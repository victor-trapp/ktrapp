package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/victor-trapp/ktrapp/internal/alert"
	"github.com/victor-trapp/ktrapp/internal/provider"
)

const (
	portraitRows = 5
	portraitW    = 14 // Saturn gets its rings into this; the others are narrower
	margin       = 2  // blank columns at both ends of the header and footer
)

// header shows the planet, how you got to this view, its name and state, and
// which cluster or host it comes from. Load and alerts are on the right.
func (a *App) header() []string {
	h := a.top().Heading(a)
	if a.headerRows() < portraitRows {
		return a.shortHeader(h)
	}

	w := a.world()
	scale, aspect := a.dots(portraitW, portraitRows)
	art, artW := w.portrait(portraitW, portraitRows, scale, aspect, a.clock()*w.spin)
	gutter := strings.Repeat(" ", margin+(portraitW-artW)/2)

	textX := margin + portraitW + 3
	room := a.width - textX - margin
	tiles := a.tiles(room - 34)
	title := a.title(h) + sFaint.Render("  ") + sMuted.Render(w.planet)
	tilesW := -2
	for _, t := range tiles {
		tilesW += t.width + 3
	}
	textW := room - max(0, tilesW) - 2
	text := [portraitRows]string{a.trail(), title, joinFit(h.summary, "   ", textW), joinFit(a.where(), dot(), textW), ""}

	out := make([]string, portraitRows)
	for i := range out {
		right := ""
		switch {
		case i == 0:
			right = strings.Join(a.badges(), " ")
		case i <= 3 && len(tiles) > 0:
			cells := make([]string, len(tiles))
			for t, x := range tiles {
				cells[t] = fit(x.lines[i-1], x.width)
			}
			right = strings.Join(cells, "   ")
		}
		out[i] = pad(gutter+art[i], textX) + spread(text[i], right, room)
	}
	return out
}

// shortHeader is the same in two lines, for short terminals.
func (a *App) shortHeader(h heading) []string {
	room := a.width - 2*margin
	w := a.world()
	left := w.style().Render(w.icon) + " " + a.title(h)
	l := a.load()
	load := ""
	if l.known {
		load = sMuted.Render("cpu ") + loadStyle(l.cpu).Render(pct(l.cpu)) + sMuted.Render("  mem ") + loadStyle(l.mem).Render(pct(l.mem))
	}
	first, _ := a.alertWords()
	alerts := strings.Join(append(a.badges(), first), " ")
	left += "   " + joinFit(h.summary, "   ", room-lipgloss.Width(left)-lipgloss.Width(alerts)-5)
	gutter := strings.Repeat(" ", margin)
	return []string{
		gutter + spread(left, alerts, room),
		gutter + spread("  "+joinFit(a.where(), dot(), room-lipgloss.Width(load)-4), load, room),
	}
}

func dot() string { return sFaint.Render(" · ") }

// joinFit joins as many parts as fit in width and leaves out the rest.
func joinFit(parts []string, sep string, width int) string {
	out := ""
	for i, p := range parts {
		next := p
		if i > 0 {
			next = out + sep + p
		}
		if i > 0 && lipgloss.Width(next) > width {
			break
		}
		out = next
	}
	return out
}

func (a *App) title(h heading) string {
	s := a.world().style().Bold(true).Render(h.title)
	if h.subject != "" {
		s += " " + sText.Render(h.subject)
	}
	return s
}

// trail is the views this one was opened from, nearest last.
func (a *App) trail() string {
	s := ""
	for _, v := range a.stack[:len(a.stack)-1] {
		s += sMuted.Render(v.Heading(a).title) + sFaint.Render(" › ")
	}
	return s
}

