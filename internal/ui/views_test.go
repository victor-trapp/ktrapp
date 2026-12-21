package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

// --- the right cluster --------------------------------------------------------

// elsewhere is a second cluster, with its own record of what reached it.
type elsewhere struct{ spyCluster }

func (elsewhere) Name() string    { return "other" }
func (elsewhere) Context() string { return "other" }

func other(calls *[]string) elsewhere {
	return elsewhere{spyCluster{Cluster: provider.NewFixture().Cluster(), calls: calls}}
}

// Switching context takes a moment. If it finishes while a question is open,
// the answer must not go to the new cluster.
func TestAnswerNeverReachesAnotherCluster(t *testing.T) {
	for name, ask := range map[string][]string{
		"delete":  {"ctrl+d"},
		"kill":    {"ctrl+k"},
		"forward": {"F"},
	} {
		var there []string
		r := newRig(t, nil)
		r.find("5", "reports").press(ask...)
		if r.a.dialog == nil && r.a.prompt == nil {
			t.Fatalf("%s asked nothing", name)
		}
		r.send(switchedMsg{kube: other(&there)})
		if r.a.dialog != nil || r.a.prompt != nil {
			t.Errorf("%s: the question survived the switch", name)
		}
		r.press("y", "enter")
		if len(there)+len(r.calls) != 0 {
			t.Errorf("%s: calls here %q, there %q", name, r.calls, there)
		}
	}
}

// Even if something replaced the cluster without closing the dialog, the action
// goes to the one on its label.
func TestDialogKeepsItsCluster(t *testing.T) {
	var there []string
	for _, c := range []struct {
		list, name string
		keys       []string
	}{
		{"5", "reports", []string{"ctrl+d"}},
		{":deployments", "reports", []string{"r"}},
		{":deployments", "reports", []string{"s", "ctrl+u", "3", "enter"}},
	} {
		r := newRig(t, nil)
		r.press(c.list)
		if strings.HasPrefix(c.list, ":") {
			r.press("enter")
		}
		r.press("/", c.name, "enter").press(c.keys...)
		if r.a.dialog == nil {
			t.Fatalf("%v opened no dialog", c)
		}
		r.a.kube = other(&there)
		r.press("y")
		if len(there) != 0 || len(r.calls) != 1 {
			t.Errorf("%v: calls here %q, there %q", c, r.calls, there)
		}
	}
}

func TestLatePortsDoNotInterrupt(t *testing.T) {
	r := newRig(t, nil)
	r.press(":", "d")
	r.send(forwardPromptMsg{kube: r.a.kube, ref: provider.Ref{Name: "x"}})
	if r.a.prompt == nil || r.a.prompt.kind != promptCommand {
		t.Error("a late answer took over the prompt being typed in")
	}
	r.press("esc")
	var there []string
	r.send(forwardPromptMsg{kube: other(&there), ref: provider.Ref{Name: "x"}})
	if r.a.prompt != nil {
		t.Error("asked about a pod on a cluster that is no longer on screen")
	}
}

func TestDeletingAManagerNeedsTheName(t *testing.T) {
	r := newRig(t, nil)
	r.press(":applications", "enter", "ctrl+d")
	r.wantScreen("TAKES OTHERS WITH IT")
	r.press("y", "enter")
	r.wantCalls()
	name := r.table().selected().data.(provider.Row).Ref.Name
	r.press("ctrl+u", name, "enter")
	r.wantCalls("delete " + name + " force=false")
}

// --- refreshing ---------------------------------------------------------------

// A list slower than the refresh interval has to show in the end.
func TestSlowListIsNotRestartedByTheClock(t *testing.T) {
	r := newRig(t, nil)
	r.press(":secrets", "enter")
	v := r.a.top().(*listView)
	gen := v.gen
	v.loading = true // an answer is on its way
	r.send(tickMsg{})
	if v.gen != gen {
		t.Error("the clock threw away a list that was still loading")
	}
	v.loading = false
	r.send(tickMsg{})
	if v.gen == gen {
		t.Error("the clock no longer refreshes lists")
	}
}

type shyCluster struct {
	spyCluster
	failures *int
}

func (c shyCluster) Resources(ctx context.Context) ([]provider.Resource, error) {
	if *c.failures > 0 {
		*c.failures--
		return nil, errors.New("connection refused")
	}
	return c.spyCluster.Resources(ctx)
}

