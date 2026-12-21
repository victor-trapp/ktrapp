package ui

import (
	"fmt"
	"math"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/victor-trapp/ktrapp/internal/alert"
	"github.com/victor-trapp/ktrapp/internal/provider"
)

// solarView is the overview. The Sun is the lab and each planet is one kind of
// thing in it. From the inside out: events, pods, alerts, VMs, nodes, hosts.
//
// Moons are problems. A planet without any is healthy.
type solarView struct {
	id  int
	sel int

	// The last painting, and what it was painted from. The screen is drawn
	// several times a second but the planets only move once.
	art    *pixels
	artKey string
}

var solarOrder = []string{"system", "events", "pods", "alerts", "vms", "nodes", "hosts"}

func newSolar() *solarView { return &solarView{} }

func (v *solarView) setID(id int)      { v.id = id }
func (v *solarView) viewID() int       { return v.id }
func (v *solarView) rootName() string  { return "system" }
func (v *solarView) worldName() string { return "system" }
func (v *solarView) selected() string  { return solarOrder[v.sel] }

func (v *solarView) Heading(a *App) heading {
	var parts []string
	add := func(source string, n int, one, many string) {
		if s := a.source(source); s != nil && s.loaded && a.missing(one) == nil {
			parts = append(parts, plural(n, one, many))
		}
	}
	add(srcHyper, len(a.snap.Hosts), "host", "hosts")
	add(srcHyper, len(a.snap.VMs), "VM", "VMs")
	add(srcKube, len(a.snap.Nodes), "node", "nodes")
	add(srcKube, len(a.snap.Pods), "pod", "pods")
	if len(parts) == 0 {
		parts = []string{spinner(a.frame) + " reaching the lab…"}
	}
	return heading{title: "Solar system", summary: []string{sText.Render(strings.Join(parts, " · "))}}
}

func (v *solarView) Position(a *App) string {
	s := worldOf(v.selected()).planet + " selected · a moon is something that needs a look"
	if a.paused {
		s += " · planets stopped"
	}
	return s
}

func (v *solarView) Update(a *App, msg tea.Msg) (bool, tea.Cmd) {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		return false, nil
	}
	n := len(solarOrder)
	switch k.String() {
	case "right", "l", "down", "j":
		v.sel = (v.sel + 1) % n
	case "left", "h", "up", "k":
		v.sel = (v.sel - 1 + n) % n
	case "g", "home":
		v.sel = 0
	case "G", "end":
		v.sel = n - 1
	case "enter":
		view, err := a.viewFor(v.target(), "")
		if err != nil {
			return true, a.flashErr(err)
		}
		return true, a.push(view)
	default:
		return false, nil
	}
	return true, nil
}

// target is the view enter opens. The Sun has no list of its own, so it opens
// the alerts.
func (v *solarView) target() string {
	if v.selected() == "system" {
		return "alerts"
	}
	return v.selected()
}

func (v *solarView) Hints(a *App) []hint {
	still := "stop the planets"
	if a.paused {
		still = "start the planets"
	}
	return []hint{{key: "enter", label: "open " + v.target()}, {key: "← →", label: "choose a planet"}, {key: "space", label: still}}
}

// census is how many of a kind there are and how they are doing.
type census struct {
	total, ok, warn, down, off int
}

func (c *census) add(h provider.Health) {
	c.total++
	switch h {
	case provider.HealthOK:
		c.ok++
	case provider.HealthWarning:
		c.warn++
	case provider.HealthDown:
		c.down++
	default:
		c.off++
	}
}

// tally lists only what is there, worst first.
func (c census) tally() string {
	var parts []string
	for _, p := range []struct {
		n  int
		h  provider.Health
		on bool
	}{{c.down, provider.HealthDown, true}, {c.warn, provider.HealthWarning, true}, {c.ok, provider.HealthOK, true}, {c.off, provider.HealthUnknown, true}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", healthGlyph(p.h), p.n))
		}
	}
	return strings.Join(parts, " ")
}

func (c census) worst() provider.Health {
	switch {
	case c.down > 0:
		return provider.HealthDown
	case c.warn > 0:
		return provider.HealthWarning
	case c.ok > 0:
		return provider.HealthOK
	}
	return provider.HealthUnknown
}