// where names the cluster or host behind the view. It is on every screen, so
// you always know what you are about to change.
func (a *App) where() []string {
	kube := func(full bool) []string {
		if a.kube == nil {
			return []string{sMuted.Render("no kubernetes")}
		}
		out := []string{sCyan.Bold(true).Render(truncate(a.contextName(), 32))}
		if a.snap.MissingPart("kubernetes", "") != nil {
			return append(out, sDown.Render("unreachable"))
		}
		if ns := a.scoped(); ns != "" {
			out = append(out, sAccent.Bold(true).Render("only "+ns))
		} else if full {
			out = append(out, sMuted.Render("all namespaces"))
		}
		if v := a.snap.Meta.KubeVersion; v != "" && full {
			out = append(out, sMuted.Render(v))
		}
		return out
	}
	pve := func(full bool) []string {
		if a.opt.Hyper == nil {
			return []string{sMuted.Render("no proxmox")}
		}
		out := []string{worlds["hosts"].style().Bold(true).Render(truncate(a.opt.Hyper.Name(), 32))}
		if a.missing("vms") != nil {
			return append(out, sDown.Render("unreachable"))
		}
		if v := a.snap.Meta.PVEVersion; v != "" && full {
			out = append(out, sMuted.Render("version "+v))
		}
		return out
	}
	switch a.worldName() {
	case "hosts", "vms":
		return pve(true)
	case "system", "alerts":
		switch {
		case a.opt.Hyper == nil:
			return kube(true)
		case a.kube == nil:
			return pve(true)
		}
		return append(kube(false), pve(false)...)
	}
	out := kube(true)
	// The group tells a CRD from a built-in kind with the same name.
	if l, ok := a.top().(*listView); ok && strings.Contains(l.spec.res.Group, ".") {
		out = append(out, sMuted.Render(l.spec.res.Group))
	}
	return out
}

// badges are the warnings on the right, like READ-ONLY or TLS UNVERIFIED.
// Usually there are none.
func (a *App) badges() []string {
	var out []string
	if a.job != nil {
		verb := "REBOOTING "
		if a.job.act == provider.PowerShutdown {
			verb = "SHUTTING DOWN "
		}
		out = append(out, sBadgeWarn.Render(verb+strings.ToUpper(a.job.node)))
	}
	if n := len(a.forwards); n > 0 {
		out = append(out, sCyan.Render("⇄ "+plural(n, "forward", "forwards"))+" ")
	}
	if a.kube != nil && a.snap.MissingPart("kubernetes", "") != nil {
		out = append(out, sBadgeDanger.Render("KUBERNETES UNREACHABLE"))
	}
	if a.opt.Hyper != nil && a.missing("vms") != nil {
		out = append(out, sBadgeDanger.Render("PROXMOX UNREACHABLE"))
	}
	if a.snap.Meta.WatchStale {
		out = append(out, sBadgeWarn.Render("STALE"))
	}
	if a.snap.Meta.TLSUnverified {
		out = append(out, sBadgeDanger.Render("TLS UNVERIFIED"))
	}
	if a.protected("") {
		out = append(out, sBadgeWarn.Render("PROTECTED"))
	}
	if a.opt.ReadOnly {
		out = append(out, sBadgeCalm.Render("READ-ONLY"))
	}
	return out
}

// --- figures ----------------------------------------------------------------

// tile is one figure: a label, the value, and a line about it.
type tile struct {
	width int
	lines [3]string
}

// tiles picks the figures that fit in room columns. When it gets tight the
// other half of the lab goes first, then load. Alerts stay longest.
func (a *App) tiles(room int) []tile {
	first, second := a.alertWords()
	label := "ALERTS"
	if a.snap.Meta.PodsOnly {
		label = "POD ALERTS"
	}
	alerts := tile{14, [3]string{sMuted.Render(label), first, second}}

	var sets [][]tile
	if l := a.load(); l.of != "" {
		label := strings.ToUpper(l.of)
		meter := func(name string, f float64) tile {
			t := tile{11, [3]string{sMuted.Render(label + " " + name), sMuted.Render("—"), sFaint.Render(l.why)}}
			if l.known {
				t.lines[1], t.lines[2] = loadStyle(f).Bold(true).Render(pct(f)), loadStyle(f).Render(bar(f, 10))
			}
			return t
		}
		cpu, mem := meter("CPU", l.cpu), meter("MEM", l.mem)
		if o, ok := a.otherSide(); ok {
			sets = append(sets, []tile{o, cpu, mem, alerts})
		}
		sets = append(sets, []tile{cpu, mem, alerts})
		if l.known {
			line := func(name string, f float64) string {
				return sMuted.Render(name+" ") + loadStyle(f).Bold(true).Render(pct(f))
			}
			sets = append(sets, []tile{{8, [3]string{sMuted.Render(label), line("cpu", l.cpu), line("mem", l.mem)}}, alerts})
		}
	}
	for _, set := range append(sets, []tile{alerts}) {
		w := 3 * (len(set) - 1)
		for _, t := range set {
			w += t.width
		}
		if w <= room {
			return set
		}
	}
	return nil
}

