package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

// build produces columns and rows for snapshot-backed lists.
func (v *listView) build(a *App) ([]column, []row) {
	s := &a.snap
	// With one namespace on screen the NAMESPACE column is redundant.
	oneNS := v.spec.ns != "" || (a.kube != nil && a.kube.Namespace() != "")
	switch v.spec.kind {
	case "hosts":
		return hostRows(s)
	case "vms":
		return vmRows(s, v.spec.host)
	case "nodes":
		return nodeRows(s, a.scoped())
	case "pods":
		return podRows(s, v.spec, oneNS)
	case "alerts":
		return alertRows(a.alerts)
	case "events":
		return eventRows(s, v.spec.ns, oneNS)
	case "forwards":
		return forwardRows(a.forwards)
	}
	return nil, nil
}

func hostRows(s *provider.Snapshot) ([]column, []row) {
	cols := []column{
		{title: "HOST", min: 8, max: 24, keep: true}, {title: "STATUS"}, {title: "CPU", min: 11}, {title: "MEMORY", min: 11},
		{title: "USED", right: true, drop: 3}, {title: "ROOT DISK", min: 11, drop: 2}, {title: "GUESTS", right: true},
		{title: "STORAGE", flex: true, min: 10, drop: 1}, {title: "UPTIME", right: true, drop: 1},
	}
	guests := map[string][2]int{}
	for _, vm := range s.VMs {
		g := guests[vm.Host]
		g[1]++
		if vm.Status == "running" {
			g[0]++
		}
		guests[vm.Host] = g
	}
	var rows []row
	for _, h := range s.Hosts {
		var st []string
		for _, p := range h.Storage {
			st = append(st, fmt.Sprintf("%s %s", p.Name, pct(ratio(p.Used, p.Total))))
		}
		m := ratio(h.Mem, h.MaxMem)
		g := guests[h.Name]
		rows = append(rows, row{
			key: h.Name, health: h.Health, data: h,
			cells: []cell{
				styled(h.Name, sBold), styled(h.Status, healthStyle(h.Health)),
				gaugeCell(h.CPU), gaugeCell(m),
				txt(humanBytes(h.Mem) + "/" + humanBytes(h.MaxMem)),
				gaugeCell(ratio(h.Disk, h.MaxDisk)),
				txt(fmt.Sprintf("%d/%d", g[0], g[1])),
				styled(strings.Join(st, " · "), sMuted),
				txt(provider.ShortDuration(h.Uptime)),
			},
		})
		// Half a percentage looks like a different percentage, so this column
		// is never truncated, only hidden.
		storage := &cols[7]
		storage.min = max(storage.min, min(44, lipgloss.Width(strings.Join(st, " · "))))
	}
	return cols, rows
}

// gaugeCell is a bar plus percentage in one cell, coloured by load.
func gaugeCell(f float64) cell {
	return styled(bar(f, 6)+fmt.Sprintf(" %3.0f%%", f*100), loadStyle(f))
}

func vmRows(s *provider.Snapshot, host string) ([]column, []row) {
	cols := []column{
		{title: "ID", right: true}, {title: "NAME", min: 10, max: 28, keep: true}, {title: "HOST", max: 14}, {title: "TYPE", drop: 4},
		{title: "STATUS"}, {title: "CPU", min: 11}, {title: "MEMORY", min: 11}, {title: "USED", right: true, drop: 3},
		{title: "K8S NODE", max: 24}, {title: "TAGS", flex: true, min: 6, drop: 5}, {title: "UPTIME", right: true, drop: 2},
	}
	var rows []row
	for _, vm := range s.VMs {
		if host != "" && vm.Host != host {
			continue
		}
		cpu, mem, used, up := txt("—"), txt("—"), txt("—"), txt("—")
		if vm.Status == "running" {
			cpu, mem = gaugeCell(vm.CPU), gaugeCell(ratio(vm.Mem, vm.MaxMem))
			used = txt(humanBytes(vm.Mem) + "/" + humanBytes(vm.MaxMem))
			up = txt(provider.ShortDuration(vm.Uptime))
		}
		node := styled("—", sFaint)
		if vm.KubeNode != "" {
			node = styled(iconNodes+" "+vm.KubeNode, sCyan)
		}
		rows = append(rows, row{
			key: fmt.Sprintf("%s/%d", vm.Host, vm.ID), health: vm.Health, data: vm,
			cells: []cell{
				txt(fmt.Sprint(vm.ID)), styled(vm.Name, sBold), styled(vm.Host, sMuted), styled(vm.Type, sMuted),
				styled(vm.Status, healthStyle(vm.Health)), cpu, mem, used, node,
				styled(strings.Join(vm.Tags, " "), sMuted), up,
			},
		})
	}
	return cols, rows
}

