package provider

import (
	"strings"
	"unicode/utf8"
)

// Pod names, labels, events, log lines and VM names are written by someone
// else, and some of them by whatever runs in a container. Terminals treat some
// bytes as commands: an escape sequence in a log line can change the window
// title, draw over the confirmation dialog or, with OSC 52, write to the
// clipboard.
//
// The adapters clean these strings before the UI gets them. Escape sequences
// are removed and not shown escaped, because that would only be noise.

// Clean makes a single-line value safe to draw: escape sequences and control
// characters are removed, and line breaks and tabs become spaces.
func Clean(s string) string { return clean(s, false) }

// oneLine is Clean for messages that go in a table cell. Multi-line probe
// output becomes one line.
func oneLine(s string) string { return strings.Join(strings.Fields(Clean(s)), " ") }

// CleanText is Clean for multi-line text such as describe output: line breaks
// are kept and tabs are expanded to the next 8-column stop.
func CleanText(s string) string { return clean(s, true) }

func clean(s string, multiline bool) string {
	if isPlainASCII(s) {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))
	col := 0

	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])

		switch {
		case r == utf8.RuneError && size == 1:
			// Invalid UTF-8. Show a placeholder, since a terminal in a legacy
			// mode might act on the raw byte.
			b.WriteRune('�')
			col++
			i++
			continue

		case r == 0x1b: // ESC: skip the whole sequence it introduces
			i = skipEscape(s, i+size)
			continue

		case r == 0x9b: // C1 CSI
			i = skipCSI(s, i+size)
			continue

		case r == 0x9d, r == 0x90, r == 0x98, r == 0x9e, r == 0x9f: // C1 OSC, DCS, SOS, PM, APC
			i = skipString(s, i+size)
			continue

		case r == '\n':
			if multiline {
				b.WriteByte('\n')
				col = 0
			} else {
				b.WriteByte(' ')
				col++
			}

		case r == '\t':
			if multiline {
				n := 8 - col%8
				b.WriteString(strings.Repeat(" ", n))
				col += n
			} else {
				b.WriteByte(' ')
				col++
			}

		case r < 0x20, r == 0x7f, r >= 0x80 && r < 0xa0:
			// The other C0 and C1 controls, CR included. A carriage return from
			// a progress bar would let a line overwrite its own start.

		case isInvisibleFormat(r):
			// Bidi overrides and zero-width characters can make a name look
			// like a different one ("Trojan Source"). That matters when the
			// question is "delete pod X?".

		default:
			b.WriteString(s[i : i+size])
			col++
		}
		i += size
	}

	return b.String()
}

func isPlainASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

func isInvisibleFormat(r rune) bool {
	switch {
	case r == 0x061c, r == 0xfeff, r == 0x180e:
		return true
	case r >= 0x200b && r <= 0x200f: // zero-width space/joiners, LRM, RLM
		return true
	case r >= 0x202a && r <= 0x202e: // bidi embeddings and overrides
		return true
	case r >= 0x2060 && r <= 0x2069: // word joiner, invisible operators, bidi isolates
		return true
	}
	return false
}

// skipEscape returns the index after the escape sequence whose ESC ended at i.
// An unterminated one runs to the end of the string.
func skipEscape(s string, i int) int {
	if i >= len(s) {
		return i
	}
	switch c := s[i]; {
	case c == '[':
		return skipCSI(s, i+1)
	case c == ']', c == 'P', c == 'X', c == '^', c == '_':
		return skipString(s, i+1)
	case c >= 0x20 && c <= 0x2f:
		// nF sequence: intermediates then one final byte.
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
			i++
		}
		if i < len(s) {
			i++
		}
		return i
	default:
		// Two-character sequence such as ESC c (full reset) or ESC 7.
		_, size := utf8.DecodeRuneInString(s[i:])
		return i + size
	}
}

// skipCSI skips parameter and intermediate bytes, then the final byte.
func skipCSI(s string, i int) int {
	for i < len(s) {
		c := s[i]
		if c >= 0x40 && c <= 0x7e {
			return i + 1
		}
		if c < 0x20 || c >= 0x7f {
			// A control or non-ASCII byte aborts the sequence, as in real
			// terminals. Leave it to the caller, which drops controls and keeps
			// text.
			return i
		}
		i++
	}
	return i
}

// skipString skips an OSC/DCS/SOS/PM/APC payload up to its terminator: BEL,
// ESC \ or the C1 string terminator.
func skipString(s string, i int) int {
	for i < len(s) {
		if s[i] == 0x07 {
			return i + 1
		}
		if s[i] == 0x1b {
			if i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
			return i + 1
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == 0x9c {
			return i + size
		}
		i += size
	}
	return i
}

// CleanLabels cleans every key and value of a label map.
func CleanLabels(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[Clean(k)] = Clean(v)
	}
	return out
}