func (a *App) alertWords() (first, second string) {
	crit, warn, _ := alert.Counts(a.alerts)
	critical := sDown.Bold(true).Render(fmt.Sprintf("%s %d critical", glyphDown, crit))
	warnings := sWarn.Render(glyphWarn + " " + plural(warn, "warning", "warnings"))
	switch {
	case crit > 0 && warn > 0:
		return critical, warnings
	case crit > 0:
		return critical, ""
	case !a.loaded():
		return sMuted.Render(spinner(a.frame) + " scanning"), ""
	case warn > 0:
		return warnings, ""
	}
	if a.snap.Meta.WatchStale {
		return sWarn.Render("stale data"), ""
	}
	if a.snap.Meta.PodsOnly {
		return sOK.Render("pods quiet"), ""
	}
	return sOK.Render(glyphOK + " all quiet"), ""
}

// load is how busy the machines behind a view are: the Proxmox hosts for
// hypervisor views, the cluster for everything else.
type load struct {
	of       string // "host", "k8s", or "" when there is neither
	cpu, mem float64
	known    bool
	why      string // why it is not known
}

func (a *App) load() load {
	onHosts := a.worldName() == "hosts" || a.worldName() == "vms" || a.worldName() == "system"
	if a.opt.Hyper != nil && (onHosts || a.kube == nil) {
		l := load{of: "host", why: "waiting"}
		var cores, busy float64
		var mem, maxMem int64
		for _, h := range a.snap.Hosts {
			cores, busy = cores+float64(h.MaxCPU), busy+h.CPU*float64(h.MaxCPU)
			mem, maxMem = mem+h.Mem, maxMem+h.MaxMem
		}
		if a.missing("hosts") != nil {
			l.why = "unreachable"
		}
		if cores > 0 && maxMem > 0 {
			l.cpu, l.mem, l.known = busy/cores, ratio(mem, maxMem), true
		}
		return l
	}
	if a.kube == nil || a.snap.Meta.PodsOnly {
		return load{}
	}
	l := load{of: "k8s", why: "waiting"}
	var cu, ca, mu, ma int64
	for _, n := range a.snap.Nodes {
		if n.HasMetrics {
			cu, ca, mu, ma = cu+n.CPUUsed, ca+n.CPUAlloc, mu+n.MemUsed, ma+n.MemAlloc
		}
	}
	switch {
	case ca > 0 && ma > 0:
		l.cpu, l.mem, l.known = ratio(cu, ca), ratio(mu, ma), true
	case a.snap.MissingPart("kubernetes", "nodes") != nil:
		l.why = "unreachable"
	case a.ready("nodes"):
		l.why = "no metrics"
	}
	return l
}

// otherSide is a short summary of the half of the lab this view isn't about.
func (a *App) otherSide() (tile, bool) {
	t := tile{width: 14}
	switch a.worldName() {
	case "system", "alerts": // about both
		return t, false
	case "hosts", "vms":
		if a.kube == nil || !a.ready("nodes") {
			return t, false
		}
		t.lines = [3]string{sMuted.Render("KUBERNETES"), sText.Render(plural(len(a.snap.Nodes), "node", "nodes")),
			sMuted.Render(plural(len(a.snap.Pods), "pod", "pods"))}
		if a.missing("nodes") != nil {
			t.lines[1], t.lines[2] = sDown.Render("unreachable"), ""
		}
	default:
		if a.opt.Hyper == nil || !a.ready("hosts") {
			return t, false
		}
		up := 0
		for _, v := range a.snap.VMs {
			if v.Status == "running" {
				up++
			}
		}
		t.lines = [3]string{sMuted.Render("PROXMOX"), sText.Render(plural(len(a.snap.Hosts), "host", "hosts")),
			sMuted.Render(fmt.Sprintf("%d of %d VMs up", up, len(a.snap.VMs)))}
		if a.missing("hosts") != nil {
			t.lines[1], t.lines[2] = sDown.Render("unreachable"), ""
		}
	}
	return t, true
}

