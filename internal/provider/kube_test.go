package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// --- pods -------------------------------------------------------------------

func statusOf(name string, ready bool, st corev1.ContainerState) corev1.ContainerStatus {
	started := st.Running != nil
	return corev1.ContainerStatus{Name: name, Ready: ready, Started: &started, State: st}
}

var (
	running = corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	exited0 = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed"}}
)

func waiting(reason string) corev1.ContainerState {
	return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}
}

// A sidecar is an init container that never finishes, so the pod isn't stuck
// initialising.
func TestPodWithASidecarIsRunning(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	p := &corev1.Pod{
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "migrate"}, {Name: "proxy", RestartPolicy: &always}},
			Containers:     []corev1.Container{{Name: "app"}},
		},
		Status: corev1.PodStatus{
			Phase:                 corev1.PodRunning,
			InitContainerStatuses: []corev1.ContainerStatus{statusOf("migrate", true, exited0), statusOf("proxy", true, running)},
			ContainerStatuses:     []corev1.ContainerStatus{statusOf("app", true, running)},
		},
	}
	if got := convertPod(p); got.Status != "Running" || got.Ready() != "2/2" || got.Health != HealthOK {
		t.Errorf("got %s %s %v, want Running 2/2 healthy", got.Status, got.Ready(), got.Health)
	}
}

func TestCrashingInitContainerIsCounted(t *testing.T) {
	bad := statusOf("migrate", false, waiting("CrashLoopBackOff"))
	bad.RestartCount = 7
	p := &corev1.Pod{
		Spec: corev1.PodSpec{InitContainers: []corev1.Container{{Name: "migrate"}}, Containers: []corev1.Container{{Name: "app"}}},
		Status: corev1.PodStatus{
			Phase:                 corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{bad},
			ContainerStatuses:     []corev1.ContainerStatus{statusOf("app", false, waiting("PodInitializing"))},
		},
	}
	got := convertPod(p)
	if got.Status != "Init:CrashLoopBackOff" || got.Restarts != 7 || got.Waiting != "CrashLoopBackOff" || got.Health != HealthDown {
		t.Errorf("got %s, %d restarts, waiting %q, %v", got.Status, got.Restarts, got.Waiting, got.Health)
	}
}

func TestMemoryLimitNeedsEveryContainer(t *testing.T) {
	limited := corev1.Container{Name: "a", Resources: corev1.ResourceRequirements{
		Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")}}}
	if got := convertPod(&corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{limited, {Name: "b"}}}}); got.MemLim != 0 {
		t.Errorf("a pod with an unlimited container got a limit of %d", got.MemLim)
	}
	if got := convertPod(&corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{limited}}}); got.MemLim != 64<<20 {
		t.Errorf("limit = %d", got.MemLim)
	}
}

// --- a cluster that misbehaves ----------------------------------------------

// fakeAPI answers the paths it is given; everything else is an empty list.
type fakeAPI struct {
	mu   sync.Mutex
	on   map[string]http.HandlerFunc // by path prefix
	seen []string
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.seen = append(f.seen, r.URL.String())
	var h http.HandlerFunc
	for prefix, fn := range f.on {
		if strings.HasPrefix(r.URL.Path, prefix) {
			h = fn
		}
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if h != nil {
		h(w, r)
		return
	}
	fmt.Fprint(w, `{"kind":"List","apiVersion":"v1","metadata":{},"items":[]}`)
}

func (f *fakeAPI) set(prefix string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.on[prefix] = h
}

func status(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		fmt.Fprint(w, body)
	}
}

