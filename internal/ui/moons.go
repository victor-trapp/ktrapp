package ui

import "math"

const (
	moonGap    = 3.5 // distance from the planet's edge to the moon's centre
	moonRadius = 1.15
)

// Show the most severe problems first. Alerts and events are themselves
// problems, so only their critical entries get moons.
type moonSet struct{ down, total int }

func (c census) moons(kind string) moonSet {
	total := c.down + c.warn
	if kind == "alerts" || kind == "events" {
		total = c.down
	}
	return moonSet{min(c.down, 5), min(total, 5)}
}

func (m moonSet) paint(px *pixels, i int, x, y, r float64) {
	col := hexRGB(0xffc777)
	if i < m.down {
		col = hexRGB(0xff5f6d)
	}
	moon := world{moon: true, surface: func(_, _ float64) rgb { return col }}
	px.paint(&moon, x, y, r, 0)
}

// Keep moons outside the disc and rings. If a label or the edge of the
// screen blocks the orbit, look alternately clockwise and anticlockwise.
func (p placed) drawMoons(px *pixels, c *canvas, phase float64) {
	radius := moonRadius
	if p.r < 4 {
		radius = 0.8
	}
	rx, ry := p.r*max(1, p.w.ring)+moonGap, p.r+moonGap
	const steps = 48
	for i := 0; i < p.moons.total; i++ {
		angle := phase + 2*math.Pi*float64(i)/float64(p.moons.total)
		for step := 0; step < steps; step++ {
			offset := (step + 1) / 2
			if step%2 == 0 {
				offset = -offset
			}
			sin, cos := math.Sincos(angle + float64(offset)*2*math.Pi/steps)
			x, y := p.x+rx*cos, p.y+ry*sin
			if px.scale == textScale {
				// Keep each tiny sprite the same shape at every angle.
				x = (math.Floor(x*2) + 0.5) / 2
				if radius < 1 {
					y = math.Round(y)
				} else {
					y = math.Floor(y) + 0.5
				}
			}
			if px.moonFits(c, x, y, radius) {
				p.moons.paint(px, i, x, y, radius)
				break
			}
		}
	}
}

func (p *pixels) moonFits(c *canvas, x, y, r float64) bool {
	if x < r || y < r || x+r > float64(c.w) || y+r > c.aspect*float64(c.h) {
		return false
	}
	for row := int((y - r) / c.aspect); row <= int((y+r)/c.aspect) && row < c.h; row++ {
		for col := int(x - r); col <= int(x+r) && col < c.w; col++ {
			if c.cells[row][col].prio >= 6 {
				return false
			}
		}
	}
	// Leave a visible sliver of sky between adjacent sprites.
	margin := r + 0.65
	sx, sy := float64(p.scale), float64(p.stepY)
	for j := int((y - margin) * sy); j <= int((y+margin)*sy); j++ {
		for i := int((x - margin) * sx); i <= int((x+margin)*sx); i++ {
			if p.img.RGBAAt(i, j).A != 0 && math.Hypot((float64(i)+0.5)/sx-x, (float64(j)+0.5)/sy-y) < margin {
				return false
			}
		}
	}
	return true
}
