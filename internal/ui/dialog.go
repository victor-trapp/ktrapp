package ui

import (
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// dialog is a confirmation. Only "y" confirms, because enter is too easy to hit
// by accident. When typed is set the user has to type that text instead. That
// is for protected contexts, and for anything that takes more with it than its
// own row, like shutting down a VM that is a Kubernetes node.
type dialog struct {
	title  string
	lines  []string
	note   string
	danger bool
	typed  string
	why    string // why typing is required, shown above the field
	badge  string // short label for why, e.g. PROTECTED
	input  []rune
	onYes  func() tea.Cmd
}

func (d *dialog) handle(a *App, k tea.KeyMsg) tea.Cmd {
	key := k.String()
	if d.typed != "" {
		switch key {
		case "esc":
			a.dialog = nil
			return a.flashInfo("cancelled")
		case "enter":
			if string(d.input) == d.typed {
				a.dialog = nil
				return d.onYes()
			}
			return a.flashWarn("that does not match; type the name exactly, or esc to cancel")
		case "backspace":
			if len(d.input) > 0 {
				d.input = d.input[:len(d.input)-1]
			}
		case "ctrl+u":
			d.input = nil
		default:
			if k.Type == tea.KeyRunes {
				for _, r := range k.Runes {
					if unicode.IsPrint(r) && len(d.input) < 253 {
						d.input = append(d.input, r)
					}
				}
			}
		}
		return nil
	}

	a.dialog = nil
	if key == "y" || key == "Y" {
		return d.onYes()
	}
	return a.flashInfo("cancelled")
}

func (d *dialog) render(width, height int) []string {
	w := min(72, max(40, width-8))
	inner := w - 4

	border := colAccent
	if d.danger {
		border = colDown
	}
	titleStyle := lipgloss.NewStyle().Foreground(border).Bold(true)

	var body []string
	body = append(body, titleStyle.Render(truncate(d.title, inner)), "")
	for _, l := range d.lines {
		body = append(body, truncate(l, inner))
	}
	if d.note != "" {
		body = append(body, "")
		for _, l := range wrap(d.note, inner) {
			body = append(body, sMuted.Render(l))
		}
	}
	body = append(body, "")
	if d.typed != "" {
		if d.why != "" {
			badge := sBadgeDanger.Render(d.badge)
			body = append(body, badge+" "+sMuted.Render(truncate(d.why, inner-lipgloss.Width(badge)-1)))
		}
		for _, l := range hardWrap("Type "+d.typed+" to confirm:", inner) { // all of it: it has to be copied
			body = append(body, sBold.Render(l))
		}
		field := string(d.input)
		match := sDown
		if field == d.typed {
			match = sOK
		}
		body = append(body, match.Render("❯ "+tail(field, inner-4))+sAccent.Render("█"))
		body = append(body, "", sKey.Render("enter")+sMuted.Render(" confirm    ")+sKey.Render("esc")+sMuted.Render(" cancel"))
	} else {
		yes := sKey.Render("y")
		if d.danger {
			yes = sDown.Bold(true).Render("y")
		}
		body = append(body, yes+sMuted.Render(" confirm    ")+sKey.Render("any other key")+sMuted.Render(" cancel"))
	}

	// On a short terminal the blank lines go before any of the words do.
	for i := len(body) - 1; i >= 0 && len(body)+2 > height; i-- {
		if body[i] == "" {
			body = append(body[:i], body[i+1:]...)
		}
	}

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(border).
		Padding(0, 1).
		Width(w - 2).
		Render(strings.Join(body, "\n"))
	return strings.Split(box, "\n")
}

// tail is the end of s that fits in width, so you can see what you are typing.
func tail(s string, width int) string {
	if over := lipgloss.Width(s) - width; over > 0 {
		return "…" + ansi.TruncateLeft(s, over+1, "")
	}
	return s
}

// wrap breaks text into lines of at most width columns at spaces.
func wrap(s string, width int) []string {
	var out []string
	for _, para := range strings.Split(s, "\n") {
		line := ""
		for _, word := range strings.Fields(para) {
			switch {
			case line == "":
				line = word
			case lipgloss.Width(line)+1+lipgloss.Width(word) <= width:
				line += " " + word
			default:
				out = append(out, line)
				line = word
			}
		}
		out = append(out, line)
	}
	return out
}
