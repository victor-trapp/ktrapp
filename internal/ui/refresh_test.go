package ui

import (
	"context"
	"testing"
	"time"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

type testLiveCluster struct {
	provider.Cluster
	streams *[]context.Context
}

func (c testLiveCluster) Live(ctx context.Context, _ bool) provider.Provider {
	*c.streams = append(*c.streams, ctx)
	return c.Cluster
}

func (c testLiveCluster) WaitForTableChange(context.Context, provider.Resource, string, string) error {
	return nil
}

func TestFeedLifetimeAndManualMode(t *testing.T) {
	var streams []context.Context
	opts := Options{Kube: testLiveCluster{provider.NewFixture().Cluster(), &streams}, Start: "pods", Interval: time.Second * 5}
	a := New(opts)
	first := a.fetch(false)
	if a.fetch(false) != nil {
		t.Fatal("clock overlapped an active fetch")
	}
	a.handleKey(key("ctrl+r"))
	if len(streams) != 1 || streams[0].Err() != nil {
		t.Fatal("user refresh created overlapping work")
	}
	a.Update(first())
	a.Update(a.fetch(false)())
	if len(streams) != 1 || streams[0].Err() != nil {
		t.Fatal("tick discarded healthy watch")
	}
	a.resetTo("events", "")
	if len(streams) != 2 || streams[0].Err() == nil || streams[1].Err() != nil {
		t.Fatal("focused watch survived view change")
	}
	a.fetch(true)
	if len(streams) != 3 || streams[1].Err() == nil {
		t.Fatal("forced fetch did not cancel the old feed")
	}
	a.useSource(srcKube, opts.Kube)
	if streams[2].Err() == nil {
		t.Fatal("watch survived scope change")
	}
	a.fetch(false)
	a.quit()
	if len(streams) != 4 || streams[3].Err() == nil {
		t.Fatal("watch survived quit")
	}

	opts.Interval = -1
	a = New(opts)
	a.Update(a.fetch(false)())
	if len(streams) != 4 || len(a.snap.Pods) == 0 {
		t.Fatal("manual mode started a stream or failed to load")
	}
}

func TestTableInvalidation(t *testing.T) {
	var streams []context.Context
	a := New(Options{Kube: testLiveCluster{provider.NewFixture().Cluster(), &streams}})
	v := newList(listSpec{kind: "generic", res: provider.ResDeployments})
	a.stack = []View{v}
	v.gen = 2
	v.watching = true
	if a.refreshDue() || a.onDemand() {
		t.Fatal("unchanged table should wait for its watch")
	}
	v.Update(a, tableChangedMsg{gen: 1})
	if a.refreshDue() {
		t.Fatal("stale change triggered a list")
	}
	v.Update(a, tableChangedMsg{gen: 2})
	if !a.refreshDue() {
		t.Fatal("missed invalidation")
	}
	if cmd := v.watchTable(a, "12"); cmd == nil || !v.watching {
		t.Fatal("missing deployment watch")
	}
	v.Close()
	v.spec.res = provider.ResSecrets
	if cmd := v.watchTable(a, "12"); cmd != nil {
		t.Fatal("attempted to watch secrets")
	}
}

func TestHistoryIgnoresCachedMetrics(t *testing.T) {
	var h history
	now := time.Now()
	s := provider.Snapshot{Pods: []provider.Pod{{Name: "api", Namespace: "prod", HasMetrics: true, CPU: 10, Mem: 20}}}
	h.record(s, now)
	s.Meta.CachedMetrics = true
	h.record(s, now.Add(5*time.Second))
	if h.count(podKey("prod", "api", "cpu")) != 1 || h.count(podKey("prod", "api", "mem")) != 1 || h.count(podKey("prod", "api", "restarts")) != 2 {
		t.Fatal("cached measurements recorded as fresh")
	}
}
