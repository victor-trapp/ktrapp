package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

// historySpan is how far back the graphs go. Samples live in memory only, so
// they start again with ktrapp.
const historySpan = 30 * time.Minute

// history keeps the last half hour of the figures ktrapp shows, so a panel can
// draw where they have been and not only where they are. Each refresh adds a
// sample: CPU and memory of hosts, VMs, nodes and pods, and pod restarts.
type history struct {
	series map[string]*series
	start  time.Time // the first sample, to know how much there is
}

// A sample stores wall time at nanosecond resolution without retaining a
// time.Location or monotonic clock per reading. Allocate only as we grow.
type sample struct {
	nanos int64
	value float64
}

const (
	maxSamples = int(historySpan/(5*time.Second)) + 1
	maxSeries  = 32768 // also bound churn from short-lived objects
)

type series struct {
	buf          []sample
	first, count int
}

// at indexes the live readings in chronological order, including after wrap.
func (s *series) at(i int) sample { return s.buf[(s.first+i)%len(s.buf)] }
func (x sample) time() time.Time  { return time.Unix(0, x.nanos) }

func (s *series) push(x sample) {
	if s.count == len(s.buf) {
		if s.count == maxSamples {
			s.drop()
		} else {
			b := make([]sample, min(maxSamples, max(4, 2*s.count)))
			for i := range s.count {
				b[i] = s.at(i)
			}
			s.buf, s.first = b, 0
		}
	}
	s.buf[(s.first+s.count)%len(s.buf)] = x
	s.count++
}

func (s *series) drop() {
	s.first = (s.first + 1) % len(s.buf)
	s.count--
}

func hostKey(name, what string) string { return "host/" + name + "/" + what }
func vmKey(vm provider.VM, what string) string {
	return fmt.Sprintf("vm/%s/%d/%s", vm.Host, vm.ID, what)
}
func nodeKey(name, what string) string { return "node/" + name + "/" + what }
func podKey(ns, name, what string) string {
	return "pod/" + ns + "/" + name + "/" + what
}

func (h *history) add(key string, at time.Time, v float64) {
	if h.series == nil {
		h.series = map[string]*series{}
	}
	if h.start.IsZero() {
		h.start = at
	}
	s := h.series[key]
	if s == nil {
		if len(h.series) >= maxSeries {
			return
		}
		s = &series{}
		h.series[key] = s
	}
	s.push(sample{at.UnixNano(), v})
}

// record adds what one source just reported, and forgets what is older than
// the span.
func (h *history) record(s provider.Snapshot, at time.Time) {
	h.trim(at.Add(-historySpan))
	for _, x := range s.Hosts {
		if x.MaxMem > 0 {
			h.add(hostKey(x.Name, "cpu"), at, x.CPU)
			h.add(hostKey(x.Name, "mem"), at, ratio(x.Mem, x.MaxMem))
		}
	}
	for _, x := range s.VMs {
		if x.Status == "running" {
			h.add(vmKey(x, "cpu"), at, x.CPU)
			h.add(vmKey(x, "mem"), at, ratio(x.Mem, x.MaxMem))
		}
	}
	for _, x := range s.Nodes {
		if x.HasMetrics && !s.Meta.CachedMetrics {
			h.add(nodeKey(x.Name, "cpu"), at, ratio(x.CPUUsed, x.CPUAlloc))
			h.add(nodeKey(x.Name, "mem"), at, ratio(x.MemUsed, x.MemAlloc))
		}
	}
	for _, x := range s.Pods {
		h.add(podKey(x.Namespace, x.Name, "restarts"), at, float64(x.Restarts))
		if x.HasMetrics && !s.Meta.CachedMetrics {
			h.add(podKey(x.Namespace, x.Name, "cpu"), at, float64(x.CPU))
			h.add(podKey(x.Namespace, x.Name, "mem"), at, float64(x.Mem))
		}
	}
}

func (h *history) trim(before time.Time) {
	cutoff := before.UnixNano()
	for key, s := range h.series {
		for s.count > 0 && s.at(0).nanos < cutoff {
			s.drop()
		}
		if s.count == 0 {
			delete(h.series, key)
		}
	}
}

