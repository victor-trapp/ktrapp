package ui

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

type promptKind int

const (
	promptCommand promptKind = iota
	promptFilter
	promptInput
)

// prompt is the line at the bottom: ":" commands, "/" filters, and typed
// values for scale and port-forward.
type prompt struct {
	kind     promptKind
	label    string
	value    []rune
	target   filterer
	onSubmit func(string) tea.Cmd
	stem     string // what was typed before the first tab
	sugIdx   int    // how many tabs since
	histIdx  int
}

// maxPromptLen bounds typed input. Nothing ktrapp accepts is longer.
const maxPromptLen = 256

func (a *App) openCommand() {
	a.prompt = &prompt{kind: promptCommand, label: ":", histIdx: len(a.history)}
}

func (a *App) openFilter(f filterer) {
	a.prompt = &prompt{kind: promptFilter, label: "/", target: f, value: []rune(f.Filter())}
}

func (a *App) openInput(label, initial string, submit func(string) tea.Cmd) {
	a.prompt = &prompt{kind: promptInput, label: label + " ", value: []rune(initial), onSubmit: submit}
}

func (p *prompt) handle(a *App, k tea.KeyMsg) tea.Cmd {
	switch k.String() {
	case "esc":
		if p.kind == promptFilter {
			p.target.SetFilter("")
		}
		a.prompt = nil
		return nil
	case "enter":
		a.prompt = nil
		val := strings.TrimSpace(string(p.value))
		switch p.kind {
		case promptCommand:
			if val == "" {
				return nil
			}
			a.history = append(a.history, val)
			if len(a.history) > 50 {
				a.history = a.history[1:]
			}
			return a.runCommandLine(val)
		case promptFilter:
			p.target.SetFilter(val)
			return nil
		default:
			return p.onSubmit(val)
		}
	case "backspace":
		if len(p.value) > 0 {
			p.value = p.value[:len(p.value)-1]
		} else if p.kind != promptInput {
			if p.kind == promptFilter {
				p.target.SetFilter("")
			}
			a.prompt = nil
			return nil
		}
	case "ctrl+u":
		p.value = nil
	case "ctrl+w":
		s := strings.TrimRightFunc(string(p.value), unicode.IsSpace)
		if i := strings.LastIndexFunc(s, unicode.IsSpace); i >= 0 {
			p.value = []rune(s[:i+1])
		} else {
			p.value = nil
		}
	case "tab":
		if p.kind == promptCommand {
			if p.sugIdx == 0 {
				p.stem = string(p.value)
			}
			if s := a.suggestions(p.stem); len(s) > 0 {
				p.value = []rune(s[p.sugIdx%len(s)])
				p.sugIdx++
			}
		}
		return nil
	case "up":
		if p.kind == promptCommand && p.histIdx > 0 {
			p.histIdx--
			p.value = []rune(a.history[p.histIdx])
		}
		return nil
	case "down":
		if p.kind == promptCommand && p.histIdx < len(a.history)-1 {
			p.histIdx++
			p.value = []rune(a.history[p.histIdx])
		}
		return nil
	case " ":
		p.value = append(p.value, ' ')
	default:
		if k.Type == tea.KeyRunes && len(p.value)+len(k.Runes) <= maxPromptLen {
			for _, r := range k.Runes {
				if unicode.IsPrint(r) {
					p.value = append(p.value, r)
				}
			}
		}
	}
	p.sugIdx = 0
	if p.kind == promptFilter {
		p.target.SetFilter(string(p.value))
	}
	return nil
}

// render draws the prompt on one line, with the cursor always in sight.
func (p *prompt) render(a *App, width int) string {
	label := sAccent.Bold(true).Render(p.label)
	if p.kind == promptInput {
		label = sCyan.Render(p.label)
	}
	label = truncate(label, width*2/3)
	val := string(p.value)
	ghost := ""
	if p.kind == promptCommand && val != "" && !strings.Contains(val, " ") {
		if s := a.suggestions(val); len(s) > 0 {
			ghost = strings.TrimPrefix(s[0], val)
		}
	}
	shown := tail(val, width-lipgloss.Width(label)-1)
	return truncate(label+sText.Render(shown)+sAccent.Render("█")+sFaint.Render(ghost), width)
}

// completions lists what tab goes through, the one it is on standing out.
func (p *prompt) completions(a *App, width int) string {
	if p.kind != promptCommand || len(p.value) == 0 {
		return ""
	}
	stem, at := p.stem, p.sugIdx-1
	if p.sugIdx == 0 {
		stem = string(p.value)
	}
	names := a.suggestions(stem)
	if len(names) == 0 {
		return ""
	}
	if at >= 0 {
		at %= len(names)
	}
	out := sKey.Render("tab") + " "
	for i := max(0, at-3); i < len(names); i++ {
		s := "  " + names[i]
		if lipgloss.Width(out)+lipgloss.Width(s) > width {
			break
		}
		st := sMuted
		if i == at {
			st = sText.Bold(true)
		}
		out += st.Render(s)
	}
	return out
}

func (p *prompt) hints() []hint {
	switch p.kind {
	case promptCommand:
		return []hint{{key: "enter", label: "go"}, {key: "tab", label: "complete"}, {key: "↑ ↓", label: "history"}, {key: "esc", label: "cancel"}}
	case promptFilter:
		return []hint{{key: "enter", label: "keep"}, {key: "esc", label: "clear"}, {key: "!text", label: "leave those out"}}
	}
	return []hint{{key: "enter", label: "ok"}, {key: "esc", label: "cancel"}}
}

