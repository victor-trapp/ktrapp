package ui

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

// humanBytes formats sizes like kubectl and Proxmox do: binary units, one
// decimal below ten.
func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%dB", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	v := float64(b) / float64(div)
	suffix := string("KMGTP"[exp]) + "i"
	if v < 10 {
		return fmt.Sprintf("%.1f%s", v, suffix)
	}
	return fmt.Sprintf("%.0f%s", v, suffix)
}

// millicores formats CPU like kubectl top does, always in millicores.
func millicores(m int64) string { return fmt.Sprintf("%dm", m) }

func ago(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return provider.ShortDuration(time.Since(t))
}

func ratio(used, total int64) float64 {
	if total <= 0 {
		return 0
	}
	return float64(used) / float64(total)
}

// loadStyle colours a utilisation figure: calm, then amber, then red.
func loadStyle(f float64) lipgloss.Style {
	switch {
	case f >= 0.9:
		return sDown
	case f >= 0.75:
		return sWarn
	default:
		return sOK
	}
}

// bar draws a small gauge of filled and empty segments.
func bar(f float64, width int) string {
	if width <= 0 {
		return ""
	}
	if math.IsNaN(f) || f < 0 {
		f = 0
	}
	if f > 1 {
		f = 1
	}
	full := int(math.Round(f * float64(width)))
	return strings.Repeat("▰", full) + strings.Repeat("▱", width-full)
}

// gauge is a coloured bar plus a percentage, e.g. "▰▰▰▱▱ 61%".
func gauge(f float64, width int) string {
	st := loadStyle(f)
	return st.Render(bar(f, width)) + " " + st.Render(fmt.Sprintf("%3.0f%%", f*100))
}

func pct(f float64) string { return fmt.Sprintf("%.0f%%", f*100) }

// truncate shortens styled or plain text to a display width with an ellipsis.
func truncate(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= width {
		return s
	}
	return ansi.Truncate(s, width, "…")
}

// truncateMiddle keeps both ends of a name. The hashes at the end of a pod name
// are what tells two replicas apart.
func truncateMiddle(s string, width int) string {
	w := lipgloss.Width(s)
	if w <= width {
		return s
	}
	if width < 8 {
		return truncate(s, width)
	}
	right := (width - 1) * 2 / 5
	left := width - 1 - right
	return ansi.Truncate(s, left, "") + "…" + ansi.TruncateLeft(s, w-right, "")
}

// pad right-pads to a display width; padLeft left-pads.
func pad(s string, width int) string {
	if w := lipgloss.Width(s); w < width {
		return s + strings.Repeat(" ", width-w)
	}
	return s
}

func padLeft(s string, width int) string {
	if w := lipgloss.Width(s); w < width {
		return strings.Repeat(" ", width-w) + s
	}
	return s
}

// fit pads or truncates to exactly width columns.
func fit(s string, width int) string { return pad(truncate(s, width), width) }

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// sortValue gets a number out of a cell, so that "5d" sorts after "3h", "2.1Gi"
// after "512Mi" and "10" after "9".
func sortValue(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	// Gauges render as "▰▰▱ 61%": sort on the number.
	if i := strings.LastIndexByte(s, ' '); i >= 0 && strings.HasSuffix(s, "%") {
		s = s[i+1:]
	}
	if s == "" || s == "—" || s == "<none>" {
		return 0, false
	}
	s, _, _ = strings.Cut(s, " (") // "3581 (3m)" sorts on 3581
	if a, _, ok := strings.Cut(s, "/"); ok {
		s = a // "1/3" sorts on ready count, "2.1Gi/4Gi" on usage
	}
	if strings.HasSuffix(s, "%") {
		f, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
		return f, err == nil
	}
	if d, ok := parseAge(s); ok {
		return d, true
	}
	if q, ok := parseQuantity(s); ok {
		return q, true
	}
	return 0, false
}

func parseAge(s string) (float64, bool) {
	units := map[byte]float64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400, 'y': 31536000}
	var total, cur float64
	digits := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			cur = cur*10 + float64(c-'0')
			digits = true
		case units[c] > 0 && digits:
			total += cur * units[c]
			cur, digits = 0, false
		default:
			return 0, false
		}
	}
	if digits {
		return 0, false // a bare number is not an age
	}
	return total, total > 0 || s == "0s"
}

func parseQuantity(s string) (float64, bool) {
	mult := 1.0
	for _, u := range []struct {
		suffix string
		m      float64
	}{
		{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40},
		{"K", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}, {"m", 1e-3}, {"B", 1},
	} {
		if strings.HasSuffix(s, u.suffix) {
			s, mult = strings.TrimSuffix(s, u.suffix), u.m
			break
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return f * mult, true
}
