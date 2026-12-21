// Package ui is the Bubble Tea front end. It knows about provider types and
// interfaces, never about client-go or the Proxmox API directly.
package ui

import (
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

// Options configure the app. Kube and Hyper may each be nil when that side is
// not configured.
type Options struct {
	Kube     provider.Cluster
	Hyper    provider.Hypervisor
	Extra    []provider.Provider // e.g. an Alertmanager reached by URL
	ReadOnly bool
	Interval time.Duration
	// Protect marks contexts and namespaces where destructive actions need
	// the object's name typed out, not just a "y".
	Protect *regexp.Regexp
	Animate bool
	Start   string // first view: system, pods, vms, ...
	// Skipped says why "kubernetes" or "proxmox" was asked for but isn't here.
	// Its views show the reason.
	Skipped map[string]string
}

// after schedules a message. A variable so tests need not wait for timers.
var after = tea.Tick

// View is one screen in the navigation stack.
type View interface {
	Heading(a *App) heading
	// Position says where in the content you are, for the status line.
	Position(a *App) string
	// Update handles a message; handled=false lets global keys apply.
	Update(a *App, msg tea.Msg) (handled bool, cmd tea.Cmd)
	Render(a *App, width, height int) string
	Hints(a *App) []hint
}

// Optional view behaviour.
type (
	initer      interface{ Init(a *App) tea.Cmd }
	snapshotter interface{ OnSnapshot(a *App) }
	// refresher loads its own data. busy means an answer is still on its way.
	refresher interface {
		Refresh(a *App) tea.Cmd
		busy() bool
	}
	filterer interface {
		SetFilter(string)
		Filter() string
	}
	closer interface{ Close() }
	ider   interface{ setID(int) }
)

type hint struct {
	key, label string
	danger     bool
}

// heading is what the top of the screen says about a view.
type heading struct {
	title   string   // what kind of thing: "Pods"
	subject string   // which ones: "on worker-01"; "" when it is all of them
	summary []string // how they are doing, most important first, already styled
}

// Messages.
type (
	tickMsg      struct{}
	frameMsg     struct{}
	flashDoneMsg struct{ seq int }
	resourcesMsg struct {
		gen int
		res []provider.Resource
	}
	// viewMsg delivers an async result to the view that asked for it, and
	// is dropped if that view has since been closed.
	viewMsg struct {
		id  int
		msg tea.Msg
	}
	actionMsg struct {
		ok      string
		err     error
		refresh bool
	}
	execDoneMsg struct {
		what    string
		err     error
		stderr  string // kubectl's or ssh's last message, if it was captured
		refresh bool
		ssh     bool   // it was ssh to a VM
		program string // what had to be on the VM, "" for a shell
	}
	switchedMsg struct {
		kube provider.Cluster
		err  error
	}
)

type flashLevel int

const (
	flashInfo flashLevel = iota
	flashOK
	flashWarn
	flashErr
)

type flash struct {
	text  string
	level flashLevel
	seq   int
}

// App is the root model.
type App struct {
	opt  Options
	kube provider.Cluster // current; replaced on context switch or scope change

	sources   []*source
	snap      provider.Snapshot // every source that has answered, combined
	alerts    []provider.Alert
	gen       int // bumped on context switch; stale resource lists are dropped
	resources []provider.Resource
	// discovering is true while the resource types are being listed.
	discovering       bool
	discoveryFailures int
	discoverAfter     time.Time

	stack  []View
	nextID int

	prompt  *prompt
	dialog  *dialog
	help    bool
	helpOff int // lines scrolled
	flash   flash
	history []string

	forwards  []*provider.Forward
	nextFwdID int

	job     *nodeJob // a node being drained and rebooted, if any
	nextJob int
	hist    history // the last half hour of figures, for the graphs

	width, height int
	cellAspect    float64 // height of a cell over its width
	cellKnown     bool    // the terminal has reported it for this window size
	started       time.Time
	frame         int
	paused        bool // orbit animation
}

func New(o Options) *App {
	if o.Interval == 0 {
		o.Interval = 5 * time.Second
	}
	a := &App{opt: o, kube: o.Kube, sources: newSources(o), started: time.Now(), cellAspect: blockAspect}

	start := o.Start
	if start == "" {
		switch {
		case o.Hyper != nil:
			start = "system"
		case o.Kube != nil:
			start = "pods"
		default:
			start = "system"
		}
	}
	v, err := a.viewFor(start, "")
	if err != nil {
		v, _ = a.viewFor("system", "")
	}
	a.stack = []View{a.adopt(v)}
	return a
}

func (a *App) adopt(v View) View {
	a.nextID++
	if s, ok := v.(ider); ok {
		s.setID(a.nextID)
	}
	return v
}

func (a *App) Init() tea.Cmd {
	cmds := []tea.Cmd{a.fetch(false), a.tick(), a.loadResources(), tea.SetWindowTitle("ktrapp")}
	for _, source := range []string{"proxmox", "kubernetes"} {
		if why := a.opt.Skipped[source]; why != "" {
			cmds = append(cmds, a.setFlash(source+" is not shown: "+why, flashWarn, 12*time.Second))
		}
	}
	if a.opt.Animate {
		cmds = append(cmds, a.frameTick())
	}
	if in, ok := a.top().(initer); ok {
		cmds = append(cmds, in.Init(a))
	}
	return tea.Batch(cmds...)
}

func (a *App) top() View { return a.stack[len(a.stack)-1] }

// --- data -------------------------------------------------------------------

// Single-flight refreshes allow a slow list to finish even in manual mode.
func (a *App) fetchTimeout() time.Duration { return 15 * time.Second }

// loadResources asks the API server which resources it has. Only the well-known
// ones can be opened until it answers, so a failure is tried again.
func (a *App) loadResources() tea.Cmd {
	if a.kube == nil || a.discovering || time.Now().Before(a.discoverAfter) {
		return nil
	}
	a.discovering = true
	gen, kube := a.gen, a.kube
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res, _ := kube.Resources(ctx)
		return resourcesMsg{gen: gen, res: res}
	}
}

