package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

// refOf returns the Kubernetes object a row stands for, if any.
func (a *App) refOf(v *listView, r *row) (provider.Ref, bool) {
	switch d := r.data.(type) {
	case provider.Pod:
		return provider.Ref{Res: provider.ResPods, Namespace: d.Namespace, Name: d.Name}, true
	case provider.Node:
		return provider.Ref{Res: provider.ResNodes, Name: d.Name}, true
	case provider.Row:
		return d.Ref, true
	case provider.Event:
		if res, ok := a.resourceByKind(d.Kind); ok {
			ns := d.Namespace
			if !res.Namespaced {
				ns = ""
			}
			return provider.Ref{Res: res, Namespace: ns, Name: d.Name}, true
		}
	case provider.Alert:
		return a.alertRef(d)
	case provider.Container:
		return v.spec.pod, true
	}
	return provider.Ref{}, false
}

func (a *App) alertRef(al provider.Alert) (provider.Ref, bool) {
	t := al.Target
	switch t.Kind {
	case "pod":
		return provider.Ref{Res: provider.ResPods, Namespace: t.Namespace, Name: t.Name}, true
	case "node":
		return provider.Ref{Res: provider.ResNodes, Name: t.Name}, true
	case "deployment", "statefulset", "daemonset":
		if res, ok := a.resourceByKind(t.Kind); ok {
			return provider.Ref{Res: res, Namespace: t.Namespace, Name: t.Name}, true
		}
	}
	return provider.Ref{}, false
}

