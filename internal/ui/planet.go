package ui

import (
	"fmt"
	"image"
	"image/color"
	"math"

	"github.com/charmbracelet/lipgloss"
)

// Every main view has a planet sprite with a distinct shape and palette.
//
// Layout uses square units, one per column and usually two per row. Each unit
// contains a grid of smaller dots, so changing resolution doesn't move the
// labels.

type rgb struct{ r, g, b float64 } // 0..1

func hexRGB(h uint32) rgb {
	return rgb{float64(h>>16&255) / 255, float64(h>>8&255) / 255, float64(h&255) / 255}
}

func mix(a, b rgb, t float64) rgb {
	t = min(1, max(0, t))
	return rgb{a.r + (b.r-a.r)*t, a.g + (b.g-a.g)*t, a.b + (b.b-a.b)*t}
}

// world is the planet of a view and how it looks.
type world struct {
	planet string
	what   string // what the planet stands for in the lab
	icon   string
	color  lipgloss.AdaptiveColor
	size   float64 // diameter relative to Jupiter
	ring   float64 // outer ring radius in planet radii; 0 = no ring
	star   bool    // shines by itself: no day and night side
	moon   bool    // alert marker
	spin   float64 // radians per second
	// surface gives the colour at a longitude and latitude, in radians.
	surface func(lon, lat float64) rgb

	portraits map[portraitSize]portrait
}

