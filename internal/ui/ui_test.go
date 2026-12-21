package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

func TestMain(m *testing.M) {
	// Timers would make every flash message cost seconds.
	after = func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil }
	os.Exit(m.Run())
}

// --- harness ------------------------------------------------------------------

// spyCluster records every call that would change or expose something, so a
// test can assert on what reached the API and not just on what was drawn.
type spyCluster struct {
	provider.Cluster
	calls     *[]string
	fail      error // when set, Fetch reports the whole cluster as unreachable
	failDrain error // when set, Drain returns it
}

func (c spyCluster) rec(f string, a ...any) { *c.calls = append(*c.calls, fmt.Sprintf(f, a...)) }

func (c spyCluster) Fetch(ctx context.Context) provider.Snapshot {
	if c.fail != nil {
		return provider.Snapshot{Errors: []error{&provider.SourceError{Source: "kubernetes", Err: c.fail}}}
	}
	return c.Cluster.Fetch(ctx)
}
func (c spyCluster) Scoped(ns string) provider.Cluster {
	c.Cluster = c.Cluster.Scoped(ns)
	return c
}
func (c spyCluster) Delete(ctx context.Context, r provider.Ref, force bool) error {
	c.rec("delete %s force=%t", r.Name, force)
	return c.Cluster.Delete(ctx, r, force)
}
func (c spyCluster) Restart(ctx context.Context, r provider.Ref) error {
	c.rec("restart %s", r.Name)
	return c.Cluster.Restart(ctx, r)
}
func (c spyCluster) Scale(ctx context.Context, r provider.Ref, n int32) error {
	c.rec("scale %s %d", r.Name, n)
	return c.Cluster.Scale(ctx, r, n)
}
func (c spyCluster) Cordon(ctx context.Context, node string, on bool) error {
	c.rec("cordon %s %t", node, on)
	return c.Cluster.Cordon(ctx, node, on)
}
func (c spyCluster) Drain(ctx context.Context, node string) (provider.DrainState, error) {
	c.rec("drain %s", node)
	if c.failDrain != nil {
		return provider.DrainState{}, c.failDrain
	}
	return c.Cluster.Drain(ctx, node)
}
func (c spyCluster) YAML(ctx context.Context, r provider.Ref, reveal bool) (string, error) {
	if reveal {
		c.rec("reveal %s", r.Name)
	}
	return c.Cluster.YAML(ctx, r, reveal)
}

type spyHyper struct {
	provider.Hypervisor
	calls *[]string
}

func (h spyHyper) Power(ctx context.Context, vm provider.VM, a provider.PowerAction) (string, error) {
	*h.calls = append(*h.calls, fmt.Sprintf("power %s %v", vm.Name, a))
	return h.Hypervisor.Power(ctx, vm, a)
}

func (h spyHyper) Command(ctx context.Context, vm provider.VM, what provider.GuestCommand, addr string) (*exec.Cmd, error) {
	*h.calls = append(*h.calls, fmt.Sprintf("ssh %s %s %s", vm.Name, what, addr))
	return h.Hypervisor.Command(ctx, vm, what, addr)
}

type rig struct {
	t     *testing.T
	a     *App
	calls []string
}

func newRig(t *testing.T, tweak func(*Options)) *rig {
	t.Helper()
	r := &rig{t: t}
	fx := provider.NewFixture()
	o := Options{
		Kube:     spyCluster{Cluster: fx.Cluster(), calls: &r.calls},
		Hyper:    spyHyper{Hypervisor: fx.Hypervisor(), calls: &r.calls},
		Interval: -1,
		Protect:  regexp.MustCompile("(?i)prod"),
	}
	if tweak != nil {
		tweak(&o)
	}
	r.a = New(o)
	r.send(tea.WindowSizeMsg{Width: 140, Height: 40})
	r.run(r.a.Init())
	return r
}

func (r *rig) send(m tea.Msg) {
	_, cmd := r.a.Update(m)
	r.run(cmd)
}

// run executes commands to completion, in order.
func (r *rig) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch m := cmd().(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range m {
			r.run(c)
		}
	default:
		r.send(m)
	}
}

