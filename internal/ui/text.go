package ui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

// textView shows describe output, YAML, or a VM's configuration.
type textView struct {
	cancel  context.CancelFunc
	id      int
	kind    string // describe, yaml, vm
	ref     provider.Ref
	vm      provider.VM
	reveal  bool
	lines   []string
	err     error
	loading bool
	gen     int

	offset  int // in rows: a wrapped line has several
	rows    []textRow
	rowsFor int // the width rows was cut for; 0 when it is out of date
	wrapOn  bool
	search  string
	matches []int // source lines
	current int
	width   int
	height  int
}

// textRow is one line on screen and the source line it is part of.
type textRow struct {
	line int
	text string
}

type textDataMsg struct {
	gen  int
	text string
	err  error
}

func newDescribe(ref provider.Ref) *textView { return &textView{kind: "describe", ref: ref} }
func newYAML(ref provider.Ref) *textView     { return &textView{kind: "yaml", ref: ref} }
func newVMDescribe(vm provider.VM) *textView { return &textView{kind: "vm", vm: vm} }

func (v *textView) setID(id int) { v.id = id }
func (v *textView) viewID() int  { return v.id }

func (v *textView) isSecret() bool {
	return v.kind == "yaml" && v.ref.Res.Kind == "Secret" && v.ref.Res.Group == ""
}

func (v *textView) Heading(a *App) heading {
	switch {
	case v.kind == "vm":
		return heading{title: v.vm.Name, subject: "configuration", summary: []string{sMuted.Render(fmt.Sprintf("%s %d on %s", v.vm.Type, v.vm.ID, v.vm.Host))}}
	case v.kind == "yaml":
		return heading{title: v.ref.Name, subject: "YAML", summary: []string{sMuted.Render(refWhere(v.ref))}}
	}
	return heading{title: v.ref.Name, subject: "described", summary: []string{sMuted.Render(refWhere(v.ref))}}
}

// refWhere says what an object is and where it lives.
func refWhere(ref provider.Ref) string {
	s := strings.ToLower(ref.Res.Kind)
	if ref.Namespace != "" {
		s += " in " + ref.Namespace
	}
	return s
}

func (v *textView) Position(a *App) string {
	if len(v.lines) == 0 {
		return ""
	}
	v.cut()
	first := min(v.offset, len(v.rows)-1)
	last := min(first+v.height, len(v.rows)) - 1
	s := fmt.Sprintf("lines %d to %d of %d", v.rows[first].line+1, v.rows[max(first, last)].line+1, len(v.lines))
	if v.search != "" {
		s += " · " + matchCount(v.search, v.current, len(v.matches))
	}
	return s
}

// matchCount reports a search the way both text and logs show it.
func matchCount(search string, current, n int) string {
	if n == 0 {
		return fmt.Sprintf("%q is not in here", search)
	}
	return fmt.Sprintf("match %d of %d for %q", min(current, n-1)+1, n, search)
}

func (v *textView) busy() bool { return v.loading }

func (v *textView) Init(a *App) tea.Cmd { return v.load(a) }

func (v *textView) Refresh(a *App) tea.Cmd {
	// Keep describe output current, but never change whether a secret is
	// revealed.
	if v.kind == "describe" {
		return v.load(a)
	}
	return nil
}

func (v *textView) load(a *App) tea.Cmd {
	if v.cancel != nil {
		v.cancel()
	}
	v.loading = true
	v.gen++
	gen, id, kind, ref, vm, reveal := v.gen, v.id, v.kind, v.ref, v.vm, v.reveal
	kube, hv := a.kube, a.opt.Hyper
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	v.cancel = cancel
	return func() tea.Msg {
		defer cancel()
		var (
			out string
			err error
		)
		switch {
		case kind == "vm" && hv != nil:
			out, err = hv.Describe(ctx, vm)
		case kind == "vm":
			err = fmt.Errorf("proxmox is not configured")
		case kube == nil:
			err = fmt.Errorf("kubernetes is not configured")
		case kind == "yaml":
			out, err = kube.YAML(ctx, ref, reveal)
		default:
			out, err = kube.Describe(ctx, ref)
		}
		return viewMsg{id: id, msg: textDataMsg{gen: gen, text: out, err: err}}
	}
}

