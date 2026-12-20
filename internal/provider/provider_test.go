package provider

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestSortPutsUnhealthyFirst(t *testing.T) {
	s := Snapshot{
		Pods: []Pod{
			{Name: "healthy-a", Namespace: "ns", Health: HealthOK},
			{Name: "broken", Namespace: "ns", Health: HealthDown},
			{Name: "healthy-b", Namespace: "ns", Health: HealthOK},
			{Name: "degraded", Namespace: "ns", Health: HealthWarning},
		},
	}
	s.Sort()

	want := []string{"broken", "degraded", "healthy-a", "healthy-b"}
	for i, name := range want {
		if s.Pods[i].Name != name {
			t.Errorf("pod %d = %q, want %q", i, s.Pods[i].Name, name)
		}
	}
}

func TestSortIsStableWithinAHealthLevel(t *testing.T) {
	s := Snapshot{Nodes: []Node{{Name: "zulu", Health: HealthOK}, {Name: "alpha", Health: HealthOK}}}
	s.Sort()
	if s.Nodes[0].Name != "alpha" {
		t.Errorf("nodes not name-sorted within a health level: got %q first", s.Nodes[0].Name)
	}
}

func TestSortEventsNewestFirst(t *testing.T) {
	now := time.Now()
	s := Snapshot{Events: []Event{{Reason: "old", Last: now.Add(-time.Hour)}, {Reason: "new", Last: now.Add(-time.Minute)}}}
	s.Sort()
	if s.Events[0].Reason != "new" {
		t.Errorf("events[0] = %q, want newest first", s.Events[0].Reason)
	}
}

func TestLinkJoinsVMsToNodesByName(t *testing.T) {
	s := Snapshot{
		VMs: []VM{
			{ID: 102, Name: "k8s-cp-01", Host: "pve1"},
			{ID: 101, Name: "bastion", Host: "pve1"},
			{ID: 300, Name: "Worker-01.lab.local", Host: "pve2"},
		},
		Nodes: []Node{{Name: "k8s-cp-01"}, {Name: "worker-01"}},
	}
	s.Link()

	if s.VMs[0].KubeNode != "k8s-cp-01" || s.Nodes[0].VM != "pve1/102" {
		t.Errorf("exact name not linked: vm=%q node=%q", s.VMs[0].KubeNode, s.Nodes[0].VM)
	}
	if s.VMs[1].KubeNode != "" {
		t.Errorf("bastion linked to %q, want nothing", s.VMs[1].KubeNode)
	}
	if s.VMs[2].KubeNode != "worker-01" {
		t.Errorf("case/domain-insensitive link missing: %q", s.VMs[2].KubeNode)
	}
}

func TestFixtureIsUsableWithoutACluster(t *testing.T) {
	f := NewFixture()
	k := f.Cluster().Fetch(context.Background())
	p := f.Hypervisor().Fetch(context.Background())

	if len(k.Errors)+len(p.Errors) != 0 {
		t.Fatalf("fixture returned errors: %v %v", k.Errors, p.Errors)
	}
	if len(k.Nodes) == 0 || len(k.Pods) == 0 || len(k.Events) == 0 || len(p.VMs) == 0 || len(p.Hosts) == 0 {
		t.Fatal("fixture returned an empty snapshot")
	}
}

// The fixture must include unhealthy rows, or the warning and error styling is
// never exercised by anyone running the demo.
func TestFixtureCoversEveryHealthState(t *testing.T) {
	snap := NewFixture().Cluster().Fetch(context.Background())

	seen := map[Health]bool{}
	for _, p := range snap.Pods {
		seen[p.Health] = true
	}
	for _, h := range []Health{HealthOK, HealthWarning, HealthDown} {
		if !seen[h] {
			t.Errorf("no fixture pod with health %s", h)
		}
	}
}

func TestFixtureRespectsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if snap := NewFixture().Cluster().Fetch(ctx); len(snap.Errors) == 0 {
		t.Error("cancelled context produced no error")
	}
}

