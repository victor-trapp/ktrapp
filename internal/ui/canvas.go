package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// canvas is a grid of single-width cells. Every write has a priority and never
// overwrites a higher one, so drawing order does not matter.
type canvas struct {
	w, h   int
	aspect float64 // of a cell, height over width; square units per row
	cells  [][]canvasCell
	upload string
}

type canvasCell struct {
	s     string
	style lipgloss.Style
	seq   string // a ready colour sequence (planet pixels); used instead of style
	key   string // cheap identity of the style, for batching runs
	prio  int
}

func newCanvas(w, h int) *canvas {
	c := &canvas{w: w, h: h, aspect: blockAspect, cells: make([][]canvasCell, h)}
	for y := range c.cells {
		c.cells[y] = make([]canvasCell, w)
	}
	return c
}

func (c *canvas) put(x, y int, cell canvasCell) {
	if x < 0 || y < 0 || x >= c.w || y >= c.h || c.cells[y][x].prio > cell.prio {
		return
	}
	c.cells[y][x] = cell
}

func (c *canvas) set(x, y int, s string, st lipgloss.Style, prio int) {
	c.put(x, y, canvasCell{s: s, style: st, key: styleKey(st), prio: prio})
}

// text writes a label, one cell per rune.
func (c *canvas) text(x, y int, s string, st lipgloss.Style, prio int) {
	for i, ch := range []rune(s) {
		c.set(x+i, y, string(ch), st, prio)
	}
}

// pixels lays a pixel grid of the same width over the canvas.
func (c *canvas) pixels(p *pixels, id, prio int) {
	if p.cells == nil {
		p.encode(id)
	}
	c.upload = p.upload
	for _, cell := range p.cells {
		c.put(cell.x, cell.y, canvasCell{s: cell.glyph, seq: cell.seq, key: "px" + cell.seq, prio: prio})
	}
}

func (c *canvas) render() []string {
	out := make([]string, c.h)
	for y, row := range c.cells {
		var b, run strings.Builder
		cur := canvasCell{}
		flush := func() {
			switch {
			case run.Len() == 0:
				return
			case cur.s == "" || (cur.seq == "" && strings.HasPrefix(cur.key, "px")):
				b.WriteString(run.String())
			case cur.seq != "":
				b.WriteString("\x1b[" + cur.seq + "m" + run.String() + "\x1b[0m")
			default:
				b.WriteString(cur.style.Render(run.String()))
			}
			run.Reset()
		}
		for _, cell := range row {
			if (cell.s == "") != (cur.s == "") || cell.key != cur.key {
				flush()
				cur = cell
			}
			if cell.s == "" {
				run.WriteByte(' ')
			} else {
				run.WriteString(cell.s)
			}
		}
		flush()
		out[y] = b.String()
	}
	if c.upload != "" {
		out[0] = c.upload + out[0]
	}
	return out
}

// styleKey identifies a style by the only properties the canvas varies.
func styleKey(st lipgloss.Style) string {
	return fmt.Sprint(st.GetForeground(), st.GetBackground(), st.GetBold())
}

// hash gives each cell a stable pseudo-random value.
func hash(x, y int) uint32 {
	h := uint32(x)*374761393 + uint32(y)*668265263
	h = (h ^ (h >> 13)) * 1274126177
	return h ^ (h >> 16)
}

// The faintest stars are most numerous. Vary brightness without changing
// positions when the view refreshes.
func starfield(c *canvas, frame int) {
	for y := 0; y < c.h; y++ {
		for x := 0; x < c.w; x++ {
			h := hash(x, y)
			if h%24 != 0 {
				continue
			}
			glyph, st := "·", sFaint
			if h%96 == 0 {
				glyph, st = "⋆", sOrbit
			}
			if h%432 == 0 {
				glyph, st = "✧", sMuted
			}
			if (int(h>>8)+frame/4)%13 == 0 {
				st = sMuted
			}
			c.set(x, y, glyph, st, 0)
		}
	}
}
