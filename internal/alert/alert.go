// Package alert works out alerts from a snapshot, so a lab without Prometheus
// still shows crash loops, NotReady nodes, full storage and so on.
//
// The rules only look at the snapshot and the current time, so they can be
// tested without a cluster and work the same in the demo. Thresholds are on the
// high side to keep the noise down.
package alert

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

// Thresholds.
const (
	hostMemWarn    = 0.90
	hostMemCrit    = 0.95
	hostCPUWarn    = 0.90
	storageWarn    = 0.85
	storageCrit    = 0.95
	vmMemWarn      = 0.95
	nodeUsageWarn  = 0.90
	pendingGrace   = 5 * time.Minute // scheduling and image pulls take a moment
	notReadyGrace  = 5 * time.Minute // so do readiness probes after a start
	oomWindow      = time.Hour
	restartWindow  = 15 * time.Minute
	restartMinimum = 3
)

const (
	critical = provider.SeverityCritical
	warning  = provider.SeverityWarning
	info     = provider.SeverityInfo
)

// Evaluate returns every alert for a snapshot, worst first. External alerts
// already in the snapshot (from Alertmanager) are included.
func Evaluate(s provider.Snapshot, now time.Time) []provider.Alert {
	// Since stays zero when the start time isn't known. Using "now" would make
	// the alert look new on every refresh.
	var out []provider.Alert
	add := func(a provider.Alert) { out = append(out, a) }

	sources(s, add)
	hosts(s, add)
	vms(s, add)
	nodes(s, add)
	pods(s, now, add)
	workloads(s, add)
	out = append(out, s.Alerts...)

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Severity != out[j].Severity {
			return out[i].Severity > out[j].Severity
		}
		return out[i].Since.After(out[j].Since)
	})
	return out
}

// Counts tallies alerts by severity.
func Counts(alerts []provider.Alert) (crit, warn, inf int) {
	for _, a := range alerts {
		switch a.Severity {
		case critical:
			crit++
		case warning:
			warn++
		default:
			inf++
		}
	}
	return crit, warn, inf
}

// sources raises an alert for every backend that failed to answer.
func sources(s provider.Snapshot, add func(provider.Alert)) {
	for _, err := range s.Errors {
		subject, summary := "unknown source", provider.Clean(err.Error())
		var se *provider.SourceError
		if errors.As(err, &se) {
			subject, summary = se.Subject(), se.Cause()
		}
		add(provider.Alert{
			Severity: critical, Source: "ktrapp", Rule: "SourceUnreachable",
			Subject: subject, Summary: summary,
		})
	}
}

func ratio(used, total int64) float64 {
	if total <= 0 {
		return 0
	}
	return float64(used) / float64(total)
}

func pct(f float64) string { return fmt.Sprintf("%.0f%%", f*100) }

func hosts(s provider.Snapshot, add func(provider.Alert)) {
	for _, h := range s.Hosts {
		target := provider.Target{Kind: "host", Name: h.Name, Host: h.Name}
		subject := "host " + h.Name

		if h.Status != "online" {
			add(provider.Alert{Severity: critical, Source: "proxmox", Rule: "HostDown", Subject: subject,
				Summary: "Proxmox node is " + h.Status, Target: target})
			continue
		}

		if m := ratio(h.Mem, h.MaxMem); m >= hostMemWarn {
			sev := warning
			if m >= hostMemCrit {
				sev = critical
			}
			add(provider.Alert{Severity: sev, Source: "proxmox", Rule: "HostMemoryHigh", Subject: subject,
				Summary: fmt.Sprintf("memory at %s: VMs may be ballooned or OOM-killed", pct(m)), Target: target})
		}
		if h.CPU >= hostCPUWarn {
			add(provider.Alert{Severity: warning, Source: "proxmox", Rule: "HostCPUHigh", Subject: subject,
				Summary: "CPU at " + pct(h.CPU), Target: target})
		}
		for _, st := range h.Storage {
			if st.Status != "" && st.Status != "available" {
				add(provider.Alert{Severity: warning, Source: "proxmox", Rule: "StorageUnavailable",
					Subject: "storage " + h.Name + "/" + st.Name, Summary: "storage is " + st.Status, Target: target})
				continue
			}
			if u := ratio(st.Used, st.Total); u >= storageWarn {
				sev := warning
				if u >= storageCrit {
					sev = critical
				}
				add(provider.Alert{Severity: sev, Source: "proxmox", Rule: "StorageFilling",
					Subject: "storage " + h.Name + "/" + st.Name,
					Summary: fmt.Sprintf("%s used: thin pools that fill up freeze every VM on them", pct(u)), Target: target})
			}
		}
	}
}