func TestFixtureDeleteReplacesOwnedPod(t *testing.T) {
	f := NewFixture()
	c := f.Cluster()
	ref := Ref{Res: ResPods, Namespace: "sandbox", Name: "nginx-7c79c4bf97-tl5w2"}
	if err := c.Delete(context.Background(), ref, false); err != nil {
		t.Fatal(err)
	}
	snap := c.Fetch(context.Background())
	var replacement bool
	for _, p := range snap.Pods {
		if p.Name == ref.Name {
			t.Fatal("deleted pod still present")
		}
		if p.Namespace == "sandbox" && strings.HasPrefix(p.Name, "nginx-7c79c4bf97-") {
			replacement = true
		}
	}
	if !replacement {
		t.Error("ReplicaSet-owned pod was not replaced")
	}
}

func TestSecretsAreMaskedUnlessRevealed(t *testing.T) {
	c := NewFixture().Cluster()
	ref := Ref{Res: ResSecrets, Namespace: "production", Name: "db-credentials"}

	masked, err := c.YAML(context.Background(), ref, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"correct-horse", "Y29ycmVjdC1ob3JzZQ", "last-applied-configuration"} {
		if strings.Contains(masked, leak) {
			t.Errorf("masked YAML contains %q:\n%s", leak, masked)
		}
	}
	if !strings.Contains(masked, "<hidden: 28 bytes>") {
		t.Errorf("masked YAML does not say how big the value is:\n%s", masked)
	}
	if strings.Contains(masked, "managedFields") {
		t.Error("managedFields not stripped")
	}

	revealed, err := c.YAML(context.Background(), ref, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(revealed, "correct-horse-battery-staple") {
		t.Errorf("revealed YAML does not show the decoded value:\n%s", revealed)
	}
}

func TestDeleteRefusesHighBlastRadiusKinds(t *testing.T) {
	for _, res := range []Resource{
		ResNamespaces, ResNodes,
		{Group: "apiextensions.k8s.io", Plural: "customresourcedefinitions", Kind: "CustomResourceDefinition"},
		{Plural: "persistentvolumes", Kind: "PersistentVolume"},
		{Plural: "persistentvolumeclaims", Kind: "PersistentVolumeClaim", Namespaced: true},
	} {
		if err := CanDelete(res); err == nil {
			t.Errorf("CanDelete(%s) allowed it", res.Kind)
		}
		err := NewFixture().Cluster().Delete(context.Background(), Ref{Res: res, Name: "x"}, false)
		if err == nil {
			t.Errorf("Delete(%s) went through", res.Kind)
		}
	}
	if err := CanDelete(ResPods); err != nil {
		t.Errorf("pods should be deletable: %v", err)
	}
}

func TestForceDeleteIsPodsOnly(t *testing.T) {
	k := &Kube{}
	err := k.Delete(context.Background(), Ref{Res: ResDeployments, Namespace: "a", Name: "b"}, true)
	if err == nil || !strings.Contains(err.Error(), "only pods") {
		t.Errorf("force delete of a deployment: %v", err)
	}
}

func TestParsePortPair(t *testing.T) {
	good := map[string][2]int{"8080:80": {8080, 80}, "8200": {8200, 8200}, " 9090 : 9093 ": {9090, 9093}}
	for in, want := range good {
		l, r, err := ParsePortPair(in)
		if err != nil || l != want[0] || r != want[1] {
			t.Errorf("ParsePortPair(%q) = %d,%d,%v", in, l, r, err)
		}
	}
	for _, in := range []string{"", "80", "80:80", "abc", "8080:0", "8080:70000", "1e3:80", "-1:80", "8080:80:90", "123456"} {
		if _, _, err := ParsePortPair(in); err == nil {
			t.Errorf("ParsePortPair(%q) accepted", in)
		}
	}
}

func TestFindResource(t *testing.T) {
	list := []Resource{
		ResPods, ResDeployments,
		{Version: "v1", Plural: "events", Singular: "event", Kind: "Event", ShortNames: []string{"ev"}},
		{Group: "events.k8s.io", Version: "v1", Plural: "events", Singular: "event", Kind: "Event", ShortNames: []string{"ev"}},
		{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Plural: "kustomizations", Singular: "kustomization",
			Kind: "Kustomization", ShortNames: []string{"ks"}},
	}
	cases := map[string]string{
		"po": "pods", "Pods": "pods", "pod": "pods", "deploy": "deployments.apps",
		"deployments.apps": "deployments.apps", "ev": "events", "events.events.k8s.io": "events.events.k8s.io",
		"ks": "kustomizations.kustomize.toolkit.fluxcd.io", "kustomization": "kustomizations.kustomize.toolkit.fluxcd.io",
	}
	for in, want := range cases {
		r, ok := FindResource(list, in)
		if !ok || r.ID() != want {
			t.Errorf("FindResource(%q) = %q,%v want %q", in, r.ID(), ok, want)
		}
	}
	if _, ok := FindResource(list, "nope"); ok {
		t.Error("FindResource matched nonsense")
	}
}

func TestAPIPathEscapes(t *testing.T) {
	got := apiPath(ResPods, "../../secrets", "x/y")
	if strings.Count(got, "/") != 6 || strings.Contains(got, "/../") {
		t.Errorf("apiPath did not escape: %s", got)
	}
	if dots := apiPath(ResPods, "..", ".."); strings.Contains(dots, "/..") {
		t.Errorf("dot segments not encoded: %s", dots)
	}
	if p := apiPath(ResDeployments, "", ""); p != "/apis/apps/v1/deployments" {
		t.Errorf("cluster-wide path = %s", p)
	}
}

func TestValidNamespace(t *testing.T) {
	for _, ok := range []string{"default", "kube-system", "a", "demo-lab2"} {
		if !ValidNamespace(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"", "-x", "x-", "Kube", "a/b", "..", "a b", strings.Repeat("a", 64)} {
		if ValidNamespace(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestKubectlCommandPinsContextAndUsesNoShellInterpolation(t *testing.T) {
	ref := Ref{Res: ResPods, Namespace: "demo-lab", Name: "edge-0"}
	cmd, err := kubectlCommand("/tmp/kc", "--evil-context", CommandShell, ref, "app")
	if err != nil {
		t.Skipf("kubectl not on PATH: %v", err)
	}
	args := strings.Join(cmd.Args[1:], " ")
	for _, want := range []string{"--kubeconfig=/tmp/kc", "--context=--evil-context", "--namespace=demo-lab", "--container=app", "edge-0 -- sh -c"} {
		if !strings.Contains(args, want) {
			t.Errorf("argv %q missing %q", args, want)
		}
	}
	if _, err := kubectlCommand("", "c", CommandShell, Ref{Res: ResDeployments, Name: "x"}, ""); err == nil {
		t.Error("shell into a deployment was allowed")
	}
}

func TestDecodeTableKeepsPriorityZeroColumnsAndJudgesHealth(t *testing.T) {
	body := []byte(`{"kind":"Table","apiVersion":"meta.k8s.io/v1",
	 "columnDefinitions":[{"name":"Name","type":"string","priority":0},{"name":"Ready","type":"string","priority":0},
	   {"name":"Containers","type":"string","priority":1}],
	 "rows":[{"cells":["web","1/3","nginx"],"object":{"metadata":{"name":"web","namespace":"prod"},
	   "spec":{"replicas":3,"selector":{"matchLabels":{"app":"web"}}},"status":{"readyReplicas":1}}},
	   {"cells":["bad\u001b]52;c;aGk=\u0007","0/1","x"],"object":{"metadata":{"name":"bad","namespace":"prod"},
	   "spec":{"replicas":1},"status":{}}}]}`)
	tb, err := decodeTable(body, ResDeployments, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tb.Columns, ",") != "NAMESPACE,NAME,READY" {
		t.Errorf("columns = %v", tb.Columns)
	}
	if tb.Rows[0].Health != HealthWarning || tb.Rows[1].Health != HealthDown {
		t.Errorf("health = %v, %v", tb.Rows[0].Health, tb.Rows[1].Health)
	}
	if tb.Rows[0].Selector["app"] != "web" {
		t.Errorf("selector = %v", tb.Rows[0].Selector)
	}
	if tb.Rows[1].Cells[1] != "bad" {
		t.Errorf("escape sequence survived into a cell: %q", tb.Rows[1].Cells[1])
	}
}

func TestObjectHealthConventions(t *testing.T) {
	cases := []struct {
		name string
		kind string
		obj  map[string]any
		want Health
	}{
		{"flux ready", "Kustomization", map[string]any{"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": "True"}}}}, HealthOK},
		{"flux failing", "HelmRelease", map[string]any{"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": "False"}}}}, HealthDown},
		{"flux suspended", "Kustomization", map[string]any{"spec": map[string]any{"suspend": true}}, HealthUnknown},
		{"argo degraded", "Application", map[string]any{"status": map[string]any{"health": map[string]any{"status": "Degraded"}}}, HealthDown},
		{"argo out of sync", "Application", map[string]any{"status": map[string]any{
			"health": map[string]any{"status": "Healthy"}, "sync": map[string]any{"status": "OutOfSync"}}}, HealthWarning},
		{"configmap", "ConfigMap", map[string]any{"data": map[string]any{}}, HealthUnknown},
		{"deployment stuck", "Deployment", map[string]any{"spec": map[string]any{"replicas": 2.0}, "status": map[string]any{
			"readyReplicas": 2.0, "conditions": []any{map[string]any{"type": "Progressing", "status": "False", "reason": "ProgressDeadlineExceeded"}}}}, HealthDown},
		{"terminating", "ConfigMap", map[string]any{"metadata": map[string]any{"deletionTimestamp": "2026-01-01T00:00:00Z"}}, HealthWarning},
		{"pvc pending", "PersistentVolumeClaim", map[string]any{"status": map[string]any{"phase": "Pending"}}, HealthWarning},
	}
	for _, tc := range cases {
		if got := ObjectHealth(tc.kind, tc.obj); got != tc.want {
			t.Errorf("%s: got %s want %s", tc.name, got, tc.want)
		}
	}
}