func (v *listView) handleKey(a *App, key string) (bool, tea.Cmd) {
	r := v.tbl.selected()
	if r == nil {
		return false, nil
	}

	// Things every Kubernetes-backed row can do.
	if ref, ok := a.refOf(v, r); ok && a.kube != nil && v.spec.kind != "contexts" {
		switch key {
		case "d":
			return true, a.push(newDescribe(ref))
		case "y":
			return true, a.push(newYAML(ref))
		case "e":
			if v.spec.kind == "containers" || v.spec.kind == "alerts" || v.spec.kind == "events" {
				break
			}
			if cmd, ok := a.guardWrite("edit"); !ok {
				return true, cmd
			}
			return true, a.runCommand(provider.CommandEdit, ref, "", "editor for "+ref.Name)
		case "ctrl+d":
			if v.spec.kind == "alerts" || v.spec.kind == "events" || v.spec.kind == "containers" {
				break
			}
			return true, a.confirmDelete(ref, false)
		case "ctrl+k":
			if ref.Res.Kind == "Pod" && v.spec.kind != "containers" {
				return true, a.confirmDelete(ref, true)
			}
		}
	}

	switch v.spec.kind {
	case "hosts":
		h := r.data.(provider.Host)
		if key == "enter" {
			return true, a.push(newList(listSpec{kind: "vms", host: h.Name, what: "on " + h.Name, title: "Virtual machines"}))
		}

	case "vms":
		vm := r.data.(provider.VM)
		switch key {
		case "enter":
			if vm.KubeNode != "" && a.kube != nil {
				return true, a.push(podsOnNode(vm.KubeNode))
			}
			return true, a.push(newVMDescribe(vm))
		case "d":
			return true, a.push(newVMDescribe(vm))
		case "s":
			return true, a.onGuest(vm, provider.GuestShell)
		case vmJournalKey:
			return true, a.onGuest(vm, provider.GuestJournal)
		case "t":
			return true, a.onGuest(vm, provider.GuestTop)
		case "U":
			return true, a.confirmPower(vm, provider.PowerStart)
		case "D":
			return true, a.confirmPower(vm, provider.PowerShutdown)
		case "R":
			return true, a.confirmPower(vm, provider.PowerReboot)
		}

	case "nodes":
		n := r.data.(provider.Node)
		switch key {
		case "enter":
			return true, a.push(podsOnNode(n.Name))
		case "c":
			return true, a.confirmCordon(n)
		}

	case "pods":
		p := r.data.(provider.Pod)
		ref := provider.Ref{Res: provider.ResPods, Namespace: p.Namespace, Name: p.Name}
		switch key {
		case "enter":
			return true, a.push(containersOf(ref))
		case "l":
			return true, a.push(newLogs(ref, p.DefaultContainer, p.Containers, false))
		case "p":
			return true, a.push(newLogs(ref, p.DefaultContainer, p.Containers, true))
		case "s":
			return true, a.shell(ref, p.DefaultContainer)
		case "F":
			return true, a.promptForward(ref)
		}

	case "containers":
		c := r.data.(provider.Container)
		switch key {
		case "enter", "l":
			return true, a.push(newLogs(v.spec.pod, c.Name, v.containerNames(), false))
		case "p":
			return true, a.push(newLogs(v.spec.pod, c.Name, v.containerNames(), true))
		case "s":
			if c.Init && !strings.HasPrefix(c.State, "Running") { // a sidecar is an init container that stays
				return true, a.flashWarn("this init container is not running; nothing to shell into")
			}
			return true, a.shell(v.spec.pod, c.Name)
		case "F":
			return true, a.promptForward(v.spec.pod)
		}

	case "alerts":
		al := r.data.(provider.Alert)
		if key == "enter" {
			return true, a.jumpTo(al.Target)
		}

	case "events":
		e := r.data.(provider.Event)
		if key == "enter" {
			if e.Kind == "Pod" {
				return true, a.jumpTo(provider.Target{Kind: "pod", Namespace: e.Namespace, Name: e.Name})
			}
			if ref, ok := a.refOf(v, r); ok {
				return true, a.push(newDescribe(ref))
			}
		}

	case "contexts":
		name := r.data.(string)
		if key == "enter" {
			if name == a.contextName() {
				return true, a.flashInfo("already using " + name)
			}
			return true, a.switchTo(name)
		}

	case "forwards":
		f := r.data.(*provider.Forward)
		if key == "ctrl+d" {
			a.stopForward(f.ID)
			v.OnSnapshot(a)
			return true, a.flashOK("stopped port-forward " + f.Address())
		}

	case "generic":
		row := r.data.(provider.Row)
		ref := row.Ref
		switch key {
		case "enter":
			switch {
			case ref.Res.Kind == "Namespace" && ref.Res.Group == "":
				return true, a.setScope(ref.Name)
			case ref.Res.Kind == "Pod" && ref.Res.Group == "":
				return true, a.push(containersOf(ref))
			case ref.Res.Kind == "Node" && ref.Res.Group == "":
				return true, a.push(podsOnNode(ref.Name))
			case len(row.Selector) > 0:
				return true, a.push(podsBySelector(ref, row.Selector))
			}
			return true, a.push(newDescribe(ref))
		case "l":
			if ref.Res.Kind == "Pod" {
				return true, a.push(newLogs(ref, "", nil, false))
			}
		case "s":
			switch {
			case ref.Res.Kind == "Pod":
				return true, a.shell(ref, "")
			case provider.CanScale(ref.Res):
				return true, a.promptScale(ref, r)
			}
		case "r":
			if provider.CanRestart(ref.Res) {
				return true, a.confirmRestart(ref)
			}
		case "F":
			if ref.Res.Kind == "Pod" || ref.Res.Kind == "Service" || len(row.Selector) > 0 {
				return true, a.promptForward(ref)
			}
		}
	}
	return false, nil
}

func podsOnNode(node string) View {
	return newList(listSpec{kind: "pods", node: node, what: "on " + node, title: "Pods"})
}

func containersOf(pod provider.Ref) View {
	return newList(listSpec{kind: "containers", pod: pod, what: "in " + pod.Name, title: "Containers"})
}

func (v *listView) containerNames() []string {
	var out []string
	for _, r := range v.tbl.rows {
		if c, ok := r.data.(provider.Container); ok {
			out = append(out, c.Name)
		}
	}
	return out
}

func podsBySelector(ref provider.Ref, sel map[string]string) View {
	return newList(listSpec{
		kind: "pods", ns: ref.Namespace, sel: sel, title: "Pods",
		what: "of " + strings.ToLower(ref.Res.Kind) + " " + ref.Name,
	})
}

// jumpTo opens the natural view for an alert or event target with the
// cursor on it.
func (a *App) jumpTo(t provider.Target) tea.Cmd {
	switch t.Kind {
	case "pod":
		return a.push(newList(listSpec{kind: "pods", ns: t.Namespace, name: t.Name, what: "in " + t.Namespace, title: "Pods"}))
	case "node":
		return a.push(podsOnNode(t.Name))
	case "vm":
		return a.push(newList(listSpec{kind: "vms", host: t.Host, what: "on " + t.Host, title: "Virtual machines"}))
	case "host":
		return a.push(newList(listSpec{kind: "vms", host: t.Name, what: "on " + t.Name, title: "Virtual machines"}))
	case "deployment", "statefulset", "daemonset":
		if res, ok := a.resourceByKind(t.Kind); ok {
			ref := provider.Ref{Res: res, Namespace: t.Namespace, Name: t.Name}
			for _, w := range a.snap.Workloads {
				if w.Namespace == t.Namespace && w.Name == t.Name && len(w.Selector) > 0 {
					return a.push(podsBySelector(ref, w.Selector))
				}
			}
			return a.push(newDescribe(ref))
		}
	}
	return a.flashInfo("nothing to jump to for this one")
}