func nodeRows(s *provider.Snapshot, scope string) ([]column, []row) {
	// With one namespace in scope the snapshot only has its pods, so don't show
	// them as everything on the node.
	pods := "PODS"
	if scope != "" {
		pods = "PODS IN " + strings.ToUpper(truncate(scope, 14))
	}
	cols := []column{
		{title: "NAME", min: 10, max: 30, keep: true}, {title: "STATUS", max: 30}, {title: "ROLES", max: 22, drop: 1}, {title: "VERSION", drop: 3},
		{title: "INTERNAL-IP", drop: 2}, {title: "CPU", min: 11}, {title: "MEMORY", min: 11}, {title: pods, right: true},
		{title: "VM", flex: true, min: 12, drop: 1}, {title: "AGE", right: true},
	}
	podCount := map[string]int{}
	for _, p := range s.Pods {
		podCount[p.Node]++
	}
	var rows []row
	for _, n := range s.Nodes {
		cpu, mem := styled("n/a", sFaint), styled("n/a", sFaint)
		if n.HasMetrics {
			cpu, mem = gaugeCell(ratio(n.CPUUsed, n.CPUAlloc)), gaugeCell(ratio(n.MemUsed, n.MemAlloc))
		}
		status := n.Status
		if len(n.Pressure) > 0 {
			status += "," + strings.Join(n.Pressure, ",")
		}
		vm := styled("—", sFaint)
		if n.VM != "" {
			vm = styled(iconVMs+" "+n.VM, sCyan)
		}
		rows = append(rows, row{
			key: n.Name, health: n.Health, data: n,
			cells: []cell{
				styled(n.Name, sBold), styled(status, healthStyle(n.Health)), styled(n.Roles, sMuted), txt(n.Version),
				txt(n.Internal), cpu, mem, txt(fmt.Sprint(podCount[n.Name])), vm, txt(ago(n.Created)),
			},
		})
	}
	return cols, rows
}

func podRows(s *provider.Snapshot, spec listSpec, oneNS bool) ([]column, []row) {
	cols := []column{
		{title: "NAMESPACE", min: 8, max: 18}, {title: "NAME", min: 14, max: 64, flex: true, keep: true}, {title: "READY"},
		// Wide enough for CrashLoopBackOff and ImagePullBackOff.
		{title: "STATUS", min: 16, max: 26}, {title: "RESTARTS", right: true}, {title: "CPU", right: true, drop: 3},
		{title: "MEM", right: true, drop: 2}, {title: "%MEM/L", right: true, drop: 5}, {title: "NODE", max: 22, drop: 4},
		{title: "AGE", right: true},
	}
	rows := make([]row, 0, len(s.Pods))
	for _, p := range s.Pods {
		if spec.ns != "" && p.Namespace != spec.ns {
			continue
		}
		if spec.node != "" && p.Node != spec.node {
			continue
		}
		if spec.sel != nil && !(p.Namespace == spec.ns && provider.SelectorMatches(spec.sel, p.Labels)) {
			continue
		}

		cpu, mem, memPct := cell{text: "n/a", style: &sFaint}, cell{text: "n/a", style: &sFaint}, cell{text: "—", style: &sFaint}
		if p.HasMetrics {
			cpu, mem = txt(millicores(p.CPU)), txt(humanBytes(p.Mem))
			if p.MemLim > 0 {
				f := ratio(p.Mem, p.MemLim)
				memPct = styled(pct(f), loadStyle(f))
			}
		}
		restarts := txt(fmt.Sprint(p.Restarts))
		if p.Restarts > 0 && !p.LastTerminatedAt.IsZero() && time.Since(p.LastTerminatedAt) < time.Hour {
			// To the minute: one long cell here costs every pod its CPU and MEM.
			restarts = styled(fmt.Sprintf("%d (%dm)", p.Restarts, int(time.Since(p.LastTerminatedAt).Minutes())), sWarn)
		}
		ready := cell{text: p.Ready(), style: &sText}
		if p.ReadyN < p.TotalN && p.Phase != "Succeeded" {
			ready = cell{text: p.Ready(), style: &sWarn}
		}
		node := p.Node
		if node == "" {
			node = "<unscheduled>"
		}
		rows = append(rows, row{
			key: p.Namespace + "/" + p.Name, health: p.Health, data: p,
			cells: []cell{
				{text: p.Namespace, style: &sMuted}, {text: p.Name, style: &sBold}, ready,
				styled(p.Status, healthStyle(p.Health)), restarts, cpu, mem, memPct,
				{text: node, style: &sMuted}, txt(ago(p.Created)),
			},
		})
	}
	if oneNS {
		cols, rows = withoutColumn(cols, rows, 0)
	}
	return cols, rows
}

