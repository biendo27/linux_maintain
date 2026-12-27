package ui

import (
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

var (
	flatProgress = regexp.MustCompile(`^(?:(?:Updating|Installing|Uninstalling)(?: \d+/\d+)?(?:…|\.{3})|[^:\t\n]+(?:…|\.{3})[\s▀-▟]*\d{1,3}\s*%(?:\s.*)?)$`)
	leadingANSI  = regexp.MustCompile(`^(?:` + ansiPattern + `)`)
)

type stream struct {
	d                      *Display
	native, colors, open   bool
	saved                  io.Writer
	rows                   commandRows
	showing, active        string
	rail, utfTail, pending string
	row                    strings.Builder
}

func NewStream(d *Display, name string) io.WriteCloser {
	return NewLoggedStream(d, name, nil)
}

// NewLoggedStream shares the committed rows between live output and the
// private log. The runner separately keeps the raw tail for classification.
func NewLoggedStream(d *Display, name string, saved io.Writer) io.WriteCloser {
	enabled := colorEnabled()
	rows := commandRows{name: name}
	return &stream{
		d: d, colors: enabled, rail: paint("│", "task", enabled && !rows.apt()) + "  ",
		rows: rows, saved: saved,
		native: name == "mise tools" && os.Getenv("TERM") != "dumb" && term.IsTerminal(int(os.Stdout.Fd())) && term.IsTerminal(int(os.Stderr.Fd())),
	}
}

func (s *stream) Write(p []byte) (int, error) {
	text := s.utfTail + string(p)
	// Keep only an incomplete trailing rune for the next read.
	start := len(text) - 1
	for start > 0 && !utf8.RuneStart(text[start]) && len(text)-start < utf8.UTFMax {
		start--
	}
	s.utfTail = ""
	if start >= 0 && !utf8.FullRuneInString(text[start:]) {
		s.utfTail = text[start:]
		text = text[:start]
	}
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "�")
	}
	s.render(text, false)
	return len(p), nil
}

func (s *stream) Close() error {
	s.render(strings.ToValidUTF8(s.utfTail, "�"), true)
	return nil
}

func (s *stream) render(text string, final bool) {
	if !s.native {
		text = s.pending + text
		s.pending = ""
		// A split CRLF terminates a real row, even if it ends in a percent.
		if !final && strings.HasSuffix(text, "\r") {
			text = text[:len(text)-1]
			s.pending = "\r"
		}
		s.renderRows(text, final)
		return
	}
	if s.saved != nil && text != "" {
		io.WriteString(s.saved, text)
	}
	text = s.pending + text
	s.pending = ""
	var out strings.Builder
	for {
		line, rest, newline := strings.Cut(text, "\n")
		s.terminal(&out, line, newline, final)
		if !newline {
			break
		}
		text = rest
	}
	if out.Len() > 0 {
		io.WriteString(s.d, out.String())
	}
}

// mise emits cursor movement before each new frame. Place the rail after
// movement and before the first text or color, including across split reads.
func (s *stream) terminal(out *strings.Builder, line string, newline, final bool) {
	if !s.open {
		for len(line) > 0 {
			if line[0] == '\r' {
				out.WriteByte('\r')
				line = line[1:]
				continue
			}
			if line[0] != '\x1b' {
				break
			}
			seq := leadingANSI.FindString(line)
			if seq == "" {
				if !newline && !final {
					s.pending = line
					return
				}
				if final {
					out.WriteString(line)
					return
				}
				break
			}
			if strings.HasSuffix(seq, "m") {
				break
			}
			out.WriteString(seq)
			line = line[len(seq):]
		}
		if line != "" {
			out.WriteString(s.rail)
			s.open = true
		}
	}
	out.WriteString(line)
	if newline || final && s.open {
		if !s.open {
			out.WriteString(strings.TrimRight(s.rail, " "))
		}
		out.WriteByte('\n')
		s.open = false
	}
}

