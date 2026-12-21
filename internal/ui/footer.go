package ui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// A live feed can update typed resources without reissuing storage-backed
// describe, generic Table or container requests while the screen is idle.
func (a *App) onDemand() bool {
	if _, ok := a.kube.(liveProvider); !ok {
		return false
	}
	switch v := a.top().(type) {
	case *listView:
		return (v.spec.kind == "generic" && !v.dirty && !v.watching) || (v.spec.kind == "containers" && v.podVersion == "")
	case *textView:
		return v.kind == "describe"
	}
	return false
}

// status is the line above the keys: where you are in the view, or what just
// happened. An open prompt replaces it.
func (a *App) status() string {
	gutter := strings.Repeat(" ", margin)
	room := a.width - 2*margin
	if a.prompt != nil {
		return gutter + a.prompt.render(a, room)
	}

	left := sMuted.Render(a.top().Position(a))
	if a.job != nil {
		left = sWarn.Render(spinner(a.frame) + " " + a.job.status())
	}
	if a.help {
		left = sMuted.Render("every key, and what it does")
	}
	if a.flash.text != "" {
		st, icon := sMuted, "∙"
		switch a.flash.level {
		case flashOK:
			st, icon = sOK, glyphOK
		case flashWarn:
			st, icon = sWarn, glyphWarn
		case flashErr:
			st, icon = sDown, glyphDown
		}
		left = st.Render(icon + " " + a.flash.text)
	}

	right := ""
	if a.loaded() && !a.snap.TakenAt.IsZero() {
		right = "updated " + a.snap.TakenAt.Format("15:04:05")
		// Always the same width, so nothing moves when a refresh starts.
		if a.fetching() {
			right = "◌ " + right
		}
	}
	switch {
	case a.onDemand():
		right = "snapshot · ctrl+r refresh"
	case a.snap.Meta.WatchStale:
		right = "watch unavailable · ctrl+r refresh"
	case a.snap.Meta.KubeMetrics && !a.snap.Meta.MetricsAt.IsZero():
		right = "metrics " + a.snap.Meta.MetricsAt.Format("15:04:05") + " · " + right
	}
	return gutter + spread(left, sMuted.Render(right), room)
}

// keys lists what can be pressed: this view's keys on the left, most used
// first, and the global ones on the right.
func (a *App) keys() string {
	gutter := strings.Repeat(" ", margin)
	room := a.width - 2*margin
	show := func(h hint) string {
		ks := sKey
		if h.danger {
			ks = sDown.Bold(true)
		}
		return ks.Render(h.key) + " " + sMuted.Render(h.label)
	}
	row := func(hs []hint, width int) string {
		out := ""
		for _, h := range hs {
			s := show(h)
			if out != "" {
				s = "   " + s
			}
			if lipgloss.Width(out)+lipgloss.Width(s) > width {
				break
			}
			out += s
		}
		return out
	}

	switch {
	case a.dialog != nil: // it lists its own
		return ""
	case a.prompt != nil:
		if s := a.prompt.completions(a, room); s != "" {
			return gutter + s
		}
		return gutter + row(a.prompt.hints(), room)
	case a.help:
		return gutter + row([]hint{{key: "esc", label: "close"}, {key: "↑ ↓", label: "scroll"}}, room)
	}

	var hs []hint
	for _, h := range a.top().Hints(a) {
		if !(a.opt.ReadOnly && h.danger) {
			hs = append(hs, h)
		}
	}
	find := "filter"
	if _, ok := a.top().(*listView); ok {
		if len(a.stack) > 1 {
			hs = append([]hint{{key: "esc", label: "back"}}, hs...)
		}
	} else {
		find = "search"
	}
	global := []hint{{key: ":", label: "go to"}, {key: "?", label: "all keys"}}
	if _, ok := a.top().(filterer); ok {
		global = append([]hint{{key: "/", label: find}}, global...)
	}
	right := row(global, room)
	return gutter + spread(row(hs, room-lipgloss.Width(right)-4), right, room)
}
