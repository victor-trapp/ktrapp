package alert

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

func fixtureSnapshot(t *testing.T) provider.Snapshot {
	t.Helper()
	f := provider.NewFixture()
	ctx := context.Background()
	return provider.Combine(f.Hypervisor().Fetch(ctx), f.Cluster().Fetch(ctx))
}

func rules(alerts []provider.Alert) map[string]provider.Alert {
	m := map[string]provider.Alert{}
	for _, a := range alerts {
		m[a.Rule+" "+a.Subject] = a
	}
	return m
}

// The demo lab is built to trigger these. If one is missing, either a rule
// broke or the fixture changed.
func TestFixtureTripsTheExpectedRules(t *testing.T) {
	got := rules(Evaluate(fixtureSnapshot(t), time.Now()))

	want := map[string]provider.Severity{
		"PodCrashLooping pod reporting/reports-757b4fff7-fvf2v":  provider.SeverityCritical,
		"PodImagePullFailing pod production/web-6c4b9d7f8-zz9kp": provider.SeverityCritical,
		"PodPending pod batch/memory-hog-5c8d7f6b9-8m2kd":        provider.SeverityWarning,
		"PodNotReady pod vault/vault-0":                          provider.SeverityWarning,
		"PodOOMKilled pod production/api-7b6c5d4f3-hh2lm":        provider.SeverityWarning,
		"HostMemoryHigh host pve1":                               provider.SeverityWarning,
		"StorageFilling storage pve2/local-lvm":                  provider.SeverityWarning,
		"VMPaused vm staging (204)":                              provider.SeverityWarning,
		"DeploymentUnavailable deployment reporting/reports":     provider.SeverityCritical,
		"StatefulSetUnavailable statefulset vault/vault":         provider.SeverityCritical,
		"DeploymentUnavailable deployment production/web":        provider.SeverityWarning,
	}
	for key, sev := range want {
		a, ok := got[key]
		if !ok {
			t.Errorf("missing alert %q", key)
			continue
		}
		if a.Severity != sev {
			t.Errorf("%q severity = %s, want %s", key, a.Severity, sev)
		}
	}

	// Healthy things must stay quiet.
	for key := range got {
		for _, quiet := range []string{"coredns", "argocd-server", "edge-worker-01", "bastion"} {
			if strings.Contains(key, quiet) {
				t.Errorf("unexpected alert %q", key)
			}
		}
	}
}

func TestPendingAlertExplainsItselfWithTheLatestEvent(t *testing.T) {
	got := rules(Evaluate(fixtureSnapshot(t), time.Now()))
	a := got["PodPending pod batch/memory-hog-5c8d7f6b9-8m2kd"]
	if !strings.Contains(a.Summary, "Insufficient memory") {
		t.Errorf("pending alert does not carry the scheduler's reason: %q", a.Summary)
	}
}

func TestStoppedNodeVMIsCritical(t *testing.T) {
	s := provider.Snapshot{
		VMs:   []provider.VM{{ID: 102, Name: "k8s-cp-01", Host: "pve1", Status: "stopped"}},
		Nodes: []provider.Node{{Name: "k8s-cp-01", Status: "NotReady"}},
	}
	s.Link()
	got := rules(Evaluate(s, time.Now()))
	if a, ok := got["NodeVMNotRunning vm k8s-cp-01 (102)"]; !ok || a.Severity != provider.SeverityCritical {
		t.Errorf("stopped node VM not critical: %+v", got)
	}
	if _, ok := got["NodeNotReady node k8s-cp-01"]; !ok {
		t.Error("NotReady node not reported")
	}
}

func TestStoppedPlainVMIsQuiet(t *testing.T) {
	s := provider.Snapshot{VMs: []provider.VM{{ID: 203, Name: "edge-worker-01", Status: "stopped"}}}
	if got := Evaluate(s, time.Now()); len(got) != 0 {
		t.Errorf("a deliberately stopped VM raised %v", got)
	}
}

func TestGraceWindows(t *testing.T) {
	now := time.Now()
	s := provider.Snapshot{Pods: []provider.Pod{
		{Namespace: "a", Name: "just-created", Phase: "Pending", Created: now.Add(-time.Minute)},
		{Namespace: "a", Name: "just-unready", Phase: "Running", ReadyN: 0, TotalN: 1, NotReadySince: now.Add(-time.Minute)},
		{Namespace: "a", Name: "old-oom", Phase: "Running", ReadyN: 1, TotalN: 1,
			LastTermination: "OOMKilled (exit 137)", LastTerminatedAt: now.Add(-3 * time.Hour)},
		{Namespace: "a", Name: "done", Phase: "Succeeded"},
	}}
	if got := Evaluate(s, now); len(got) != 0 {
		t.Errorf("alerts inside grace windows: %+v", got)
	}
}

func TestSourceErrorsBecomeAlerts(t *testing.T) {
	s := provider.Snapshot{Errors: []error{&provider.SourceError{Source: "proxmox", Err: errors.New("dial tcp 10.0.0.10:8006: i/o timeout")}}}
	got := Evaluate(s, time.Now())
	if len(got) != 1 || got[0].Rule != "SourceUnreachable" || got[0].Subject != "proxmox" {
		t.Errorf("got %+v", got)
	}
}

func TestOrderingIsWorstFirst(t *testing.T) {
	got := Evaluate(fixtureSnapshot(t), time.Now())
	for i := 1; i < len(got); i++ {
		if got[i].Severity > got[i-1].Severity {
			t.Fatalf("alert %d (%s) outranks alert %d (%s)", i, got[i].Severity, i-1, got[i-1].Severity)
		}
	}
	c, w, _ := Counts(got)
	if c == 0 || w == 0 {
		t.Errorf("counts = %d critical, %d warning", c, w)
	}
}
