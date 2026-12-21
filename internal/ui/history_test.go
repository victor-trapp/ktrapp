package ui

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

func TestHistoryColumnsKeepTheHighest(t *testing.T) {
	var h history
	now := time.Now()
	for i, v := range []float64{0.2, 0.9, 0.3, 0.5} {
		h.add("k", now.Add(time.Duration(i-4)*time.Minute), v)
	}
	// Four minutes in two columns: 0.2 and 0.9 share the first, 0.3 and 0.5
	// the second.
	got := h.columns("k", 2, now, 4*time.Minute)
	if got[0] != 0.9 || got[1] != 0.5 {
		t.Errorf("columns = %v, want [0.9 0.5]", got)
	}
	// Only the last minute: three columns without a sample.
	got = h.columns("k", 4, now, time.Minute+time.Second)
	if n := countNaN(got); n != 3 {
		t.Errorf("columns = %v, want 3 empty", got)
	}
	if s := stripANSI(spark([]float64{0, 1, math.NaN()})); s != "▁█·" {
		t.Errorf("spark = %q", s)
	}
}

func countNaN(fs []float64) int {
	n := 0
	for _, f := range fs {
		if math.IsNaN(f) {
			n++
		}
	}
	return n
}

func TestHistoryForgetsWhatIsTooOld(t *testing.T) {
	var h history
	now := time.Now()
	snap := func(restarts int32) provider.Snapshot {
		return provider.Snapshot{Pods: []provider.Pod{{Namespace: "ns", Name: "p", Restarts: restarts}}}
	}
	h.record(snap(1), now.Add(-time.Hour))
	h.record(snap(1), now.Add(-10*time.Minute))
	h.record(snap(4), now.Add(-5*time.Minute))
	h.record(snap(0), now.Add(-2*time.Minute)) // a new pod with the same name
	h.record(snap(2), now)
	key := podKey("ns", "p", "restarts")
	if n := h.count(key); n != 4 {
		t.Errorf("kept %d samples, want the 4 from the last half hour", n)
	}
	if n, last := h.rise(key); n != 5 || !last.Equal(now) {
		t.Errorf("rise = %v at %v, want 5 now: going back to 0 is a reset, not a fall", n, last)
	}

	h.record(provider.Snapshot{Hosts: []provider.Host{{Name: "pve1", MaxMem: 1}}}, now)
	h.forget("pod/")
	if h.count(key) != 0 || h.count(hostKey("pve1", "cpu")) != 1 {
		t.Error("forget took the wrong series")
	}
}

// refresh fetches every source again n times, like the interval would.
func (r *rig) refresh(n int) *rig {
	for range n {
		r.run(r.a.fetch(true))
	}
	return r
}

func TestPanelsDrawGraphsOnceThereIsHistory(t *testing.T) {
	r := newRig(t, nil)
	if strings.Contains(r.screen(), "graphs: the last") {
		t.Fatal("a graph from a single sample")
	}
	r.refresh(2)
	if scr := r.screen(); !graphed.MatchString(scr) || strings.Contains(scr, "CPU  ▰") {
		t.Errorf("a host's CPU is still a gauge:\n%s", scr)
	}
	r.press("right", "right", "right", "right") // Jupiter
	r.wantScreen("virtual machines", "graphs: the last")
}

// graphed matches a meter drawn as a graph: ten columns, then the percentage.
var graphed = regexp.MustCompile(`CPU  [·▁▂▃▄▅▆▇█]{10} +\d+%`)

func TestPanelSaysWhetherAPodIsStillRestarting(t *testing.T) {
	r := newRig(t, nil)
	r.refresh(1)
	r.press("right", "right") // Earth
	r.wantScreen("CrashLoopBackOff 0/1 · no restarts in")

	r.a.hist.add(podKey("reporting", "reports-757b4fff7-fvf2v", "restarts"), time.Now(), 3583)
	r.wantScreen("CrashLoopBackOff 0/1 · +2 in")
}

func TestDescriptionsStartWithHistory(t *testing.T) {
	r := newRig(t, nil)
	r.refresh(2)
	r.find("3", "k8s-worker").press("d")
	r.wantScreen("History:", "CPU:", "Memory:", "Name:       k8s-worker-01")

	r = newRig(t, nil)
	r.refresh(2)
	r.find("5", "reports").press("d")
	r.wantScreen("History:", "Restarts:   none in")
	if strings.Contains(r.screen(), "CPU:") {
		t.Error("a CPU graph for a pod that has used none")
	}
}

func TestAnotherClusterStartsWithoutHistory(t *testing.T) {
	r := newRig(t, nil)
	r.refresh(2)
	var there []string
	r.send(switchedMsg{kube: other(&there)})
	// The other cluster has answered once, so its figures have one sample.
	for key, s := range r.a.hist.series {
		if (strings.HasPrefix(key, "pod/") || strings.HasPrefix(key, "node/")) && s.count != 1 {
			t.Fatalf("%s kept %d samples from before the switch", key, s.count)
		}
	}
	if r.a.hist.count(hostKey("pve1", "cpu")) < 3 {
		t.Error("the hosts' history went with the cluster")
	}
}

func TestHistoryWrapPreservesChronologyAndStopsAllocating(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	var h history
	for i := range maxSamples * 3 {
		h.add("k", now.Add(time.Duration(i)*time.Second), float64(i))
	}
	last := now.Add(time.Duration(maxSamples*3-1) * time.Second)
	if h.count("k") != maxSamples || h.kept("k", last) != time.Duration(maxSamples-1)*time.Second {
		t.Fatal("bad retention at rollover")
	}
	if v, at := h.peak("k"); v != float64(maxSamples*3-1) || !at.Equal(last) || v != h.latest("k") {
		t.Fatal(v, at)
	}
	if n, at := h.rise("k"); n != float64(maxSamples-1) || !at.Equal(last) {
		t.Fatal(n, at)
	}
	h.trim(last.Add(-5 * time.Second))
	if h.count("k") != 6 {
		t.Fatalf("lost cutoff sample: %d left", h.count("k"))
	}
	if n := testing.AllocsPerRun(1000, func() { h.add("k", last, 1) }); n != 0 {
		t.Fatalf("steady-state ring allocated %v times", n)
	}
	h.trim(last.Add(time.Second))
	if h.count("k") != 0 {
		t.Fatal("expired samples retained")
	}
}

func TestHistoryReusesCapacityAfterExpiry(t *testing.T) {
	var h history
	now := time.Now()
	for i := range maxSeries {
		h.add(strconv.Itoa(i), now, 1)
	}
	h.add("overflow", now, 1)
	if len(h.series) != maxSeries || h.count("overflow") != 0 {
		t.Fatal("retained more series than the session limit")
	}
	h.add("0", now.Add(time.Second), 2)
	if h.latest("0") != 2 {
		t.Fatal("existing series stopped updating at the limit")
	}
	h.trim(now.Add(time.Second))
	h.add("new", now.Add(time.Second), 3)
	if len(h.series) != 2 || h.latest("new") != 3 {
		t.Fatal("expired series still consume capacity")
	}
}
