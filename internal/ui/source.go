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
	seq int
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

// fetch refreshes every source that isn't already being fetched. With force it
// replaces fetches in flight, for when something has just changed.
func (a *App) fetch(force bool) tea.Cmd {
	var cmds []tea.Cmd
	for _, s := range a.sources {
		if s.inflight && !force {
			continue
		}
		s.seq++
		s.inflight = true
		id, seq, p, timeout := s.id, s.seq, s.provider, a.fetchTimeout()
		cmds = append(cmds, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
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
	at := m.snap.TakenAt
	if at.IsZero() {
		at = time.Now()
	}
	a.hist.record(m.snap, at)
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
	for _, v := range a.stack {
		if s, ok := v.(snapshotter); ok {
			s.OnSnapshot(a)
		}
	}
}

// useSource points the cluster source at another context or namespace and
// clears its data. Other sources keep theirs.
func (a *App) useSource(id string, p provider.Provider) {
	if s := a.source(id); s != nil {
		s.provider, s.snap = p, provider.Snapshot{}
		s.loaded, s.inflight = false, false
		s.seq++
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