func TestDiscoveryIsTriedAgain(t *testing.T) {
	failures := 1
	r := newRig(t, func(o *Options) { o.Kube = shyCluster{o.Kube.(spyCluster), &failures} })
	if len(r.a.resources) != 0 {
		t.Fatal("the first discovery should have failed")
	}
	r.send(tickMsg{})
	if len(r.a.resources) != 0 || r.a.discoverAfter.IsZero() {
		t.Fatal("failed discovery retried immediately")
	}
	r.a.discoverAfter = time.Time{}
	r.send(tickMsg{})
	if len(r.a.resources) == 0 {
		t.Fatal("custom resources stayed unknown after the cluster came back")
	}
	failures = 1
	r.send(key("ctrl+r"))
	if len(r.a.resources) == 0 {
		t.Error("a failed reload forgot what was known")
	}
}

// --- scope --------------------------------------------------------------------

func (r *rig) namespaces() map[string]bool {
	out := map[string]bool{}
	for _, x := range r.table().rows {
		switch d := x.data.(type) {
		case provider.Pod:
			out[d.Namespace] = true
		case provider.Row:
			out[d.Ref.Namespace] = true
		}
	}
	return out
}

func TestNamespaceInACommandMovesTheScope(t *testing.T) {
	r := newRig(t, nil)
	r.press(":ns vault", "enter")
	if r.a.scoped() != "vault" {
		t.Fatalf("scope is %q", r.a.scoped())
	}
	r.press(":pods argocd", "enter")
	if ns := r.namespaces(); len(ns) != 1 || !ns["argocd"] {
		t.Errorf(":pods argocd from inside vault shows %v", ns)
	}
	for _, kind := range []string{"pods", "deployments"} {
		r.press(":ns vault", "enter", ":"+kind+" all", "enter")
		if ns := r.namespaces(); len(ns) < 3 {
			t.Errorf(":%s all from inside vault shows %v", kind, ns)
		}
	}
	// And the kinds found at startup are still known after it.
	r.press(":ns vault", "enter", ":applications", "enter")
	r.wantScreen("Applications")
}

// With one namespace in scope the pods on a node are only part of it, and the
// screen has to say so.
func TestPartialPodCountsSaySo(t *testing.T) {
	r := newRig(t, nil)
	r.press(":ns vault", "enter", "4")
	r.wantScreen("PODS IN VAULT")
	r.press("3", "/", "k8s-worker-01", "enter", "D")
	r.wantScreen("other namespaces")
}

func TestUnknownKindAfterASwitchFallsBackToPods(t *testing.T) {
	var there []string
	r := newRig(t, nil)
	r.press(":applications", "enter")
	r.send(switchedMsg{kube: other(&there)})
	if got := r.a.top().(*listView).spec.kind; got != "pods" {
		t.Errorf("landed on %s", got)
	}
}

// --- saying why ---------------------------------------------------------------

func TestSkippedSourceSaysWhyOnItsView(t *testing.T) {
	r := newRig(t, func(o *Options) {
		o.Hyper = nil
		o.Skipped = map[string]string{"proxmox": "there is no token for https://pve:8006"}
	})
	r.a.flash = flash{} // the startup message has gone
	r.press("3")
	r.wantScreen("Proxmox is not shown", "there is no token for https://pve:8006")

	r = newRig(t, func(o *Options) { o.Hyper = nil })
	r.press("3")
	r.wantScreen("Proxmox is not set up", "ktrapp config init")
}

func TestShellEndings(t *testing.T) {
	exit := func(code string) error { return exec.Command("sh", "-c", "exit "+code).Run() }
	for _, c := range []struct {
		code, stderr, want string
		level              flashLevel
	}{
		{"126", "command terminated with exit code 126", "there is no shell in this container", flashErr},
		{"1", "command terminated with exit code 1", "closed", flashInfo}, // the last command typed in it failed
		{"1", "error: unable to upgrade connection: container not found", "container not found", flashErr},
		{"0", "", "closed", flashInfo},
	} {
		r := newRig(t, nil)
		r.send(execDoneMsg{what: "shell in x", err: exit(c.code), stderr: c.stderr})
		if f := r.a.flash; f.level != c.level || !strings.Contains(f.text, c.want) {
			t.Errorf("exit %s, %q: %+v", c.code, c.stderr, f)
		}
	}
}

func TestListThatWasCutOffSaysSo(t *testing.T) {
	r := newRig(t, nil)
	r.press(":secrets", "enter")
	r.a.top().(*listView).more = true
	r.wantScreen("only the first part is loaded")
}

