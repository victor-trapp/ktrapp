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

const vmJournalKey = "j"

// listSpec says what a list shows. Drill-downs are the same list with a
// narrower spec, like the pods on one node.
type listSpec struct {
	kind  string // hosts, vms, nodes, pods, alerts, events, generic, containers, contexts, forwards
	root  string // set when this list is a top-level view
	ns    string // namespace filter for namespaced lists ("" = whole scope)
	node  string // pods: only those on this node
	host  string // vms: only those on this hypervisor
	name  string // pods: preselect this pod
	sel   map[string]string
	what  string // the drill filter in words, e.g. "of deployment web"
	res   provider.Resource
	pod   provider.Ref // containers of this pod
	title string
}

type listView struct {
	cancel          context.CancelFunc
	watching, dirty bool
	podVersion      string
	id              int
	spec            listSpec
	tbl             table
	loading         bool
	err             error
	loaded          time.Time
	more            bool // the server had more rows than it was asked for
	gen             int  // async list generation, so a slow old answer cannot overwrite a newer one
}

type tableChangedMsg struct {
	gen int
	err error
}

type listDataMsg struct {
	rv   string
	gen  int
	cols []column
	rows []row
	more bool
	err  error
}

func newList(spec listSpec) *listView {
	return &listView{spec: spec, tbl: newTable()}
}

func (v *listView) setID(id int)     { v.id = id }
func (v *listView) viewID() int      { return v.id }
func (v *listView) rootName() string { return v.spec.root }

// worldName gives a drilled-into list the planet of what it shows. The VMs of
// one host are still Jupiter.
func (v *listView) worldName() string {
	if v.spec.kind == "containers" {
		return "pods"
	}
	return v.spec.kind
}

// namespaced reports whether a namespace means anything to this list.
func (v *listView) namespaced() bool {
	switch v.spec.kind {
	case "pods", "events":
		return true
	case "generic":
		return v.spec.res.Namespaced
	}
	return false
}

func (v *listView) SetFilter(f string) { v.tbl.setFilter(f) }
func (v *listView) Filter() string     { return v.tbl.filter }

func (v *listView) busy() bool { return v.loading }

func (v *listView) async() bool {
	switch v.spec.kind {
	case "generic", "containers", "contexts":
		return true
	}
	return false
}

func (v *listView) Init(a *App) tea.Cmd {
	if v.async() {
		return v.Refresh(a)
	}
	v.OnSnapshot(a)
	if v.spec.name != "" {
		v.tbl.selectKey(v.spec.ns + "/" + v.spec.name)
	}
	return nil
}

// OnSnapshot rebuilds snapshot-backed lists. The table keeps the cursor on
// the same object by key.
func (v *listView) OnSnapshot(a *App) {
	if v.async() {
		return
	}
	cols, rows := v.build(a)
	v.tbl.setData(cols, rows)
}

func (v *listView) Close() {
	if v.cancel != nil {
		v.cancel()
		v.cancel = nil
	}
	v.watching = false
}

func (v *listView) currentPodVersion(a *App) string {
	for _, p := range a.snap.Pods {
		if p.Namespace == v.spec.pod.Namespace && p.Name == v.spec.pod.Name {
			return p.ResourceVersion
		}
	}
	return ""
}

func (v *listView) Refresh(a *App) tea.Cmd {
	switch v.spec.kind {
	case "forwards":
		v.OnSnapshot(a)
		return nil
	case "generic", "containers", "contexts":
	default:
		return nil
	}
	if a.kube == nil {
		v.err = fmt.Errorf("kubernetes is not configured")
		return nil
	}
	v.Close()
	v.dirty = false
	if v.spec.kind == "containers" {
		v.podVersion = v.currentPodVersion(a)
	}
	v.loading = true
	v.gen++
	gen, id, kube, spec := v.gen, v.id, a.kube, v.spec
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	v.cancel = cancel
	return func() tea.Msg {
		defer cancel()
		cols, rows, more, rv, err := fetchList(ctx, kube, spec)
		return viewMsg{id: id, msg: listDataMsg{gen: gen, rv: rv, cols: cols, rows: rows, more: more, err: err}}
	}
}

type tableWatcher interface {
	WaitForTableChange(context.Context, provider.Resource, string, string) error
}

