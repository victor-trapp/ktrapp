package ui

import (
	"context"
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

// nodeJob reboots or shuts down a VM that is a Kubernetes node without
// pulling the floor out from under its pods: cordon the node, drain it, then
// ask Proxmox. A reboot then waits for the node to come back and uncordons it.
// A shut-down node stays cordoned, so its pods don't rush back the moment it
// starts.
//
// Every step is one call and a message, so the screen keeps working while it
// runs. Only one job runs at a time.
type nodeJob struct {
	id    int
	vm    provider.VM
	node  string
	act   provider.PowerAction
	kube  provider.Cluster // the cluster the dialog was opened on
	hyper provider.Hypervisor

	step       jobStep
	began      time.Time // the job
	stepBegan  time.Time
	cordonedBy bool   // we cordoned it, so we uncordon it
	bootID     string // before the reboot
	sawDown    bool   // the node went NotReady after the reboot was asked for
	left       int    // pods still to leave
	blocked    string // a pod a PodDisruptionBudget holds, if any
	quiet      bool   // the API server didn't answer the last check
	failed     error  // the drain failed: uncordon, then report this
}

type jobStep int

const (
	stepCordon jobStep = iota
	stepDrain
	stepPower
	stepBoot
	stepUncordon
)

// How long each wait may take, and how often to look.
var (
	drainTimeout = 5 * time.Minute
	bootTimeout  = 10 * time.Minute
	drainEvery   = 2 * time.Second
	bootEvery    = 5 * time.Second
)

type (
	// jobMsg is the answer to one step.
	jobMsg struct {
		id     int
		step   jobStep
		err    error
		drain  provider.DrainState
		bootID string
		ready  bool
	}
	// jobTickMsg asks for a step again.
	jobTickMsg struct {
		id   int
		step jobStep
	}
)

func (a *App) startNodeJob(vm provider.VM, node provider.Node, act provider.PowerAction) tea.Cmd {
	a.nextJob++
	now := time.Now()
	a.job = &nodeJob{
		id: a.nextJob, vm: vm, node: node.Name, act: act, kube: a.kube, hyper: a.opt.Hyper,
		began: now, stepBegan: now, cordonedBy: !node.Unschedulable,
	}
	return a.runJob(stepCordon)
}

// runJob makes the call for one step.
func (a *App) runJob(step jobStep) tea.Cmd {
	j := a.job
	if j == nil {
		return nil
	}
	if step != j.step {
		j.step, j.stepBegan = step, time.Now()
	}
	id, node, kube, hyper, vm, act, cordon := j.id, j.node, j.kube, j.hyper, j.vm, j.act, j.cordonedBy
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		m := jobMsg{id: id, step: step}
		switch step {
		case stepCordon:
			// The boot ID from before tells a finished reboot from one that
			// has not started yet.
			if m.bootID, _, m.err = kube.NodeBoot(ctx, node); m.err == nil && cordon {
				m.err = kube.Cordon(ctx, node, true)
			}
		case stepDrain:
			m.drain, m.err = kube.Drain(ctx, node)
		case stepPower:
			_, m.err = hyper.Power(ctx, vm, act)
		case stepBoot:
			m.bootID, m.ready, m.err = kube.NodeBoot(ctx, node)
		case stepUncordon:
			m.err = kube.Cordon(ctx, node, false)
		}
		return m
	}
}

// again asks for a step after a pause.
func (a *App) again(step jobStep, d time.Duration) tea.Cmd {
	id := a.job.id
	return after(d, func(time.Time) tea.Msg { return jobTickMsg{id: id, step: step} })
}

// advance takes the answer to a step and starts the next one.
func (a *App) advance(m jobMsg) tea.Cmd {
	j := a.job
	if j == nil || m.id != j.id || m.step != j.step {
		return nil
	}
	switch m.step {
	case stepCordon:
		if m.err != nil {
			return a.endJob(fmt.Errorf("cordon %s: %w", j.node, m.err))
		}
		j.bootID = m.bootID
		return tea.Batch(a.fetch(true), a.runJob(stepDrain))

	case stepDrain:
		if m.err != nil {
			return a.undo(fmt.Errorf("drain %s: %w", j.node, m.err))
		}
		j.left, j.blocked = m.drain.Left, m.drain.Blocked
		if j.left == 0 {
			return tea.Batch(a.fetch(true), a.runJob(stepPower))
		}
		if time.Since(j.stepBegan) > drainTimeout {
			why := plural(j.left, "pod", "pods") + " still there"
			if j.blocked != "" {
				why += ", " + j.blocked + " held by a PodDisruptionBudget"
			}
			return a.undo(fmt.Errorf("drain %s took over %s: %s", j.node, provider.ShortDuration(drainTimeout), why))
		}
		return tea.Batch(a.fetch(false), a.again(stepDrain, drainEvery))

	case stepPower:
		if m.err != nil {
			return a.endJob(fmt.Errorf("%s %s: %w", j.act, j.vm.Name, m.err))
		}
		if j.act == provider.PowerShutdown {
			return a.endJob(nil)
		}
		j.step, j.stepBegan = stepBoot, time.Now()
		return tea.Batch(a.fetch(true), a.again(stepBoot, bootEvery))

	case stepBoot:
		// While the node reboots the API server may not answer, above all
		// when it runs there too. Keep asking.
		j.quiet = m.err != nil
		if m.err == nil && !m.ready {
			j.sawDown = true
		}
		back := m.err == nil && m.ready && (m.bootID != j.bootID || j.sawDown)
		switch {
		case back && j.cordonedBy:
			return a.runJob(stepUncordon)
		case back:
			return a.endJob(nil)
		case time.Since(j.stepBegan) > bootTimeout:
			return a.endJob(fmt.Errorf("%s is not back after %s", j.node, provider.ShortDuration(bootTimeout)))
		}
		return tea.Batch(a.fetch(false), a.again(stepBoot, bootEvery))

	case stepUncordon:
		switch {
		case j.failed != nil && m.err != nil:
			return a.endJob(fmt.Errorf("%w. %s wasn't %s, but uncordoning %s failed: %v. c on the node uncordons it",
				j.failed, j.vm.Name, j.done(), j.node, m.err))
		case j.failed != nil:
			return a.endJob(fmt.Errorf("%w. %s wasn't %s and %s is uncordoned again", j.failed, j.vm.Name, j.done(), j.node))
		case m.err != nil:
			return a.endJob(fmt.Errorf("uncordon %s: %w", j.node, m.err))
		}
		return a.endJob(nil)
	}
	return nil
}