// --- lists --------------------------------------------------------------------

func TestTitles(t *testing.T) {
	for _, c := range [][3]string{
		{"Ingress", "ingresses", "Ingresses"}, {"NetworkPolicy", "networkpolicies", "NetworkPolicies"},
		{"Endpoints", "endpoints", "Endpoints"}, {"Deployment", "deployments", "Deployments"},
		{"Gateway", "gateways", "Gateways"}, {"", "things", "things"},
	} {
		if got := titleFor(provider.Resource{Kind: c[0], Plural: c[1]}); got != c[2] {
			t.Errorf("%s: %s, want %s", c[0], got, c[2])
		}
	}
}

func TestRestartsSortAsNumbers(t *testing.T) {
	if !cellLess("9", "3581 (3m)") || !cellLess("3581 (3m)", "4000") {
		t.Error("restart counts with an age do not sort as numbers")
	}
}

func TestSameAlertTwiceIsTwoRows(t *testing.T) {
	al := provider.Alert{Rule: "Down", Subject: "x"}
	_, rows := alertRows([]provider.Alert{al, al, al})
	tb := newTable()
	tb.setData([]column{{title: "A"}}, rows)
	tb.move(1)
	tb.setData([]column{{title: "A"}}, rows)
	if tb.cursor != 1 {
		t.Errorf("the cursor jumped to row %d on refresh", tb.cursor)
	}
}

// Every list has to fit a narrow terminal.
func TestListsFitNarrowTerminals(t *testing.T) {
	r := newRig(t, nil)
	for _, view := range []string{"2", "3", "4", "5", "6", "7"} {
		r.press(view)
		for _, w := range []int{72, 80, 100} {
			for i, l := range r.table().render(w-2, 20) {
				if lw := lipgloss.Width(l); lw > w-2 {
					t.Errorf("view %s at %d: line %d is %d wide: %s", view, w, i, lw, stripANSI(l))
					break
				}
			}
		}
	}
}

// One pod that keeps restarting must not push CPU and memory off a normal
// screen.
func TestPodListShowsUsage(t *testing.T) {
	r := newRig(t, nil)
	r.send(tea.WindowSizeMsg{Width: 110, Height: 28})
	r.press("5")
	r.wantScreen("CPU ", "MEM ", "RESTARTS", "CrashLoopBackOff")
	head := strings.Split(r.screen(), "\n")[r.a.bodyTop()]
	for _, col := range []string{"CPU", "MEM", "AGE"} {
		if !strings.Contains(head, col) {
			t.Errorf("no %s column: %s", col, head)
		}
	}
}

func TestTroubleComesFirstInEveryList(t *testing.T) {
	r := newRig(t, nil)
	for _, view := range []string{":deployments", ":statefulsets", ":pods", ":vms"} {
		r.press(view, "enter")
		last := 2
		for _, x := range r.table().rows {
			if n := trouble(x.health); n > last {
				t.Errorf("%s: %s comes after something healthier", view, x.key)
			} else {
				last = n
			}
		}
	}
}

func TestJoinFitLeavesOutWholeParts(t *testing.T) {
	parts := []string{"one", "two", "three"}
	for w, want := range map[int]string{20: "one · two · three", 10: "one · two", 8: "one", 1: "one"} {
		if got := joinFit(parts, " · ", w); got != want {
			t.Errorf("%d: %q, want %q", w, got, want)
		}
	}
}

func TestContainersOfferEachOthersLogs(t *testing.T) {
	r := newRig(t, nil)
	r.press("5", "/", "vault-0", "enter", "enter", "G")
	r.a.Update(key("l")) // not run to its end: a live log has none
	v := r.a.top().(*logView)
	defer v.Close()
	if len(v.containers) < 2 {
		t.Errorf("logs know of %v", v.containers)
	}
}

// --- text and logs ------------------------------------------------------------