// tick schedules the next refresh. A negative interval means manual only.
func (a *App) tick() tea.Cmd {
	if a.opt.Interval < 0 {
		return nil
	}
	return after(a.opt.Interval, func(time.Time) tea.Msg { return tickMsg{} })
}

// Either the object version or the table invalidation watch must change
// before an expensive detail read. Describe has no collection RV.
func (a *App) refreshDue() bool {
	if _, ok := a.kube.(liveProvider); !ok {
		return true
	}
	switch v := a.top().(type) {
	case *listView:
		switch v.spec.kind {
		case "generic":
			return v.dirty
		case "containers":
			return v.podVersion != v.currentPodVersion(a)
		}
	case *textView:
		return false
	}
	return true
}

func (a *App) frameTick() tea.Cmd {
	return after(time.Second, func(time.Time) tea.Msg { return frameMsg{} })
}

// --- update -----------------------------------------------------------------

func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		a.width, a.height = msg.Width, msg.Height
		a.cellKnown = false // the font may have changed
		return a, nil

	case sourceMsg:
		a.receive(msg)
		return a, nil

	case resourcesMsg:
		if msg.gen != a.gen {
			return a, nil
		}
		a.discovering = false
		if len(msg.res) > 0 { // a failed reload keeps what is known
			a.resources = msg.res
			a.discoveryFailures, a.discoverAfter = 0, time.Time{}
		} else {
			// Empty or malformed discovery can have HTTP status 200.
			delay := min(5*time.Minute, 10*time.Second<<min(a.discoveryFailures, 5))
			a.discoveryFailures++
			a.discoverAfter = time.Now().Add(delay + rand.N(delay/4))
		}
		return a, nil

	case tickMsg:
		cmds := []tea.Cmd{a.tick(), a.fetch(false), a.reapForwards()}
		// Don't start again while an answer is on its way, or a list slower
		// than the interval would never show.
		// Describe and arbitrary server-rendered lists may hit storage.
		// Reload on changes or explicit Ctrl+R.
		if r, ok := a.top().(refresher); ok && a.dialog == nil && !r.busy() && a.refreshDue() {
			cmds = append(cmds, r.Refresh(a))
		}
		if len(a.resources) == 0 {
			cmds = append(cmds, a.loadResources())
		}
		return a, tea.Batch(cmds...)

	case frameMsg:
		if !a.paused {
			a.frame += 5
		}
		return a, a.frameTick()

	case flashDoneMsg:
		if msg.seq == a.flash.seq {
			a.flash = flash{}
		}
		return a, nil

	case viewMsg:
		for _, v := range a.stack {
			if id, ok := v.(interface{ viewID() int }); ok && id.viewID() == msg.id {
				_, cmd := v.Update(a, msg.msg)
				return a, cmd
			}
		}
		return a, nil

	case actionMsg:
		if msg.err != nil {
			return a, a.flashErr(msg.err)
		}
		cmds := []tea.Cmd{a.flashOK(msg.ok)}
		if msg.refresh {
			cmds = append(cmds, a.refreshAll())
		}
		return a, tea.Batch(cmds...)

	case execDoneMsg:
		return a, a.execDone(msg)

	case jobMsg:
		return a, a.advance(msg)

	case jobTickMsg:
		if a.job != nil && msg.id == a.job.id {
			return a, a.runJob(msg.step)
		}
		return a, nil

	case guestCommandMsg:
		return a, a.runGuest(msg)

	case forwardPromptMsg:
		return a, a.openForwardPrompt(msg)

	case forwardStartedMsg:
		if msg.err != nil {
			return a, a.flashErr(fmt.Errorf("port-forward: %w", msg.err))
		}
		a.addForward(msg.fwd)
		f := msg.fwd
		return a, a.flashOK(fmt.Sprintf("forwarding %s → %s:%d  (:pf lists them)", f.Address(), f.Pod.Name, f.Remote))

	case switchedMsg:
		if msg.err != nil {
			return a, a.flashErr(msg.err)
		}
		return a, a.useCluster(msg.kube, a.rootName(), "switched to "+msg.kube.Context())

	case tea.KeyMsg:
		return a, a.handleBurst(msg)
	}

	if aspect, ok := cellReply(msg); ok {
		a.cellAspect, a.cellKnown = aspect, true
		return a, nil
	}

	// Anything else (log lines, list data) belongs to the top view.
	_, cmd := a.top().Update(a, msg)
	return a, cmd
}

