package ui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/clipperhouse/uax29/v2/graphemes"
	"github.com/mattn/go-runewidth"
)

const sgrReset = "\x1b[0m"
const maxSGR = 256

// Accept only SGR, including semicolon and colon forms of extended colors.
// Cursor movement, terminal queries and private CSI modes must never replay.
func sgrLen(s string) int {
	if !strings.HasPrefix(s, "\x1b[") {
		return 0
	}
	for i := 2; i < len(s) && i < maxSGR; i++ {
		c := s[i]
		if c == 'm' {
			return i + 1
		}
		if (c < '0' || c > '9') && c != ';' && c != ':' {
			break
		}
	}
	return 0
}

// Keep the full escape on one side of a storage or replay boundary.
func sgrBoundary(text string, pos int) int {
	lo := max(0, pos-maxSGR)
	if i := strings.LastIndexByte(text[lo:pos], '\x1b'); i >= 0 {
		start := lo + i
		if start+sgrLen(text[start:]) > pos {
			return start
		}
	}
	return pos
}

// A row may be the first on screen. Preserve style changes since the last
// reset so that it can be drawn independently of the preceding rows.
func applySGR(active, seq string) string {
	switch seq {
	case sgrReset, "\x1b[m", "\x1b[00m":
		return ""
	}
	if strings.HasPrefix(seq, "\x1b[0;") {
		return seq
	}
	if strings.HasSuffix(active, seq) {
		return active
	}
	if len(active)+len(seq) > 512 {
		return compactStyle(active + seq)
	}
	return active + seq
}

func styleAfter(active, text string) string {
	// Most tool output resets at the end of each label or line.
	if i := strings.LastIndexByte(text, '\x1b'); i < 0 {
		return active
	} else if strings.HasPrefix(text[i:], sgrReset) {
		return ""
	}
	for {
		i := strings.IndexByte(text, '\x1b')
		if i < 0 {
			return active
		}
		text = text[i:]
		n := sgrLen(text)
		if n != 0 {
			active = applySGR(active, text[:n])
		}
		text = text[max(n, 1):]
	}
}

// Most lines fit as-is. The UTF-8 byte length is an upper bound on the
// number of printed cells, even before discounting the color codes.
func fitsRow(s string, width int) bool {
	size := len(s)
	for len(s) > 0 {
		c := s[0]
		switch {
		case c >= ' ' && c < 127:
			s = s[1:]
		case c == '\x1b':
			n := sgrLen(s)
			if n == 0 {
				return false
			}
			size -= n
			s = s[n:]
		case c >= utf8.RuneSelf:
			r, n := utf8.DecodeRuneInString(s)
			if (r == utf8.RuneError && n == 1) || (!unicode.IsPrint(r) && r != '\u200d') {
				return false
			}
			s = s[n:]
		default:
			return false
		}
	}
	return size <= width
}

// Never split a grapheme, measure an escape as printable text, or let a style
// escape the visible row. The fast path reuses the original strings.
func appendRows(rows []string, line string, width int, active *string) []string {
	if fitsRow(line, width) {
		prefix := *active
		*active = styleAfter(prefix, line)
		if prefix == "" && *active == "" {
			return append(rows, line)
		}
		suffix := ""
		if *active != "" {
			suffix = sgrReset
		}
		return append(rows, prefix+line+suffix)
	}
	if !utf8.ValidString(line) {
		line = strings.ToValidUTF8(line, "�")
	}
	var b strings.Builder
	b.WriteString(*active)
	col, total := 0, 0
	finish := func() {
		if *active != "" {
			b.WriteString(sgrReset)
		}
		rows = append(rows, b.String())
	}
	write := func(s string, cells int) {
		if col > 0 && col+cells > width {
			finish()
			b.Reset()
			b.WriteString(*active)
			col = 0
		}
		b.WriteString(s)
		col += cells
		total += cells
	}
	for len(line) > 0 {
		if line[0] == '\x1b' {
			n := sgrLen(line)
			if n > 0 {
				*active = applySGR(*active, line[:n])
				b.WriteString(line[:n])
			}
			line = line[max(n, 1):]
			continue
		}
		n := strings.IndexByte(line, '\x1b')
		if n < 0 {
			n = len(line)
		}
		g := graphemes.FromString(line[:n])
		for g.Next() {
			part := g.Value()
			if part == "\t" {
				for range 4 - total%4 {
					write(" ", 1)
				}
				continue
			}
			r, _ := utf8.DecodeRuneInString(part)
			if !unicode.IsPrint(r) {
				continue
			}
			write(part, runewidth.RuneWidth(r))
		}
		line = line[n:]
	}
	finish()
	return rows
}