func (v *textView) SetFilter(s string) {
	v.search = s
	v.findMatches()
	v.current = 0
	v.showMatch()
}

func (v *textView) showMatch() {
	if len(v.matches) > 0 {
		v.offset = max(0, v.rowOf(v.matches[v.current])-3)
	}
}

// cut splits the text into rows for the current width.
func (v *textView) cut() {
	if v.rowsFor == v.width {
		return
	}
	v.rows, v.rowsFor = v.rows[:0], v.width
	for i, l := range v.lines {
		if v.wrapOn && lipgloss.Width(l) > v.width-2 {
			for _, w := range hardWrap(l, v.width-2) {
				v.rows = append(v.rows, textRow{i, w})
			}
		} else {
			v.rows = append(v.rows, textRow{i, l})
		}
	}
}

// rowOf is the first row of a source line.
func (v *textView) rowOf(line int) int {
	v.cut()
	return sort.Search(len(v.rows), func(i int) bool { return v.rows[i].line >= line })
}

func (v *textView) Filter() string { return v.search }

func (v *textView) findMatches() {
	v.matches = v.matches[:0]
	if v.search == "" {
		return
	}
	q := strings.ToLower(v.search)
	for i, l := range v.lines {
		if strings.Contains(strings.ToLower(l), q) {
			v.matches = append(v.matches, i)
		}
	}
}

func (v *textView) Update(a *App, msg tea.Msg) (bool, tea.Cmd) {
	switch msg := msg.(type) {
	case textDataMsg:
		if msg.gen != v.gen {
			return true, nil
		}
		v.loading = false
		v.err = msg.err
		if msg.err == nil {
			v.lines, v.rowsFor = strings.Split(strings.TrimRight(msg.text, "\n"), "\n"), 0
			if v.kind != "yaml" {
				v.lines = append(a.historyLines(v), v.lines...)
			}
			v.findMatches()
			v.current = max(0, min(v.current, len(v.matches)-1))
			v.clamp()
		}
		return true, nil

	case tea.KeyMsg:
		page := max(1, v.height-1)
		switch msg.String() {
		case "down", "j":
			v.offset++
		case "up", "k":
			v.offset--
		case "pgdown", "ctrl+f", " ":
			v.offset += page
		case "pgup", "ctrl+b":
			v.offset -= page
		case "ctrl+d":
			v.offset += page / 2
		case "ctrl+u":
			v.offset -= page / 2
		case "g", "home":
			v.offset = 0
		case "G", "end":
			v.cut()
			v.offset = len(v.rows)
		case "w":
			// Stay on the same line of text, whichever row that is now.
			line := 0
			if v.cut(); v.offset < len(v.rows) {
				line = v.rows[v.offset].line
			}
			v.wrapOn, v.rowsFor = !v.wrapOn, 0
			v.offset = v.rowOf(line)
		case "n":
			if n := len(v.matches); n > 0 {
				v.current = (v.current + 1) % n
				v.showMatch()
			}
		case "N":
			if n := len(v.matches); n > 0 {
				v.current = (v.current - 1 + n) % n
				v.showMatch()
			}
		case "x":
			if !v.isSecret() {
				return false, nil
			}
			if v.reveal {
				v.reveal = false
				return true, tea.Batch(v.load(a), a.flashInfo("secret values hidden"))
			}
			a.dialog = &dialog{
				title:  "Reveal secret values",
				danger: true,
				lines:  a.targetLines(v.ref),
				note:   "Decoded values will be on screen until you press x again or leave this view. Mind screen-shares and screenshots.",
				onYes: func() tea.Cmd {
					v.reveal = true
					return v.load(a)
				},
			}
			return true, nil
		case "y":
			if v.kind == "describe" {
				return true, a.push(newYAML(v.ref))
			}
			return false, nil
		case "d":
			if v.kind == "yaml" {
				return true, a.push(newDescribe(v.ref))
			}
			return false, nil
		default:
			return false, nil
		}
		v.clamp()
		return true, nil
	}
	return false, nil
}