// --- navigation -------------------------------------------------------------

type navItem struct {
	name, num, label string
	mark             string // how many are in the worst state, if that is not a good one
	markStyle        lipgloss.Style
}

func (a *App) navItems() []navItem {
	var items []navItem
	active := a.worldName()
	found := false
	for i, r := range roots {
		it := navItem{name: r.name, num: fmt.Sprint(i + 1), label: r.label}
		found = found || r.name == active
		c := a.census(r.name)
		switch {
		case r.name == "system":
		case a.missing(r.name) != nil:
			it.mark, it.markStyle = "?", sDown.Bold(true) // unknown is not zero
		case c.down > 0:
			it.mark, it.markStyle = fmt.Sprintf("%s %d", glyphDown, c.down), sDown
		case c.warn > 0 && r.name == "events": // there are always a few
			it.mark, it.markStyle = fmt.Sprint(c.warn), sMuted
		case c.warn > 0:
			it.mark, it.markStyle = fmt.Sprintf("%s %d", glyphWarn, c.warn), sWarn
		}
		items = append(items, it)
	}
	if !found { // some other kind: it gets a place of its own while it is open
		label := a.top().Heading(a).title
		for _, v := range a.stack {
			if l, ok := v.(*listView); ok && l.worldName() == active {
				label = l.spec.title
			}
		}
		items = append(items, navItem{name: active, label: label})
	}
	return items
}

// nav is the row of views and the line under it, which is thicker below the
// current one so it shows without colour too. If the row doesn't fit, the gaps
// shrink first and then the other views get their planet's symbol instead of a
// name.
func (a *App) nav() []string {
	items := a.navItems()
	active := a.worldName()

	draw := func(names bool, gap int) (row string, from, width int) {
		row = strings.Repeat(" ", margin)
		for i, it := range items {
			if i > 0 {
				row += strings.Repeat(" ", gap)
			}
			w := worldOf(it.name)
			num := ""
			if it.num != "" {
				num = it.num + " "
			}
			s := sMuted.Render(num)
			switch {
			case it.name == active:
				s += w.style().Bold(true).Render(truncate(it.label, 26))
			case names:
				s += sMuted.Render(it.label)
			default:
				s += w.style().Render(w.icon)
			}
			if it.mark != "" {
				s += " " + it.markStyle.Render(it.mark)
			}
			if it.name == active {
				from, width = lipgloss.Width(row), lipgloss.Width(s)
			}
			row += s
		}
		return row, from, width
	}

	var row string
	var from, width int
	for _, try := range []struct {
		names bool
		gap   int
	}{{true, 4}, {true, 3}, {true, 2}, {false, 3}, {false, 2}, {false, 1}} {
		row, from, width = draw(try.names, try.gap)
		if lipgloss.Width(row)+margin <= a.width {
			break
		}
	}
	from = min(from, a.width)
	width = min(width, a.width-from)
	line := sFaint.Render(strings.Repeat("─", from)) +
		a.world().style().Render(strings.Repeat("━", width)) +
		sFaint.Render(strings.Repeat("─", a.width-from-width))
	return []string{truncate(row, a.width), line}
}

// words says how a list is doing, worst first.
func (c census) words(ok, off, warn, down string) []string {
	if c.total == 0 {
		return []string{sMuted.Render("none")}
	}
	var parts []string
	for _, p := range []struct {
		n    int
		h    provider.Health
		word string
	}{{c.down, provider.HealthDown, down}, {c.warn, provider.HealthWarning, warn}, {c.ok, provider.HealthOK, ok}, {c.off, provider.HealthUnknown, off}} {
		if p.n == 0 {
			continue
		}
		switch {
		case p.word == "warning" && p.n != 1:
			p.word = "warnings"
		case p.n == 1 && strings.HasPrefix(p.word, "need "):
			p.word = "needs" + p.word[len("need"):]
		}
		st := healthStyle(p.h)
		text := fmt.Sprintf(" %d %s", p.n, p.word)
		if p.h == provider.HealthOK { // problems stand out more
			parts = append(parts, st.Render(glyphOK)+sText.Render(text))
			continue
		}
		parts = append(parts, st.Render(healthGlyph(p.h)+text))
	}
	return parts
}