func (a *App) switchTo(contextName string) tea.Cmd {
	kube := a.kube
	return func() tea.Msg {
		k, err := kube.Switch(contextName)
		return switchedMsg{kube: k, err: err}
	}
}

func (a *App) setScope(ns string) tea.Cmd {
	if a.kube == nil {
		return a.flashWarn("kubernetes is not configured")
	}
	if ns != "" && !provider.ValidNamespace(ns) {
		return a.flashErr(fmt.Errorf("%q is not a valid namespace name", ns))
	}
	return a.rescope(ns, a.rootName())
}

// rescope limits the Kubernetes side to one namespace ("" for all) and opens
// a view on it.
func (a *App) rescope(ns, view string) tea.Cmd {
	label := "namespace " + ns
	if ns == "" {
		label = "all namespaces"
	}
	return a.useCluster(a.kube.Scoped(ns), view, "showing "+label)
}

// --- terminal hand-offs -----------------------------------------------------

func (a *App) shell(ref provider.Ref, container string) tea.Cmd {
	if cmd, ok := a.guardWrite("shell"); !ok {
		return cmd
	}
	what := "shell in " + ref.Name
	if container != "" {
		what += "/" + container
	}
	return a.runCommand(provider.CommandShell, ref, container, what)
}

// runCommand suspends the UI and hands the terminal to kubectl.
func (a *App) runCommand(kind provider.CommandKind, ref provider.Ref, container, what string) tea.Cmd {
	if a.kube == nil {
		return a.flashWarn("kubernetes is not configured")
	}
	cmd, err := a.kube.Command(kind, ref, container)
	if err != nil {
		return a.flashErr(err)
	}
	// Whatever kubectl prints last is gone when the screen comes back, so keep
	// a copy. Not for the editor, which needs a real terminal.
	tail := &provider.LastLine{}
	if kind == provider.CommandShell {
		cmd.Stderr = io.MultiWriter(os.Stderr, tail)
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return execDoneMsg{what: what, err: err, stderr: tail.String(), refresh: kind == provider.CommandEdit}
	})
}

type guestCommandMsg struct {
	cmd  *exec.Cmd
	err  error
	what provider.GuestCommand
	vm   string
}

// onGuest opens a shell, the journal or top on a VM over ssh. Working out the
// address reads the VM's config, so that happens off the UI goroutine and the
// terminal is handed over when it's done.
func (a *App) onGuest(vm provider.VM, what provider.GuestCommand) tea.Cmd {
	if a.opt.Hyper == nil {
		return a.flashWarn("proxmox is not configured")
	}
	// The journal only reads. In a shell or top anything can be changed or
	// killed.
	if what != provider.GuestJournal {
		if cmd, ok := a.guardWrite(what.String()); !ok {
			return cmd
		}
	}
	if vm.Status != "running" {
		return a.flashInfo(vm.Name + " is not running")
	}
	addr := ""
	for _, n := range a.snap.Nodes {
		if vm.KubeNode != "" && n.Name == vm.KubeNode {
			addr = n.Internal
		}
	}
	hv := a.opt.Hyper
	return tea.Batch(a.flashInfo("connecting to "+vm.Name+"…"), func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd, err := hv.Command(ctx, vm, what, addr)
		return guestCommandMsg{cmd: cmd, err: err, what: what, vm: vm.Name}
	})
}

// runGuest hands the terminal to ssh. Its own errors are on stderr and gone
// when the screen comes back, so the last one is kept.
func (a *App) runGuest(m guestCommandMsg) tea.Cmd {
	what := m.what.String() + " on " + m.vm
	if m.err != nil {
		return a.flashErr(fmt.Errorf("%s: %w", what, m.err))
	}
	tail := &provider.LastLine{}
	m.cmd.Stderr = io.MultiWriter(os.Stderr, tail)
	return tea.ExecProcess(m.cmd, func(err error) tea.Msg {
		return execDoneMsg{what: what, err: err, stderr: tail.String(), ssh: true, program: m.what.Program()}
	})
}