// Wrapped text has more rows than lines, and you have to be able to reach the
// last one.
func TestWrappedTextScrollsToItsEnd(t *testing.T) {
	var lines []string
	for i := range 30 {
		lines = append(lines, fmt.Sprintf("line-%02d %s", i, strings.Repeat("x", 150)))
	}
	r := newRig(t, nil)
	v := &textView{kind: "describe"}
	r.a.push(v)
	v.Update(r.a, textDataMsg{gen: v.gen, text: strings.Join(lines, "\n") + "\nthe very end"})
	r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	r.screen()

	r.press("w", "G")
	r.wantScreen("the very end")
	r.press("/", "line-20", "enter")
	r.wantScreen("line-20", "match 1 of 1")
	r.press("w")
	r.wantScreen("line-20") // still there after unwrapping
	r.press("/", "x", "enter", "esc", "/", "nowhere", "enter")
	r.wantScreen(`"nowhere" is not in here`)
}

func logsWith(r *rig, lines ...string) *logView {
	v := newLogs(provider.Ref{Name: "p", Namespace: "n"}, "c", nil, false)
	r.a.adopt(v)
	r.a.stack = append(r.a.stack, v)
	v.lines = lines
	return v
}

func TestWrappedLogsFollowTheNewestLine(t *testing.T) {
	var lines []string
	for i := range 40 {
		lines = append(lines, fmt.Sprintf("log-%02d %s", i, strings.Repeat("y", 200)))
	}
	r := newRig(t, nil)
	r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	v := logsWith(r, append(lines, "newest")...)
	r.press("w")
	r.wantScreen("newest", "log-39")
	r.press("k")
	if v.follow {
		t.Error("scrolling up did not stop following")
	}
	r.screen()
	r.press("G")
	r.wantScreen("newest")
	r.press("/", "log-05", "enter")
	r.wantScreen("log-05", "match 1 of 1")
}

func TestScrollingLogsDownResumesFollowing(t *testing.T) {
	var lines []string
	for i := range 100 {
		lines = append(lines, fmt.Sprintf("log-%02d", i))
	}
	r := newRig(t, nil)
	v := logsWith(r, lines...)
	r.screen()
	r.press("k", "k", "k")
	if v.follow || strings.Contains(r.screen(), "log-99") {
		t.Fatal("three lines up should have left the end behind")
	}
	r.press("j", "j")
	if v.follow {
		t.Error("following again before the end")
	}
	r.press("j")
	if !v.follow {
		t.Error("back at the end, but not following")
	}
}

// torrent is a log that never stops.
type torrent struct{ spyCluster }

func (torrent) Logs(ctx context.Context, _ provider.Ref, _ provider.LogOptions) (io.ReadCloser, error) {
	pr, pw := io.Pipe()
	go func() {
		for {
			if _, err := fmt.Fprintln(pw, "spam"); err != nil {
				return
			}
		}
	}()
	return pr, nil
}

// Leaving a log view has to end its goroutines.
func TestLeavingLogsStopsTheStream(t *testing.T) {
	var calls []string
	ctx, cancel := context.WithCancel(t.Context())
	ch := make(chan logChunk) // nobody reads: the worst case
	done := make(chan struct{})
	go func() {
		streamLogs(ctx, torrent{spyCluster{Cluster: provider.NewFixture().Cluster(), calls: &calls}}, provider.Ref{}, provider.LogOptions{}, 1, ch)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream outlived the view")
	}
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Error("the channel was left open, and whoever waits on it waits for ever")
	}

	// The reader must not block on a line nobody takes.
	err := readLines(ctx, strings.NewReader("a\nb\n"), make(chan string))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("readLines = %v", err)
	}
}

// --- prompt, dialogs and help ---------------------------------------------------

func TestPromptKeepsTheCursorInSight(t *testing.T) {
	p := &prompt{kind: promptFilter, label: "/", value: []rune(strings.Repeat("a", 150) + "end")}
	got := stripANSI(p.render(&App{}, 76))
	if lipgloss.Width(got) > 76 || !strings.Contains(got, "end█") {
		t.Errorf("%d wide: %s", lipgloss.Width(got), got)
	}
}

func TestTabGoesThroughTheCompletions(t *testing.T) {
	r := newRig(t, nil)
	r.press(":", "de")
	want := r.a.suggestions("de")
	if len(want) < 2 {
		t.Fatalf("only %v", want)
	}
	for i := range len(want) + 1 {
		r.press("tab")
		if got := string(r.a.prompt.value); got != want[i%len(want)] {
			t.Fatalf("tab %d gave %s, want %s", i+1, got, want[i%len(want)])
		}
	}
}