type portraitSize struct {
	width, rows, scale int
	aspect             float64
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

// spot is how far inside an oval storm a point is: 1 at its centre, 0 outside.
func spot(lon, lat, clon, clat, rlon, rlat float64) float64 {
	dx := math.Remainder(lon-clon, 2*math.Pi) / rlon
	dy := (lat - clat) / rlat
	return max(0, 1-math.Hypot(dx, dy))
}

func sunSurface(lon, lat float64) rgb {
	if fbm(lon, lat, 23, 3) > 0.64 {
		return hexRGB(0xffed69)
	}
	return hexRGB(0xffd130)
}

func mercurySurface(lon, lat float64) rgb {
	// A dark hollow and a pale lip for each crater.
	for _, crater := range [...]struct{ lon, lat, r float64 }{
		{-0.48, 0.23, 0.28}, {0.34, -0.35, 0.35}, {0.57, 0.52, 0.18},
		{-0.6, -0.43, 0.14}, {-2, 0.25, 0.37}, {2, -0.2, 0.27},
	} {
		if s := spot(lon, lat, crater.lon, crater.lat, crater.r, crater.r); s > 0 {
			if s < 0.3 && lat < crater.lat {
				return hexRGB(0xfff4ce)
			}
			return hexRGB(0x8174af)
		}
	}
	return hexRGB(0xc9c3ea)
}

func jupiterSurface(lon, lat float64) rgb {
	if s := spot(lon, lat, 0.44, -0.32, 0.46, 0.24); s > 0 {
		if s < 0.21 {
			return hexRGB(0xffecad)
		}
		if s > 0.63 {
			return hexRGB(0xc82d55)
		}
		return hexRGB(0xff5241)
	}
	l := lat + 0.055*math.Sin(4*lon+lat*5)
	switch {
	case l > 0.86, l < -0.95:
		return hexRGB(0xff8847)
	case l > 0.56, l < -0.59:
		return hexRGB(0xffcd76)
	case l > 0.27, l < -0.28:
		return hexRGB(0xf46635)
	case l > 0.15, l < -0.13:
		return hexRGB(0xffac47)
	default:
		return hexRGB(0xffe893)
	}
}

func saturnSurface(lon, lat float64) rgb {
	l := lat + 0.03*math.Sin(lon*6)
	if l > 0.75 || l < -0.58 {
		return hexRGB(0xff9042)
	}
	if l > 0.46 || l < -0.24 {
		return hexRGB(0xffb537)
	}
	if l > 0.28 {
		return hexRGB(0xffec86)
	}
	return hexRGB(0xffce3a)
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
	terrain := fbm(lon, lat, 37, 41)
	land += (terrain - 0.5) * 0.52 // rough coastline

	c := hexRGB(0x1683ff)
	if land > 0.20 {
		c = hexRGB(0x41e9ed)
	}
	if land > 0.42 {
		c = hexRGB(0x4edd5d)
		if terrain > 0.48 {
			c = hexRGB(0xa6ed38)
		}
	}
	if math.Abs(lat) > 1.21 || fbm(lon+0.6, lat*2.8, 9, 47) > 0.72 {
		return hexRGB(0xf3ffff)
	}
	return c
}

func marsSurface(lon, lat float64) rgb {
	if math.Abs(lat) > 1.18 {
		return hexRGB(0xffeddb)
	}
	if fbm(lon, lat*1.5, 7, 53) < 0.4 {
		return hexRGB(0xcf3349)
	}
	return hexRGB(0xff603f)
}

func neptuneSurface(lon, lat float64) rgb {
	if spot(lon, lat, 0.3, -0.3, 0.5, 0.22) > 0 {
		return hexRGB(0x4732b2)
	}
	l := lat + 0.08*math.Sin(lon*3+lat*5)
	if math.Abs(l-0.36) < 0.08 || math.Abs(l+0.57) < 0.05 {
		return hexRGB(0x3ee8ff)
	}
	if l > 0.35 {
		return hexRGB(0x21a8ff)
	}
	return hexRGB(0x426bff)
}

func uranusSurface(lon, lat float64) rgb {
	if lat > 0.52 {
		return hexRGB(0x9effee)
	}
	return hexRGB(0x2aded6)
}

// --- painting ---------------------------------------------------------------

type pixels struct {
	w, rows, scale int
	aspect         float64 // of a cell, height over width
	stepY          int
	img            *image.RGBA
	cells          []artCell
	upload         string
}

// The terminal scales an image to fit its cells without stretching it. Unless
// both have the same proportions, it lands on other cells than it was drawn for.
func newPixels(w, rows, scale int, aspect float64) *pixels {
	stepY := scale
	if scale == textScale {
		stepY = 1
	} // four solid quadrants per terminal cell
	h := int(math.Round(float64(rows*stepY) * aspect))
	return &pixels{w: w, rows: rows, scale: scale, aspect: aspect, stepY: stepY, img: image.NewRGBA(image.Rect(0, 0, w*scale, h))}
}

// Light comes from the left, where the Sun is drawn.
var light = func() [3]float64 {
	x, y, z := -0.62, 0.3, 0.72
	n := math.Sqrt(x*x + y*y + z*z)
	return [3]float64{x / n, y / n, z / n}
}()

// Sample each pixel once at its centre. The silhouette and every colour
// boundary snap to the same grid, with no blending against the sky.
func (p *pixels) paint(w *world, cx, cy, r, turn float64) {
	if r <= 0 {
		return
	}
	sx, sy := float64(p.scale), float64(p.stepY)
	reach := r * max(1, w.ring)
	bounds := p.img.Bounds()
	for y := max(0, int((cy-r)*sy)); y < min(bounds.Max.Y, int(math.Ceil((cy+r)*sy))); y++ {
		for x := max(0, int((cx-reach)*sx)); x < min(bounds.Max.X, int(math.Ceil((cx+reach)*sx))); x++ {
			dx := ((float64(x)+0.5)/sx - cx) / r
			dy := (cy - (float64(y)+0.5)/sy) / r
			if c, ok := w.sample(dx, dy, turn, r*sy); ok {
				p.img.SetRGBA(x, y, color.RGBA{uint8(c.r*255 + 0.5), uint8(c.g*255 + 0.5), uint8(c.b*255 + 0.5), 255})
			}
		}
	}
}

// sample returns the colour at a point in units of the planet's radius.
func (w *world) sample(x, y, turn, radiusPixels float64) (rgb, bool) {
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
			c := hexRGB(0xfff49a)
			switch f := (d - 1.28) / (w.ring - 1.28); {
			case f < 0.2:
				c = hexRGB(0xea7945)
				// Draw the Cassini division only when its projected width
			// is at least a pixel at the narrowest part of the ring.
			case f > 0.62 && f < 0.74 && radiusPixels*tilt*(w.ring-1.28)*0.12 >= 1:
				c = hexRGB(0x853d76)
			case f >= 0.68:
				c = hexRGB(0xffad37)
			}

			if rx > 0.5 && ry > 0 {
				c = mix(c, hexRGB(0x722d78), 0.58) // the planet's shadow on the far side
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
		if z < 0.33 {
			return hexRGB(0xff5233), true
		}
		if z < 0.58 {
			return hexRGB(0xff9426), true
		}
		return c, true
	}
	// Discrete light levels and a cool reflected edge give the sprites
	// depth even when the whole planet is only a few characters across.
	lit := x*light[0] + y*light[1] + z*light[2]
	if w.moon {
		// Small indicators need a solid severity colour even on the night side.
		if lit < 0.25 {
			return mix(c, hexRGB(0x651643), 0.32), true
		}
		return c, true
	}
	shadow := hexRGB(0x371750)
	if z < 0.30 {
		if lit > 0.12 {
			return mix(c, hexRGB(0xfff6cb), 0.6), true
		}
		return mix(c, shadow, 0.78), true
	}
	if math.Hypot((x+0.5)*0.8, y-0.5) < 0.14 || math.Hypot(x+0.24, y-0.64) < 0.072 {
		return hexRGB(0xfffee5), true
	}
	switch {
	case lit < 0.08:
		c = mix(c, shadow, 0.64)
	case lit < 0.38:
		c = mix(c, shadow, 0.36)
	case lit > 0.86:
		c = mix(c, hexRGB(0xfff6d1), 0.24)
	}
	return c, true
}

// --- to the terminal --------------------------------------------------------

// sgrCache holds colour sequences. On 256-colour terminals each one is a
// nearest-match search, which is too slow to repeat for every pixel of every
// frame.
var sgrCache = map[uint32]string{}

func sgr(c rgb, background bool) string {
	// Five bits a channel: no visible difference, and it bounds the cache.
	q := func(f float64) uint32 { return uint32(min(1, max(0, f))*31 + 0.5) }
	profile := lipgloss.ColorProfile()
	key := uint32(profile)<<16 | q(c.r)<<10 | q(c.g)<<5 | q(c.b)
	if background {
		key |= 1 << 15
	}
	if s, ok := sgrCache[key]; ok {
		return s
	}
	up := func(v uint32) uint32 { return v * 255 / 31 }
	s := ""
	if col := profile.Color(fmt.Sprintf("#%02x%02x%02x", up(key>>10&31), up(key>>5&31), up(key&31))); col != nil {
		s = col.Sequence(background)
	}
	sgrCache[key] = s
	return s
}

// portrait draws one planet to fit rows lines and at most width columns,
// and returns how wide it came out.
func (w *world) portrait(width, rows, scale int, aspect, turn float64) ([]string, int) {
	size := portraitSize{width, rows, scale, aspect}
	if p, ok := w.portraits[size]; ok && p.turn == turn {
		return p.lines, p.w
	}
	d := float64(rows) * aspect
	reach := max(1, w.ring)
	if d*reach > float64(width) {
		d = float64(width) / reach
	}
	pw := int(math.Ceil(d * reach))
	radius := d/2 - 0.2
	px := newPixels(pw, rows, scale, aspect)
	cx, cy := float64(pw)/2, float64(rows)*aspect/2
	px.paint(w, cx, cy, radius, turn)
	c := newCanvas(pw, rows)
	if len(w.portraits) > 8 { // sizes left behind by resizing the terminal
		w.portraits = nil
	}
	if w.portraits == nil {
		w.portraits = map[portraitSize]portrait{}
	}
	c.pixels(px, portraitID, 5)
	p := portrait{turn: turn, lines: c.render(), w: pw}
	w.portraits[size] = p
	return p.lines, p.w
}
