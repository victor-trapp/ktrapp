package ui

import (
	"fmt"
	"math"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Every main view has a planet, drawn from how it really looks so they can be
// told apart by shape as well as colour.
//
// They are painted on a pixel grid. A terminal cell is about twice as tall as
// it is wide, so one cell holds two square pixels: a half block with the upper
// pixel as foreground and the lower one as background.

type rgb struct{ r, g, b float64 } // 0..1

func hexRGB(h uint32) rgb {
	return rgb{float64(h>>16&255) / 255, float64(h>>8&255) / 255, float64(h&255) / 255}
}

func mix(a, b rgb, t float64) rgb {
	t = min(1, max(0, t))
	return rgb{a.r + (b.r-a.r)*t, a.g + (b.g-a.g)*t, a.b + (b.b-a.b)*t}
}

func (c rgb) scale(f float64) rgb { return rgb{min(1, c.r*f), min(1, c.g*f), min(1, c.b*f)} }

// world is the planet of a view and how it looks.
type world struct {
	planet string
	what   string // what the planet stands for in the lab
	icon   string
	color  lipgloss.AdaptiveColor
	size   float64 // diameter relative to Jupiter
	ring   float64 // outer ring radius in planet radii; 0 = no ring
	star   bool    // shines by itself: no day and night side
	spin   float64 // radians per second
	// surface gives the colour at a longitude and latitude, in radians.
	surface func(lon, lat float64) rgb

	portraits map[[2]int]portrait // by width and rows
}

// portrait is a rendered picture of a planet, good until the planet turns.
type portrait struct {
	turn  float64
	lines []string
	w     int
}

func (w *world) style() lipgloss.Style { return lipgloss.NewStyle().Foreground(w.color) }

// worlds maps root views to planets. Anything without its own (a deployment
// list, contexts) is Uranus.
var worlds = map[string]*world{
	"system": {planet: "Sun", what: "the whole lab", icon: "☼", size: 2.4, star: true, spin: 0.05, surface: sunSurface,
		color: lipgloss.AdaptiveColor{Light: "#b15c00", Dark: "#ffc24d"}},
	"events": {planet: "Mercury", what: "cluster events", icon: "☿", size: 0.42, spin: 0.06, surface: mercurySurface,
		color: lipgloss.AdaptiveColor{Light: "#6b625a", Dark: "#b8aca0"}},
	"pods": {planet: "Earth", what: "pods", icon: "⊕", size: 0.68, spin: 0.22, surface: earthSurface,
		color: lipgloss.AdaptiveColor{Light: "#1c6fb5", Dark: "#5fb8ff"}},
	"alerts": {planet: "Mars", what: "alerts", icon: "♂", size: 0.52, spin: 0.2, surface: marsSurface,
		color: lipgloss.AdaptiveColor{Light: "#b0401f", Dark: "#f0714a"}},
	"vms": {planet: "Jupiter", what: "virtual machines", icon: "♃", size: 1, spin: 0.3, surface: jupiterSurface,
		color: lipgloss.AdaptiveColor{Light: "#9c5a2c", Dark: "#e0a878"}},
	"nodes": {planet: "Saturn", what: "kubernetes nodes", icon: "♄", size: 0.74, ring: 2.15, spin: 0.28, surface: saturnSurface,
		color: lipgloss.AdaptiveColor{Light: "#8a6d1f", Dark: "#ecd48a"}},
	"hosts": {planet: "Neptune", what: "proxmox hosts", icon: "♆", size: 0.62, spin: 0.15, surface: neptuneSurface,
		color: lipgloss.AdaptiveColor{Light: "#2b4fc0", Dark: "#7c9cff"}},
	"": {planet: "Uranus", what: "other resources", icon: "♅", size: 0.62, spin: 0.12, surface: uranusSurface,
		color: lipgloss.AdaptiveColor{Light: "#1d7f86", Dark: "#8fe3e6"}},
}

func worldOf(root string) *world {
	if w, ok := worlds[root]; ok {
		return w
	}
	return worlds[""]
}

// --- surfaces ---------------------------------------------------------------

// noise is smooth value noise, 0..1. x wraps every `wrap` cells so there is no
// seam where the longitude comes round.
func noise(x, y float64, wrap int, seed uint32) float64 {
	x0, y0 := math.Floor(x), math.Floor(y)
	fx, fy := x-x0, y-y0
	fx, fy = fx*fx*(3-2*fx), fy*fy*(3-2*fy)
	at := func(ix, iy int) float64 {
		ix = ((ix % wrap) + wrap) % wrap
		return float64(hash(ix+int(seed)*57, iy+int(seed)*131)%1024) / 1023
	}
	ix, iy := int(x0), int(y0)
	top := at(ix, iy)*(1-fx) + at(ix+1, iy)*fx
	bot := at(ix, iy+1)*(1-fx) + at(ix+1, iy+1)*fx
	return top*(1-fy) + bot*fy
}

// fbm layers noise at doubling frequencies over a sphere's lon/lat.
func fbm(lon, lat float64, freq int, seed uint32) float64 {
	sum, amp, total := 0.0, 1.0, 0.0
	for o := 0; o < 3; o++ {
		f := freq << o
		sum += amp * noise((lon/(2*math.Pi)+0.5)*float64(f), (lat/math.Pi+0.5)*float64(f)/2, f, seed+uint32(o))
		total += amp
		amp /= 2
	}
	return sum / total
}

// bands blends between colours by latitude, pole to pole.
func bands(lat float64, cs ...rgb) rgb {
	p := (0.5 - lat/math.Pi) * float64(len(cs)-1)
	i := int(min(max(p, 0), float64(len(cs)-2)))
	f := p - float64(i)
	return mix(cs[i], cs[i+1], f*f*(3-2*f))
}

// spot is how far inside an oval storm a point is: 1 at its centre, 0 outside.
func spot(lon, lat, clon, clat, rlon, rlat float64) float64 {
	dx := math.Remainder(lon-clon, 2*math.Pi) / rlon
	dy := (lat - clat) / rlat
	return max(0, 1-math.Hypot(dx, dy))
}

func sunSurface(lon, lat float64) rgb {
	n := fbm(lon, lat, 14, 3)
	c := mix(hexRGB(0xff9a1f), hexRGB(0xfff0a0), n*1.5-0.15)
	if n < 0.3 { // sunspots
		c = mix(c, hexRGB(0xd9600f), (0.3-n)*6)
	}
	return c
}

func mercurySurface(lon, lat float64) rgb {
	return mix(hexRGB(0x5d554e), hexRGB(0xcfc4b8), fbm(lon, lat, 9, 11)*1.5-0.25)
}

func jupiterSurface(lon, lat float64) rgb {
	// Noise on the latitude makes the edges of the belts uneven.
	l := lat + (fbm(lon, lat*3, 10, 21)-0.5)*0.16
	zone, belt := hexRGB(0xead6b0), hexRGB(0xa9622f)
	c := bands(l, hexRGB(0x8d7c6b), hexRGB(0xb7a084), hexRGB(0xc08a5a), zone, hexRGB(0x98502a),
		hexRGB(0xf2e4c6), hexRGB(0xecd5a8), belt, zone, hexRGB(0xc48f60), hexRGB(0xa08a72), hexRGB(0x7d6d5f))
	if s := spot(lon, lat, 0.6, -0.36, 0.5, 0.26); s > 0 {
		c = mix(hexRGB(0xf6e6cc), hexRGB(0xd1401c), s*3.2) // pale edge, red centre
	}
	return c
}

func saturnSurface(lon, lat float64) rgb {
	return bands(lat+(fbm(lon, lat*2, 8, 31)-0.5)*0.06,
		hexRGB(0xa88f58), hexRGB(0xd2b574), hexRGB(0xf2e0aa), hexRGB(0xd9bd7c), hexRGB(0xf7eac0), hexRGB(0xe2c787),
		hexRGB(0xc7a763), hexRGB(0xdcc084), hexRGB(0x9d844f))
}

// earthMap is land at ten degrees a cell, 180°W to 180°E, north to south. The
// other planets use noise, but Earth needs its real continents to be
// recognisable.
var earthMap = [18]string{
	"....................................",
	".......#######.####.........###.....",
	".####################..###.#########",
	"....#########.####.#..##############",
	".....########......#.#############..",
	"......#####.......##..############..",
	".......###.......#######.###.####...",
	"........###.....##########.##..##...",
	"..........####...########.....#.#...",
	"..........######...#####......#.###.",
	"...........######..####.#......###..",
	"...........#####...####.#.....#####.",
	"...........###......##........##.##.",
	"...........##....................#.#",
	"...........#........................",
	"....................................",
	"....................................",
	"....................................",
}

func earthSurface(lon, lat float64) rgb {
	u, v := (lon/(2*math.Pi)+0.5)*36-0.5, (0.5-lat/math.Pi)*18-0.5
	at := func(x, y int) float64 {
		x = ((x % 36) + 36) % 36
		if y < 0 || y > 17 || earthMap[y][x] != '#' {
			return 0
		}
		return 1
	}
	x0, y0 := math.Floor(u), math.Floor(v)
	fx, fy := u-x0, v-y0
	ix, iy := int(x0), int(y0)
	land := (at(ix, iy)*(1-fx)+at(ix+1, iy)*fx)*(1-fy) + (at(ix, iy+1)*(1-fx)+at(ix+1, iy+1)*fx)*fy
	land += (fbm(lon, lat, 18, 41) - 0.5) * 0.3 // rough coastline

	c := mix(hexRGB(0x0f3f8f), hexRGB(0x2f86d8), 1-math.Abs(lat))
	if land > 0.42 {
		dry := spot(lon, lat, 0.25, 0.4, 1.1, 0.35) + spot(lon, lat, 2.35, -0.43, 0.5, 0.3)
		c = mix(hexRGB(0x2f8f3f), hexRGB(0xd2b068), dry*2.4) // Sahara, Arabia, outback
	}
	if ice := math.Abs(lat) - 1.2 + (fbm(lon, lat, 10, 43)-0.5)*0.2; ice > 0 {
		c = hexRGB(0xf4f8ff)
	}
	if cloud := fbm(lon+0.6, lat*1.6, 9, 47); cloud > 0.6 {
		c = mix(c, hexRGB(0xffffff), (cloud-0.6)*5)
	}
	return c
}

func marsSurface(lon, lat float64) rgb {
	c := mix(hexRGB(0xb5482a), hexRGB(0xf08a55), fbm(lon, lat, 7, 53)*1.4-0.2)
	if dark := fbm(lon, lat*1.3, 5, 59); dark > 0.5 { // dark areas like Syrtis Major
		c = mix(c, hexRGB(0x5a2417), (dark-0.5)*5)
	}
	if lat > 1.15 || lat < -1.3 {
		c = hexRGB(0xf5ece6) // polar caps
	}
	return c
}

func neptuneSurface(lon, lat float64) rgb {
	c := bands(lat+(fbm(lon, lat, 8, 61)-0.5)*0.15,
		hexRGB(0x1d3a9c), hexRGB(0x2c57cc), hexRGB(0x4f86f0), hexRGB(0x2f5bd2), hexRGB(0x3f74e6), hexRGB(0x2443ac), hexRGB(0x17307f))
	if s := spot(lon, lat, 0.3, -0.3, 0.5, 0.25); s > 0 {
		c = mix(c, hexRGB(0x10246b), s*2)
	}
	if w := fbm(lon, lat*4, 8, 67); w > 0.68 {
		c = mix(c, hexRGB(0xe6efff), (w-0.68)*6)
	}
	return c
}

func uranusSurface(lon, lat float64) rgb {
	return bands(lat, hexRGB(0xd5fbfa), hexRGB(0xa9ecec), hexRGB(0x86dadd), hexRGB(0x74ccd2), hexRGB(0x63b7c2))
}

// --- painting ---------------------------------------------------------------

type pixels struct {
	w, h int
	c    []rgb
	on   []bool
}

func newPixels(w, h int) *pixels {
	w, h = max(0, w), max(0, h)
	return &pixels{w: w, h: h, c: make([]rgb, w*h), on: make([]bool, w*h)}
}

func (p *pixels) set(x, y int, c rgb) {
	if x >= 0 && y >= 0 && x < p.w && y < p.h {
		p.c[y*p.w+x], p.on[y*p.w+x] = c, true
	}
}

// Light comes from the left, where the Sun is drawn.
var light = func() [3]float64 {
	x, y, z := -0.62, 0.3, 0.72
	n := math.Sqrt(x*x + y*y + z*z)
	return [3]float64{x / n, y / n, z / n}
}()

// paint draws a planet of radius r pixels centred on (cx, cy), turned by
// `turn` radians.
func (p *pixels) paint(w *world, cx, cy, r, turn float64) {
	if r <= 0 {
		return
	}
	reach := r
	if w.ring > 0 {
		reach = r * w.ring
	}
	const sub = 3 // samples per pixel side; smooths edges and small textures
	for y := int(cy - r - 1); y <= int(cy+r+1); y++ {
		for x := int(cx - reach - 1); x <= int(cx+reach+1); x++ {
			if x < 0 || y < 0 || x >= p.w || y >= p.h {
				continue
			}
			var sum rgb
			hits := 0
			for i := 0; i < sub*sub; i++ {
				sx := (float64(x) + (float64(i%sub)+0.5)/sub - cx) / r
				sy := (cy - float64(y) - (float64(i/sub)+0.5)/sub) / r
				if c, ok := w.sample(sx, sy, turn); ok {
					sum.r, sum.g, sum.b = sum.r+c.r, sum.g+c.g, sum.b+c.b
					hits++
				}
			}
			if hits*2 >= sub*sub {
				p.set(x, y, sum.scale(1/float64(hits)))
			}
		}
	}
}

// sample returns the colour at a point in units of the planet's radius.
func (w *world) sample(x, y, turn float64) (rgb, bool) {
	if w.ring > 0 {
		// The near side of the ring passes in front of the planet and the far
		// side behind it.
		const tilt = 0.3
		// Tip the whole system a little, the way Saturn is always drawn.
		const lean = 0.16
		rx, ry := x*math.Cos(lean)-y*math.Sin(lean), x*math.Sin(lean)+y*math.Cos(lean)
		d := math.Hypot(rx, ry/tilt)
		inFront := ry < 0 || math.Hypot(x, y) > 1
		if d > 1.28 && d < w.ring && inFront {
			c := hexRGB(0xe9d7a6)
			switch f := (d - 1.28) / (w.ring - 1.28); {
			case f < 0.2:
				c = hexRGB(0x8f7c55)
			case f > 0.62 && f < 0.74:
				c = hexRGB(0x3a3326) // the Cassini division
			case f > 0.74:
				c = hexRGB(0xbca777)
			}
			if rx > 0.5 && ry > 0 {
				c = c.scale(0.45) // the planet's shadow on the far side
			}
			return c, true
		}
	}

	d2 := x*x + y*y
	if d2 > 1 {
		return rgb{}, false
	}
	z := math.Sqrt(1 - d2)
	lon := math.Remainder(math.Atan2(x, z)-turn, 2*math.Pi)
	c := w.surface(lon, math.Asin(y))
	if w.star {
		return mix(hexRGB(0xe2560c), c, 0.15+1.1*z), true // redder at the limb
	}
	lit := x*light[0] + y*light[1] + z*light[2]
	// The night side keeps enough light to stand out from a dark terminal.
	return c.scale(0.3 + 0.78*max(0, lit)), true
}

// --- to the terminal --------------------------------------------------------

// sgrCache holds colour sequences. On 256-colour terminals each one is a
// nearest-match search, which is too slow to repeat for every pixel of every
// frame.
var sgrCache = map[uint32]string{}

func sgr(c rgb, background bool) string {
	// Five bits a channel: no visible difference, and it bounds the cache.
	q := func(f float64) uint32 { return uint32(min(1, max(0, f))*31 + 0.5) }
	key := q(c.r)<<10 | q(c.g)<<5 | q(c.b)
	if background {
		key |= 1 << 15
	}
	if s, ok := sgrCache[key]; ok {
		return s
	}
	up := func(v uint32) uint32 { return v * 255 / 31 }
	s := ""
	if col := lipgloss.ColorProfile().Color(fmt.Sprintf("#%02x%02x%02x", up(key>>10&31), up(key>>5&31), up(key&31))); col != nil {
		s = col.Sequence(background)
	}
	sgrCache[key] = s
	return s
}

// cell turns two stacked pixels into a glyph and its colour sequence.
func (p *pixels) cell(x, row int) (glyph, seq string, ok bool) {
	i, j := 2*row*p.w+x, (2*row+1)*p.w+x
	top := p.on[i]
	bottom := 2*row+1 < p.h && p.on[j]
	switch {
	case top && bottom:
		fg, bg := sgr(p.c[i], false), sgr(p.c[j], true)
		if fg == "" || bg == "" {
			return "█", fg + bg, true // no colour: a solid silhouette
		}
		return "▀", fg + ";" + bg, true
	case top:
		return "▀", sgr(p.c[i], false), true
	case bottom:
		return "▄", sgr(p.c[j], false), true
	}
	return "", "", false
}

// lines renders the pixels alone, with empty cells as spaces.
func (p *pixels) lines() []string {
	out := make([]string, (p.h+1)/2)
	for row := range out {
		var b strings.Builder
		last := ""
		for x := 0; x < p.w; x++ {
			g, seq, ok := p.cell(x, row)
			if !ok {
				g, seq = " ", ""
			}
			if seq != last {
				if last != "" {
					b.WriteString("\x1b[0m")
				}
				if seq != "" {
					b.WriteString("\x1b[" + seq + "m")
				}
				last = seq
			}
			b.WriteString(g)
		}
		if last != "" {
			b.WriteString("\x1b[0m")
		}
		out[row] = b.String()
	}
	return out
}

// portrait draws one planet to fit rows lines and at most width columns,
// and returns how wide it came out.
func (w *world) portrait(width, rows int, turn float64) ([]string, int) {
	size := [2]int{width, rows}
	if p, ok := w.portraits[size]; ok && p.turn == turn {
		return p.lines, p.w
	}
	d := float64(rows * 2)
	reach := max(1, w.ring)
	if d*reach > float64(width) {
		d = float64(width) / reach
	}
	pw := int(math.Ceil(d * reach))
	px := newPixels(pw, rows*2)
	px.paint(w, float64(pw)/2, float64(rows), d/2-0.2, turn) // a hair under full size, or the poles go flat
	if len(w.portraits) > 8 {                                // sizes left behind by resizing the terminal
		w.portraits = nil
	}
	if w.portraits == nil {
		w.portraits = map[[2]int]portrait{}
	}
	p := portrait{turn: turn, lines: px.lines(), w: pw}
	w.portraits[size] = p
	return p.lines, p.w
}
