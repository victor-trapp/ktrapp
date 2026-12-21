package ui

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// finishJob plays the node job's timers, which never fire in tests, until the
// job ends.
func (r *rig) finishJob() {
	r.t.Helper()
	for i := 0; r.a.job != nil; i++ {
		if i == 50 {
			r.t.Fatalf("job still running: %s", r.a.job.status())
		}
		r.send(jobTickMsg{id: r.a.job.id, step: r.a.job.step})
	}
}

// wantCallsLike matches the calls, joined by |, against a pattern.
func (r *rig) wantCallsLike(pattern string) {
	r.t.Helper()
	if got := strings.Join(r.calls, "|"); !regexp.MustCompile("^" + pattern + "$").MatchString(got) {
		r.t.Fatalf("API calls = %q, want %s", r.calls, pattern)
	}
}

func (r *rig) cordoned(node string) bool {
	r.t.Helper()
	n, ok := r.a.nodeNamed(node)
	if !ok {
		r.t.Fatalf("no node %s", node)
	}
	return n.Unschedulable
}

func TestNodeRebootDrainsFirst(t *testing.T) {
	r := newRig(t, nil)
	r.find("3", "k8s-worker-01").press("R", "k8s-worker-01", "enter")
	r.wantCalls("cordon k8s-worker-01 true", "drain k8s-worker-01")
	r.wantScreen("REBOOTING K8S-WORKER-01", "rebooting k8s-worker-01: draining")

	r.finishJob()
	r.wantCallsLike(`cordon k8s-worker-01 true(\|drain k8s-worker-01)+\|power k8s-worker-01 reboot\|cordon k8s-worker-01 false`)
	r.wantScreen("k8s-worker-01 rebooted, is Ready and uncordoned")
	if r.cordoned("k8s-worker-01") {
		t.Error("node still cordoned")
	}
	for _, p := range r.a.snap.Pods {
		if p.Node == "k8s-worker-01" && !strings.HasPrefix(p.Owner, "DaemonSet/") {
			t.Errorf("%s is still on the node", p.Name)
		}
	}
}

func TestNodeShutdownStaysCordoned(t *testing.T) {
	r := newRig(t, nil)
	r.find("3", "k8s-worker-01").press("D", "k8s-worker-01", "enter")
	r.finishJob()
	r.wantCallsLike(`cordon k8s-worker-01 true(\|drain k8s-worker-01)+\|power k8s-worker-01 shutdown`)
	r.wantScreen("It stays cordoned")
	if !r.cordoned("k8s-worker-01") {
		t.Error("a shut-down node was uncordoned")
	}
}

// A drain that fails leaves the node up, so it must take pods again, and the
// reason must not be lost behind "uncordoned".
func TestFailedDrainUncordonsAndRebootsNothing(t *testing.T) {
	r := newRig(t, func(o *Options) {
		k := o.Kube.(spyCluster)
		k.failDrain = errors.New("pod default/debug has no controller")
		o.Kube = k
	})
	r.find("3", "k8s-worker-01").press("R", "k8s-worker-01", "enter")
	r.wantCalls("cordon k8s-worker-01 true", "drain k8s-worker-01", "cordon k8s-worker-01 false")
	r.wantScreen("default/debug has no controller")
	if r.a.job != nil || r.cordoned("k8s-worker-01") {
		t.Error("job still running or node still cordoned")
	}
}

func TestRebootKeepsACordonItDidNotMake(t *testing.T) {
	r := newRig(t, nil)
	r.find("4", "k8s-worker-01").press("c")
	r.wantScreen("Cordon node k8s-worker-01")
	r.press("y")
	if !r.cordoned("k8s-worker-01") {
		t.Fatal("c did not cordon")
	}

	r.calls = nil
	r.find("3", "k8s-worker-01").press("R", "k8s-worker-01", "enter")
	r.finishJob()
	r.wantCallsLike(`(drain k8s-worker-01\|)+power k8s-worker-01 reboot`)
	r.wantScreen("It was cordoned before, so it stays cordoned")

	r.calls = nil
	r.find("4", "k8s-worker-01").press("c")
	r.wantScreen("Uncordon node k8s-worker-01")
	r.press("y")
	r.wantCalls("cordon k8s-worker-01 false")
}

func TestQuitAsksWhileANodeIsDraining(t *testing.T) {
	r := newRig(t, nil)
	r.find("3", "k8s-worker-01").press("R", "k8s-worker-01", "enter")

	r.press("ctrl+c")
	r.wantScreen("Quit ktrapp?", "k8s-worker-01 keeps running", "stays cordoned")
	r.press("n")
	if r.a.job == nil || r.a.dialog != nil {
		t.Fatal("cancelling the quit stopped the job")
	}

	r.press("ctrl+c")
	if _, cmd := r.a.Update(key("ctrl+c")); cmd == nil || cmd() != tea.Quit() {
		t.Fatal("ctrl+c twice did not quit")
	}
}

// A node that is already down has nothing to drain: the VM gets a plain
// reboot, as before.
func TestNotReadyNodeGetsAPlainReboot(t *testing.T) {
	r := newRig(t, nil)
	r.find("3", "k8s-worker-01").press("D", "k8s-worker-01", "enter")
	r.finishJob()
	r.press("U", "y")

	r.calls = nil
	r.press("R")
	r.wantScreen("NotReady")
	r.press("k8s-worker-01", "enter")
	r.wantCalls("power k8s-worker-01 reboot")
	if r.a.job != nil {
		t.Error("a node job started for a NotReady node")
	}
}