// A confirmation has to show what it is about and how to answer.
func TestDialogFitsTheSmallestTerminal(t *testing.T) {
	r := newRig(t, nil)
	r.press(":ns vault", "enter") // makes the note longer
	r.find("3", "k8s-worker-01")
	r.send(tea.WindowSizeMsg{Width: minWidth, Height: minHeight})
	r.press("D")
	r.wantScreen("Shut down VM k8s-worker-01", "proxmox", "K8S NODE", "Type k8s-worker-01 to confirm", "esc cancel", "╰")
	if n := len(strings.Split(r.a.View(), "\n")); n != minHeight {
		t.Errorf("%d lines", n)
	}
}

func TestHelpCanBeReadToTheEnd(t *testing.T) {
	r := newRig(t, nil)
	for _, size := range [][2]int{{72, 16}, {80, 24}, {111, 28}, {170, 50}} {
		r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		r.press("?")
		seen := ""
		for range 100 {
			seen += r.screen()
			r.press("j")
		}
		for _, s := range r.a.helpSections() {
			for _, h := range s.keys {
				if !strings.Contains(seen, h.label) {
					t.Errorf("%dx%d: %q cannot be read in full", size[0], size[1], h.label)
				}
			}
		}
		r.press("esc")
	}
}

// --- header -------------------------------------------------------------------

// The mark under the current view shows which one it is without colour.
func TestNavLineMarksTheCurrentView(t *testing.T) {
	r := newRig(t, nil)
	for _, w := range []int{72, 80, 111, 160} {
		r.send(tea.WindowSizeMsg{Width: w, Height: 28})
		for i, root := range roots {
			r.press(fmt.Sprint(i + 1))
			nav := r.a.nav()
			row, line := []rune(stripANSI(nav[0])), []rune(stripANSI(nav[1]))
			from := strings.IndexRune(string(line), '━') / len("─")
			to := from + strings.Count(string(line), "━")
			if to > len(row) || !strings.Contains(string(row[from:to]), root.label) {
				t.Errorf("%s at %d: the mark is under %q of\n%s\n%s", root.name, w, string(row[from:min(to, len(row))]), string(row), string(line))
			}
		}
	}
}

// The menu has names without symbols. Only a terminal too narrow for the names
// gets the symbols.
func TestNavHasNoSymbolsNextToNames(t *testing.T) {
	r := newRig(t, nil)
	for _, w := range []int{72, 100, 150} {
		r.send(tea.WindowSizeMsg{Width: w, Height: 28})
		row := stripANSI(r.a.nav()[0])
		for _, root := range roots {
			name, symbol := strings.Contains(row, root.label), strings.Contains(row, worldOf(root.name).icon)
			if name == symbol || (w >= 100 && !name) {
				t.Errorf("%s at %d: name %v, symbol %v in\n%s", root.name, w, name, symbol, row)
			}
		}
	}
}

// Every screen shows the cluster, the namespace and whether it can change
// things.
func TestHeaderAlwaysSaysWhere(t *testing.T) {
	r := newRig(t, func(o *Options) { o.ReadOnly = true })
	r.press(":ns vault", "enter")
	for _, size := range [][2]int{{72, 16}, {80, 24}, {111, 28}, {150, 44}} {
		r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, view := range []string{"1", "4", "5", "6", "7"} {
			r.press(view)
			r.wantScreen("homelab (demo)", "only vault", "READ-ONLY")
		}
	}
}

// --- virtual machines ---------------------------------------------------------

// Every key on a VM reaches the hypervisor with the right VM, and only after a
// y where it asks.
func TestEveryVMKeyDoesWhatItSays(t *testing.T) {
	r := newRig(t, nil)
	for _, c := range []struct {
		vm   string
		keys []string
		want string
	}{
		{"k8s-cp-01", []string{"s"}, "ssh k8s-cp-01 shell 10.0.0.21"}, // the node's address
		{"k8s-cp-01", []string{"j"}, "ssh k8s-cp-01 journal 10.0.0.21"},
		{"k8s-cp-01", []string{"t"}, "ssh k8s-cp-01 top 10.0.0.21"},
		{"bastion", []string{"s"}, "ssh bastion shell "}, // not a node: Proxmox finds it
		{"dns", []string{"j"}, "ssh dns journal "},       // a container
		{"edge-worker-01", []string{"U", "y"}, "power edge-worker-01 start"},
		{"ci-runner", []string{"D", "y"}, "power ci-runner shutdown"},
		{"bastion", []string{"R", "y"}, "power bastion reboot"},
	} {
		r.calls = nil
		r.find("3", c.vm).press(c.keys...)
		r.wantCalls(c.want)
		if c.keys[0] == "s" || c.keys[0] == "j" || c.keys[0] == "t" {
			continue
		}
		if f := r.a.flash; f.level != flashOK {
			t.Errorf("%s %v: %+v", c.vm, c.keys, f)
		}
	}

	// Power is asked first: anything but y leaves the VM alone.
	r.calls = nil
	r.find("3", "bastion").press("R", "enter", "n", "esc")
	r.wantCalls()

	// The refresh after the power actions shows the new state.
	r.find("3", "edge-worker-01")
	if vm := r.table().selected().data.(provider.VM); vm.Status != "running" {
		t.Errorf("edge-worker-01 is %s after start", vm.Status)
	}
	r.find("3", "ci-runner")
	if vm := r.table().selected().data.(provider.VM); vm.Status != "stopped" {
		t.Errorf("ci-runner is %s after shutdown", vm.Status)
	}
}