// builtinCommands are ktrapp's own commands, with aliases.
var builtinCommands = map[string]string{
	"system": "system", "sys": "system", "orbit": "system", "orrery": "system",
	"hosts": "hosts", "host": "hosts", "pve": "hosts", "proxmox": "hosts",
	"vms": "vms", "vm": "vms", "guests": "vms", "qemu": "vms",
	"nodes": "nodes", "node": "nodes", "no": "nodes",
	"pods": "pods", "pod": "pods", "po": "pods",
	"alerts": "alerts", "alert": "alerts", "al": "alerts",
	"events": "events", "event": "events", "ev": "events",
	"ctx": "contexts", "context": "contexts", "contexts": "contexts",
	"ns": "namespaces", "namespace": "namespaces", "namespaces": "namespaces",
	"pf": "forwards", "portforward": "forwards", "portforwards": "forwards", "forwards": "forwards",
	"help": "help", "q": "quit", "quit": "quit", "q!": "quit",
}

// suggestions completes a partial command against built-ins and every
// resource the API server offers, short names included.
func (a *App) suggestions(prefix string) []string {
	prefix = strings.ToLower(prefix)
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if strings.HasPrefix(s, prefix) && !seen[s] && s != prefix {
			seen[s] = true
			out = append(out, s)
		}
	}
	for name := range builtinCommands {
		add(name)
	}
	for _, r := range a.resources {
		add(r.Plural)
		for _, s := range r.ShortNames {
			add(s)
		}
		if r.Group != "" {
			add(r.ID())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) < len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

// runCommandLine executes ":name [arg]".
func (a *App) runCommandLine(line string) tea.Cmd {
	fields := strings.Fields(line)
	name := strings.ToLower(fields[0])
	arg := ""
	if len(fields) > 1 {
		arg = fields[1]
	}

	switch builtinCommands[name] {
	case "quit":
		return a.quit()
	case "help":
		a.help, a.helpOff = true, 0
		return nil
	case "contexts":
		if arg != "" {
			if a.kube == nil {
				return a.flashWarn("kubernetes is not configured")
			}
			return a.switchTo(arg)
		}
	case "namespaces":
		if arg != "" {
			if arg == "all" || arg == "-A" || arg == "*" {
				return a.setScope("")
			}
			return a.setScope(arg)
		}
	}
	// Another namespace moves the whole scope there, because the snapshot
	// behind pods and events only has the current one.
	if scope := a.scoped(); scope != "" && arg != "" && arg != scope {
		v, err := a.viewFor(name, arg)
		if err != nil {
			return a.flashErr(err)
		}
		if l, ok := v.(*listView); ok && l.namespaced() {
			ns := arg
			if ns == "all" {
				ns = ""
			}
			return a.rescope(ns, name)
		}
	}
	return a.resetTo(name, arg)
}

// viewFor builds a root view by name. arg is a namespace for namespaced
// lists, as in ":pods kube-system".
func (a *App) viewFor(name, arg string) (View, error) {
	if arg != "" && arg != "all" && !provider.ValidNamespace(arg) {
		return nil, fmt.Errorf("%q is not a valid namespace name", arg)
	}
	if arg == "all" {
		arg = ""
	}
	key := builtinCommands[strings.ToLower(name)]
	switch key {
	case "system":
		return newSolar(), nil
	case "hosts":
		return newList(listSpec{kind: "hosts", root: "hosts", title: "Proxmox hosts"}), nil
	case "vms":
		return newList(listSpec{kind: "vms", root: "vms", title: "Virtual machines"}), nil
	case "nodes":
		return newList(listSpec{kind: "nodes", root: "nodes", title: "Nodes"}), nil
	case "pods":
		return newList(listSpec{kind: "pods", root: "pods", ns: arg, title: "Pods"}), nil
	case "alerts":
		return newList(listSpec{kind: "alerts", root: "alerts", title: "Alerts"}), nil
	case "events":
		return newList(listSpec{kind: "events", root: "events", ns: arg, title: "Events"}), nil
	case "contexts":
		return newList(listSpec{kind: "contexts", title: "Contexts"}), nil
	case "forwards":
		return newList(listSpec{kind: "forwards", title: "Port-forwards"}), nil
	case "namespaces":
		return newList(listSpec{kind: "generic", res: provider.ResNamespaces, title: "Namespaces"}), nil
	}

	res, ok := a.resolveResource(name)
	if !ok {
		if a.kube == nil {
			return nil, fmt.Errorf("unknown command %q", name)
		}
		return nil, fmt.Errorf("no resource called %q on %s", name, a.contextName())
	}
	ns := arg
	if ns == "" && a.kube != nil {
		ns = a.kube.Namespace()
	}
	if !res.Namespaced {
		ns = ""
	}
	return newList(listSpec{kind: "generic", root: res.ID(), res: res, ns: ns, title: titleFor(res)}), nil
}

// titleFor gives the plural of a resource type with its kind's capitals:
// NetworkPolicies, Ingresses, Endpoints.
func titleFor(r provider.Resource) string {
	kind := strings.ToLower(r.Kind)
	switch {
	case kind == "":
		return r.Plural
	case strings.HasPrefix(r.Plural, kind):
		return r.Kind + r.Plural[len(kind):]
	case strings.HasSuffix(kind, "y") && strings.HasSuffix(r.Plural, "ies"):
		return r.Kind[:len(r.Kind)-1] + "ies"
	}
	return r.Kind
}
