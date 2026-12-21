package provider

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const (
	loadPods    = 1000
	loadMinutes = 10
	loadRefresh = 5 * time.Second // the default --interval
)

var loadKinds = map[string]string{
	"pods": "Pod", "nodes": "Node", "events": "Event", "services": "Service",
	"deployments": "Deployment", "statefulsets": "StatefulSet", "daemonsets": "DaemonSet",
}

// loadAPI answers in memory, so synctest can run minutes of refreshing in
// moments. One pod changes every second. It counts what the API server is
// asked for.
type loadAPI struct {
	pods []byte
	down bool // answer everything with 429

	mu                              sync.Mutex
	lists, watches, metrics, others int
	podsSent                        int
}

func (a *loadAPI) requests() int { return a.lists + a.watches + a.metrics + a.others }

func (a *loadAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	path, q := r.URL.Path, r.URL.Query()
	pods := path == "/api/v1/pods"
	resp := &http.Response{StatusCode: 200, Request: r, Header: http.Header{"Content-Type": {"application/json"}}}
	kind := loadKinds[path[strings.LastIndex(path, "/")+1:]]
	version := "v1"
	if strings.HasPrefix(path, "/apis/apps/") {
		version = "apps/v1"
	}
	body := fmt.Appendf(nil, `{"kind":"%sList","apiVersion":"%s","metadata":{"resourceVersion":"1"},"items":[]}`, kind, version)
	switch {
	case q.Get("watch") == "true":
		a.watches++
		if !a.down {
			resp.Body = a.stream(r.Context(), q.Get("timeoutSeconds"), pods)
			return resp, nil
		}
	case strings.HasPrefix(path, "/apis/metrics.k8s.io/"):
		a.metrics++
	case path == "/version":
		a.others++
		body = []byte(`{"gitVersion":"v1"}`)
	default:
		a.lists++
		if pods && !a.down {
			a.podsSent += loadPods
			body = a.pods
		}
	}
	if a.down {
		resp.StatusCode = http.StatusTooManyRequests
		resp.Header.Set("Retry-After", "1")
		body = []byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","code":429}`)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

// stream is a watch that ends when the client asked it to, as the real one does.
func (a *loadAPI) stream(ctx context.Context, timeout string, pods bool) io.ReadCloser {
	seconds, _ := strconv.Atoi(timeout)
	r, w := io.Pipe()
	go func() {
		defer w.Close()
		end := time.After(time.Duration(seconds) * time.Second)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				return
			case <-end:
				return
			case <-tick.C:
			}
			if !pods {
				continue
			}
			a.mu.Lock()
			a.podsSent++
			a.mu.Unlock()
			if _, err := fmt.Fprintf(w, `{"type":"MODIFIED","object":{"kind":"Pod","apiVersion":"v1","metadata":{"name":"pod-%d","namespace":"lab","resourceVersion":"%d"}}}`+"\n", i%loadPods, i+2); err != nil {
				return
			}
		}
	}()
	return r
}

// refresh does what the UI does for loadMinutes: a Fetch every five seconds.
// live is how it runs; without it, every Fetch lists everything again.
func refresh(t *testing.T, live, podsOnly, down bool) *loadAPI {
	t.Helper()
	k, _ := fakeKube(t)
	items := make([]string, loadPods)
	for i := range items {
		items[i] = fmt.Sprintf(`{"metadata":{"name":"pod-%d","namespace":"lab","resourceVersion":"1"}}`, i)
	}
	api := &loadAPI{down: down, pods: []byte(`{"kind":"PodList","apiVersion":"v1","metadata":{"resourceVersion":"1"},"items":[` + strings.Join(items, ",") + `]}`)}
	synctest.Test(t, func(t *testing.T) {
		client := func(c *rest.Config) kubernetes.Interface {
			c = rest.CopyConfig(c)
			c.Transport = api
			cs, err := kubernetes.NewForConfig(c)
			if err != nil {
				t.Fatal(err)
			}
			return cs
		}
		k.client, k.stream = client(k.restCfg), client(k.streamCfg)
		var p Provider = k
		ctx, cancel := context.WithCancel(t.Context())
		if live {
			p = k.Live(ctx, podsOnly)
		}
		for range loadMinutes * time.Minute / loadRefresh {
			s := p.Fetch(ctx)
			if !down && len(s.Pods) != loadPods {
				t.Fatalf("%d pods: %v", len(s.Pods), s.Errors)
			}
			// A paused watch would make the numbers look better than they are.
			if live && !down && s.Meta.WatchStale {
				t.Fatal("a watch is not running")
			}
			time.Sleep(loadRefresh)
		}
		cancel()
		synctest.Wait()
	})
	return api
}

// TestLoadOnTheAPIServer backs the numbers in the README. Run it with -v to see
// them. The limits fail if a refresh ever goes back to listing everything.
func TestLoadOnTheAPIServer(t *testing.T) {
	report := func(name string, a *loadAPI) {
		t.Logf("%-28s %5d requests: %4d lists, %3d watches, %4d metrics, %d other; %7d pods sent",
			name, a.requests(), a.lists, a.watches, a.metrics, a.others, a.podsSent)
	}
	live, pods := refresh(t, true, false, false), refresh(t, true, true, false)
	polled, down := refresh(t, false, false, false), refresh(t, true, false, true)
	report("watching", live)
	report("watching pods only", pods)
	report("listing on every refresh", polled)
	report("watching, all answers 429", down)

	// Six kinds and up to three Alertmanager lookups every five minutes.
	if live.lists > 6+3*3 {
		t.Errorf("%d lists, want each kind listed once", live.lists)
	}
	// Watches last 5 to 7 minutes, so ten minutes need two of each.
	if live.watches != 6*2 {
		t.Errorf("%d watches, want two for each kind", live.watches)
	}
	if limit := 2 * 2 * loadMinutes; live.metrics > limit {
		t.Errorf("%d metrics reads, want at most %d", live.metrics, limit)
	}
	if pods.lists != 1 || pods.requests() >= live.requests() {
		t.Errorf("the pods view took %d requests, %d of them lists", pods.requests(), pods.lists)
	}
	if polled.requests() < 10*live.requests() {
		t.Errorf("watching took %d requests and listing %d", live.requests(), polled.requests())
	}
	if down.requests() > live.requests() {
		t.Errorf("an overloaded API server got %d requests, a healthy one %d", down.requests(), live.requests())
	}
}