// sshDone reports how an ssh session ended. ssh exits with 255 when it can't
// connect or log in, and otherwise with whatever ran on the VM. For a shell
// that's the last command typed, so it isn't reported.
//
// 255 is also what ssh gives when the program on the VM was killed by a
// signal, after ctrl+c for example. Then its last words are "Connection to
// host closed.", which it only says about a session it had.
func (a *App) sshDone(m execDoneMsg) tea.Cmd {
	var exit *exec.ExitError
	if !errors.As(m.err, &exit) {
		if m.err != nil {
			return a.flashErr(fmt.Errorf("%s: %w", m.what, m.err))
		}
		return a.flashInfo(m.what + " closed")
	}
	switch code := exit.ExitCode(); {
	case code == 255 && strings.HasPrefix(m.stderr, "Connection to ") && strings.HasSuffix(m.stderr, " closed."):
	case code == 255 && m.stderr != "":
		return a.flashErr(fmt.Errorf("%s: %s", m.what, strings.TrimPrefix(m.stderr, "ssh: ")))
	case code == 255:
		return a.flashErr(fmt.Errorf("%s: ssh failed with exit code 255", m.what))
	case code == 127 && m.program != "":
		return a.flashErr(fmt.Errorf("%s: %s is not installed there", m.what, m.program))
	case code < 0:
		return a.flashErr(fmt.Errorf("%s: %w", m.what, m.err))
	}
	return a.flashInfo(m.what + " closed")
}

// execDone reports how a shell or an editor ended. A shell exits with the
// status of the last command typed in it, so that isn't reported.
func (a *App) execDone(m execDoneMsg) tea.Cmd {
	if m.ssh {
		return a.sshDone(m)
	}
	var exit *exec.ExitError
	_, remote, ended := strings.Cut(m.stderr, "command terminated with exit code ")
	switch {
	case m.err == nil, ended && remote != "126" && remote != "127":
	case ended:
		return a.flashErr(fmt.Errorf("%s: there is no shell in this container", m.what))
	case errors.As(m.err, &exit) && m.stderr != "":
		return a.flashErr(fmt.Errorf("%s: %s", m.what, strings.TrimPrefix(m.stderr, "error: ")))
	default:
		return a.flashErr(fmt.Errorf("%s: %w", m.what, m.err))
	}
	cmds := []tea.Cmd{a.flashInfo(m.what + " closed")}
	if m.refresh {
		cmds = append(cmds, a.refreshAll())
	}
	return tea.Batch(cmds...)
}

// refreshAll reads everything again. Answers already on their way are dropped,
// because they may be from before the change.
func (a *App) refreshAll() tea.Cmd {
	cmds := []tea.Cmd{a.fetch(true)}
	if r, ok := a.top().(refresher); ok {
		cmds = append(cmds, r.Refresh(a))
	}
	return tea.Batch(cmds...)
}

// --- confirmed actions ------------------------------------------------------

func (a *App) confirmDelete(ref provider.Ref, force bool) tea.Cmd {
	if cmd, ok := a.guardWrite("delete"); !ok {
		return cmd
	}
	if err := provider.CanDelete(ref.Res); err != nil {
		return a.flashErr(err)
	}
	verb, title := "delete", "Delete "+strings.ToLower(ref.Res.Kind)
	if force {
		verb, title = "force delete", "Kill pod (no grace period)"
	}
	// Use the cluster the dialog was opened for, whatever is current by now.
	// The same goes for every action below.
	kube := a.kube
	d := &dialog{
		title:  title,
		danger: true,
		lines:  a.targetLines(ref),
		note:   deleteNote(ref, force),
		onYes: func() tea.Cmd {
			return action(fmt.Sprintf("%sd %s/%s", verb, strings.ToLower(ref.Res.Kind), ref.Name), true,
				func(ctx context.Context) error { return kube.Delete(ctx, ref, force) })
		},
	}
	if provider.Manages(ref.Res) {
		d.typed, d.why, d.badge = ref.Name, "it manages other objects", "TAKES OTHERS WITH IT"
	}
	a.guardTyped(d, ref)
	a.dialog = d
	return nil
}