// withoutColumn removes column i, for a NAMESPACE column that would only repeat
// the scope.
func withoutColumn(cols []column, rows []row, i int) ([]column, []row) {
	cols = append(cols[:i:i], cols[i+1:]...)
	for r := range rows {
		rows[r].cells = append(rows[r].cells[:i:i], rows[r].cells[i+1:]...)
	}
	return cols, rows
}

func alertRows(alerts []provider.Alert) ([]column, []row) {
	cols := []column{
		{title: "SEVERITY"}, {title: "RULE", max: 28}, {title: "SUBJECT", min: 12, max: 56, keep: true},
		{title: "SUMMARY", flex: true, min: 20}, {title: "SOURCE", drop: 2}, {title: "SINCE", right: true, drop: 1},
	}
	var rows []row
	seen := map[string]int{}
	for _, al := range alerts {
		h := severityHealth(al.Severity)
		// The same rule can fire twice for one subject, and two rows with one
		// key would send the cursor back to the first on every refresh.
		key := al.Rule + "|" + al.Subject
		if seen[key]++; seen[key] > 1 {
			key = fmt.Sprintf("%s|%d", key, seen[key])
		}
		rows = append(rows, row{
			key: key, health: h, data: al,
			cells: []cell{
				styled(al.Severity.String(), healthStyle(h).Bold(true)), styled(al.Rule, sText),
				styled(al.Subject, sBold), txt(al.Summary), styled(al.Source, sMuted), txt(ago(al.Since)),
			},
		})
	}
	return cols, rows
}

func eventRows(s *provider.Snapshot, ns string, oneNS bool) ([]column, []row) {
	cols := []column{
		{title: "LAST SEEN", right: true}, {title: "TYPE", drop: 3}, {title: "NAMESPACE", max: 18}, {title: "REASON", max: 22},
		{title: "OBJECT", max: 44, keep: true}, {title: "COUNT", right: true, drop: 2}, {title: "MESSAGE", flex: true, min: 20},
	}
	var rows []row
	for _, e := range s.Events {
		if ns != "" && e.Namespace != ns {
			continue
		}
		// Don't use the position as the key, or every new event would move the
		// cursor to another row.
		key := e.UID
		if key == "" {
			key = e.Namespace + "/" + e.Object() + "/" + e.Reason
		}
		h := provider.HealthOK
		st := sMuted
		if e.Type == "Warning" {
			h, st = provider.HealthWarning, sWarn
		}
		rows = append(rows, row{
			key: key, health: h, data: e,
			cells: []cell{
				txt(ago(e.Last)), styled(e.Type, st), styled(e.Namespace, sMuted), styled(e.Reason, sBold),
				txt(e.Object()), txt(fmt.Sprint(e.Count)), txt(e.Message),
			},
		})
	}
	if oneNS {
		cols, rows = withoutColumn(cols, rows, 2)
	}
	return cols, rows
}

func forwardRows(fs []*provider.Forward) ([]column, []row) {
	cols := []column{
		{title: "ID", right: true}, {title: "LOCAL", min: 16}, {title: "TARGET", max: 48, keep: true}, {title: "POD", max: 48},
		{title: "REMOTE", right: true}, {title: "CONTEXT", flex: true, drop: 2}, {title: "AGE", right: true, drop: 1},
	}
	var rows []row
	for _, f := range fs {
		h := provider.HealthOK
		if !f.Active() {
			h = provider.HealthDown
		}
		rows = append(rows, row{
			key: fmt.Sprint(f.ID), health: h, data: f,
			cells: []cell{
				txt(fmt.Sprint(f.ID)), styled(f.Address(), sCyan.Bold(true)),
				txt(strings.ToLower(f.Target.Res.Kind) + "/" + f.Target.Namespace + "/" + f.Target.Name),
				styled(f.Pod.Name, sMuted), txt(fmt.Sprint(f.Remote)), styled(f.Context, sMuted), txt(ago(f.Started)),
			},
		})
	}
	return cols, rows
}

// podCounts tallies pod health on a node, for the orbit panel.
func podCounts(pods []provider.Pod, node string) (ok, warn, down int) {
	for _, p := range pods {
		if node != "" && p.Node != node {
			continue
		}
		switch p.Health {
		case provider.HealthDown:
			down++
		case provider.HealthWarning:
			warn++
		default:
			ok++
		}
	}
	return
}

func healthTally(ok, warn, down int) string {
	parts := []string{sOK.Render(fmt.Sprintf("%s %d", glyphOK, ok))}
	if warn > 0 {
		parts = append(parts, sWarn.Render(fmt.Sprintf("%s %d", glyphWarn, warn)))
	}
	if down > 0 {
		parts = append(parts, sDown.Render(fmt.Sprintf("%s %d", glyphDown, down)))
	}
	return strings.Join(parts, "  ")
}
