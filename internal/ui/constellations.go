package ui

import (
	"image"
	"math"
)

// Small sky charts in character cells. The charts keep their relative star
// positions, but move independently to fit the available sky.
type constellation struct {
	anchor image.Point // preferred centre as percentages of the canvas
	stars  []image.Point
	links  [][2]int
}

var charts = []constellation{
	{ // Cassiopeia
		image.Pt(12, 7),
		[]image.Point{{0, 0}, {4, 3}, {8, 1}, {12, 3}, {16, 0}},
		[][2]int{{0, 1}, {1, 2}, {2, 3}, {3, 4}},
	},
	{ // The Big Dipper in Ursa Major
		image.Pt(44, 43),
		[]image.Point{{0, 1}, {5, 0}, {9, 1}, {13, 2}, {21, 1}, {20, 4}, {15, 5}},
		[][2]int{{0, 1}, {1, 2}, {2, 3}, {3, 4}, {4, 5}, {5, 6}, {6, 3}},
	},
	{ // Orion, with the three belt stars between the shoulders and feet
		image.Pt(21, 77),
		[]image.Point{{0, 0}, {9, 1}, {7, 4}, {5, 5}, {3, 6}, {1, 9}, {10, 10}},
		[][2]int{{0, 1}, {1, 2}, {2, 3}, {3, 4}, {4, 0}, {4, 5}, {5, 6}, {6, 2}},
	},
	{ // Crux, the Southern Cross
		image.Pt(83, 64),
		[]image.Point{{5, 0}, {0, 2}, {8, 3}, {2, 6}},
		[][2]int{{0, 3}, {1, 2}},
	},
	{ // Lyra, Vega beside the parallelogram
		image.Pt(43, 8),
		[]image.Point{{0, 1}, {4, 0}, {5, 2}, {11, 2}, {13, 5}, {7, 5}},
		[][2]int{{0, 1}, {1, 2}, {2, 0}, {2, 3}, {3, 4}, {4, 5}, {5, 2}},
	},
}

// Reserve the whole orbit of each moon and room for labels and selection
// marks. A chart should never jump when a planet turns or focus changes.
func drawConstellations(c *canvas, sun placed, planets []placed) {
	var reserved []image.Rectangle
	for _, p := range planets {
		rx := int(math.Ceil(p.r*max(1, p.w.ring))) + 3
		x, y := int(p.x), p.labelRow
		if p.moons.total > 0 {
			rx += 2
		}
		reserved = append(reserved,
			image.Rect(x-rx, int((p.y-p.r)/c.aspect)-1, x+rx+1, y+1),
			image.Rect(x-8, y, x+9, y+2))
	}
	limit := min(len(charts), 1+c.w*c.h/970)
	count := 0
	for _, chart := range charts {
		if c.h < 30 {
			// Compress the charts for short windows without moving the
			// endpoints of their links independently.
			scaled := make([]image.Point, len(chart.stars))
			for i, s := range chart.stars {
				scaled[i] = image.Pt((2*s.X+1)/3, (2*s.Y+1)/3)
			}
			chart.stars = scaled
		}
		var w, h int
		for _, s := range chart.stars {
			w = max(w, s.X+1)
			h = max(h, s.Y+1)
		}
		target := image.Pt(c.w*chart.anchor.X/100-w/2, c.h*chart.anchor.Y/100-h/2)
		var best image.Rectangle
		score := math.MaxInt
		for y := 0; y+h <= c.h; y++ {
			for x := 1; x+w < c.w; x++ {
				dx, dy := x-target.X, 2*(y-target.Y)
				if dx*dx+dy*dy >= score {
					continue
				}
				// Test the nearest point of the rectangle against the Sun.
				sx := float64(x) - sun.x
				sy := max(0, c.aspect*float64(y)-sun.y, sun.y-c.aspect*float64(y+h))
				if math.Hypot(sx, sy) < sun.r+2 || (x < 11 && y+h >= int((sun.y+sun.r)/c.aspect)) {
					continue
				}
				box := image.Rect(x, y, x+w, y+h)
				if overlapsAny(box, reserved) {
					continue
				}
				score, best = dx*dx+dy*dy, box
			}
		}
		if best.Empty() {
			continue
		}
		chart.draw(c, best.Min)
		reserved = append(reserved, best.Inset(-4))
		count++
		if count >= limit {
			break
		}
	}
}

func overlapsAny(box image.Rectangle, reserved []image.Rectangle) bool {
	for _, r := range reserved {
		if box.Overlaps(r) {
			return true
		}
	}
	return false
}

// Trace dim links on a 2x4 Braille grid. The stars themselves sit above
// the links and orbital tracks, below all planets and text.
func (chart constellation) draw(c *canvas, origin image.Point) {
	lines := make(map[image.Point]rune)
	for _, link := range chart.links {
		a, b := chart.stars[link[0]], chart.stars[link[1]]
		dx, dy := (b.X-a.X)*2, (b.Y-a.Y)*4
		steps := int(max(math.Abs(float64(dx)), math.Abs(float64(dy))))
		for i := 1; i < steps; i++ {
			x := a.X*2 + int(math.Round(float64(dx*i)/float64(steps)))
			y := a.Y*4 + 2 + int(math.Round(float64(dy*i)/float64(steps)))
			cell := origin.Add(image.Pt(x/2, y/4))
			lines[cell] |= [4][2]rune{{1, 8}, {2, 16}, {4, 32}, {64, 128}}[y%4][x%2]
		}
	}
	for pt, bits := range lines {
		c.set(pt.X, pt.Y, string(0x2800+bits), sOrbit, 2)
	}
	for i, s := range chart.stars {
		pt := origin.Add(s)
		glyph, st := "✦", sMuted
		if i == 0 {
			st = sCyan
		} else if i%3 == 0 {
			glyph, st = "✧", sAccent
		}
		c.set(pt.X, pt.Y, glyph, st, 3)
	}
}
