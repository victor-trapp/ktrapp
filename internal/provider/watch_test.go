package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
)

func waitUntil(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for watch transition")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLivePodsListOnceAndWatchScopedChanges(t *testing.T) {
	k, api := fakeKube(t)
	var lists, watches, metrics atomic.Int32
	stopped := make(chan struct{})
	api.set("/api/v1/namespaces/lab/pods", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" {
			t.Errorf("unexpected verb %s", r.Method)
		}
		if q.Get("watch") != "true" {
			lists.Add(1)
			if q.Get("resourceVersion") != "0" {
				t.Error("uncached pod list")
			}
			fmt.Fprint(w, `{"kind":"PodList","apiVersion":"v1","metadata":{"resourceVersion":"81"},"items":[{"metadata":{"name":"old","namespace":"lab"}}]}`)
			return
		}
		if watches.Add(1) != 1 {
			t.Error("duplicate watch")
			return
		}
		defer close(stopped)
		if q.Get("resourceVersion") != "81" || q.Get("allowWatchBookmarks") != "true" {
			t.Error(q)
		}
		for i, typ := range []string{"ADDED", "MODIFIED", "DELETED", "BOOKMARK"} {
			name := "new"
			if typ == "DELETED" {
				name = "old"
			}
			fmt.Fprintf(w, `{"type":"%s","object":{"kind":"Pod","apiVersion":"v1","metadata":{"name":"%s","namespace":"lab","resourceVersion":"%d"}}}`+"\n", typ, name, 82+i)
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	api.set("/apis/metrics.k8s.io/v1beta1/namespaces/lab/pods", func(w http.ResponseWriter, _ *http.Request) {
		metrics.Add(1)
		fmt.Fprint(w, `{"items":[]}`)
	})
	api.set("/version", status(200, `{"gitVersion":"v1"}`))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	live := k.Scoped("lab").(*Kube).Live(ctx, true).(*Kube)
	start := live.Fetch(ctx)
	if len(start.Pods) != 1 || start.Pods[0].Name != "old" || start.Meta.CachedMetrics {
		t.Fatalf("initial: %+v", start)
	}
	c := &live.feed.pods
	waitUntil(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.rv == "85" })
	for range 12 {
		s := live.Fetch(ctx)
		if len(s.Pods) != 1 || s.Pods[0].Name != "new" || s.Pods[0].ResourceVersion != "83" || !s.Meta.CachedMetrics || s.Meta.WatchStale {
			t.Fatalf("watched: %+v", s)
		}
		s.Pods[0].Name = "mutated copy"
	}
	if start.Pods[0].Name != "old" || lists.Load() != 1 || watches.Load() != 1 || metrics.Load() != 1 {
		t.Errorf("lists %d, watches %d, metrics %d", lists.Load(), watches.Load(), metrics.Load())
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("watch leaked after cancellation")
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	for _, path := range api.seen {
		if !strings.HasPrefix(path, "/version?") && !strings.Contains(path, "/namespaces/lab/pods?") {
			t.Errorf("inactive resource requested: %s", path)
		}
	}
}

func TestWatchReconnectExpirationAndDeniedFallback(t *testing.T) {
	ctx := t.Context()
	var cache collection[Pod]
	lists := 0
	list := func(context.Context, metav1.ListOptions) (*corev1.PodList, error) {
		lists++
		return &corev1.PodList{ListMeta: metav1.ListMeta{ResourceVersion: strconv.Itoa(lists)}, Items: []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "test"}}}}, nil
	}
	versions := make(chan string, 4)
	stream := func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
		versions <- o.ResourceVersion
		switch o.ResourceVersion {
		case "1":
			f := watch.NewRaceFreeFake()
			f.Action(watch.Bookmark, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{ResourceVersion: "44"}})
			f.Stop()
			return f, nil
		case "44":
			f := watch.NewRaceFreeFake()
			status := apierrors.NewResourceExpired("compacted").ErrStatus
			f.Error(&status)
			return f, nil
		default:
			return nil, apierrors.NewForbidden(corev1.Resource("pods"), "", errors.New("list only"))
		}
	}
	read := func() {
		pods, err := readCollection(ctx, ctx, &cache, list, stream, fromCache, convertPod)
		if err != nil || len(pods) != 1 || pods[0].Name != "test" {
			t.Fatalf("lost last good rows %v / %v", pods, err)
		}
	}
	for _, want := range []string{"1", "44", "2"} {
		read()
		waitUntil(t, func() bool { cache.mu.Lock(); defer cache.mu.Unlock(); return !cache.active })
		if got := <-versions; got != want {
			t.Fatalf("resumed from %s, want %s", got, want)
		}
		if !cache.stale() {
			t.Fatal("user was not warned about a disconnected watch")
		}
		for range 5 {
			read()
		}
		cache.mu.Lock()
		cache.retry.next = time.Time{}
		cache.mu.Unlock()
	}
	read()
	if lists != 2 || !cache.paused || len(versions) != 0 {
		t.Fatalf("lists=%d paused=%v additional watches=%d", lists, cache.paused, len(versions))
	}
}