func key(s string) tea.KeyMsg {
	named := map[string]tea.KeyType{
		"enter": tea.KeyEnter, "esc": tea.KeyEsc, "down": tea.KeyDown, "ctrl+d": tea.KeyCtrlD,
		"ctrl+k": tea.KeyCtrlK, "ctrl+u": tea.KeyCtrlU, "ctrl+c": tea.KeyCtrlC, "tab": tea.KeyTab,
		"left": tea.KeyLeft, "right": tea.KeyRight,
	}
	if k, ok := named[s]; ok {
		return tea.KeyMsg{Type: k}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func (r *rig) press(keys ...string) *rig {
	for _, k := range keys {
		r.send(key(k))
	}
	return r
}

// select filters the current list down to one row.
func (r *rig) find(view, name string) *rig {
	r.t.Helper()
	r.press(view, "/", name, "enter")
	if n := len(r.table().view); n != 1 {
		r.t.Fatalf("filter %q matched %d rows, want 1", name, n)
	}
	return r
}

func (r *rig) table() *table  { return &r.a.top().(*listView).tbl }
func (r *rig) screen() string { return stripANSI(r.a.View()) }

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSI(s string) string { return ansiRE.ReplaceAllString(s, "") }

func (r *rig) wantScreen(subs ...string) {
	r.t.Helper()
	for _, s := range subs {
		if scr := r.screen(); !strings.Contains(scr, s) {
			r.t.Fatalf("screen lacks %q:\n%s", s, scr)
		}
	}
}

func (r *rig) wantCalls(want ...string) {
	r.t.Helper()
	if strings.Join(r.calls, "|") != strings.Join(want, "|") {
		r.t.Fatalf("API calls = %q, want %q", r.calls, want)
	}
}

// --- safety -------------------------------------------------------------------

func TestOnlyYConfirms(t *testing.T) {
	for _, k := range []string{"enter", "esc", "n", " ", "ctrl+d", "yes", "tab"} {
		r := newRig(t, nil)
		r.find("5", "reports").press("ctrl+d")
		if r.a.dialog == nil {
			t.Fatal("ctrl+d did not ask")
		}
		r.press(k)
		r.wantCalls()
	}
	r := newRig(t, nil)
	r.find("5", "reports").press("ctrl+d", "y")
	if len(r.calls) != 1 || !strings.HasPrefix(r.calls[0], "delete reports-") {
		t.Fatalf("y did not delete: %q", r.calls)
	}
}

// Keys that arrive in one read must open a dialog at most, never answer it.
func TestBurstCannotConfirm(t *testing.T) {
	r := newRig(t, nil)
	r.find("3", "dns").press("Dy")
	if r.a.dialog == nil {
		t.Fatal("the burst should have opened the shutdown dialog")
	}
	r.press("yy")
	r.wantCalls()

	r = newRig(t, nil)
	r.find("3", "dns").press("D", "y")
	if len(r.calls) != 1 {
		t.Fatalf("separate keystrokes should confirm, got %q", r.calls)
	}
}

func TestBurstOpensPrompt(t *testing.T) {
	r := newRig(t, nil)
	r.press(":secrets", "enter")
	r.wantScreen("Secrets", "db-credentials")
}

func TestProtectedNamespaceNeedsTheName(t *testing.T) {
	r := newRig(t, nil)
	r.find("5", "web-6c").press("ctrl+d")
	r.wantScreen("PROTECTED", "namespace production matches --protect")
	r.press("y", "enter")
	r.wantCalls()
	r.press("ctrl+u", "web-6c4b9d7f8-zz9k", "enter") // one character short
	r.wantCalls()
	r.press("p", "enter")
	r.wantCalls("delete web-6c4b9d7f8-zz9kp force=false")
}

func TestProtectedContextCoversEveryNamespace(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Protect = regexp.MustCompile("homelab") })
	r.find("5", "reports").press("ctrl+d", "y")
	r.wantCalls()
	r.wantScreen("context homelab (demo) matches --protect")
}

func TestNodeVMNeedsTheName(t *testing.T) {
	r := newRig(t, nil)
	r.find("3", "k8s-worker-01").press("R", "y", "enter")
	r.wantCalls()
	r.wantScreen("K8S NODE", "pods on it")
	r.press("ctrl+u", "k8s-worker-01", "enter")
	if len(r.calls) == 0 {
		t.Fatal("typed name should confirm")
	}
}

func TestReadOnlyBlocksEveryWrite(t *testing.T) {
	r := newRig(t, func(o *Options) { o.ReadOnly = true })
	for _, view := range []string{"2", "3", "4", "5", "6", "7", ":deployments", ":secrets", ":services"} {
		r.press(view)
		if strings.HasPrefix(view, ":") {
			r.press("enter")
		}
		for _, k := range []string{"ctrl+d", "ctrl+k", "r", "s", "S", "e", "F", "U", "D", "R", "c"} {
			depth := len(r.a.stack)
			r.press(k)
			if r.a.dialog != nil || r.a.prompt != nil {
				t.Errorf("%s in view %s got past read-only mode", k, view)
				r.a.dialog, r.a.prompt = nil, nil
			}
			for len(r.a.stack) > depth {
				r.press("esc")
			}
		}
	}
	r.wantCalls()
	if len(r.a.forwards) != 0 {
		t.Error("a port-forward was opened in read-only mode")
	}
	r.wantScreen("READ-ONLY")

	r.press("3")
	for _, label := range []string{"start", "shut down", "reboot"} {
		if strings.Contains(r.screen(), label) {
			t.Errorf("read-only mode still offers %q on a VM", label)
		}
	}
}