func vms(s provider.Snapshot, add func(provider.Alert)) {
	for _, vm := range s.VMs {
		target := provider.Target{Kind: "vm", Name: vm.Name, Host: vm.Host, VMID: vm.ID}
		subject := fmt.Sprintf("vm %s (%d)", vm.Name, vm.ID)

		switch {
		case vm.KubeNode != "" && vm.Status != "running":
			add(provider.Alert{Severity: critical, Source: "proxmox", Rule: "NodeVMNotRunning", Subject: subject,
				Summary: fmt.Sprintf("VM is %s but runs Kubernetes node %s", vm.Status, vm.KubeNode), Target: target})
		case vm.Status == "paused" || vm.Status == "suspended":
			add(provider.Alert{Severity: warning, Source: "proxmox", Rule: "VMPaused", Subject: subject,
				Summary: "VM is " + vm.Status + ": it holds its memory but does no work", Target: target})
		case vm.Status == "running":
			if m := ratio(vm.Mem, vm.MaxMem); m >= vmMemWarn {
				add(provider.Alert{Severity: warning, Source: "proxmox", Rule: "VMMemoryHigh", Subject: subject,
					Summary: "memory at " + pct(m) + " of allocation", Target: target})
			}
		}
	}
}

func nodes(s provider.Snapshot, add func(provider.Alert)) {
	for _, n := range s.Nodes {
		target := provider.Target{Kind: "node", Name: n.Name}
		subject := "node " + n.Name

		switch {
		case strings.HasPrefix(n.Status, "NotReady"):
			add(provider.Alert{Severity: critical, Source: "kubernetes", Rule: "NodeNotReady", Subject: subject,
				Summary: "kubelet is not reporting Ready: pods on it will be evicted", Target: target})
		case strings.HasPrefix(n.Status, "Unknown"):
			add(provider.Alert{Severity: warning, Source: "kubernetes", Rule: "NodeStatusUnknown", Subject: subject,
				Summary: "node has stopped posting status", Target: target})
		}
		for _, p := range n.Pressure {
			add(provider.Alert{Severity: warning, Source: "kubernetes", Rule: "Node" + p, Subject: subject,
				Summary: p + " is True", Target: target})
		}
		if n.Unschedulable {
			add(provider.Alert{Severity: info, Source: "kubernetes", Rule: "NodeCordoned", Subject: subject,
				Summary: "cordoned: no new pods will be scheduled here", Target: target})
		}
		if n.HasMetrics {
			if c := ratio(n.CPUUsed, n.CPUAlloc); c >= nodeUsageWarn {
				add(provider.Alert{Severity: warning, Source: "kubernetes", Rule: "NodeCPUHigh", Subject: subject,
					Summary: "CPU at " + pct(c) + " of allocatable", Target: target})
			}
			if m := ratio(n.MemUsed, n.MemAlloc); m >= nodeUsageWarn {
				add(provider.Alert{Severity: warning, Source: "kubernetes", Rule: "NodeMemoryHigh", Subject: subject,
					Summary: "memory at " + pct(m) + " of allocatable: the kubelet will start evicting", Target: target})
			}
		}
	}
}