func TestJournalKeyIsScopedToVMs(t *testing.T) {
	r := newRig(t, nil)
	r.find("3", "bastion").press("l")
	r.wantCalls()
	r.wantScreen("j journal")
	r.press("esc", "g", "down")
	if r.table().cursor != 1 {
		t.Fatal("down should still move to the next VM")
	}

	r.press("5", "g", "j")
	if r.table().cursor != 1 {
		t.Fatal("j should still move to the next pod")
	}
	r.a.Update(key("l")) // Don't run the live log stream.
	logs, ok := r.a.top().(*logView)
	if !ok {
		t.Fatal("l should still open pod logs")
	}
	logs.Close()
	r.wantCalls()
}

func TestVMKeysOpenTheirViews(t *testing.T) {
	r := newRig(t, nil)
	r.find("3", "k8s-cp-01").press("enter")
	r.wantScreen("Pods", "on k8s-cp-01")

	r.find("3", "bastion").press("enter")
	r.wantScreen("bastion", "configuration", "VMID:")

	r.find("3", "bastion").press("d")
	r.wantScreen("bastion", "configuration", "ciuser:")
}

func TestStoppedVMHasNoShell(t *testing.T) {
	r := newRig(t, nil)
	for _, k := range []string{"s", "j", "t"} {
		r.find("3", "edge-worker-01").press(k)
		if !strings.Contains(r.a.flash.text, "not running") {
			t.Errorf("%s on a stopped VM: %+v", k, r.a.flash)
		}
	}
	r.wantCalls()
}

// The journal only reads, so read-only mode keeps it. A shell and top don't.
func TestReadOnlyKeepsOnlyTheJournal(t *testing.T) {
	r := newRig(t, func(o *Options) { o.ReadOnly = true })
	r.find("3", "bastion").press("s", "t")
	r.wantCalls()
	r.press("j")
	r.wantCalls("ssh bastion journal ")
	r.press("3")
	for _, label := range []string{"shell", " top"} {
		if strings.Contains(r.screen(), label) {
			t.Errorf("read-only mode still offers %q on a VM", label)
		}
	}
}

func TestSSHEndings(t *testing.T) {
	exit := func(code string) error { return exec.Command("sh", "-c", "exit "+code).Run() }
	for _, c := range []struct {
		code, program, stderr, want string
		level                       flashLevel
	}{
		{"255", "", "ssh: connect to host 10.0.0.9 port 22: Connection refused", "shell on x: connect to host", flashErr},
		{"255", "", "", "exit code 255", flashErr},
		{"255", "", "Connection to 10.0.0.9 closed.", "closed", flashInfo}, // ctrl+c killed what ran there
		{"255", "", "Connection to 10.0.0.9 closed by remote host.", "closed by remote host", flashErr},
		{"255", "", "Host key verification failed.", "Host key verification failed", flashErr},
		{"127", "journalctl", "", "journalctl is not installed there", flashErr},
		{"127", "", "", "closed", flashInfo}, // the last command typed in the shell
		{"1", "", "Connection to 10.0.0.9 closed.", "closed", flashInfo},
		{"0", "top", "", "closed", flashInfo},
	} {
		r := newRig(t, nil)
		r.send(execDoneMsg{what: "shell on x", err: exit(c.code), stderr: c.stderr, ssh: true, program: c.program})
		if f := r.a.flash; f.level != c.level || !strings.Contains(f.text, c.want) {
			t.Errorf("exit %s, %q: %+v", c.code, c.stderr, f)
		}
	}
}
