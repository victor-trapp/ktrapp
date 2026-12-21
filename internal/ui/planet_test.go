package ui

import (
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/muesli/termenv"
)

func TestPlanetResolution(t *testing.T) {
	t.Setenv("KTRAPP_GRAPHICS", "")
	t.Setenv("TERM", "xterm-kitty")
	t.Setenv("TMUX", "")
	t.Setenv("STY", "")
	t.Setenv("NO_COLOR", "")
	if dotScale(100, 30) != textScale {
		t.Fatal("expected solid blocks by default")
	}
	t.Setenv("KTRAPP_GRAPHICS", "auto")
	if dotScale(100, 30) != 10 || dotScale(500, 30) != 2 {
		t.Fatal("unexpected Kitty resolution or placeholder limit")
	}
	t.Setenv("TMUX", "session")
	if dotScale(100, 30) != 2 {
		t.Fatal("multiplexer should default to text")
	}
	t.Setenv("KTRAPP_GRAPHICS", "kitty")
	r := newRig(t, nil)
	view := r.a.View()
	if !strings.ContainsRune(view, kitty.Placeholder) {
		t.Fatal("no image cells")
	}
	for _, line := range strings.Split(view, "\n") {
		// Bubble Tea measures and truncates every line before writing it.
		if lipgloss.Width(line) > 140 || ansi.Truncate(line, 140, "") != line {
			t.Fatal("image changed terminal layout")
		}
	}
	// 140 columns minus margins, divider and panel. Each cell is 10x20 until
	// the terminal says otherwise.
	images := placements(t, view)
	if len(images) != 2 || images[0].size != image.Pt(100, 100) || images[1].size != image.Pt(910, 20*r.a.bodyHeight()) {
		t.Fatalf("unexpected planet dimensions %v", images)
	}
	t.Setenv("KTRAPP_GRAPHICS", "text")
	fallback := r.a.View()
	if strings.Contains(fallback, "\x1b_G") || strings.Contains(fallback, askCell) || strings.ContainsRune(fallback, kitty.Placeholder) {
		t.Fatal("graphics escaped into text mode")
	}
	for _, name := range solarOrder {
		if !strings.Contains(ansi.Strip(view), name) || !strings.Contains(ansi.Strip(fallback), name) {
			t.Errorf("missing label %s", name)
		}
	}
}

// placement is an image in pixels and the box of cells it goes in.
type placement struct{ size, cells image.Point }

func placements(t *testing.T, view string) []placement {
	t.Helper()
	var out []placement
	for _, line := range strings.Split(view, "\n") {
		if !strings.Contains(line, "\x1b_G") {
			continue
		}
		var p placement
		var data strings.Builder
		for _, chunk := range strings.Split(line, "\x1b_G")[1:] {
			options, payload, _ := strings.Cut(chunk, ";")
			for _, o := range strings.Split(options, ",") {
				fmt.Sscanf(o, "c=%d", &p.cells.X)
				fmt.Sscanf(o, "r=%d", &p.cells.Y)
			}
			payload, _, _ = strings.Cut(payload, "\x1b\\")
			data.WriteString(payload)
		}
		img, err := png.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(data.String())))
		if err != nil {
			t.Fatal(err)
		}
		p.size = img.Bounds().Size()
		out = append(out, p)
	}
	return out
}

// The terminal keeps an image's proportions and centres it in its cells. If
// they don't match, planets slide off the cells that show them.
func TestImageFitsCells(t *testing.T) {
	t.Setenv("KTRAPP_GRAPHICS", "kitty")
	for _, cell := range []image.Point{{17, 41}, {10, 20}, {9, 16}, {8, 23}} {
		r := newRig(t, nil)
		if !strings.Contains(r.a.View(), askCell) {
			t.Fatal("never asked for the size of a cell")
		}
		r.send([]byte(fmt.Sprintf("\x1b[6;%d;%dt", cell.Y, cell.X)))
		view := r.a.View()
		if strings.Contains(view, askCell) {
			t.Fatal("still asking after the answer")
		}
		images := placements(t, view)
		if len(images) != 2 {
			t.Fatalf("expected the portrait and the system, got %v", images)
		}
		for _, p := range images {
			box := image.Pt(p.cells.X*cell.X, p.cells.Y*cell.Y)
			sx, sy := float64(box.X)/float64(p.size.X), float64(box.Y)/float64(p.size.Y)
			fit := min(sx, sy)
			gapX, gapY := float64(box.X)-fit*float64(p.size.X), float64(box.Y)-fit*float64(p.size.Y)
			if max(gapX, gapY) > fit { // one image pixel, for rounding
				t.Errorf("cell %v: image %v leaves %.1f by %.1f pixels empty in %v", cell, p.size, gapX, gapY, box)
			}
		}
		r.send(tea.WindowSizeMsg{Width: 140, Height: 40})
		if !strings.Contains(r.a.View(), askCell) {
			t.Fatal("a resize can change the font, so it should ask again")
		}
	}
}