func (v *textView) clamp() {
	v.cut()
	v.offset = max(0, min(v.offset, len(v.rows)-v.height))
}

func (v *textView) Close() {
	if v.cancel != nil {
		v.cancel()
		v.cancel = nil
	}
	// Drop revealed secrets from memory when the view closes.
	v.lines, v.rows, v.rowsFor = nil, nil, 0
	v.reveal = false
}

func (v *textView) Render(a *App, width, height int) string {
	if v.loading && v.lines == nil {
		return "\n" + sMuted.Render("  "+spinner(a.frame)+" loading…")
	}
	if v.err != nil {
		return "\n" + sDown.Render("  "+glyphDown+" "+v.err.Error())
	}

	var out []string
	if v.isSecret() && v.reveal {
		out = append(out, " "+sBadgeDanger.Render("SECRET VALUES VISIBLE")+sMuted.Render("  x hides them"))
		height--
	}
	v.width, v.height = width, height
	v.clamp()

	q := strings.ToLower(v.search)
	for i := v.offset; i < len(v.rows) && i < v.offset+height; i++ {
		text := v.rows[i].text
		mark := " "
		if q != "" && strings.Contains(strings.ToLower(text), q) {
			mark = sWarn.Render("▍")
		}
		out = append(out, truncate(mark+v.highlight(text), width))
	}
	return strings.Join(out, "\n")
}

// highlight colours the keys in YAML and describe output.
func (v *textView) highlight(l string) string {
	trim := strings.TrimLeft(l, " ")
	indent := l[:len(l)-len(trim)]
	if strings.HasPrefix(trim, "#") {
		return indent + sMuted.Italic(true).Render(trim)
	}
	prefix := ""
	if strings.HasPrefix(trim, "- ") {
		prefix, trim = sFaint.Render("- "), trim[2:]
	}
	k, rest, ok := strings.Cut(trim, ":")
	isKey := ok && k != "" && len(k) < 48 && (v.kind != "yaml" || !strings.ContainsAny(k, " \"'"))
	if isKey {
		valStyle := sText
		switch strings.TrimSpace(rest) {
		case "true", "True", "Running", "Ready", "Bound", "Healthy":
			valStyle = sOK
		case "false", "False", "<none>", "null":
			valStyle = sMuted
		}
		if strings.Contains(rest, "<hidden") {
			valStyle = sWarn
		}
		return indent + prefix + sAccent.Render(k+":") + valStyle.Render(rest)
	}
	return indent + prefix + sText.Render(trim)
}

func hardWrap(s string, width int) []string {
	if width <= 0 {
		return []string{s}
	}
	var out []string
	r := []rune(s)
	for len(r) > 0 {
		n := 0
		w := 0
		for n < len(r) && w+lipgloss.Width(string(r[n])) <= width {
			w += lipgloss.Width(string(r[n]))
			n++
		}
		if n == 0 {
			n = 1
		}
		out = append(out, string(r[:n]))
		r = r[n:]
	}
	return out
}

func (v *textView) Hints(a *App) []hint {
	h := []hint{{key: "esc", label: "back"}, {key: "w", label: "wrap"}}
	if v.search != "" {
		h = append(h, hint{key: "n N", label: "next, previous match"})
	}
	switch v.kind {
	case "describe":
		h = append(h, hint{key: "y", label: "yaml"})
	case "yaml":
		h = append(h, hint{key: "d", label: "describe"})
		if v.isSecret() {
			label := "reveal"
			if v.reveal {
				label = "hide"
			}
			h = append(h, hint{key: "x", label: label, danger: !v.reveal})
		}
	}
	return h
}