func deleteNote(ref provider.Ref, force bool) string {
	switch {
	case provider.Manages(ref.Res):
		return "This can delete everything it has deployed, not just this object. If another tool manages it, it may come back."
	case force:
		return "The pod is removed without waiting for it to stop. Its containers may keep running on the node until the kubelet notices."
	case ref.Res.Kind == "Pod":
		return "A pod owned by a controller will be replaced."
	case ref.Res.Kind == "Deployment" || ref.Res.Kind == "StatefulSet" || ref.Res.Kind == "DaemonSet":
		return "Its pods are deleted with it. If GitOps manages it, it will come back on the next sync."
	}
	return ""
}

func (a *App) confirmRestart(ref provider.Ref) tea.Cmd {
	if cmd, ok := a.guardWrite("restart"); !ok {
		return cmd
	}
	kube := a.kube
	d := &dialog{
		title: "Rollout restart " + strings.ToLower(ref.Res.Kind),
		lines: a.targetLines(ref),
		note:  "Pods are replaced one by one, following the rollout strategy.",
		onYes: func() tea.Cmd {
			return action("restarted "+ref.Name, true, func(ctx context.Context) error { return kube.Restart(ctx, ref) })
		},
	}
	a.guardTyped(d, ref)
	a.dialog = d
	return nil
}

func (a *App) promptScale(ref provider.Ref, r *row) tea.Cmd {
	if cmd, ok := a.guardWrite("scale"); !ok {
		return cmd
	}
	kube := a.kube
	current := ""
	if pr, ok := r.data.(provider.Row); ok {
		for _, c := range pr.Cells {
			if strings.Contains(c, "/") {
				_, current, _ = strings.Cut(c, "/")
				break
			}
		}
	}
	a.openInput(fmt.Sprintf("scale %s to (0-%d)", ref.Name, provider.MaxReplicas), current, func(s string) tea.Cmd {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n < 0 || n > provider.MaxReplicas {
			return a.flashErr(fmt.Errorf("replicas must be a number from 0 to %d", provider.MaxReplicas))
		}
		d := &dialog{
			title: fmt.Sprintf("Scale %s to %d", strings.ToLower(ref.Res.Kind), n),
			lines: a.targetLines(ref),
			onYes: func() tea.Cmd {
				return action(fmt.Sprintf("scaled %s to %d", ref.Name, n), true,
					func(ctx context.Context) error { return kube.Scale(ctx, ref, int32(n)) })
			},
		}
		if n == 0 {
			d.danger = true
			d.note = "Scaling to zero stops every pod. Nothing will serve traffic."
			a.guardTyped(d, ref)
		}
		a.dialog = d
		return nil
	})
	return nil
}

func (a *App) promptForward(ref provider.Ref) tea.Cmd {
	if cmd, ok := a.guardWrite("port-forward"); !ok {
		return cmd
	}
	kube := a.kube
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		ports, _ := kube.Ports(ctx, ref)
		return forwardPromptMsg{kube: kube, ref: ref, ports: ports}
	}
}

type forwardPromptMsg struct {
	kube  provider.Cluster // the one the ports were read from
	ref   provider.Ref
	ports []provider.Port
}

type forwardStartedMsg struct {
	fwd *provider.Forward
	err error
}

func (a *App) openForwardPrompt(m forwardPromptMsg) tea.Cmd {
	// Reading the ports took a moment. If another dialog or cluster is open by
	// now, drop the question.
	if a.dialog != nil || a.prompt != nil || m.kube.Context() != a.contextName() {
		return nil
	}
	initial := ""
	var hints []string
	for _, p := range m.ports {
		if p.Protocol != "" && p.Protocol != "TCP" {
			continue
		}
		local := int(p.Port)
		if local < 1024 {
			local += 8000
		}
		if initial == "" {
			initial = fmt.Sprintf("%d:%d", local, p.Port)
		}
		hints = append(hints, fmt.Sprint(p.Port))
	}
	label := "forward 127.0.0.1:local → " + m.ref.Name + ":remote"
	if len(hints) > 0 {
		label += " (ports " + strings.Join(hints, ",") + ")"
	}
	ref, kube := m.ref, m.kube
	a.openInput(label, initial, func(s string) tea.Cmd {
		local, remote, err := provider.ParsePortPair(s)
		if err != nil {
			return a.flashErr(err)
		}
		for _, f := range a.forwards {
			if f.Local == local {
				return a.flashErr(fmt.Errorf("local port %d is already forwarded (id %d)", local, f.ID))
			}
		}
		return tea.Batch(a.flashInfo(fmt.Sprintf("forwarding 127.0.0.1:%d…", local)), func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			f, err := kube.PortForward(ctx, ref, local, remote)
			return forwardStartedMsg{fwd: f, err: err}
		})
	})
	return nil
}