func TestCellReply(t *testing.T) {
	for _, bad := range []tea.Msg{nil, "text", []byte("\x1b[6;0;0t"), []byte("\x1b[6;900;10t"), []byte("\x1b[4;41;17t"), []byte("\x1b[6;41"), frameMsg{}} {
		if aspect, ok := cellReply(bad); ok {
			t.Errorf("%q read as %v", bad, aspect)
		}
	}
	// Through Bubble Tea, because the type it uses isn't exported.
	got := &replyModel{}
	if _, err := tea.NewProgram(got, tea.WithInput(strings.NewReader("\x1b[6;41;17t")), tea.WithOutput(io.Discard)).Run(); err != nil {
		t.Fatal(err)
	}
	if got.aspect != 41.0/17 {
		t.Fatalf("reply was lost: %v", got.aspect)
	}
}

type replyModel struct{ aspect float64 }

func (m *replyModel) Init() tea.Cmd {
	return tea.Tick(5*time.Second, func(time.Time) tea.Msg { return tea.Quit() })
}
func (m *replyModel) View() string { return "" }
func (m *replyModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if aspect, ok := cellReply(msg); ok {
		m.aspect = aspect
		return m, tea.Quit
	}
	return m, nil
}

func TestPlanetEdges(t *testing.T) {
	p := newPixels(1, 1, textScale, blockAspect)
	for mask := 0; mask < 15; mask++ {
		for i := range 4 {
			c := color.RGBA{}
			if mask&(1<<i) != 0 {
				c = color.RGBA{255, 150, 50, 255}
			}
			p.img.SetRGBA(i%2, i/2, c)
		}
		g, seq := p.textCell(0, 0)
		if g != quadrants[mask] || strings.Contains(seq, "48;") {
			t.Fatalf("edge mask %d: %q %q", mask, g, seq)
		}
	}
	for _, scale := range []int{textScale, imageScale} {
		for _, world := range worlds {
			p := newPixels(16, 8, scale, blockAspect)
			p.paint(world, 8, 8, 6.7, 0)
			for i := 3; i < len(p.img.Pix); i += 4 {
				if a := p.img.Pix[i]; a != 0 && a != 255 {
					t.Fatalf("%s has partial pixel opacity %d", world.planet, a)
				}
			}
		}
	}
}

func TestConstellationsFitSky(t *testing.T) {
	v := newSolar()
	for _, size := range []image.Point{{78, 15}, {81, 28}, {129, 43}} {
		c := newCanvas(size.X, size.Y)
		sun, planets, _ := v.layout(c.w, c.h, c.aspect)
		drawConstellations(c, sun, planets)
		n := 0
		for _, row := range c.cells {
			for _, cell := range row {
				if cell.prio == 3 {
					n++
				}
			}
		}
		if n == 0 || size.X == 129 && n != 29 {
			t.Errorf("sky %v has %d constellation stars", size, n)
		}
	}
}

func TestSpriteContrast(t *testing.T) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	p := newPixels(1, 1, textScale, blockAspect)
	for y := range 2 {
		c := color.RGBA{255, 205, 50, 255}
		if y == 1 {
			c = color.RGBA{51, 24, 66, 255}
		}
		for x := range 2 {
			p.img.SetRGBA(x, y, c)
		}
	}
	if glyph, seq := p.textCell(0, 0); glyph != "▀" || !strings.Contains(seq, "48;2;") {
		t.Fatalf("lost the two-colour pixel boundary: %q %q", glyph, seq)
	}
}

func TestAlertMoons(t *testing.T) {
	status := census{down: 2, warn: 4}
	for _, kind := range []string{"system", "pods", "vms", "alerts", "events"} {
		want := moonSet{2, 5}
		if kind == "alerts" || kind == "events" {
			want.total = 2
		}
		if got := status.moons(kind); got != want {
			t.Errorf("%s: got %v want %v", kind, got, want)
		}
	}
}

// A full turn should always leave a clear gap, even at the poles.
func TestMoonClearance(t *testing.T) {
	for _, kind := range []string{"pods", "nodes"} {
		p := placed{name: kind, w: worldOf(kind), r: 7, x: 24, y: 16, moons: moonSet{2, 5}}
		c := newCanvas(48, 16)
		for step := range 24 {
			px := newPixels(48, 16, textScale, blockAspect)
			px.paint(p.w, p.x, p.y, p.r, 0)
			before := append([]byte(nil), px.img.Pix...)
			p.drawMoons(px, c, float64(step)*math.Pi/12)
			added := 0
			for i := 3; i < len(before); i += 4 {
				if before[i] == 0 && px.img.Pix[i] != 0 {
					added++
					x, y := (i/4)%px.img.Bounds().Dx(), (i/4)/px.img.Bounds().Dx()
					for dy := -1; dy <= 1; dy++ {
						for dx := -1; dx <= 1; dx++ {
							if before[px.img.PixOffset(x+dx, y+dy)+3] != 0 {
								t.Fatalf("%s moon touches planet at step %d", kind, step)
							}
						}
					}
				}
			}
			if added != 5*11 {
				t.Fatalf("%s at step %d: expected five 11-pixel moons, painted %d pixels", kind, step, added)
			}
		}
	}
}
