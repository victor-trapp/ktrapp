package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// The screen, top to bottom:
//
//	header   the planet, where you are, state, load and alerts
//	nav      the seven views, with a line under the current one
//	body     the view
//	status   position in the view, the last message, or a prompt
//	keys     what can be pressed

const (
	minWidth  = 72
	minHeight = 16

	navRows    = 2
	footerRows = 2
)

// headerRows is five when there is height for it and two when there isn't.
func (a *App) headerRows() int {
	if a.height >= 24 {
		return portraitRows
	}
	return 2
}

// air is the number of blank lines above the header, between it and the nav,
// and above the status line. Short terminals get none.
func (a *App) air() (top, middle, bottom int) {
	switch {
	case a.height >= 30:
		return 1, 1, 1
	case a.height >= 26:
		return 1, 0, 1
	}
	return 0, 0, 0
}

// bodyTop is the row the view starts on.
func (a *App) bodyTop() int {
	top, middle, _ := a.air()
	return top + a.headerRows() + middle + navRows
}

// bodyHeight is the number of lines a view has to itself.
func (a *App) bodyHeight() int {
	_, _, bottom := a.air()
	return max(1, a.height-a.bodyTop()-bottom-footerRows)
}

func (a *App) View() string {
	if a.width == 0 {
		return ""
	}
	if a.width < minWidth || a.height < minHeight {
		return sMuted.Render(fmt.Sprintf("\n  ktrapp needs at least %dx%d; this terminal is %dx%d\n", minWidth, minHeight, a.width, a.height))
	}

	top, middle, bottom := a.air()
	lines := make([]string, top, a.height)
	lines = append(lines, a.header()...)
	lines = append(lines, make([]string, middle)...)
	lines = append(lines, a.nav()...)
	lines = append(lines, a.body()...)
	lines = append(lines, make([]string, bottom)...)
	lines = append(lines, a.status(), a.keys())

	if a.dialog != nil {
		lines = overlay(lines, a.dialog.render(a.width, a.height), a.width)
	}
	if !a.cellKnown && dotScale(1, 1) == imageScale {
		lines[0] = askCell + lines[0]
	}
	return strings.Join(lines, "\n")
}

// body draws the view with a column of space on either side.
func (a *App) body() []string {
	w, h := a.width-2, a.bodyHeight()
	var content []string
	if a.help {
		content = a.helpBody(w, h)
	} else {
		content = strings.Split(a.top().Render(a, w, h), "\n")
		if _, ok := a.top().(*listView); ok {
			content = a.sky(content, w, h)
		}
	}
	out := make([]string, h)
	for i := range out {
		if i < len(content) {
			out[i] = " " + truncate(content[i], w)
		}
	}
	return out
}

// sky fills the empty rows under a short list with a few faint stars.
func (a *App) sky(body []string, width, height int) []string {
	const clear = 2 // rows of nothing between the list and the first star
	rows := height - len(body) - clear
	if rows < 3 {
		return body
	}
	c := newCanvas(width, rows)
	starfield(c, a.frame)
	return append(append(body, make([]string, clear)...), c.render()...)
}

// spread puts left and right at the two ends of a line. When both do not fit,
// left is the one that is cut.
func spread(left, right string, width int) string {
	rw := lipgloss.Width(right)
	if rw == 0 {
		return truncate(left, width)
	}
	if rw+2 > width {
		return truncate(right, width)
	}
	return fit(left, width-rw-2) + "  " + right
}

// overlay places a box over the centre of the screen. The edges stay visible,
// so you can still see which context and view it belongs to.
func overlay(base, box []string, width int) []string {
	bw := 0
	for _, l := range box {
		bw = max(bw, lipgloss.Width(l))
	}
	x := max(0, (width-bw)/2)
	y := max(0, (len(base)-len(box))/2)
	out := append([]string(nil), base...)
	for i, l := range box {
		row := y + i
		if row >= len(out) {
			break
		}
		left := ansi.Truncate(out[row], x, "")
		left = pad(left, x)
		right := ansi.TruncateLeft(out[row], x+bw, "")
		out[row] = left + "\x1b[0m" + pad(l, bw) + "\x1b[0m" + right
	}
	return out
}