func fakeKube(t *testing.T) (*Kube, *fakeAPI) {
	t.Helper()
	api := &fakeAPI{on: map[string]http.HandlerFunc{}}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	path := filepath.Join(t.TempDir(), "config")
	cfg := fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","current-context":"t","clusters":[{"name":"c","cluster":{"server":%q}}],
		"users":[{"name":"u","user":{}}],"contexts":[{"name":"t","context":{"cluster":"c","user":"u"}}]}`, srv.URL)
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	k, err := NewKube(path, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return k, api
}

// One slow answer from metrics-server must not blank CPU and memory for a
// minute; a cluster without it must not be asked every time.
func TestMetricsBackOffAndRecover(t *testing.T) {
	const ok = `{"items":[{"metadata":{"name":"n1"},"usage":{"cpu":"100m","memory":"1Mi"}}]}`
	k, api := fakeKube(t)
	api.set("/apis/metrics.k8s.io", status(503, `{}`))
	if k.Fetch(t.Context()).Meta.KubeMetrics {
		t.Fatal("metrics from a server that is down")
	}
	api.set("/apis/metrics.k8s.io", status(200, ok))
	if k.Fetch(t.Context()).Meta.KubeMetrics {
		t.Error("the 503 cooldown was ignored")
	}
	k.shared.reads.now = func() time.Time { return time.Now().Add(15 * time.Second) }
	if !k.Fetch(t.Context()).Meta.KubeMetrics {
		t.Error("a temporary 503 was mistaken for a missing metrics API")
	}

	k, api = fakeKube(t)
	api.set("/apis/metrics.k8s.io", status(404, `{}`))
	k.Fetch(t.Context())
	api.set("/apis/metrics.k8s.io", status(200, ok))
	if k.Fetch(t.Context()).Meta.KubeMetrics {
		t.Error("a missing metrics API was asked again straight away")
	}
}

// A slow version call must not hold up the lists.
func TestSlowVersionDoesNotLoseTheLists(t *testing.T) {
	k, api := fakeKube(t)
	api.set("/version", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	api.set("/api/v1/nodes", status(200, `{"kind":"NodeList","apiVersion":"v1","metadata":{},"items":[{"metadata":{"name":"n1"}}]}`))
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	snap := k.Fetch(ctx)
	if len(snap.Nodes) != 1 || len(snap.Errors) != 0 {
		t.Errorf("%d nodes, errors %v", len(snap.Nodes), snap.Errors)
	}
}

// Listing secrets only needs their names, so the values must not be fetched.
func TestListingSecretsDoesNotFetchValues(t *testing.T) {
	k, api := fakeKube(t)
	for res, want := range map[*Resource]string{&ResSecrets: "includeObject=Metadata", &ResServices: "includeObject=Object"} {
		api.seen = nil
		if _, err := k.List(t.Context(), *res, ""); err != nil {
			t.Fatal(err)
		}
		if len(api.seen) != 1 || !strings.Contains(api.seen[0], want) {
			t.Errorf("%s: asked for %v, want %s", res.Kind, api.seen, want)
		}
	}
}

func TestTruncatedListSaysSo(t *testing.T) {
	for body, want := range map[string]bool{
		`{"kind":"Table","metadata":{"continue":"abc"},"columnDefinitions":[{"name":"Name"}],"rows":[]}`: true,
		`{"kind":"Table","metadata":{},"columnDefinitions":[{"name":"Name"}],"rows":[]}`:                 false,
		`{"kind":"ServiceList","metadata":{"continue":"abc"},"items":[]}`:                                true,
	} {
		got, err := decodeTable([]byte(body), ResServices, "")
		if err != nil || got.More != want {
			t.Errorf("%s: More = %t, %v", body, got.More, err)
		}
	}
}

// An Alertmanager that can't be read is reported every time, unless the account
// just isn't allowed to read it.
func TestUnreadableAlertmanagerKeepsSayingSo(t *testing.T) {
	const svc = "/api/v1/namespaces/monitoring/services"
	setup := func(code int, body string) (*Kube, *fakeAPI) {
		k, api := fakeKube(t)
		k.shared.am = &amService{namespace: "monitoring", name: "am", port: "9093"}
		k.shared.amChecked = time.Now()
		api.set(svc, status(code, body))
		return k, api
	}

	k, api := setup(503, `{}`)
	for i := range 3 {
		got := k.alertmanager(t.Context())
		if len(got) != 1 || got[0].Rule != "AlertmanagerUnreachable" {
			t.Fatalf("refresh %d: %+v", i+1, got)
		}
	}
	if len(api.seen) != 1 {
		t.Fatalf("overloaded Alertmanager received %d requests during cooldown", len(api.seen))
	}
	api.set(svc, status(200, `[]`))
	k.shared.reads.now = func() time.Time { return time.Now().Add(15 * time.Second) }
	if got := k.alertmanager(t.Context()); len(got) != 0 {
		t.Errorf("back up, but still %+v", got)
	}

	k, _ = setup(200, `<html>a login page</html>`)
	if got := k.alertmanager(t.Context()); len(got) != 1 {
		t.Errorf("a page that is not alerts read as %+v, want a warning", got)
	}

	k, _ = setup(403, `{"kind":"Status","status":"Failure","reason":"Forbidden","code":403}`)
	if got := k.alertmanager(t.Context()); len(got) != 0 || !k.shared.amDisabled {
		t.Errorf("no permission: %+v, disabled %t", got, k.shared.amDisabled)
	}
}

// --- drain ------------------------------------------------------------------

func podJSON(name, owner, extra string) string {
	ref := ""
	if owner != "" {
		kind, n, _ := strings.Cut(owner, "/")
		ref = fmt.Sprintf(`,"ownerReferences":[{"apiVersion":"apps/v1","kind":%q,"name":%q,"uid":"u","controller":true}]`, kind, n)
	}
	return fmt.Sprintf(`{"metadata":{"name":%q,"namespace":"default"%s%s}}`, name, ref, extra)
}

func podList(pods ...string) http.HandlerFunc {
	return status(200, `{"kind":"PodList","apiVersion":"v1","metadata":{},"items":[`+strings.Join(pods, ",")+`]}`)
}

func evictions(api *fakeAPI) (names []string) {
	api.mu.Lock()
	defer api.mu.Unlock()
	for _, u := range api.seen {
		u, _, _ = strings.Cut(u, "?")
		if p, ok := strings.CutSuffix(u, "/eviction"); ok {
			names = append(names, p[strings.LastIndex(p, "/")+1:])
		}
	}
	return names
}

func TestDrainEvictsWhatAControllerBringsBack(t *testing.T) {
	k, api := fakeKube(t)
	api.set("/api/v1/pods", podList(
		podJSON("agent-x", "DaemonSet/agent", ""),
		podJSON("etcd-n1", "", `,"annotations":{"kubernetes.io/config.mirror":"abc"}`),
		podJSON("web-1", "ReplicaSet/web-5f", ""),
		podJSON("db-0", "StatefulSet/db", ""),
		podJSON("web-2", "ReplicaSet/web-5f", `,"deletionTimestamp":"2026-01-01T00:00:00Z"`),
		podJSON("web-3", "ReplicaSet/web-5f", ""),
	))
	api.set("/api/v1/namespaces/default/pods/web-1/eviction", status(201, `{"kind":"Status","apiVersion":"v1","status":"Success"}`))
	api.set("/api/v1/namespaces/default/pods/db-0/eviction", status(429,
		`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"TooManyRequests","code":429,"message":"Cannot evict pod as it would violate the pod's disruption budget."}`))
	api.set("/api/v1/namespaces/default/pods/web-3/eviction", status(404,
		`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))

	st, err := k.Drain(context.Background(), "n1")
	if err != nil {
		t.Fatal(err)
	}
	// web-3 is gone already, web-2 is on its way out.
	if st.Left != 3 || st.Blocked != "default/db-0" {
		t.Errorf("drain = %+v, want 3 left, blocked by default/db-0", st)
	}
	if got := strings.Join(evictions(api), " "); got != "web-1 db-0 web-3" {
		t.Errorf("evicted %q, want web-1 db-0 web-3", got)
	}
	if !strings.Contains(strings.Join(api.seen, " "), "fieldSelector=spec.nodeName%3Dn1") {
		t.Errorf("pods were not listed by node: %q", api.seen)
	}
}