func (a *App) census(kind string) census {
	var c census
	switch kind {
	case "hosts":
		for _, x := range a.snap.Hosts {
			c.add(x.Health)
		}
	case "vms":
		for _, x := range a.snap.VMs {
			c.add(x.Health)
		}
	case "nodes":
		for _, x := range a.snap.Nodes {
			c.add(x.Health)
		}
	case "pods":
		for _, x := range a.snap.Pods {
			c.add(x.Health)
		}
	case "events":
		for _, x := range a.snap.Events {
			if x.Type == "Warning" {
				c.add(provider.HealthWarning)
			} else {
				c.add(provider.HealthOK)
			}
		}
	case "alerts", "system":
		for _, x := range a.alerts {
			c.add(severityHealth(x.Severity))
		}
	}
	return c
}

// --- drawing ----------------------------------------------------------------

// clock moves the planets once a second. Faster would only cost bandwidth over
// SSH.
func (a *App) clock() float64 {
	if !a.opt.Animate {
		return 0
	}
	return float64(a.frame / 5)
}

func (v *solarView) Render(a *App, width, height int) string {
	panelW := 0
	switch {
	case width >= 130:
		panelW = 46
	case width >= 104:
		panelW = 40
	}
	if panelW == 0 {
		return strings.Join(v.draw(a, width, height), "\n")
	}

	canvasW := width - panelW - 1
	cv := v.draw(a, canvasW, height)
	panel := v.panel(a, panelW-2, height)
	sep := sBorder.Render("│")
	out := make([]string, height)
	for y := range out {
		right := ""
		if y < len(panel) {
			right = panel[y]
		}
		out[y] = pad(cv[y], canvasW) + sep + " " + truncate(right, panelW-2)
	}
	return strings.Join(out, "\n")
}

// placed is a planet with its position worked out, in square units.
type placed struct {
	name     string
	w        *world
	x, y     float64
	r        float64
	moons    moonSet
	status   census
	labelRow int
}

// layout fits the six planets next to the Sun. With enough height they
// alternate between two lanes, so each one can be bigger.
//
// Room for labels is counted in rows, and the rest in square units.
func (v *solarView) layout(w, h int, row float64) (sun placed, ps []placed, tight bool) {
	W, H := float64(w), float64(h)*row

	r := min(H/2-1.5*row, W*0.2)
	sun = placed{name: "system", w: worlds["system"], x: -0.25 * r, y: H/2 - 0.5*row, r: r}
	left := sun.x + r + 2

	names := solarOrder[1:]
	slot := (W - left) / float64(len(names))
	lanes := h >= 15
	tight = slot < 13

	// unit is Jupiter's diameter, and the others are a fraction of it. The gaps
	// are wide enough for a moon.
	gap := 2.0
	reach := func(i int) float64 { wd := worlds[names[i]]; return wd.size * max(1, wd.ring) }
	step, unit := 1, H-4*row
	if lanes {
		step, unit, gap = 2, H/2-3.5*row, 7
	}
	for i := 0; i+step < len(names); i++ {
		unit = min(unit, (slot*float64(step)-gap)/((reach(i)+reach(i+step))/2))
	}
	unit = max(unit, 4)

	for i, n := range names {
		p := placed{name: n, w: worlds[n], x: left + slot*(float64(i)+0.5), y: H/2 - 1.5*row}
		if lanes {
			p.y = H*0.25 - 0.5*row
			if i%2 == 1 {
				p.y = H*0.75 - 1.5*row
			}
		}
		p.r = max(p.w.size*unit/2, 1.5)
		p.labelRow = int((p.y+p.r)/row) + 1
		ps = append(ps, p)
	}
	return sun, ps, tight
}

func (v *solarView) draw(a *App, w, h int) []string {
	c := newCanvas(w, h)
	scale, aspect := a.dots(w, h)
	c.aspect = aspect
	starfield(c, a.frame)
	sun, ps, tight := v.layout(w, h, aspect)
	for i := range ps {
		p := &ps[i]
		p.status = a.census(p.name)
		p.moons = p.status.moons(p.name)
		if p.moons.total > 0 {
			// Leave space below the planet for the whole orbit if the lane allows it.
			last := h - 2
			if h >= 15 && i%2 == 0 {
				last = h/2 - 2
			}
			p.labelRow = max(p.labelRow, min(last, int(math.Ceil((p.y+p.r+moonGap+moonRadius)/aspect))))
		}
	}
	drawConstellations(c, sun, ps)

	for _, p := range ps {
		sel := v.selected() == p.name

		// Its orbit, an arc around the Sun.
		dist := math.Hypot(p.x-sun.x, p.y-sun.y)
		st, gap := sOrbit, 5.0
		if sel {
			st, gap = p.w.style(), 3.0
		}
		for th := -math.Pi / 2; th < math.Pi/2; th += gap / dist {
			c.set(int(sun.x+dist*math.Cos(th)), int((sun.y+dist*math.Sin(th))/aspect), "·", st, 1)
		}

		v.label(a, c, p, p.status, sel, tight)
	}

	// The Sun's own label sits under it, at the edge of the screen.
	v.sunLabel(a, c, sun)
	c.pixels(v.paint(a, c, scale, sun, ps), systemID, 5)
	return c.render()
}