// forget drops every series whose key starts with one of the prefixes, for
// when they would mean something else: another cluster has the same names.
func (h *history) forget(prefixes ...string) {
	for key := range h.series {
		for _, p := range prefixes {
			if strings.HasPrefix(key, p) {
				delete(h.series, key)
			}
		}
	}
}

func (h *history) count(key string) int {
	if s := h.series[key]; s != nil {
		return s.count
	}
	return 0
}

// columns spreads a figure over n columns covering span up to now. Each column
// is the highest sample in it, so a short spike still shows. A column with no
// sample is NaN.
func (h *history) columns(key string, n int, now time.Time, span time.Duration) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = math.NaN()
	}
	s := h.series[key]
	if s == nil || n <= 0 || span <= 0 {
		return out
	}
	from := now.Add(-span)
	for i := range s.count {
		x := s.at(i)
		t := x.time()
		if t.Before(from) {
			continue
		}
		c := min(n-1, int(float64(t.Sub(from))/float64(span)*float64(n)))
		if v := x.value; math.IsNaN(out[c]) || v > out[c] {
			out[c] = v
		}
	}
	return out
}

// peak is the highest sample kept, and when it was.
func (h *history) peak(key string) (float64, time.Time) {
	s := h.series[key]
	if s == nil {
		return 0, time.Time{}
	}
	best := s.at(0)
	for i := 1; i < s.count; i++ {
		if x := s.at(i); x.value > best.value {
			best = x
		}
	}
	return best.value, best.time()
}

// latest is the newest sample.
func (h *history) latest(key string) float64 {
	if s := h.series[key]; s != nil {
		return s.at(s.count - 1).value
	}
	return 0
}

// rise is how much a counter went up over what is kept, and when it last
// did. A counter that went down was reset, so only the rises count.
func (h *history) rise(key string) (n float64, last time.Time) {
	s := h.series[key]
	if s == nil {
		return 0, time.Time{}
	}
	for i := 1; i < s.count; i++ {
		if d := s.at(i).value - s.at(i-1).value; d > 0 {
			n += d
			last = s.at(i).time()
		}
	}
	return n, last
}

// kept is how long the history goes back for key.
func (h *history) kept(key string, now time.Time) time.Duration {
	if s := h.series[key]; s != nil {
		return now.Sub(s.at(0).time())
	}
	return 0
}

// spanText says how far back a graph goes, to the minute once it is longer
// than one.
func spanText(d time.Duration) string {
	if d >= time.Minute {
		d = d.Round(time.Minute)
	}
	return provider.ShortDuration(d.Round(time.Second))
}

// graphs is how many samples a figure needs before it is drawn as a graph.
// With fewer, the gauge says more.
const graphs = 3

// graphSpan is the stretch of time a graph of cols columns covers: everything
// there is, but at least a sample per column and at most the half hour kept.
func (a *App) graphSpan(cols int) time.Duration {
	step := a.opt.Interval
	if step <= 0 {
		step = 5 * time.Second
	}
	span := max(time.Since(a.hist.start), time.Duration(cols)*step)
	return min(span, historySpan)
}

var sparkSteps = []rune("▁▂▃▄▅▆▇█")

// spark draws fractions from 0 to 1 as one block per column, each coloured
// like a gauge. A column with no sample is a faint dot.
func spark(cols []float64) string {
	var b strings.Builder
	var run []rune
	var st lipgloss.Style
	flush := func() {
		if len(run) > 0 {
			b.WriteString(st.Render(string(run)))
			run = run[:0]
		}
	}
	for i, v := range cols {
		next, r := sFaint, '·'
		if !math.IsNaN(v) {
			f := min(max(v, 0), 1)
			next, r = loadStyle(f), sparkSteps[int(math.Round(f*float64(len(sparkSteps)-1)))]
		}
		if i > 0 && next.GetForeground() != st.GetForeground() {
			flush()
		}
		st = next
		run = append(run, r)
	}
	flush()
	return b.String()
}