// undo gives up before Proxmox is asked. The node stays up, so a cordon the
// job put on comes off again before err is reported.
func (a *App) undo(err error) tea.Cmd {
	j := a.job
	if !j.cordonedBy {
		return a.endJob(fmt.Errorf("%w. %s wasn't %s", err, j.vm.Name, j.done()))
	}
	j.failed = err
	return a.runJob(stepUncordon)
}

// endJob reports how the job went. A failure after Proxmox was asked leaves
// the node cordoned, and the message says so.
func (a *App) endJob(err error) tea.Cmd {
	j := a.job
	a.job = nil
	took := provider.ShortDuration(time.Since(j.began))
	text, kind := "", flashErr
	switch {
	case err == nil && j.act == provider.PowerShutdown:
		text, kind = j.node+" is drained and shutting down. It stays cordoned: c on the node uncordons it", flashOK
	case err == nil && j.cordonedBy:
		text, kind = fmt.Sprintf("%s rebooted, is Ready and uncordoned (%s)", j.node, took), flashOK
	case err == nil:
		text, kind = fmt.Sprintf("%s rebooted and is Ready. It was cordoned before, so it stays cordoned (%s)", j.node, took), flashOK
	case j.step >= stepPower && j.failed == nil && j.cordonedBy:
		text = err.Error() + ". It stays cordoned: c on the node uncordons it"
	default:
		text = err.Error()
	}
	return tea.Batch(a.fetch(true), a.setFlash(text, kind, 15*time.Second))
}

// status is the job's line at the bottom of the screen.
func (j *nodeJob) status() string {
	return j.doing() + " · " + provider.ShortDuration(time.Since(j.began))
}

// leftBehind says what quitting now leaves undone.
func (j *nodeJob) leftBehind() string {
	if j.step < stepPower || j.failed != nil {
		s := "ktrapp stops before asking Proxmox, so " + j.vm.Name + " keeps running."
		if j.cordonedBy {
			s += " " + j.node + " stays cordoned: c on the node uncordons it."
		}
		return s
	}
	s := "Proxmox still reboots " + j.vm.Name + "."
	if j.cordonedBy {
		s += " Nothing uncordons " + j.node + " afterwards: c on the node does that."
	}
	return s
}

// doing says what the job is at, e.g. "rebooting k8s-worker-01: draining".
func (j *nodeJob) doing() string {
	verb := "rebooting"
	if j.act == provider.PowerShutdown {
		verb = "shutting down"
	}
	s := verb + " " + j.vm.Name + ": "
	switch j.step {
	case stepCordon:
		s += "cordoning"
	case stepDrain:
		s += "draining"
		if j.left > 0 {
			s += ", " + plural(j.left, "pod", "pods") + " to go"
		}
		if j.blocked != "" {
			s += ", " + j.blocked + " held by a PodDisruptionBudget"
		}
	case stepPower:
		s += "asking Proxmox"
	case stepBoot:
		s += "waiting for the node to be Ready"
		if j.quiet {
			s += ", the API server isn't answering"
		}
	case stepUncordon:
		if j.failed != nil {
			s += "the drain failed, "
		}
		s += "uncordoning"
	}
	return s
}

// done is what the job does to the VM, for "k8s-worker-01 wasn't rebooted".
func (j *nodeJob) done() string {
	if j.act == provider.PowerShutdown {
		return "shut down"
	}
	return "rebooted"
}

func (a *App) nodeNamed(name string) (provider.Node, bool) {
	for _, n := range a.snap.Nodes {
		if n.Name == name {
			return n, true
		}
	}
	return provider.Node{}, false
}

func (a *App) confirmCordon(n provider.Node) tea.Cmd {
	if cmd, ok := a.guardWrite("cordon"); !ok {
		return cmd
	}
	if a.job != nil && a.job.node == n.Name {
		return a.flashWarn(a.job.status())
	}
	kube, on := a.kube, !n.Unschedulable
	ref := provider.Ref{Res: provider.ResNodes, Name: n.Name}
	d := &dialog{
		title: "Cordon node " + n.Name,
		lines: a.targetLines(ref),
		note:  "New pods won't be scheduled there. The ones already on it keep running.",
		onYes: func() tea.Cmd {
			return action("cordoned "+n.Name, true, func(ctx context.Context) error { return kube.Cordon(ctx, n.Name, true) })
		},
	}
	if !on {
		d.title, d.note = "Uncordon node "+n.Name, "New pods can be scheduled there again."
		d.onYes = func() tea.Cmd {
			return action("uncordoned "+n.Name, true, func(ctx context.Context) error { return kube.Cordon(ctx, n.Name, false) })
		}
	}
	a.guardTyped(d, ref)
	a.dialog = d
	return nil
}