func TestReadGateHonorsServerDelayAndRecovers(t *testing.T) {
	for _, code := range []int{429, 503} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			k, api := fakeKube(t)
			now := time.Now()
			k.shared.reads.now = func() time.Time { return now }
			var hits atomic.Int32
			api.set("/api/v1/pods", func(w http.ResponseWriter, _ *http.Request) {
				if hits.Add(1) <= 2 {
					w.Header().Set("Retry-After", "30")
					w.WriteHeader(code)
					fmt.Fprintf(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","code":%d}`, code)
					return
				}
				fmt.Fprint(w, `{"kind":"PodList","apiVersion":"v1","items":[]}`)
			})
			try := func(ok bool) {
				t.Helper()
				_, err := k.client.CoreV1().Pods("").List(t.Context(), fromCache)
				if (err == nil) != ok {
					t.Fatalf("want success %t, got %v", ok, err)
				}
			}
			for i := range 2 {
				try(false)
				now = now.Add(29 * time.Second)
				try(false)
				if hits.Load() != int32(i+1) {
					t.Fatalf("retry bypassed cooldown (%d calls)", hits.Load())
				}
				now = now.Add(8 * time.Second)
			}
			try(true)
			try(true)
			if hits.Load() != 4 || len(k.shared.reads.blocked) != 0 {
				t.Fatal("success did not clear cooldown")
			}
		})
	}
	var b retryDelay
	now := time.Now()
	for _, lower := range []time.Duration{10, 20, 40, 80, 160, 300, 300} {
		b.fail(now, 0)
		if d := b.next.Sub(now); d < lower*time.Second || d >= lower*time.Second*5/4 {
			t.Fatal(d)
		}
	}
	if d := retryAfter(now.Add(2*time.Minute).UTC().Format(http.TimeFormat), now); d < 119*time.Second || d > 2*time.Minute {
		t.Error(d)
	}
}

func TestTableWatchUsesReturnedVersionAndNamespace(t *testing.T) {
	k, api := fakeKube(t)
	api.set("/apis/apps/v1/namespaces/lab/deployments", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" {
			t.Errorf("unexpected verb %s", r.Method)
		}
		if q.Get("watch") != "true" {
			if q.Get("limit") != "5000" || q.Get("resourceVersion") != "" {
				t.Errorf("lost bounded request: %s", r.URL)
			}
			fmt.Fprint(w, `{"apiVersion":"meta.k8s.io/v1","kind":"Table","metadata":{"resourceVersion":"44"},"columnDefinitions":[{"name":"Name"}],"rows":[]}`)
			return
		}
		if q.Get("resourceVersion") != "44" || !strings.Contains(r.Header.Get("Accept"), "PartialObjectMetadata") {
			t.Errorf("unexpected watch: %s / %s", r.URL, r.Header.Get("Accept"))
		}
		fmt.Fprintln(w, `{"type":"BOOKMARK","object":{"kind":"PartialObjectMetadata","apiVersion":"meta.k8s.io/v1","metadata":{"resourceVersion":"45"}}}`)
		fmt.Fprintln(w, `{"type":"MODIFIED","object":{"kind":"PartialObjectMetadata","apiVersion":"meta.k8s.io/v1","metadata":{"namespace":"lab","name":"api","resourceVersion":"46"}}}`)
	})
	table, err := k.List(t.Context(), ResDeployments, "lab")
	if err != nil || table.ResourceVersion != "44" {
		t.Fatalf("table version %s, err %v", table.ResourceVersion, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := k.WaitForTableChange(ctx, ResDeployments, "lab", table.ResourceVersion); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.seen) != 2 {
		t.Errorf("unexpected additional reads: %v", api.seen)
	}
}

func TestManualFetchNeverStartsAWATCH(t *testing.T) {
	k, api := fakeKube(t)
	api.set("/api/v1/pods", status(200, `{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"7"},"items":[{"metadata":{"name":"web"}}]}`))
	snap := k.Fetch(t.Context())
	if len(snap.Pods) != 1 || snap.Pods[0].Name != "web" {
		t.Fatal("one-shot snapshot unavailable")
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	for _, path := range api.seen {
		if strings.Contains(path, "watch=true") {
			t.Errorf("manual refresh started watch %s", path)
		}
	}
}