// APT can start a color on one line and emit the reset on a line of its
// own. Keep that state even when the row filter discards the empty line.
// End each visible row in the default style so the rail and UI stay neutral.
func (s *stream) aptLine(line string, end bool) string {
	if !s.colors {
		return Plain(line)
	}
	line = clean(line)
	prefix := s.active
	s.active = styleAfter(prefix, line)
	if !s.open {
		line = prefix + line
	}
	if end && s.active != "" {
		line += sgrReset
	}
	return line
}

func (s *stream) command(out *strings.Builder, line string, end bool) {
	if line != "" {
		if !s.open {
			out.WriteString(s.rail)
			if s.colors && !s.rows.apt() {
				line = highlight(line)
			}
			s.open = true
		}
		out.WriteString(line)
	}
	if end && s.open {
		out.WriteByte('\n')
		s.open = false
	}
}

// Keep unframed messages streaming for other commands. Only wait for
// text that may be a redraw, or needs a complete row for progress filtering.
func (s *stream) bufferRow(part string) bool {
	if s.open || s.row.Len()+len(part) > 16<<10 {
		return false
	}
	if s.rows.apt() || s.rows.name == "Flatpak" || s.row.Len() > 0 {
		return true
	}
	part = strings.TrimSpace(part)
	return part == "" || part[0] == '(' || part[0] == '\x1b' || part[0] >= '0' && part[0] <= '9'
}

// A progress frame is drawn outside the log and transcript. Clear the
// previous frame before writing any stable rows, then draw the latest.
func (s *stream) flush(out *strings.Builder) {
	if out.Len() > 0 {
		if s.showing != "" {
			s.d.progress("")
			s.showing = ""
		}
		io.WriteString(s.d, out.String())
		out.Reset()
	}
	// Only the serialized package stages own the live progress line.
	if s.d.tty && (s.rows.apt() || s.rows.name == "Flatpak") && s.showing != s.rows.progress {
		s.d.progress(s.rows.progress)
		s.showing = s.rows.progress
	}
}

func (s *stream) renderRows(text string, final bool) {
	var out, saved strings.Builder
	emit := func(line string, end bool) {
		if s.saved != nil {
			saved.WriteString(line)
			if end {
				saved.WriteByte('\n')
			}
		}
		s.command(&out, line, end)
	}
	for len(text) > 0 || final && (s.row.Len() > 0 || s.open) {
		i := strings.IndexAny(text, "\r\n")
		var line string
		overwrite := false
		if i < 0 {
			line, text = text, ""
		} else {
			line, text = text[:i], text[i:]
			overwrite = text[0] == '\r' && !strings.HasPrefix(text, "\r\n")
			text = strings.TrimPrefix(strings.TrimPrefix(text, "\r"), "\n")
		}
		if i < 0 && !final && s.bufferRow(line) {
			s.row.WriteString(line)
			break
		}
		if s.row.Len() > 0 {
			s.row.WriteString(line)
			line = s.row.String()
			s.row.Reset()
		}
		previous := s.rows.progress
		end := i >= 0 || final
		if s.rows.apt() {
			line = s.aptLine(line, end)
		}
		if !s.open && end && !s.rows.keep(line, overwrite) {
			// Flatpak uses complete lines for each stage of its progress.
			if s.rows.name == "Flatpak" {
				s.flush(&out)
			}
			continue
		}
		if previous != "" && s.rows.name == "Flatpak" && !s.d.tty {
			s.command(&out, previous, true)
		}
		if !end {
			s.rows.progress, s.rows.lastFetch = "", ""
		}
		emit(line, end)
	}
	if final && s.rows.progress != "" {
		if s.rows.name != "Flatpak" {
			emit(s.rows.progress, true)
		} else if !s.d.tty {
			s.command(&out, s.rows.progress, true)
		}
		s.rows.progress = ""
	}
	if saved.Len() > 0 {
		io.WriteString(s.saved, saved.String())
	}
	s.flush(&out)
}