// useCluster swaps the Kubernetes side for a new context or namespace and opens
// a view on it. Open views and dialogs are closed, so nothing keeps a Ref from
// the old side.
func (a *App) useCluster(k provider.Cluster, view, note string) tea.Cmd {
	if a.kube == nil || k.Context() != a.kube.Context() {
		a.gen++
		a.resources, a.discovering = nil, false
		a.discoveryFailures, a.discoverAfter = 0, time.Time{}
		a.hist.forget("node/", "pod/")
	}
	a.kube = k
	a.dialog, a.prompt = nil, nil
	a.useSource(srcKube, k)
	if _, err := a.viewFor(view, ""); err != nil {
		view = "pods" // a kind only the other cluster has, as far as we know
	}
	cmds := []tea.Cmd{a.resetTo(view, ""), a.fetch(false), a.flashOK(note)}
	if len(a.resources) == 0 {
		cmds = append(cmds, a.loadResources())
	}
	return tea.Batch(cmds...)
}

// rootName is the view to come back to after the cluster side has changed.
func (a *App) rootName() string {
	if r, ok := a.stack[0].(interface{ rootName() string }); ok && r.rootName() != "" {
		return r.rootName()
	}
	return "pods"
}

// handleBurst splits keys that arrived in one read. Bubble Tea delivers fast
// typing or a paste as one message with several runes, and ":pods" would never
// match the ":" binding.
//
// It stops as soon as a dialog opens and never splits a burst while one is
// showing. So "ky" arriving together can open the kill dialog but not answer
// it.
func (a *App) handleBurst(k tea.KeyMsg) tea.Cmd {
	if k.Type != tea.KeyRunes || len(k.Runes) < 2 || k.Paste || a.dialog != nil {
		return a.handleKey(k)
	}
	var cmds []tea.Cmd
	for _, r := range k.Runes {
		cmds = append(cmds, a.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}))
		if a.dialog != nil {
			break
		}
	}
	return tea.Batch(cmds...)
}

func (a *App) handleKey(k tea.KeyMsg) tea.Cmd {
	key := k.String()
	if key == "ctrl+c" {
		return a.quit()
	}

	// Modal layers first.
	if a.dialog != nil {
		return a.dialog.handle(a, k)
	}
	if a.help {
		a.helpKey(key)
		return nil
	}
	if a.prompt != nil {
		return a.prompt.handle(a, k)
	}

	// The view gets first refusal, so log search can own "/" and "n".
	if handled, cmd := a.top().Update(a, k); handled {
		return cmd
	}

	switch key {
	case "?":
		a.help, a.helpOff = true, 0
		return nil
	case ":":
		a.openCommand()
		return nil
	case "/":
		if f, ok := a.top().(filterer); ok {
			a.openFilter(f)
		}
		return nil
	case "ctrl+r":
		if r, ok := a.top().(refresher); a.fetching() || (ok && r.busy()) {
			return a.flashInfo("refresh already running")
		}
		return tea.Batch(a.refreshAll(), a.loadResources(), a.flashInfo("refreshing…"))
	case "esc":
		if f, ok := a.top().(filterer); ok && f.Filter() != "" {
			f.SetFilter("")
			return nil
		}
		return a.back()
	case "q":
		if len(a.stack) > 1 {
			return a.back()
		}
		return a.quit()
	case "tab":
		return a.cycleRoot(1)
	case "shift+tab":
		return a.cycleRoot(-1)
	case " ":
		a.paused = !a.paused
		return nil
	}
	for i, r := range roots {
		if key == fmt.Sprint(i+1) {
			return a.resetTo(r.name, "")
		}
	}
	return nil
}

