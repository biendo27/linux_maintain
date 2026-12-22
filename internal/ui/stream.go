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
	d                          *Display
	native, flat, colors, open bool
	rail, utfTail, pending     string
	row                        strings.Builder
}

func NewStream(d *Display, name string) io.WriteCloser {
	enabled := colorEnabled()
	return &stream{d: d, colors: enabled, rail: paint("│", "task", enabled) + "  ", flat: name == "Flatpak",
		native: name == "mise tools" && term.IsTerminal(int(os.Stdout.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))}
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
	text = s.pending + text
	s.pending = ""
	var out strings.Builder
	for {
		line, rest, newline := strings.Cut(text, "\n")
		if s.flat {
			s.row.WriteString(line)
			if newline || final {
				row := s.row.String()
				s.row.Reset()
				plain := strings.TrimSpace(Plain(row))
				if flatProgress.MatchString(plain) {
					s.d.progress(plain)
				} else {
					s.d.progress("")
					s.command(&out, row, true)
					if out.Len() > 0 {
						io.WriteString(s.d, out.String())
						out.Reset()
					}
				}
			}
		} else if s.native {
			s.terminal(&out, line, newline, final)
		} else {
			if !newline && !final && strings.HasSuffix(line, "\r") {
				s.pending = "\r"
				line = strings.TrimSuffix(line, "\r")
			}
			s.command(&out, line, newline || final)
		}
		if !newline {
			break
		}
		text = rest
	}
	if out.Len() > 0 {
		io.WriteString(s.d, out.String())
	}
	if final && s.flat {
		s.d.progress("")
	}
}

func (s *stream) command(out *strings.Builder, line string, end bool) {
	if end {
		line = strings.TrimSuffix(line, "\r")
	}
	if line != "" {
		if !s.open {
			out.WriteString(s.rail)
			if s.colors {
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