// graph is a figure's last stretch drawn in cols columns, or "" while there
// are too few samples to draw.
func (a *App) graph(key string, cols int) string {
	if a.hist.count(key) < graphs {
		return ""
	}
	return spark(a.hist.columns(key, cols, time.Now(), a.graphSpan(cols)))
}

// restartTrend says whether a pod is still restarting: "+3 in 12m, last 2m
// ago", or "none in 12m". Empty until there is something to compare.
func (a *App) restartTrend(p provider.Pod) string {
	key := podKey(p.Namespace, p.Name, "restarts")
	if a.hist.count(key) < 2 {
		return ""
	}
	over := spanText(a.hist.kept(key, time.Now()))
	n, last := a.hist.rise(key)
	if n == 0 {
		return "no restarts in " + over
	}
	return fmt.Sprintf("+%.0f in %s, last %s ago", n, over, provider.ShortDuration(time.Since(last)))
}

// historyLines start the description of a VM, node or pod: how it has been
// doing lately, as plain text the description colours like the rest. Empty
// while there is too little to show.
func (a *App) historyLines(v *textView) []string {
	const cols = 24
	now := time.Now()
	span := a.graphSpan(cols)
	var out []string
	// row draws a figure: fractions run from 0 to 1, amounts up to their own
	// peak. One that never rose above nothing is left out.
	row := func(label, key string, fraction bool, show func(float64) string) {
		if a.hist.count(key) < graphs {
			return
		}
		peak, at := a.hist.peak(key)
		top := peak
		if fraction {
			top = 1
		}
		if peak <= 0 {
			return
		}
		out = append(out, fmt.Sprintf("  %-10s  %s  now %s, highest %s at %s", label+":",
			plainSpark(a.hist.columns(key, cols, now, span), top), show(a.hist.latest(key)), show(peak), at.Format("15:04")))
	}
	fraction := func(label, key string) { row(label, key, true, pct) }
	amount := func(label, key string, show func(float64) string) { row(label, key, false, show) }

	switch {
	case v.kind == "vm":
		fraction("CPU", vmKey(v.vm, "cpu"))
		fraction("Memory", vmKey(v.vm, "mem"))
	case v.kind == "describe" && v.ref.Res.Group == "" && v.ref.Res.Kind == "Node":
		fraction("CPU", nodeKey(v.ref.Name, "cpu"))
		fraction("Memory", nodeKey(v.ref.Name, "mem"))
	case v.kind == "describe" && v.ref.Res.Group == "" && v.ref.Res.Kind == "Pod":
		ns, name := v.ref.Namespace, v.ref.Name
		amount("CPU", podKey(ns, name, "cpu"), func(f float64) string { return millicores(int64(f)) })
		amount("Memory", podKey(ns, name, "mem"), func(f float64) string { return humanBytes(int64(f)) })
		if key := podKey(ns, name, "restarts"); a.hist.count(key) >= 2 {
			n, last := a.hist.rise(key)
			s := "none in " + spanText(a.hist.kept(key, now))
			if n > 0 {
				s = fmt.Sprintf("+%.0f in %s, last %s ago", n, spanText(a.hist.kept(key, now)), provider.ShortDuration(now.Sub(last)))
			}
			out = append(out, fmt.Sprintf("  %-10s  %s", "Restarts:", s))
		}
	}
	if len(out) == 0 {
		return nil
	}
	head := fmt.Sprintf("History:      the last %s in ktrapp, newest on the right", spanText(span))
	return append(append([]string{head}, out...), "")
}

// plainSpark is spark without colour, scaled so that top is the tallest block.
func plainSpark(cols []float64, top float64) string {
	var b strings.Builder
	for _, v := range cols {
		if math.IsNaN(v) {
			b.WriteRune('·')
			continue
		}
		f := 0.0
		if top > 0 {
			f = min(max(v/top, 0), 1)
		}
		b.WriteRune(sparkSteps[int(math.Round(f*float64(len(sparkSteps)-1)))])
	}
	return b.String()
}