// Evicting a pod nothing owns deletes it for good, so the drain stops before
// it evicts anything.
func TestDrainRefusesABarePod(t *testing.T) {
	k, api := fakeKube(t)
	api.set("/api/v1/pods", podList(podJSON("web-1", "ReplicaSet/web-5f", ""), podJSON("debug", "", "")))
	_, err := k.Drain(context.Background(), "n1")
	if err == nil || !strings.Contains(err.Error(), "default/debug has no controller") {
		t.Fatalf("err = %v", err)
	}
	if got := evictions(api); len(got) != 0 {
		t.Errorf("evicted %q", got)
	}
}

func TestManages(t *testing.T) {
	for _, c := range []struct {
		group, kind string
		want        bool
	}{
		{"argoproj.io", "Application", true}, {"argoproj.io", "AppProject", false},
		{"kustomize.toolkit.fluxcd.io", "Kustomization", true}, {"helm.toolkit.fluxcd.io", "HelmRelease", true},
		{"cluster.x-k8s.io", "Cluster", true}, {"apps", "Deployment", false},
	} {
		if got := Manages(Resource{Group: c.group, Kind: c.kind}); got != c.want {
			t.Errorf("%s/%s = %t", c.group, c.kind, got)
		}
	}
}

func TestLastLineFromManyWriters(t *testing.T) {
	l := &LastLine{}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { fmt.Fprintln(l, "connection refused") })
	}
	wg.Wait()
	if l.String() != "connection refused" {
		t.Errorf("got %q", l)
	}
}