func pods(s provider.Snapshot, now time.Time, add func(provider.Alert)) {
	// Use the latest warning event per pod for the message. "0/2 nodes:
	// Insufficient memory" says more than "Pending".
	why := map[string]provider.Event{}
	for _, e := range s.Events {
		if e.Type != "Warning" || e.Kind != "Pod" {
			continue
		}
		key := e.Namespace + "/" + e.Name
		if prev, ok := why[key]; !ok || e.Last.After(prev.Last) {
			why[key] = e
		}
	}

	for _, p := range s.Pods {
		key := p.Namespace + "/" + p.Name
		target := provider.Target{Kind: "pod", Namespace: p.Namespace, Name: p.Name}
		subject := "pod " + key
		explain := func(fallback string) string {
			if e, ok := why[key]; ok && e.Message != "" {
				return e.Message
			}
			return fallback
		}

		switch {
		case p.Phase == "Succeeded":
			continue

		case p.Waiting == "CrashLoopBackOff":
			sum := fmt.Sprintf("crash-looping, %d restarts", p.Restarts)
			if p.LastTermination != "" {
				sum += ", last exit " + p.LastTermination
			}
			add(provider.Alert{Severity: critical, Source: "kubernetes", Rule: "PodCrashLooping", Subject: subject,
				Summary: sum, Since: p.LastTerminatedAt, Target: target})
			continue

		case p.Waiting == "ImagePullBackOff" || p.Waiting == "ErrImagePull" || p.Waiting == "InvalidImageName":
			add(provider.Alert{Severity: critical, Source: "kubernetes", Rule: "PodImagePullFailing", Subject: subject,
				Summary: explain(p.WaitingMessage), Since: p.Created, Target: target})
			continue

		case provider.IsBadWaiting(p.Waiting):
			add(provider.Alert{Severity: critical, Source: "kubernetes", Rule: "PodCannotStart", Subject: subject,
				Summary: p.Waiting + ": " + explain(p.WaitingMessage), Since: p.Created, Target: target})
			continue

		case p.Phase == "Failed":
			rule, sev := "PodFailed", warning
			if p.Status == "Evicted" {
				rule, sev = "PodEvicted", info
			}
			add(provider.Alert{Severity: sev, Source: "kubernetes", Rule: rule, Subject: subject,
				Summary: "pod " + strings.ToLower(p.Status), Since: p.Created, Target: target})
			continue

		case p.Phase == "Pending" && now.Sub(p.Created) > pendingGrace:
			add(provider.Alert{Severity: warning, Source: "kubernetes", Rule: "PodPending", Subject: subject,
				Summary: fmt.Sprintf("pending for %s: %s", provider.ShortDuration(now.Sub(p.Created)), explain("not scheduled yet")),
				Since:   p.Created, Target: target})
			continue

		case p.Phase == "Running" && !p.NotReadySince.IsZero() && now.Sub(p.NotReadySince) > notReadyGrace:
			add(provider.Alert{Severity: warning, Source: "kubernetes", Rule: "PodNotReady", Subject: subject,
				Summary: fmt.Sprintf("%s ready for %s: %s", p.Ready(), provider.ShortDuration(now.Sub(p.NotReadySince)),
					explain("readiness probe failing")),
				Since: p.NotReadySince, Target: target})
		}

		// These can accompany a pod that is otherwise Running and Ready.
		recent := !p.LastTerminatedAt.IsZero() && now.Sub(p.LastTerminatedAt) < oomWindow
		switch {
		case recent && strings.HasPrefix(p.LastTermination, "OOMKilled"):
			sum := "container was OOM-killed " + provider.ShortDuration(now.Sub(p.LastTerminatedAt)) + " ago"
			if p.MemLim > 0 {
				sum += fmt.Sprintf(" (limit %dMi)", p.MemLim>>20)
			}
			add(provider.Alert{Severity: warning, Source: "kubernetes", Rule: "PodOOMKilled", Subject: subject,
				Summary: sum, Since: p.LastTerminatedAt, Target: target})
		case !p.LastTerminatedAt.IsZero() && now.Sub(p.LastTerminatedAt) < restartWindow && p.Restarts >= restartMinimum:
			add(provider.Alert{Severity: warning, Source: "kubernetes", Rule: "PodRestarting", Subject: subject,
				Summary: fmt.Sprintf("%d restarts, last %s ago: %s", p.Restarts,
					provider.ShortDuration(now.Sub(p.LastTerminatedAt)), p.LastTermination),
				Since: p.LastTerminatedAt, Target: target})
		}
	}
}

func workloads(s provider.Snapshot, add func(provider.Alert)) {
	for _, w := range s.Workloads {
		if w.Health != provider.HealthDown && w.Health != provider.HealthWarning {
			continue
		}
		sev := warning
		if w.Health == provider.HealthDown {
			sev = critical
		}
		kind := strings.ToLower(w.Kind)
		add(provider.Alert{
			Severity: sev, Source: "kubernetes", Rule: w.Kind + "Unavailable",
			Subject: kind + " " + w.Namespace + "/" + w.Name, Summary: w.Reason,
			Target: provider.Target{Kind: kind, Namespace: w.Namespace, Name: w.Name},
		})
	}
}

// For reports the alerts that concern one object, for the orbit side panel.
func For(alerts []provider.Alert, kind, namespace, name string) []provider.Alert {
	var out []provider.Alert
	for _, a := range alerts {
		if a.Target.Kind == kind && a.Target.Namespace == namespace && a.Target.Name == name {
			out = append(out, a)
		}
	}
	return out
}
