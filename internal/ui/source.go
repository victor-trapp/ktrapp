package ui

import (
	"context"
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/victor-trapp/ktrapp/internal/alert"
	"github.com/victor-trapp/ktrapp/internal/provider"
)

// source is one backend's latest state. Each one is fetched and shown on its
// own, so with the cluster down you can still see the hypervisor it runs on.
type source struct {
	id       string
	provider provider.Provider

	snap     provider.Snapshot
	loaded   bool // answered at least once, even if the answer was an error
	inflight bool
	// seq numbers the fetches and only the newest is used. A slow answer from
	// before a delete, or from the previous context, is dropped.
	seq      int
	cancel   context.CancelFunc // current snapshot only
	live     provider.Provider
	stop     context.CancelFunc // subscription lifetime, spans multiple snapshots
	podsOnly bool
}

const (
	srcHyper = "hypervisor"
	srcKube  = "cluster"
)

type sourceMsg struct {
	id   string
	seq  int
	snap provider.Snapshot
}

func newSources(o Options) []*source {
	var out []*source
	if o.Hyper != nil {
		out = append(out, &source{id: srcHyper, provider: o.Hyper})
	}
	if o.Kube != nil {
		out = append(out, &source{id: srcKube, provider: o.Kube})
	}
	for i, p := range o.Extra {
		out = append(out, &source{id: fmt.Sprintf("extra-%d", i), provider: p})
	}
	return out
}

func (a *App) source(id string) *source {
	for _, s := range a.sources {
		if s.id == id {
			return s
		}
	}
	return nil
}

// A streaming provider owns the lifetime of its subscriptions independently
// of the shorter deadline for reading one snapshot.
type liveProvider interface {
	Live(context.Context, bool) provider.Provider
}

func (s *source) close() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	if s.stop != nil {
		s.stop()
		s.stop = nil
	}
	s.live = nil
	s.inflight = false
	s.seq++
}

func (a *App) podsOnly() bool {
	// With a hypervisor the node mapping is needed for VM actions.
	if a.opt.Hyper != nil {
		return false
	}
	switch a.worldName() {
	case "pods", "generic", "contexts", "forwards":
		return true
	}
	return false
}

// Switch the subscription when entering or leaving the focused Pods view.
// Never reuse a feed across namespaces, contexts or an explicit refresh.
func (a *App) updateFeed() tea.Cmd {
	s := a.source(srcKube)
	if s == nil || s.live == nil || s.podsOnly == a.podsOnly() {
		return nil
	}
	s.close()
	s.loaded = false
	a.assemble()
	return a.fetch(false)
}

func (a *App) fetch(force bool) tea.Cmd {
	var cmds []tea.Cmd
	for _, s := range a.sources {
		if s.inflight && !force {
			continue
		}
		if force {
			s.close()
		}
		p := s.provider
		if k, ok := p.(liveProvider); ok && a.opt.Interval > 0 {
			if s.live == nil {
				lifetime, stop := context.WithCancel(context.Background())
				s.stop, s.podsOnly = stop, a.podsOnly()
				s.live = k.Live(lifetime, s.podsOnly)
			}
			p = s.live
		}
		s.seq++
		s.inflight = true
		id, seq := s.id, s.seq
		ctx, cancel := context.WithTimeout(context.Background(), a.fetchTimeout())
		s.cancel = cancel
		cmds = append(cmds, func() tea.Msg {
			defer cancel()
			return sourceMsg{id: id, seq: seq, snap: p.Fetch(ctx)}
		})
	}
	return tea.Batch(cmds...)
}

// receive stores one source's answer and redraws from what is known so far.
func (a *App) receive(m sourceMsg) {
	s := a.source(m.id)
	if s == nil || s.seq != m.seq {
		return
	}
	s.inflight, s.loaded, s.snap = false, true, m.snap
	s.cancel = nil
	at := m.snap.TakenAt
	if at.IsZero() {
		at = time.Now()
	}
	if !m.snap.Meta.WatchStale {
		a.hist.record(m.snap, at)
	}
	a.assemble()
}

func (a *App) assemble() {
	var parts []provider.Snapshot
	for _, s := range a.sources {
		if s.loaded {
			parts = append(parts, s.snap)
		}
	}
	a.snap = provider.Combine(parts...)
	a.alerts = alert.Evaluate(a.snap, time.Now())
	// back() rebuilds a covered view when it becomes visible again.
	if v, ok := a.top().(snapshotter); ok {
		v.OnSnapshot(a)
	}
}

// useSource points the cluster source at another context or namespace and
// clears its data. Other sources keep theirs.
func (a *App) useSource(id string, p provider.Provider) {
	if s := a.source(id); s != nil {
		s.close()
		s.provider, s.snap = p, provider.Snapshot{}
		s.loaded = false
	}
	a.assemble()
}

// ready reports whether the source behind a view has answered. One that isn't
// configured counts as ready.
func (a *App) ready(kind string) bool {
	id := ""
	switch kind {
	case "system":
		// Laid out around the hosts; without a hypervisor, the cluster.
		if id = srcHyper; a.source(id) == nil {
			id = srcKube
		}
	case "hosts", "vms":
		id = srcHyper
	case "nodes", "pods", "events":
		id = srcKube
	default:
		return a.loaded()
	}
	s := a.source(id)
	return s == nil || s.loaded
}

// missing explains why the list behind a view could not be read, or is nil.
func (a *App) missing(kind string) *provider.SourceError {
	switch kind {
	case "hosts", "vms":
		return a.snap.MissingPart("proxmox", kind)
	case "nodes", "pods", "events":
		return a.snap.MissingPart("kubernetes", kind)
	}
	return nil
}

// loaded means every source has answered. Nothing should say "all quiet" before
// that.
func (a *App) loaded() bool {
	for _, s := range a.sources {
		if !s.loaded {
			return false
		}
	}
	return true
}

func (a *App) fetching() bool {
	for _, s := range a.sources {
		if s.inflight {
			return true
		}
	}
	return false
}
