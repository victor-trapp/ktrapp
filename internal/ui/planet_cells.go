package ui

import (
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/x/ansi/kitty"
)

const (
	textScale  = 2
	imageScale = 10
	// Reuse two image IDs as the planets rotate, bounding terminal storage.
	portraitID = 0x4b5401
	systemID   = 0x4b5402
)

func dotScale(w, rows int) int {
	// Virtual placements encode the row and column with combining marks.
	// Kitty returns mark zero for indices outside the protocol's alphabet.
	fits := func(n int) bool { return n == 1 || n > 1 && kitty.Diacritic(n-1) != kitty.Diacritic(0) }
	if !fits(w) || !fits(rows) {
		return textScale
	}
	switch os.Getenv("KTRAPP_GRAPHICS") {
	case "kitty":
		return imageScale
	case "auto":
		if os.Getenv("TERM") == "xterm-kitty" && os.Getenv("TMUX") == "" && os.Getenv("STY") == "" && os.Getenv("NO_COLOR") == "" {
			return imageScale
		}
	}
	return textScale
}

type artCell struct {
	x, y       int
	glyph, seq string
}

// encode once per rotation. Virtual placements behave like ordinary text
// under Bubble Tea's line updates, so labels and dialogs can cover the image.
func (p *pixels) encode(id int) {
	p.cells = make([]artCell, 0)
	if p.scale == imageScale {
		var b strings.Builder
		err := kitty.EncodeGraphics(&b, p.img, &kitty.Options{
			Action: kitty.TransmitAndPut, Transmission: kitty.Direct, Format: kitty.PNG,
			VirtualPlacement: true, Columns: p.w, Rows: p.rows, ID: id, Quite: 2, Chunk: true,
		})
		if err != nil {
			return
		} // in-memory PNG and string writer
		p.upload = b.String()
		seq := fmt.Sprintf("38;2;%d;%d;%d", id>>16, id>>8&255, id&255)
		for y := 0; y < p.rows; y++ {
			for x := 0; x < p.w; x++ {
				if !p.occupied(x, y) {
					continue
				}
				g := string([]rune{kitty.Placeholder, kitty.Diacritic(y), kitty.Diacritic(x)})
				p.cells = append(p.cells, artCell{x, y, g, seq})
			}
		}
		return
	}
	for y := 0; y < p.rows; y++ {
		for x := 0; x < p.w; x++ {
			if glyph, seq := p.textCell(x, y); glyph != "" {
				p.cells = append(p.cells, artCell{x, y, glyph, seq})
			}
		}
	}
}

// Leave completely transparent cells free for stars and orbits.
func (p *pixels) occupied(x, y int) bool {
	for j := 0; j < 2*p.scale; j++ {
		i := p.img.PixOffset(x*p.scale, 2*y*p.scale+j)
		for k := i + 3; k < i+4*p.scale; k += 4 {
			if p.img.Pix[k] != 0 {
				return true
			}
		}
	}
	return false
}

// Mask bits are top left, top right, bottom left, bottom right. An edge
// always uses the terminal's own background for the uncovered quadrants.
var quadrants = [...]string{"", "▘", "▝", "▀", "▖", "▌", "▞", "▛", "▗", "▚", "▐", "▜", "▄", "▙", "▟", "█"}

func (p *pixels) textCell(x, y int) (string, string) {
	var colours [4]rgb
	var mask int
	var fg, bg rgb
	for i := range colours {
		c := p.img.RGBAAt(x*2+i%2, y*2+i/2)
		if c.A == 0 {
			continue
		}
		colours[i] = rgb{float64(c.R) / 255, float64(c.G) / 255, float64(c.B) / 255}
		if mask == 0 {
			fg = colours[i]
		}
		mask |= 1 << i
	}
	if mask == 0 {
		return "", ""
	}
	if mask != 15 {
		// Use the most frequent colour when a boundary crosses the limb.
		for i, c := range colours {
			if mask&(1<<i) == 0 {
				continue
			}
			for j := 0; j < i; j++ {
				if mask&(1<<j) != 0 && colours[j] == c {
					fg = c
				}
			}
		}
		return quadrants[mask], sgr(fg, false)
	}

	// Each cell can display two inks. Choose the strongest colour contrast
	// and snap the other quadrants to the nearer ink to keep bands sharp.
	distance := func(a, b rgb) float64 {
		r, g, bv := a.r-b.r, a.g-b.g, a.b-b.b
		return r*r + g*g + bv*bv
	}
	var best float64
	for i, a := range colours {
		for _, b := range colours[i+1:] {
			if d := distance(a, b); d > best {
				best, fg, bg = d, a, b
			}
		}
	}
	front := sgr(fg, false)
	if best == 0 && front != "" {
		return " ", sgr(fg, true)
	}
	if front == "" {
		return "█", front
	}
	mask = 0
	for i, c := range colours {
		if distance(c, fg) <= distance(c, bg) {
			mask |= 1 << i
		}
	}
	return quadrants[mask], front + ";" + sgr(bg, true)
}
