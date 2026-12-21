package provider

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// fixtureBoot is where a node is in coming back. A node without one is up.
type fixtureBoot struct {
	off   bool      // its VM is stopped
	since time.Time // when it started booting
	polls int       // NodeBoot calls since then
}

// fixtureBootTime is how long a demo node takes to be Ready again, unless
// someone keeps asking: then two answers are enough, so tests need not wait.
const fixtureBootTime = 20 * time.Second

// powered follows a VM's power change on the node it runs, if it is one.
// Called with the lock held.
func (f *Fixture) powered(vm string, action PowerAction) {
	if f.node(vm) == nil {
		return
	}
	if f.boots == nil {
		f.boots, f.bootIDs = map[string]*fixtureBoot{}, map[string]int{}
	}
	if action == PowerShutdown {
		f.boots[vm] = &fixtureBoot{off: true}
		return
	}
	f.boots[vm] = &fixtureBoot{since: time.Now()}
	f.bootIDs[vm]++
}

func (f *Fixture) node(name string) *Node {
	for i := range f.nodes {
		if f.nodes[i].Name == name {
			return &f.nodes[i]
		}
	}
	return nil
}

// ready says whether a node is up. poll counts the question towards the end
// of a boot. Called with the lock held.
func (f *Fixture) ready(name string, poll bool) bool {
	b := f.boots[name]
	switch {
	case b == nil:
		return true
	case b.off:
		return false
	}
	if poll {
		b.polls++
	}
	if b.polls >= 2 || time.Since(b.since) >= fixtureBootTime {
		delete(f.boots, name)
		return true
	}
	return false
}

// nodeStatus is what kubectl would say about a node now.
func (f *Fixture) nodeStatus(n Node) Node {
	n.Status, n.Health = "Ready", HealthOK
	if !f.ready(n.Name, false) {
		n.Status, n.Health, n.HasMetrics = "NotReady", HealthDown, false
	}
	if n.Unschedulable {
		n.Status += ",SchedulingDisabled"
		n.Health = Worst(n.Health, HealthWarning)
	}
	return n
}

func (c *FixtureCluster) Cordon(ctx context.Context, node string, on bool) error {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.node(node)
	if n == nil {
		return fmt.Errorf("node %q not found", node)
	}
	n.Unschedulable = on
	return nil
}

// fixtureEvictions is how many pods one Drain call asks to leave, so the demo
// shows the count going down.
const fixtureEvictions = 4

// Drain moves pods the way a cluster would, a few at a time: the ones asked to
// leave last time are replaced on another node, then more are asked.
func (c *FixtureCluster) Drain(ctx context.Context, node string) (DrainState, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	var st DrainState
	if f.node(node) == nil {
		return st, fmt.Errorf("node %q not found", node)
	}
	target := ""
	for _, n := range f.nodes {
		if n.Name != node && !n.Unschedulable && f.ready(n.Name, false) {
			target = n.Name
			break
		}
	}
	asked := 0
	for i := range f.pods {
		p := &f.pods[i]
		if p.Node != node || strings.HasPrefix(p.Owner, "DaemonSet/") {
			continue
		}
		if p.Status == "Terminating" {
			next := f.replacement(*p)
			if next.Node = target; target == "" {
				next.Status = "Pending" // nowhere to go; settle leaves it be
			}
			*p = next
			continue
		}
		st.Left++
		if asked < fixtureEvictions {
			p.Status, p.Health = "Terminating", HealthWarning
			asked++
		}
	}
	return st, nil
}

func (c *FixtureCluster) NodeBoot(ctx context.Context, node string) (string, bool, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.node(node) == nil {
		return "", false, fmt.Errorf("node %q not found", node)
	}
	return fmt.Sprintf("%s-boot-%d", node, f.bootIDs[node]), f.ready(node, true), nil
}