func (a *App) quit() tea.Cmd {
	// Walking away in the middle of a reboot can leave a node cordoned, so ask
	// once. Asking again quits.
	if a.job != nil && a.dialog == nil {
		a.dialog = &dialog{
			title:  "Quit ktrapp?",
			danger: true,
			lines:  []string{sWarn.Render(a.job.status())},
			note:   a.job.leftBehind(),
			onYes:  func() tea.Cmd { a.job = nil; return a.quit() },
		}
		return nil
	}
	for _, s := range a.sources {
		s.close()
	}
	for _, f := range a.forwards {
		f.Stop()
	}
	for _, v := range a.stack {
		if c, ok := v.(closer); ok {
			c.Close()
		}
	}
	return tea.Quit
}

// --- navigation -------------------------------------------------------------

// roots are the top-level views, reachable by number.
var roots = []struct{ name, label string }{
	{"system", "System"}, {"hosts", "Hosts"}, {"vms", "VMs"}, {"nodes", "Nodes"},
	{"pods", "Pods"}, {"alerts", "Alerts"}, {"events", "Events"},
}

// worldName is the planet the screen is on, taken from the nearest view that
// has one. Logs of a pod are still on Earth.
func (a *App) worldName() string {
	for i := len(a.stack) - 1; i >= 0; i-- {
		if w, ok := a.stack[i].(interface{ worldName() string }); ok {
			return w.worldName()
		}
	}
	return "system"
}

func (a *App) world() *world { return worldOf(a.worldName()) }

func (a *App) push(v View) tea.Cmd {
	a.stack = append(a.stack, a.adopt(v))
	if in, ok := v.(initer); ok {
		return tea.Batch(in.Init(a), a.updateFeed())
	}
	return a.updateFeed()
}

func (a *App) back() tea.Cmd {
	if len(a.stack) == 1 {
		return nil
	}
	if c, ok := a.top().(closer); ok {
		c.Close()
	}
	a.stack = a.stack[:len(a.stack)-1]
	if s, ok := a.top().(snapshotter); ok {
		s.OnSnapshot(a)
	}
	if r, ok := a.top().(refresher); ok {
		return tea.Batch(r.Refresh(a), a.updateFeed())
	}
	return a.updateFeed()
}

func (a *App) resetTo(name, arg string) tea.Cmd {
	v, err := a.viewFor(name, arg)
	if err != nil {
		return a.flashErr(err)
	}
	for _, old := range a.stack {
		if c, ok := old.(closer); ok {
			c.Close()
		}
	}
	a.stack = []View{a.adopt(v)}
	if in, ok := v.(initer); ok {
		return tea.Batch(in.Init(a), a.updateFeed())
	}
	return a.updateFeed()
}

func (a *App) cycleRoot(delta int) tea.Cmd {
	cur := 0
	for i, x := range roots {
		if x.name == a.worldName() {
			cur = i
		}
	}
	next := (cur + delta + len(roots)) % len(roots)
	return a.resetTo(roots[next].name, "")
}

// --- flash ------------------------------------------------------------------

func (a *App) setFlash(text string, level flashLevel, d time.Duration) tea.Cmd {
	a.flash.seq++
	a.flash.text, a.flash.level = provider.Clean(text), level
	seq := a.flash.seq
	return after(d, func(time.Time) tea.Msg { return flashDoneMsg{seq: seq} })
}

func (a *App) flashInfo(s string) tea.Cmd { return a.setFlash(s, flashInfo, 3*time.Second) }
func (a *App) flashOK(s string) tea.Cmd   { return a.setFlash(s, flashOK, 4*time.Second) }
func (a *App) flashWarn(s string) tea.Cmd { return a.setFlash(s, flashWarn, 5*time.Second) }
func (a *App) flashErr(err error) tea.Cmd { return a.setFlash(err.Error(), flashErr, 8*time.Second) }