func TestSecretsStayHiddenUntilConfirmed(t *testing.T) {
	const secret = "correct-horse-battery-staple"
	r := newRig(t, nil)
	r.press(":secrets", "enter", "/", "db-cred", "enter", "y")
	r.wantScreen("db-credentials YAML", "<hidden: 28 bytes>")
	r.press("x", "enter") // a reflexive Enter cancels
	r.wantCalls()
	if strings.Contains(r.a.View(), secret) {
		t.Fatal("secret on screen without confirmation")
	}
	r.press("x", "y")
	r.wantScreen(secret, "SECRET VALUES VISIBLE")
	r.press("x")
	if strings.Contains(r.a.View(), secret) {
		t.Fatal("secret still on screen after hiding")
	}
	r.press("x", "y", "esc")
	if strings.Contains(r.a.View(), secret) {
		t.Fatal("secret still on screen after leaving")
	}
}

// --- sources ------------------------------------------------------------------

func TestDeadClusterKeepsHypervisorAndSaysSo(t *testing.T) {
	r := newRig(t, func(o *Options) {
		c := o.Kube.(spyCluster)
		c.fail = errors.New("dial tcp: connect: no route to host")
		o.Kube = c
	})
	r.press("3")
	r.wantScreen("6 running", "1 of 8", "KUBERNETES UNREACHABLE", "Pods ?")
	r.press("5")
	r.wantScreen("cannot read kubernetes", "no route to host")
	if strings.Contains(r.screen(), "nothing in orbit") {
		t.Error("an unreachable cluster was shown as an empty one")
	}
}

func TestNotQuietUntilEverySourceAnswers(t *testing.T) {
	fx := provider.NewFixture()
	a := New(Options{Kube: fx.Cluster(), Hyper: fx.Hypervisor(), Interval: -1})
	a.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	a.fetch(false)
	h := a.source(srcHyper)
	a.Update(sourceMsg{id: srcHyper, seq: h.seq, snap: provider.Snapshot{}})
	if s := stripANSI(a.View()); strings.Contains(s, "all quiet") || !strings.Contains(s, "scanning") {
		t.Fatal("claimed all quiet before the cluster answered")
	}
}

func TestStaleAnswerCannotOverwriteNewer(t *testing.T) {
	r := newRig(t, nil)
	s := r.a.source(srcKube)
	old := s.seq
	r.a.fetch(true)
	r.a.receive(sourceMsg{id: srcKube, seq: old, snap: provider.Snapshot{}})
	if len(r.a.snap.Pods) == 0 {
		t.Fatal("a superseded response replaced the current state")
	}
}

// --- table --------------------------------------------------------------------

func rowsOf(names ...string) []row {
	var out []row
	for _, n := range names {
		out = append(out, row{key: n, health: provider.HealthOK, cells: []cell{txt(n), styled("x", sMuted), txt("y")}})
	}
	return out
}

func TestSelectionFollowsTheObject(t *testing.T) {
	cols := []column{{title: "NAME", keep: true}, {title: "A"}, {title: "B"}}
	tb := newTable()
	tb.setData(cols, rowsOf("b", "c", "d"))
	tb.move(1) // on c
	tb.setData(cols, rowsOf("a", "b", "bb", "c", "d"))
	if got := tb.selected(); got == nil || got.key != "c" {
		t.Fatalf("after rows were inserted above, cursor is on %+v, want c", got)
	}
}

// Regression: inner resets used to clear the background after three columns.
func TestSelectedRowIsHighlightedEdgeToEdge(t *testing.T) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	tb := newTable()
	tb.setData([]column{{title: "NAME", keep: true}, {title: "A"}, {title: "B"}}, rowsOf("pod"))
	line := tb.render(60, 3)[1]
	for _, seg := range strings.Split(line, "\x1b[0m") {
		if seg != "" && !strings.Contains(seg, "48;2;") {
			t.Fatalf("segment %q has no background", seg)
		}
	}
	if w := lipgloss.Width(line); w != 60 {
		t.Errorf("selected row is %d wide, want 60", w)
	}
}

func TestLongMessageDoesNotHideColumns(t *testing.T) {
	cols := []column{{title: "SUBJECT", keep: true}, {title: "SUMMARY", flex: true, min: 20}, {title: "SOURCE", drop: 1}}
	tb := newTable()
	tb.setData(cols, []row{{key: "a", cells: []cell{txt("pod a/b"), txt(strings.Repeat("long ", 200)), txt("kubernetes")}}})
	out := stripANSI(strings.Join(tb.render(120, 3), "\n"))
	if !strings.Contains(out, "SOURCE") || !strings.Contains(out, "pod a/b ") {
		t.Fatalf("free text crowded out other columns:\n%s", out)
	}
}