// paint draws the Sun, the planets and their moons, or returns the last
// painting if nothing in it has changed.
func (v *solarView) paint(a *App, c *canvas, scale int, sun placed, ps []placed) *pixels {
	t := a.clock()
	key := fmt.Sprint(c.w, c.h, scale, c.aspect, t, v.sel, ps)
	if key == v.artKey {
		return v.art
	}
	px := newPixels(c.w, c.h, scale, c.aspect)
	v.art, v.artKey = px, key
	px.paint(sun.w, sun.x, sun.y, sun.r, t*sun.w.spin)
	for _, p := range ps {
		px.paint(p.w, p.x, p.y, p.r, t*p.w.spin)
	}
	// Paint after all the planets so the orbit can avoid nearby sprites.
	for i, p := range ps {
		p.drawMoons(px, c, t*0.35+float64(i))
	}
	return px
}

// label names a planet in two centred lines: what it is and how it is doing.
func (v *solarView) label(a *App, c *canvas, p placed, cen census, sel, tight bool) {
	name, sub := fmt.Sprintf("%s %s %d", p.w.icon, p.name, cen.total), cen.tally()
	st := healthStyle(cen.worst())
	if tight {
		name = p.name
		sub = fmt.Sprint(cen.total)
		if cen.down+cen.warn > 0 {
			sub = census{down: cen.down, warn: cen.warn}.tally()
		}
	}
	switch {
	case !a.ready(p.name):
		name, sub, st = p.w.icon+" "+p.name, spinner(a.frame), sMuted
	case a.missing(p.name) != nil:
		name, sub, st = p.w.icon+" "+p.name+" ?", "unreachable", sDown
	case cen.total == 0:
		sub, st = "none", sFaint
	}

	y := p.labelRow
	nst := p.w.style().Bold(true)
	if sel {
		name = " " + name + " "
		nst = lipgloss.NewStyle().Foreground(colBadge).Background(p.w.color).Bold(true)

		// Corner marks, so the selection does not rest on colour alone.
		rx := int(p.r*max(1, p.w.ring)) + 2
		x0, x1, y0 := int(p.x)-rx, int(p.x)+rx, int((p.y-p.r)/c.aspect)-1
		for _, m := range []struct {
			x, y int
			s    string
		}{{x0, y0, "┌"}, {x1, y0, "┐"}, {x0, y, "└"}, {x1, y, "┘"}} {
			c.set(m.x, m.y, m.s, p.w.style().Bold(true), 6)
		}
	}
	centre := func(s string) int {
		n := len([]rune(s))
		return max(0, min(c.w-n, int(p.x)-n/2))
	}
	c.text(centre(name), y, name, nst, 7)
	c.text(centre(sub), y+1, sub, st, 7)
}

func (v *solarView) sunLabel(a *App, c *canvas, sun placed) {
	name := "☼ system"
	st := sun.w.style().Bold(true)
	if v.selected() == "system" {
		name = " " + name + " "
		st = lipgloss.NewStyle().Foreground(colBadge).Background(sun.w.color).Bold(true)
	}
	c.text(1, min(c.h-1, int((sun.y+sun.r)/c.aspect)+1), name, st, 7)
}

// --- side panel -------------------------------------------------------------

