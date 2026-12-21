package provider

import (
	"context"
	"strings"
	"testing"
)

func TestFixtureDrainMovesAllButDaemonSets(t *testing.T) {
	ctx := context.Background()
	c := NewFixture().Cluster()
	before := len(c.Fetch(ctx).Pods)
	if err := c.Cordon(ctx, "k8s-worker-01", true); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		st, err := c.Drain(ctx, "k8s-worker-01")
		if err != nil {
			t.Fatal(err)
		}
		if st.Left == 0 {
			break
		}
		if i == 20 {
			t.Fatalf("%d pods still to go after %d drains", st.Left, i+1)
		}
	}
	snap := c.Fetch(ctx)
	if len(snap.Pods) != before {
		t.Errorf("%d pods before the drain, %d after", before, len(snap.Pods))
	}
	for _, p := range snap.Pods {
		if p.Node == "k8s-worker-01" && !strings.HasPrefix(p.Owner, "DaemonSet/") {
			t.Errorf("%s is still on the node", p.Name)
		}
	}
	for _, n := range snap.Nodes {
		if n.Name == "k8s-worker-01" && n.Status != "Ready,SchedulingDisabled" {
			t.Errorf("cordoned node is %q", n.Status)
		}
	}
}

func TestFixtureNodeFollowsItsVM(t *testing.T) {
	ctx := context.Background()
	f := NewFixture()
	c, h := f.Cluster(), f.Hypervisor()
	var vm VM
	for _, v := range h.Fetch(ctx).VMs {
		if v.Name == "k8s-worker-01" {
			vm = v
		}
	}
	boot := func() (string, bool) {
		t.Helper()
		id, ready, err := c.NodeBoot(ctx, "k8s-worker-01")
		if err != nil {
			t.Fatal(err)
		}
		return id, ready
	}

	first, ready := boot()
	if !ready {
		t.Fatal("node not Ready to begin with")
	}
	if _, err := h.Power(ctx, vm, PowerReboot); err != nil {
		t.Fatal(err)
	}
	if id, ready := boot(); id == first || ready {
		t.Fatalf("just after the reboot: boot ID %q (was %q), ready %t", id, first, ready)
	}
	if _, ready := boot(); !ready {
		t.Fatal("not Ready again after the reboot")
	}

	if _, err := h.Power(ctx, vm, PowerShutdown); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, ready := boot(); ready {
			t.Fatal("a node whose VM is stopped is Ready")
		}
	}
}