func (a *App) confirmPower(vm provider.VM, act provider.PowerAction) tea.Cmd {
	if a.opt.Hyper == nil {
		return a.flashWarn("proxmox is not configured")
	}
	if cmd, ok := a.guardWrite("VM power"); !ok {
		return cmd
	}
	switch {
	case act == provider.PowerStart && vm.Status == "running":
		return a.flashInfo(vm.Name + " is already running")
	case act != provider.PowerStart && vm.Status != "running":
		return a.flashInfo(vm.Name + " is not running")
	}

	verbs := map[provider.PowerAction]string{
		provider.PowerStart: "Start", provider.PowerShutdown: "Shut down", provider.PowerReboot: "Reboot",
	}
	d := &dialog{
		title:  fmt.Sprintf("%s VM %s", verbs[act], vm.Name),
		danger: act != provider.PowerStart,
		lines: []string{
			kv("proxmox", a.snap.Meta.ProxmoxName),
			kv("host", vm.Host),
			kv("vm", fmt.Sprintf("%s (%s %d)", vm.Name, vm.Type, vm.ID)),
		},
		onYes: func() tea.Cmd {
			hv := a.opt.Hyper
			return action(fmt.Sprintf("%s requested for %s", strings.ToLower(verbs[act]), vm.Name), true,
				func(ctx context.Context) error {
					_, err := hv.Power(ctx, vm, act)
					return err
				})
		},
	}
	if act == provider.PowerShutdown {
		d.note = "ACPI shutdown: the guest OS decides when to power off."
		if vm.Type == "lxc" {
			d.note = "The container's init is asked to stop cleanly."
		}
	}
	// A VM that is a Kubernetes node is drained first, so its pods move
	// instead of failing. That takes the typed name, and only one at a time.
	if vm.KubeNode != "" && act != provider.PowerStart {
		if a.job != nil {
			return a.flashWarn("one node at a time: " + a.job.status())
		}
		on, warn, down := podCounts(a.snap.Pods, vm.KubeNode)
		pods := plural(on+warn+down, "pod", "pods")
		if ns := a.scoped(); ns != "" {
			pods += " from " + ns + ", plus any from other namespaces,"
		}
		d.typed, d.why, d.badge = vm.Name, "it is a Kubernetes node", "K8S NODE"
		node, ok := a.nodeNamed(vm.KubeNode)
		switch {
		case !ok || a.kube == nil:
			d.note = fmt.Sprintf("This VM is Kubernetes node %s with %s on it. They will be evicted or fail until it is back.",
				vm.KubeNode, pods)
		case !strings.HasPrefix(node.Status, "Ready"):
			d.note = fmt.Sprintf("This VM is Kubernetes node %s, which is %s, so it can't be drained first. Its %s fail until it is back.",
				vm.KubeNode, node.Status, pods)
		case act == provider.PowerReboot:
			d.note = fmt.Sprintf("This VM is Kubernetes node %s with %s on it. ktrapp cordons and drains it, reboots it, "+
				"waits for the node to be Ready, then uncordons it. DaemonSet pods stay, emptyDir data on the others is lost.",
				vm.KubeNode, pods)
			d.onYes = func() tea.Cmd { return a.startNodeJob(vm, node, act) }
		default:
			d.note = fmt.Sprintf("This VM is Kubernetes node %s with %s on it. ktrapp cordons and drains it, then shuts it down. "+
				"It stays cordoned: c on the node uncordons it once it's back.", vm.KubeNode, pods)
			d.onYes = func() tea.Cmd { return a.startNodeJob(vm, node, act) }
		}
	}
	a.dialog = d
	return nil
}

// targetLines say exactly what an action will run against.
func (a *App) targetLines(ref provider.Ref) []string {
	lines := []string{kv("context", a.contextName())}
	if ref.Namespace != "" {
		lines = append(lines, kv("namespace", ref.Namespace))
	}
	lines = append(lines, kv(strings.ToLower(ref.Res.Kind), ref.Name))
	return lines
}

func kv(k, v string) string {
	return sMuted.Render(pad(k, 10)) + " " + sBold.Render(v)
}