func TestShortDuration(t *testing.T) {
	cases := map[time.Duration]string{
		30 * time.Second: "30s", 5*time.Minute + 10*time.Second: "5m10s", 42 * time.Minute: "42m",
		3*time.Hour + 4*time.Minute: "3h4m", 30 * time.Hour: "30h", 3*24*time.Hour + 4*time.Hour: "3d4h",
		40 * 24 * time.Hour: "40d", -time.Second: "0s",
	}
	for d, want := range cases {
		if got := ShortDuration(d); got != want {
			t.Errorf("ShortDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestParseAlertmanagerSkipsHeartbeatsAndMapsTargets(t *testing.T) {
	body := []byte(`[
	 {"labels":{"alertname":"Watchdog","severity":"none"},"annotations":{},"startsAt":"2026-12-19T10:00:00Z","status":{"state":"active"}},
	 {"labels":{"alertname":"KubePodCrashLooping","severity":"warning","namespace":"prod","pod":"api-1"},
	  "annotations":{"summary":"Pod is crash looping.\u001b[2J"},"startsAt":"2026-12-19T10:00:00Z","status":{"state":"active"}},
	 {"labels":{"alertname":"NodeDown","severity":"critical","node":"n1"},"annotations":{"description":"gone"},
	  "startsAt":"2026-12-19T10:00:00Z","status":{"state":"active"}}]`)
	alerts, err := ParseAlertmanager(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 2 {
		t.Fatalf("got %d alerts, want 2 (Watchdog dropped)", len(alerts))
	}
	if alerts[0].Target.Kind != "pod" || alerts[0].Severity != SeverityWarning || alerts[0].Summary != "Pod is crash looping." {
		t.Errorf("first alert = %+v", alerts[0])
	}
	if alerts[1].Target.Kind != "node" || alerts[1].Severity != SeverityCritical {
		t.Errorf("second alert = %+v", alerts[1])
	}
}

func TestNewAlertmanagerRejectsCredentialsAndOddSchemes(t *testing.T) {
	for _, u := range []string{"ftp://am:9093", "http://user:pw@am:9093", "am:9093", "http://"} {
		if _, err := NewAlertmanager(u); err == nil {
			t.Errorf("NewAlertmanager(%q) accepted", u)
		}
	}
}