func TestTruncateMiddleKeepsTheHash(t *testing.T) {
	got := truncateMiddle("external-secrets-webhook-69c7b5d9-kq2xv", 28)
	if lipgloss.Width(got) != 28 || !strings.HasSuffix(got, "-kq2xv") || !strings.HasPrefix(got, "external-secrets") {
		t.Errorf("truncateMiddle = %q", got)
	}
}

// --- layout -------------------------------------------------------------------

// Every view must fill the terminal exactly. One line too many scrolls the
// screen and one column too many wraps.
func TestEveryViewFitsEveryTerminal(t *testing.T) {
	views := []string{"system", "hosts", "vms", "nodes", "pods", "alerts", "events", "deployments", "secrets", "contexts", "pf"}
	lineOfItsOwn := regexp.MustCompile(`updated \d\d:\d\d:\d\d\s*$`)
	for _, view := range views {
		r := newRig(t, nil)
		r.press(":"+view, "enter")
		for _, w := range []int{72, 80, 97, 100, 112, 140, 220} {
			for _, h := range []int{16, 23, 24, 26, 30, 40, 60} {
				for _, overlay := range []string{"", "?", ":"} {
					r.send(tea.WindowSizeMsg{Width: w, Height: h})
					if overlay != "" {
						r.press(overlay)
					}
					lines := strings.Split(r.a.View(), "\n")
					if len(lines) != h {
						t.Errorf("%s%s at %dx%d: %d lines", view, overlay, w, h, len(lines))
					}
					if overlay == "" && !lineOfItsOwn.MatchString(stripANSI(lines[len(lines)-2])) {
						t.Errorf("%s at %dx%d: no status line in %q", view, w, h, stripANSI(lines[len(lines)-2]))
					}
					for i, l := range lines {
						if lw := lipgloss.Width(l); lw > w {
							t.Errorf("%s%s at %dx%d: line %d is %d wide", view, overlay, w, h, i, lw)
							break
						}
					}
					if overlay != "" {
						r.press("esc")
					}
				}
			}
		}
	}
}

// --- planets ------------------------------------------------------------------

// Every kind has to be named on screen at every size.
func TestSolarSystemNamesEveryPlanet(t *testing.T) {
	r := newRig(t, nil)
	for _, size := range [][2]int{{72, 16}, {80, 24}, {100, 24}, {104, 30}, {130, 40}, {220, 60}} {
		r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for i := range solarOrder {
			lines := strings.Split(r.screen(), "\n")
			body := strings.Join(lines[r.a.bodyTop():], "\n") // not the nav
			for _, name := range solarOrder {
				if !strings.Contains(body, name) {
					t.Errorf("%dx%d with %s selected: no %s in\n%s", size[0], size[1], solarOrder[i], name, body)
				}
			}
			r.press("l")
		}
	}
}

func TestPlanetsOpenTheirOwnView(t *testing.T) {
	want := map[string]string{"system": "Mars", "events": "Mercury", "pods": "Earth", "alerts": "Mars",
		"vms": "Jupiter", "nodes": "Saturn", "hosts": "Neptune"}
	for i, name := range solarOrder {
		r := newRig(t, nil)
		for range i {
			r.press("l")
		}
		r.press("enter")
		if got := r.a.world().planet; got != want[name] {
			t.Errorf("enter on %s opened %s, want %s", name, got, want[name])
		}
	}
}

// The planet follows what is on screen, not where you started.
func TestPlanetFollowsWhatIsShown(t *testing.T) {
	r := newRig(t, nil)
	for _, step := range []struct{ key, planet string }{
		{"2", "Neptune"}, {"enter", "Jupiter"}, // a host, then its VMs
		{"4", "Saturn"}, {"enter", "Earth"}, {"enter", "Earth"}, // a node, its pods, their containers
	} {
		r.press(step.key)
		if got := r.a.world().planet; got != step.planet {
			t.Fatalf("after %s: %s, want %s\n%s", step.key, got, step.planet, r.screen())
		}
		r.wantScreen(step.planet)
	}
}

// Moons are the failing things. A healthy kind must not have any.
func TestMoonsAreProblems(t *testing.T) {
	r := newRig(t, nil)
	for kind, want := range map[string]bool{"pods": true, "vms": true, "nodes": false, "hosts": false} {
		c := r.a.census(kind)
		if got := c.down+c.warn > 0; got != want {
			t.Errorf("%s: moons %v, want %v (%+v)", kind, got, want, c)
		}
	}
}
