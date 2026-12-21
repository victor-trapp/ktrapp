package ui

type helpSection struct {
	title string
	keys  []hint
}

func (a *App) helpSections() []helpSection {
	here := helpSection{title: "Here: " + a.top().Heading(a).title}
	for _, h := range a.top().Hints(a) {
		if !(a.opt.ReadOnly && h.danger) {
			here.keys = append(here.keys, h)
		}
	}
	return []helpSection{
		here,
		{"Getting around", []hint{
			{key: "1 - 7", label: "go to a view"}, {key: "tab", label: "next view; shift+tab goes back"},
			{key: "enter", label: "open what is selected"}, {key: "esc", label: "back, or clear the filter"},
			{key: "↑ ↓  j k", label: "move (j opens the VM journal)"}, {key: "pgup pgdn", label: "a page at a time"}, {key: "g G", label: "first, last"},
			{key: "q", label: "back; quits from the first view"},
		}},
		{"Finding things", []hint{
			{key: "/", label: "filter a list, search a text"}, {key: "/ !text", label: "everything without that text"},
			{key: "n N", label: "next, previous match"}, {key: "o O", label: "sort by next column, reverse"},
			{key: "ctrl+r", label: "read everything again"},
		}},
		{"Go to", []hint{
			{key: ":deploy", label: "any kind, CRDs too"}, {key: ":hr flux-system", label: "the same in one namespace"},
			{key: ":ns name", label: "only one namespace; :ns all for all"}, {key: ":ctx name", label: "another cluster"},
			{key: ":pf", label: "open port-forwards"}, {key: ":q", label: "quit"},
		}},
		{"Pods and workloads", []hint{
			{key: "l p", label: "logs, of the previous run"}, {key: "d y", label: "describe, YAML"},
			{key: "s", label: "shell in a pod, scale a workload", danger: true}, {key: "F", label: "port-forward to 127.0.0.1", danger: true},
			{key: "r", label: "rollout restart", danger: true}, {key: "e", label: "edit with kubectl", danger: true},
			{key: "ctrl+d", label: "delete", danger: true}, {key: "ctrl+k", label: "kill a pod, no grace period", danger: true},
		}},
		{"Virtual machines", []hint{
			{key: "s", label: "shell, over ssh", danger: true}, {key: vmJournalKey, label: "journal, ctrl+c is back"},
			{key: "t", label: "htop, or top", danger: true},
			{key: "U", label: "start"}, {key: "D", label: "shut down", danger: true}, {key: "R", label: "reboot", danger: true},
			{key: "D R", label: "on a node: drain it first"},
		}},
		{"Nodes", []hint{
			{key: "enter", label: "the pods on it"}, {key: "c", label: "cordon, or uncordon", danger: true},
		}},
		{"Logs and text", []hint{
			{key: "f", label: "follow the newest line"}, {key: "w", label: "wrap long lines"}, {key: "t", label: "timestamps"},
			{key: "c", label: "next container"}, {key: "x", label: "show or hide secret values"},
		}},
		{"What the signs mean", []hint{
			{key: glyphOK, label: "fine"}, {key: glyphWarn, label: "needs a look"}, {key: glyphDown, label: "failing"},
			{key: glyphUnknown, label: "off, or nothing to report"}, {key: "moons", label: "what is wrong on that planet"},
			{key: "space", label: "stop or start the planets"},
		}},
		{"Before anything changes", []hint{
			{key: "y", label: "is the only key that confirms"}, {key: "name", label: "typed out when more is at stake"},
			{key: "--readonly", label: "turns off all that is in red"},
		}},
	}
}

// helpBody lays the sections out in as many columns as fit, each section in
// whichever column is shortest, and scrolls.
func (a *App) helpBody(width, height int) []string {
	const colW = 50
	cols := make([][]string, max(1, min(3, (width-2)/colW)))
	w := (width - 2) / len(cols)
	const keyW = 16
	for _, s := range a.helpSections() {
		if len(s.keys) == 0 {
			continue
		}
		c := 0
		for i := range cols {
			if len(cols[i]) < len(cols[c]) {
				c = i
			}
		}
		cols[c] = append(cols[c], "", a.world().style().Bold(true).Render(s.title))
		for _, h := range s.keys {
			ks := sKey
			if h.danger {
				ks = sDown.Bold(true)
			}
			cols[c] = append(cols[c], pad(ks.Render(h.key), keyW)+sText.Render(h.label))
		}
	}

	rows := 0
	for _, c := range cols {
		rows = max(rows, len(c))
	}
	a.helpOff = max(0, min(a.helpOff, rows-height))
	var out []string
	for i := a.helpOff; i < min(rows, a.helpOff+height); i++ {
		line := " "
		for _, c := range cols {
			cell := ""
			if i < len(c) {
				cell = c[i]
			}
			line += fit(cell, w-2) + "  "
		}
		out = append(out, line)
	}
	if more := rows - a.helpOff - height; more > 0 && len(out) > 0 {
		out[len(out)-1] = " " + sMuted.Render("↓ "+plural(more+1, "more line", "more lines"))
	}
	return out
}

func (a *App) helpKey(key string) {
	page := max(1, a.bodyHeight()-2)
	switch key {
	case "esc", "?", "q", "enter":
		a.help = false
	case "down", "j":
		a.helpOff++
	case "up", "k":
		a.helpOff--
	case "pgdown", "ctrl+f", " ":
		a.helpOff += page
	case "pgup", "ctrl+b":
		a.helpOff -= page
	case "g", "home":
		a.helpOff = 0
	case "G", "end":
		a.helpOff = 1 << 20 // helpBody stops it at the end
	}
}
