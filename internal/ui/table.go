package ui

import (
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

type column struct {
	title string
	min   int  // never narrower than this
	max   int  // never wider than this; 0 = no limit
	flex  bool // takes spare width
	right bool // right-align (numbers)
	// keep marks the column that identifies the row, usually NAME. It is
	// truncated last.
	keep bool
	// drop hides the column when the terminal is too narrow, before anything is
	// truncated. Higher goes first, 0 never hides.
	drop int
}

type cell struct {
	text  string
	style *lipgloss.Style // nil = default text colour
}

func txt(s string) cell                       { return cell{text: s} }
func styled(s string, st lipgloss.Style) cell { return cell{text: s, style: &st} }

type row struct {
	// key identifies the object. The selection follows it across refreshes, so
	// the cursor stays on the same object when the list re-sorts.
	key    string
	cells  []cell
	health provider.Health
	data   any
	// neutral draws a quiet dot for HealthUnknown. The normal glyph would read
	// as "off" on a Secret or a Service.
	neutral bool

	haystack string // lower-cased cells, for filtering
}

// table is the list widget every resource view shares.
type table struct {
	cols []column
	rows []row
	view []int // indices into rows after filtering and sorting

	cursor  int
	offset  int
	selKey  string
	filter  string
	sortCol int // -1 means the order the rows came in
	sortRev bool

	layoutWidth int
	widths      []int // computed at render time
	keys        []sortKey
	keyCol      int
}

func newTable() table { return table{sortCol: -1} }

// setData replaces columns and rows, keeping the selection on the same
// object when it still exists.
func (t *table) setData(cols []column, rows []row) {
	if len(cols) != len(t.cols) {
		t.sortCol = -1
	}
	t.cols = cols
	t.rows = rows
	t.keys = nil
	for i := range t.rows {
		var b strings.Builder
		for _, c := range t.rows[i].cells {
			b.WriteString(strings.ToLower(c.text))
			b.WriteByte(' ')
		}
		t.rows[i].haystack = b.String()
	}
	t.rebuild()
}

func (t *table) setFilter(f string) {
	t.filter = f
	t.rebuild()
}

// cycleSort moves the sort to the next visible column, then back to the
// original order.
func (t *table) cycleSort() {
	for {
		t.sortCol++
		if t.sortCol >= len(t.cols) {
			t.sortCol = -1
			break
		}
		if !t.hidden(t.sortCol) {
			break
		}
	}
	t.sortRev = false
	t.rebuild()
}

// hidden reports whether the last layout dropped column i for lack of room.
func (t *table) hidden(i int) bool {
	return i < len(t.widths) && t.widths[i] == 0
}

func (t *table) reverseSort() {
	if t.sortCol >= 0 {
		t.sortRev = !t.sortRev
		t.rebuild()
	}
}

func (t *table) rebuild() {
	t.layoutWidth = 0
	t.view = t.view[:0]
	terms, negate := parseFilter(t.filter)
	for i, r := range t.rows {
		if matches(r.haystack, terms) != negate {
			t.view = append(t.view, i)
		}
	}

	if c := t.sortCol; c >= 0 && c < len(t.cols) {
		// Parse each cell at most once per data/column change. Reversing
		// and filtering reuse the keys, and ties retain their source order.
		if t.keys == nil || t.keyCol != c {
			t.keys = make([]sortKey, len(t.rows))
			t.keyCol = c
			for i := range t.rows {
				t.keys[i] = keyFor(t.cellText(i, c))
			}
		}
		sort.SliceStable(t.view, func(a, b int) bool {
			if t.sortRev {
				a, b = b, a
			}
			return t.keys[t.view[a]].less(t.keys[t.view[b]])
		})
	}

	// Restore the selection by key; fall back to the same position.
	t.cursor = min(t.cursor, max(0, len(t.view)-1))
	if t.selKey != "" {
		for vi, ri := range t.view {
			if t.rows[ri].key == t.selKey {
				t.cursor = vi
				break
			}
		}
	}
	t.remember()
}

func (t *table) cellText(ri, c int) string {
	if c < len(t.rows[ri].cells) {
		return t.rows[ri].cells[c].text
	}
	return ""
}

type sortKey struct {
	number  float64
	numeric bool
	text    string
}

func keyFor(s string) sortKey {
	if v, ok := sortValue(s); ok {
		return sortKey{number: v, numeric: true}
	}
	return sortKey{text: strings.ToLower(s)}
}

func (a sortKey) less(b sortKey) bool {
	if a.numeric != b.numeric {
		return a.numeric
	}
	if a.numeric {
		return a.number < b.number
	}
	return a.text < b.text
}

func cellLess(a, b string) bool { return keyFor(a).less(keyFor(b)) }

// parseFilter splits "web !kube" style input. A leading "!" inverts the
// whole filter.
func parseFilter(f string) ([]string, bool) {
	f = strings.ToLower(strings.TrimSpace(f))
	negate := strings.HasPrefix(f, "!")
	f = strings.TrimPrefix(f, "!")
	return strings.Fields(f), negate
}

func matches(haystack string, terms []string) bool {
	for _, t := range terms {
		if !strings.Contains(haystack, t) {
			return false
		}
	}
	return true
}

func (t *table) remember() {
	if r := t.selected(); r != nil {
		t.selKey = r.key
	}
}

func (t *table) selected() *row {
	if t.cursor < 0 || t.cursor >= len(t.view) {
		return nil
	}
	return &t.rows[t.view[t.cursor]]
}

func (t *table) move(delta int) {
	if len(t.view) == 0 {
		return
	}
	t.cursor = max(0, min(len(t.view)-1, t.cursor+delta))
	t.remember()
}

func (t *table) top()    { t.cursor = 0; t.remember() }
func (t *table) bottom() { t.cursor = max(0, len(t.view)-1); t.remember() }

// selectKey moves the cursor to a row by key, if present.
func (t *table) selectKey(key string) bool {
	for vi, ri := range t.view {
		if t.rows[ri].key == key {
			t.cursor = vi
			t.remember()
			return true
		}
	}
	return false
}

// handleNav applies the movement keys every list shares.
func (t *table) handleNav(key string, page int) bool {
	switch key {
	case "down", "j":
		t.move(1)
	case "up", "k":
		t.move(-1)
	case "pgdown", "ctrl+f":
		t.move(page)
	case "pgup", "ctrl+b":
		t.move(-page)
	case "g", "home":
		t.top()
	case "G", "end":
		t.bottom()
	case "o":
		t.cycleSort()
	case "O":
		t.reverseSort()
	default:
		return false
	}
	return true
}

// layout computes column widths for the available width.
func (t *table) layout(width int) {
	// Navigation and animation do not change the sampled cells.
	if t.layoutWidth == width && width > 0 {
		return
	}
	t.layoutWidth = width
	const gap = 2
	n := len(t.cols)
	w := make([]int, n)
	sample := t.view
	if len(sample) > 500 {
		sample = sample[:500]
	}
	for i, c := range t.cols {
		w[i] = lipgloss.Width(c.title)
		if i == t.sortCol {
			w[i] += 2 // the arrow
		}
		for _, ri := range sample {
			if i < len(t.rows[ri].cells) {
				if cw := lipgloss.Width(t.rows[ri].cells[i].text); cw > w[i] {
					w[i] = cw
				}
			}
		}
		// Free text, like an event message, gets a share of the line. Otherwise
		// one long message would push every other column off the screen.
		if c.flex && !c.keep {
			w[i] = min(w[i], max(c.min, 40))
		}
		if c.max > 0 && w[i] > c.max {
			w[i] = c.max
		}
		if w[i] < c.min {
			w[i] = c.min
		}
	}

	// total counts the gaps too, so hiding a column gives back its gap.
	avail := width - 5 // marker, glyph and spacing on the left, a space on the right
	total := gap * (n - 1)
	for _, x := range w {
		total += x
	}

	// soft is how far an identity column shrinks before the others do. It is
	// cut in the middle, so 28 columns are enough to tell names apart.
	soft := func(i int) int { return max(t.cols[i].min, 28) }
	absorb := 2 // a couple of truncated cells beat a hidden column
	for i, c := range t.cols {
		if c.keep && w[i] > soft(i) {
			absorb += w[i] - soft(i)
		}
	}

	// Hide optional columns, highest drop first, until what is left over
	// can be absorbed by truncating.
	for total > avail+absorb {
		best := -1
		for i, c := range t.cols {
			if c.drop > 0 && w[i] > 0 && (best < 0 || c.drop > t.cols[best].drop) {
				best = i
			}
		}
		if best < 0 {
			break
		}
		total -= w[best] + gap
		w[best] = 0
	}

	// Then shrink: identity columns to their soft width, the others widest
	// first, and the identity columns again as a last resort.
	shrink := func(pick func(i int) bool, floor func(i int) int) {
		for total > avail {
			best := -1
			for i := range w {
				if w[i] == 0 || !pick(i) || w[i] <= floor(i) {
					continue
				}
				if best < 0 || w[i] > w[best] {
					best = i
				}
			}
			if best < 0 {
				return
			}
			w[best]--
			total--
		}
	}
	// A header that truncates to "RE…" is useless; keep up to 8 columns of it.
	hard := func(i int) int { return max(t.cols[i].min, min(lipgloss.Width(t.cols[i].title), 8), 3) }
	isKeep := func(i int) bool { return t.cols[i].keep }
	shrink(isKeep, soft)
	shrink(func(i int) bool { return !t.cols[i].keep }, hard)
	shrink(isKeep, hard)

	// Hand spare width to the flexible columns, or to the identity column
	// when every flexible one was hidden.
	if extra := avail - total; extra > 0 {
		var flex []int
		for i, c := range t.cols {
			if c.flex && w[i] > 0 {
				flex = append(flex, i)
			}
		}
		if len(flex) == 0 {
			for i, c := range t.cols {
				if c.keep && w[i] > 0 {
					flex = append(flex, i)
				}
			}
		}
		for k, i := range flex {
			share := extra / len(flex)
			if k == len(flex)-1 {
				share = extra - share*(len(flex)-1)
			}
			w[i] += share
		}
	}
	t.widths = w
}

// render draws the header and as many rows as fit in height.
func (t *table) render(width, height int) []string {
	t.layout(width)
	lines := make([]string, 0, height)

	// Header.
	var hb strings.Builder
	hb.WriteString("    ")
	first := true
	for i, c := range t.cols {
		if t.hidden(i) {
			continue
		}
		title := c.title
		if i == t.sortCol {
			if t.sortRev {
				title += " ↓"
			} else {
				title += " ↑"
			}
		}
		if !first {
			hb.WriteString("  ")
		}
		first = false
		if c.right {
			hb.WriteString(padLeft(truncate(title, t.widths[i]), t.widths[i]))
		} else {
			hb.WriteString(fit(title, t.widths[i]))
		}
	}
	lines = append(lines, sMuted.Bold(true).Render(fit(hb.String(), width)))

	body := height - 1
	if body <= 0 {
		return lines
	}

	if len(t.view) == 0 {
		msg := "nothing in orbit here"
		if t.filter != "" {
			msg = "nothing matches " + t.filter
		}
		return append(lines, "", sMuted.Render("  ∘ "+truncate(msg, width-4)))
	}

	// Keep the cursor on screen with a little context around it.
	if t.cursor < t.offset {
		t.offset = t.cursor
	}
	if t.cursor >= t.offset+body {
		t.offset = t.cursor - body + 1
	}
	t.offset = max(0, min(t.offset, max(0, len(t.view)-body)))

	for vi := t.offset; vi < len(t.view) && vi < t.offset+body; vi++ {
		lines = append(lines, t.renderRow(&t.rows[t.view[vi]], vi == t.cursor, width))
	}
	return lines
}

// renderRow styles every segment itself. A background around an already styled
// line doesn't work, because each inner segment ends with a reset that clears
// the background too.
func (t *table) renderRow(r *row, selected bool, width int) string {
	style := func(base lipgloss.Style) lipgloss.Style {
		if selected {
			return base.Background(colSelBg).Bold(true)
		}
		return base
	}

	var b strings.Builder
	if selected {
		b.WriteString(sAccent.Background(colSelBg).Render("▌"))
	} else {
		b.WriteString(" ")
	}
	b.WriteString(style(lipgloss.NewStyle()).Render(" "))
	if r.neutral && r.health == provider.HealthUnknown {
		b.WriteString(style(sFaint).Render("·"))
	} else {
		b.WriteString(style(healthStyle(r.health)).Render(healthGlyph(r.health)))
	}
	b.WriteString(style(lipgloss.NewStyle()).Render(" "))

	used := 4
	first := true
	for i := range t.cols {
		if t.hidden(i) {
			continue
		}
		if !first {
			b.WriteString(style(lipgloss.NewStyle()).Render("  "))
			used += 2
		}
		first = false
		var c cell
		if i < len(r.cells) {
			c = r.cells[i]
		}
		base := sText
		if c.style != nil {
			base = *c.style
		}
		text := truncate(c.text, t.widths[i])
		if t.cols[i].keep {
			text = truncateMiddle(c.text, t.widths[i])
		}
		if t.cols[i].right {
			text = padLeft(text, t.widths[i])
		} else {
			text = pad(text, t.widths[i])
		}
		b.WriteString(style(base).Render(text))
		used += t.widths[i]
	}
	if rest := width - used; rest > 0 {
		b.WriteString(style(lipgloss.NewStyle()).Render(strings.Repeat(" ", rest)))
	}
	return b.String()
}

// position describes the scroll position for the frame footer.
func (t *table) position() (cur, total int) {
	if len(t.view) == 0 {
		return 0, 0
	}
	return t.cursor + 1, len(t.view)
}