// --- safety -----------------------------------------------------------------

// protected reports whether destructive actions here need typed confirmation.
func (a *App) protected(namespace string) bool { return a.protectedBy(namespace) != "" }

// protectedBy says which part of the target matched --protect, or "".
func (a *App) protectedBy(namespace string) string {
	if a.opt.Protect == nil {
		return ""
	}
	if a.kube != nil && a.opt.Protect.MatchString(a.kube.Context()) {
		return "context " + a.kube.Context() + " matches --protect"
	}
	if namespace != "" && a.opt.Protect.MatchString(namespace) {
		return "namespace " + namespace + " matches --protect"
	}
	return ""
}

// guardTyped makes a dialog on a protected target ask for the object's
// name instead of a single key.
func (a *App) guardTyped(d *dialog, ref provider.Ref) {
	if why := a.protectedBy(ref.Namespace); why != "" {
		d.typed, d.why, d.badge = ref.Name, why, "PROTECTED"
	}
}

// guardWrite stops mutating actions in read-only mode.
func (a *App) guardWrite(what string) (tea.Cmd, bool) {
	if a.opt.ReadOnly {
		return a.flashWarn("read-only mode: " + what + " is disabled"), false
	}
	return nil, true
}

// action runs f off the UI goroutine with a deadline and reports the result.
func action(ok string, refresh bool, f func(ctx context.Context) error) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := f(ctx); err != nil {
			return actionMsg{err: err}
		}
		return actionMsg{ok: ok, refresh: refresh}
	}
}

// --- port-forwards ----------------------------------------------------------

func (a *App) addForward(f *provider.Forward) {
	a.nextFwdID++
	f.ID = a.nextFwdID
	a.forwards = append(a.forwards, f)
	sort.SliceStable(a.forwards, func(i, j int) bool { return a.forwards[i].ID < a.forwards[j].ID })
}

// reapForwards reports forwards that died on their own (pod deleted,
// connection lost) once, then forgets them.
func (a *App) reapForwards() tea.Cmd {
	var cmds []tea.Cmd
	kept := a.forwards[:0]
	for _, f := range a.forwards {
		if f.Active() {
			kept = append(kept, f)
			continue
		}
		msg := fmt.Sprintf("port-forward %s → %s:%d ended", f.Address(), f.Pod.Name, f.Remote)
		if err := f.Err(); err != nil {
			msg += ": " + err.Error()
		}
		cmds = append(cmds, a.flashWarn(msg))
	}
	a.forwards = kept
	return tea.Batch(cmds...)
}

func (a *App) stopForward(id int) {
	kept := a.forwards[:0]
	for _, f := range a.forwards {
		if f.ID == id {
			f.Stop()
			continue
		}
		kept = append(kept, f)
	}
	a.forwards = kept
}

// --- helpers ----------------------------------------------------------------

// scoped is the one namespace on screen, or "" when it is all of them.
func (a *App) scoped() string {
	if a.kube == nil {
		return ""
	}
	return a.kube.Namespace()
}

func (a *App) scopeLabel() string {
	if ns := a.scoped(); ns != "" {
		return ns
	}
	return "all namespaces"
}

func (a *App) contextName() string {
	if a.kube == nil {
		return ""
	}
	return a.kube.Context()
}

// resourceByKind finds a discovered resource for an object kind, falling back
// to the well-known ones before discovery has answered.
func (a *App) resourceByKind(kind string) (provider.Resource, bool) {
	for _, r := range append(append([]provider.Resource{}, a.resources...),
		provider.ResPods, provider.ResNodes, provider.ResNamespaces, provider.ResDeployments,
		provider.ResStatefulSets, provider.ResDaemonSets, provider.ResServices, provider.ResSecrets) {
		if strings.EqualFold(r.Kind, kind) {
			return r, true
		}
	}
	return provider.Resource{}, false
}

func (a *App) resolveResource(name string) (provider.Resource, bool) {
	if r, ok := provider.FindResource(a.resources, name); ok {
		return r, true
	}
	return provider.FindResource([]provider.Resource{
		provider.ResPods, provider.ResNodes, provider.ResNamespaces, provider.ResDeployments,
		provider.ResStatefulSets, provider.ResDaemonSets, provider.ResServices, provider.ResSecrets,
	}, name)
}