func (v *solarView) panel(a *App, w, h int) []string {
	name := v.selected()
	wd := worldOf(name)
	var out []string
	add := func(s ...string) { out = append(out, s...) }
	section := func(title string) { add("", wd.style().Bold(true).Render(strings.ToUpper(title))) }
	// A meter is a gauge until there is enough history to draw the last
	// stretch instead, with the newest on the right.
	drawn := false
	meter := func(label, key string, f float64, detail string) string {
		g := gauge(f, 10)
		if line := a.graph(key, 10); line != "" {
			g, drawn = line+" "+loadStyle(f).Render(fmt.Sprintf("%3.0f%%", f*100)), true
		}
		return "  " + sMuted.Render(pad(label, 5)) + g + "  " + sMuted.Render(detail)
	}
	head := func(h provider.Health, name, detail string) string {
		return healthStyle(h).Render(healthGlyph(h)) + " " + sBold.Render(truncate(name, w-4)) + " " + sMuted.Render(detail)
	}

	add(wd.style().Bold(true).Render(wd.icon+" "+strings.ToUpper(wd.planet))+sMuted.Render(" · "+wd.what), "")

	if !a.ready(name) {
		return append(out, sMuted.Render(spinner(a.frame)+" reaching the lab…"))
	}
	if se := a.missing(name); se != nil {
		add(sDown.Render(glyphDown + " cannot read " + se.Subject()))
		for _, l := range wrap(se.Cause(), w-2) {
			add(sMuted.Render("  " + l))
		}
		return out
	}

	cen := a.census(name)
	switch name {
	case "system":
		// What is wrong comes first; the machines get the room that is left.
		out = out[:len(out)-1]
		section("needs a look")
		v.alertList(a, &out, w, max(2, (h-8)/4))
		add("")
		for _, x := range a.snap.Hosts {
			add(head(x.Health, x.Name, "up "+provider.ShortDuration(x.Uptime)),
				meter("CPU", hostKey(x.Name, "cpu"), x.CPU, fmt.Sprintf("%d cores", x.MaxCPU)),
				meter("MEM", hostKey(x.Name, "mem"), ratio(x.Mem, x.MaxMem), humanBytes(x.Mem)+"/"+humanBytes(x.MaxMem)))
		}
		for _, x := range a.snap.Nodes {
			add(head(x.Health, x.Name, worlds["nodes"].icon))
			if x.HasMetrics {
				add(meter("CPU", nodeKey(x.Name, "cpu"), ratio(x.CPUUsed, x.CPUAlloc), millicores(x.CPUUsed)),
					meter("MEM", nodeKey(x.Name, "mem"), ratio(x.MemUsed, x.MemAlloc), humanBytes(x.MemUsed)+"/"+humanBytes(x.MemAlloc)))
			}
		}

	case "hosts":
		for _, x := range a.snap.Hosts {
			add(head(x.Health, x.Name, x.Status+" · up "+provider.ShortDuration(x.Uptime)),
				meter("CPU", hostKey(x.Name, "cpu"), x.CPU, fmt.Sprintf("%d cores", x.MaxCPU)),
				meter("MEM", hostKey(x.Name, "mem"), ratio(x.Mem, x.MaxMem), humanBytes(x.Mem)+"/"+humanBytes(x.MaxMem)),
				meter("ROOT", "", ratio(x.Disk, x.MaxDisk), humanBytes(x.Disk)+"/"+humanBytes(x.MaxDisk)))
			for _, s := range x.Storage {
				add("  " + sMuted.Render(pad(truncate(s.Name, 14), 15)) + gauge(ratio(s.Used, s.Total), 6) + " " + sMuted.Render(humanBytes(s.Total)))
			}
			add("")
		}

	case "vms":
		// With room, each VM gets a small graph of its CPU.
		const graphW = 8
		withGraph := w >= 44
		nameW := w - 18
		if withGraph {
			nameW -= graphW + 1
			add(sMuted.Render(pad("", nameW+3) + pad("CPU", graphW+5) + "   MEM"))
		} else {
			add(sMuted.Render(pad("", nameW+2) + " CPU   MEM"))
		}
		host := ""
		vms := append([]provider.VM(nil), a.snap.VMs...)
		sort.SliceStable(vms, func(i, j int) bool { return vms[i].Host < vms[j].Host })
		for _, x := range vms {
			if x.Host != host {
				host = x.Host
				add(worlds["hosts"].style().Render(worlds["hosts"].icon + " " + host))
			}
			label := x.Name
			if x.KubeNode != "" {
				label += " " + worlds["nodes"].icon
			}
			line := "  " + healthStyle(x.Health).Render(healthGlyph(x.Health)) + " " + sText.Render(fit(label, nameW-2))
			if x.Status == "running" {
				m := ratio(x.Mem, x.MaxMem)
				if withGraph {
					g := a.graph(vmKey(x, "cpu"), graphW)
					if g == "" {
						g = strings.Repeat(" ", graphW)
					} else {
						drawn = true
					}
					line += " " + g
				}
				line += loadStyle(x.CPU).Render(fmt.Sprintf("%5s", pct(x.CPU))) + " " + loadStyle(m).Render(fmt.Sprintf("%5s", pct(m)))
			} else {
				line += sMuted.Render("  " + x.Status)
			}
			add(line)
		}

	case "nodes":
		for _, x := range a.snap.Nodes {
			ok, warn, down := podCounts(a.snap.Pods, x.Name)
			add(head(x.Health, x.Name, x.Status), "  "+sMuted.Render(truncate(x.Roles+" · "+x.Version+" · "+x.Internal, w-2)))
			if x.HasMetrics {
				add(meter("CPU", nodeKey(x.Name, "cpu"), ratio(x.CPUUsed, x.CPUAlloc), millicores(x.CPUUsed)+"/"+millicores(x.CPUAlloc)),
					meter("MEM", nodeKey(x.Name, "mem"), ratio(x.MemUsed, x.MemAlloc), humanBytes(x.MemUsed)+"/"+humanBytes(x.MemAlloc)))
			}
			add("  "+sMuted.Render("pods ")+healthTally(ok, warn, down), "")
		}

	case "pods":
		add(healthTally(cen.ok+cen.off, cen.warn, cen.down))
		if cen.warn+cen.down > 0 {
			section("needs a look")
			for _, p := range a.snap.Pods {
				if p.Health == provider.HealthDown || p.Health == provider.HealthWarning {
					// Whether it is still restarting matters more than how
					// often it ever did.
					detail := healthStyle(p.Health).Render(p.Status + " " + p.Ready())
					if t := a.restartTrend(p); t != "" && p.Restarts > 0 {
						detail += sMuted.Render(" · " + t)
					}
					add(healthStyle(p.Health).Render(healthGlyph(p.Health))+" "+sText.Render(truncateMiddle(p.Namespace+"/"+p.Name, w-2)),
						"  "+truncate(detail, w-2))
				}
			}
		}
		section("most memory")
		top := append([]provider.Pod(nil), a.snap.Pods...)
		sort.SliceStable(top, func(i, j int) bool { return top[i].Mem > top[j].Mem })
		for _, p := range top[:min(6, len(top))] {
			if p.HasMetrics {
				add("  " + sText.Render(fit(truncateMiddle(p.Name, w-10), w-9)) + sMuted.Render(padLeft(humanBytes(p.Mem), 7)))
			}
		}

	case "alerts":
		v.alertList(a, &out, w, len(a.alerts))

	case "events":
		for _, e := range a.snap.Events {
			if e.Type != "Warning" {
				continue
			}
			add(sWarn.Render(glyphWarn)+" "+sText.Render(truncateMiddle(e.Object(), w-10))+" "+sMuted.Render(ago(e.Last)),
				"  "+sMuted.Render(truncate(e.Reason+": "+e.Message, w-2)))
		}
		if cen.warn == 0 {
			add(sOK.Render(glyphOK + " no warnings"))
		}
	}

	if drawn {
		add("", sFaint.Render("graphs: the last "+spanText(a.graphSpan(10))+", newest on the right"))
	}
	if len(out) > h {
		out = append(out[:max(0, h-1)], sMuted.Render("… enter to see everything"))
	}
	return out
}

// alertList shows the first `most` alerts, worst first, and how many it left
// out.
func (v *solarView) alertList(a *App, out *[]string, w, most int) {
	crit, warn, _ := alert.Counts(a.alerts)
	switch {
	case !a.loaded():
		*out = append(*out, sMuted.Render(spinner(a.frame)+" still scanning"))
	case crit+warn == 0:
		*out = append(*out, sOK.Render(glyphOK+" all quiet"))
	}
	most = min(most, len(a.alerts))
	if rest := len(a.alerts) - most; rest > 0 {
		defer func() { *out = append(*out, sMuted.Render(fmt.Sprintf("and %d more, enter lists them", rest))) }()
	}
	for _, al := range a.alerts[:most] {
		h := severityHealth(al.Severity)
		*out = append(*out, healthStyle(h).Render(healthGlyph(h)+" "+truncate(al.Rule, w-2)),
			"  "+sMuted.Render(truncateMiddle(al.Subject, w-2)))
	}
}