// A Kubernetes Table contains server-rendered columns that cannot be
// reconstructed from a metadata watch. Invalidate once, then coalesce all
// intervening changes into a single reload on the next tick.
func (v *listView) watchTable(a *App, rv string) tea.Cmd {
	k, ok := a.kube.(tableWatcher)
	if !ok || rv == "" || rv == "0" || a.opt.Interval <= 0 || v.spec.kind != "generic" || v.spec.res.Kind == "Secret" {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.cancel, v.watching = cancel, true
	id, gen, spec := v.id, v.gen, v.spec
	return func() tea.Msg {
		defer cancel()
		err := k.WaitForTableChange(ctx, spec.res, spec.ns, rv)
		return viewMsg{id: id, msg: tableChangedMsg{gen: gen, err: err}}
	}
}

func (v *listView) Update(a *App, msg tea.Msg) (bool, tea.Cmd) {
	switch msg := msg.(type) {
	case tableChangedMsg:
		if msg.gen == v.gen {
			v.watching = false
			v.dirty = msg.err == nil
			if msg.err != nil {
				v.err = fmt.Errorf("watch ended: %w", msg.err)
			}
		}
		return true, nil
	case listDataMsg:
		if msg.gen != v.gen {
			return true, nil
		}
		v.loading = false
		v.err = msg.err
		if msg.err == nil {
			v.tbl.setData(msg.cols, msg.rows)
			v.loaded, v.more = time.Now(), msg.more
			return true, v.watchTable(a, msg.rv)
		}
		return true, nil
	case tea.KeyMsg:
		key := msg.String()
		// On VMs, j opens the journal before table navigation can consume it.
		if v.spec.kind == "vms" && key == vmJournalKey {
			return v.handleKey(a, key)
		}
		if v.tbl.handleNav(key, max(1, a.bodyHeight()-2)) {
			return true, nil
		}
		return v.handleKey(a, key)
	}
	return false, nil
}

func (v *listView) Heading(a *App) heading {
	h := heading{title: v.spec.title, subject: v.spec.what}
	if h.subject == "" && v.spec.ns != "" && v.spec.ns != a.scoped() {
		h.subject = "in " + v.spec.ns
	}
	if v.showsRows(a) {
		h.summary = v.summary(a)
	}
	return h
}

// showsRows is false while Render has an explanation on screen instead.
func (v *listView) showsRows(a *App) bool {
	switch {
	case len(v.tbl.rows) > 0:
		return true
	case v.emptyReason(a) != "", v.err != nil, a.missing(v.spec.kind) != nil:
		return false
	case v.async():
		return !v.loaded.IsZero()
	}
	return a.ready(v.spec.kind)
}

// summary describes the list in words, problems first. It counts every row, and
// the status line has the filtered count.
func (v *listView) summary(a *App) []string {
	var c census
	for _, r := range v.tbl.rows {
		h := r.health
		if x, ok := r.data.(provider.Container); ok && h == provider.HealthOK && !x.Ready {
			h = provider.HealthUnknown // an init container that did its job
		}
		c.add(h)
	}
	switch v.spec.kind {
	case "hosts":
		return c.words("online", "offline", "need a look", "down")
	case "vms":
		return c.words("running", "stopped", "need a look", "in trouble")
	case "nodes":
		return c.words("ready", "unknown", "need a look", "not ready")
	case "pods":
		return c.words("healthy", "unknown", "not ready", "failing")
	case "containers":
		return c.words("ready", "done", "not ready", "failing")
	case "alerts":
		if c.total == 0 {
			if a.snap.Meta.WatchStale {
				return []string{sWarn.Render("stale data · ctrl+r refresh")}
			}
			if !a.loaded() {
				return []string{sMuted.Render(spinner(a.frame) + " still scanning")}
			}
			return []string{sOK.Render(glyphOK + " all quiet")}
		}
		return c.words("", "for information", "warning", "critical")
	case "events":
		return c.words("normal", "", "warning", "")
	case "contexts":
		return []string{sMuted.Render(plural(c.total, "context", "contexts") + " in your kubeconfig")}
	case "forwards":
		return c.words("open", "", "", "ended")
	}
	if c.off == c.total { // a kind that has no health, such as a ConfigMap
		return []string{sMuted.Render(fmt.Sprintf("%d in total", c.total))}
	}
	return c.words("healthy", "without a status", "need a look", "failing")
}

func (v *listView) Position(a *App) string {
	if !v.showsRows(a) {
		return ""
	}
	cur, total := v.tbl.position()
	parts := []string{fmt.Sprintf("%d of %d", cur, total)}
	if v.tbl.filter != "" {
		parts = append(parts, fmt.Sprintf("filter %q, %d in all", v.tbl.filter, len(v.tbl.rows)))
	}
	if c := v.tbl.sortCol; c >= 0 && c < len(v.tbl.cols) {
		arrow := "↑"
		if v.tbl.sortRev {
			arrow = "↓"
		}
		parts = append(parts, "sorted by "+strings.ToLower(v.tbl.cols[c].title)+" "+arrow)
	}
	if v.more {
		parts = append(parts, "the list goes on: only the first part is loaded")
	}
	return strings.Join(parts, " · ")
}

func (v *listView) Render(a *App, width, height int) string {
	// say shows a message in place of the list.
	say := func(head lipgloss.Style, title string, detail ...string) string {
		lines := []string{"", head.Render("  " + title)}
		for _, d := range detail {
			for _, l := range wrap(d, max(20, min(width-6, 90))) {
				lines = append(lines, sMuted.Render("    "+l))
			}
		}
		return strings.Join(lines, "\n")
	}
	if len(v.tbl.rows) == 0 {
		switch why := v.emptyReason(a); {
		case v.err != nil:
			return say(sDown, glyphDown+" cannot list "+strings.ToLower(v.spec.title), v.err.Error())
		case why != "":
			title, detail, _ := strings.Cut(why, "\n")
			return say(sMuted, title, strings.Split(detail, "\n")...)
		case !v.async() && !a.ready(v.spec.kind):
			return say(sMuted, spinner(a.frame)+" reaching the lab…")
		case v.async() && v.loaded.IsZero():
			return say(sMuted, spinner(a.frame)+" listing…")
		}
	}
	if se := a.missing(v.spec.kind); se != nil {
		// Don't say "nothing here", the list was never read.
		return say(sDown, glyphDown+" cannot read "+se.Subject(), se.Cause())
	}
	var lines []string
	if v.err != nil { // what is on screen is from before it failed
		lines = append(lines, sDown.Render("  "+glyphDown+" "+truncate("not refreshing: "+v.err.Error(), width-5)))
		height--
	}
	return strings.Join(append(lines, v.tbl.render(width, height)...), "\n")
}

// emptyReason explains a list that is empty because its source is missing. The
// first line says what is wrong, the rest what to do about it.
func (v *listView) emptyReason(a *App) string {
	off := func(source, name, otherwise string) string {
		if why := a.opt.Skipped[source]; why != "" {
			return name + " is not shown\n" + why
		}
		return name + " is not set up\n" + otherwise
	}
	switch v.spec.kind {
	case "hosts", "vms":
		if a.opt.Hyper == nil {
			return off("proxmox", "Proxmox", "Run ktrapp config init to add it.")
		}
	case "nodes", "pods", "events", "generic", "containers", "contexts":
		if a.kube == nil {
			return off("kubernetes", "Kubernetes", "Check your kubeconfig, or run ktrapp config init.")
		}
	case "forwards":
		return "No port-forwards are open\nSelect a pod or a service and press shift+f."
	}
	return ""
}

func spinner(frame int) string {
	frames := []string{"◐", "◓", "◑", "◒"}
	return frames[frame%len(frames)]
}

// fetchList loads an API-backed list.
func fetchList(ctx context.Context, kube provider.Cluster, spec listSpec) (cols []column, rows []row, more bool, rv string, err error) {
	switch spec.kind {
	case "contexts":
		names, current, err := kube.Contexts()
		if err != nil {
			return nil, nil, false, "", err
		}
		cols = []column{{title: "CONTEXT", flex: true}, {title: "CURRENT"}}
		for _, n := range names {
			h, cur := provider.HealthUnknown, ""
			if n == current {
				h, cur = provider.HealthOK, "✦ in use"
			}
			rows = append(rows, row{key: n, health: h, data: n, neutral: true, cells: []cell{txt(n), styled(cur, sAccent)}})
		}
		return cols, rows, false, "", nil

	case "containers":
		cs, err := kube.Containers(ctx, spec.pod)
		if err != nil {
			return nil, nil, false, "", err
		}
		cols = []column{
			{title: "NAME", min: 8, max: 36, keep: true}, {title: "STATE", min: 8, max: 34}, {title: "READY"},
			{title: "RESTARTS", right: true}, {title: "LAST EXIT", max: 26, drop: 1}, {title: "PORTS", max: 24, drop: 2}, {title: "IMAGE", flex: true, min: 12},
		}
		for _, c := range cs {
			name := c.Name
			if c.Init {
				name += " (init)"
			}
			var ports []string
			for _, p := range c.Ports {
				ports = append(ports, fmt.Sprint(p.Port))
			}
			ready := "no"
			if c.Ready {
				ready = "yes"
			}
			rows = append(rows, row{key: c.Name, health: c.Health, data: c, cells: []cell{
				txt(name), styled(c.State, healthStyle(c.Health)), txt(ready), txt(fmt.Sprint(c.Restarts)),
				txt(orDash(c.LastTermination)), txt(orDash(strings.Join(ports, ","))), styled(c.Image, sMuted),
			}})
		}
		return cols, rows, false, "", nil

	default: // generic
		t, err := kube.List(ctx, spec.res, spec.ns)
		if err != nil {
			return nil, nil, false, "", err
		}
		cols = make([]column, len(t.Columns))
		for i, c := range t.Columns {
			cols[i] = column{title: c, max: 60}
			switch c {
			case "NAME":
				cols[i].min, cols[i].max, cols[i].keep = 12, 64, true
			case "MESSAGE", "IMAGES", "SELECTOR", "PORT(S)", "EXTERNAL-IP", "DATA":
				cols[i].flex = true
			case "AGE", "RESTARTS", "READY", "UP-TO-DATE", "AVAILABLE", "DESIRED", "CURRENT":
				cols[i].right = c != "READY"
			}
		}
		if !hasFlex(cols) && len(cols) > 0 {
			cols[len(cols)-1].flex = true
		}
		// Trouble first, as in every other list; the rest as the server has it.
		sort.SliceStable(t.Rows, func(i, j int) bool { return trouble(t.Rows[i].Health) > trouble(t.Rows[j].Health) })
		rows = make([]row, 0, len(t.Rows))
		for _, r := range t.Rows {
			cells := make([]cell, len(r.Cells))
			for i, c := range r.Cells {
				cells[i] = txt(c)
				if t.Columns[i] == "STATUS" || t.Columns[i] == "HEALTH STATUS" || t.Columns[i] == "SYNC STATUS" {
					cells[i] = styled(c, statusStyle(c, r.Health))
				}
			}
			rows = append(rows, row{key: r.Ref.Namespace + "/" + r.Ref.Name, health: r.Health, data: r, cells: cells, neutral: true})
		}
		return cols, rows, t.More, t.ResourceVersion, nil
	}
}

func trouble(h provider.Health) int {
	switch h {
	case provider.HealthDown:
		return 2
	case provider.HealthWarning:
		return 1
	}
	return 0
}

func hasFlex(cols []column) bool {
	for _, c := range cols {
		if c.flex {
			return true
		}
	}
	return false
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// statusStyle colours a status word by the health of its row.
func statusStyle(status string, h provider.Health) lipgloss.Style {
	switch h {
	case provider.HealthDown:
		return sDown
	case provider.HealthWarning:
		return sWarn
	case provider.HealthOK:
		return sOK
	}
	return sText
}

func (v *listView) Hints(a *App) []hint {
	var h []hint
	add := func(key, label string) { h = append(h, hint{key: key, label: label}) }
	danger := func(key, label string) {
		if !a.opt.ReadOnly {
			h = append(h, hint{key: key, label: label, danger: true})
		}
	}
	kube := a.kube != nil

	switch v.spec.kind {
	case "hosts":
		add("enter", "guests")
	case "vms":
		add("enter", "open")
		add("d", "config")
		danger("s", "shell")
		add(vmJournalKey, "journal")
		danger("t", "top")
		if !a.opt.ReadOnly {
			add("U", "start")
		}
		danger("D", "shut down")
		danger("R", "reboot")
	case "nodes":
		add("enter", "pods")
		if r := v.tbl.selected(); r != nil {
			if n, ok := r.data.(provider.Node); ok && n.Unschedulable {
				danger("c", "uncordon")
			} else {
				danger("c", "cordon")
			}
		}
		add("d", "describe")
		add("y", "yaml")
		danger("e", "edit")
	case "pods":
		add("enter", "containers")
		add("l", "logs")
		add("d", "describe")
		danger("s", "shell")
		danger("F", "forward")
		danger("ctrl+d", "delete")
		add("y", "yaml")
		add("p", "previous logs")
		danger("ctrl+k", "kill")
		danger("e", "edit")
	case "containers":
		add("l", "logs")
		add("p", "previous logs")
		danger("s", "shell")
		danger("F", "forward")
	case "alerts":
		add("enter", "go there")
		add("d", "describe")
	case "events":
		add("enter", "go there")
		add("d", "describe")
	case "contexts":
		add("enter", "switch")
	case "forwards":
		h = append(h, hint{key: "ctrl+d", label: "stop", danger: true})
	case "generic":
		res := v.spec.res
		open := "open"
		if res.Kind == "Namespace" && res.Group == "" {
			open = "show only this one"
		}
		add("enter", open)
		add("d", "describe")
		add("y", "yaml")
		if res.Kind == "Pod" {
			add("l", "logs")
			danger("s", "shell")
		}
		if provider.CanScale(res) {
			danger("s", "scale")
		}
		if provider.CanRestart(res) {
			danger("r", "restart")
		}
		if res.Kind == "Pod" || res.Kind == "Service" || provider.CanScale(res) || res.Kind == "DaemonSet" {
			danger("F", "forward")
		}
		danger("e", "edit")
		if provider.CanDelete(res) == nil {
			danger("ctrl+d", "delete")
		}
	}
	if !kube && v.spec.kind != "hosts" && v.spec.kind != "vms" && v.spec.kind != "alerts" {
		return nil
	}
	return append(h, hint{key: "o", label: "sort"})
}
