package ui

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestStream(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	for _, c := range []struct{ name, data, want string }{
		{"Command", "abc ✓\r\n\nViệt Nam\nxyz", "│  abc ✓\n│  Việt Nam\n│  xyz\n"},
		{"Command", "ok\n", "│  ok\n"},
		{"Command", "", ""},
		{"Command", "abc\xf0", "│  abc�\n"},
		{"Flatpak", "pkg name\nUpdating…\nUpdating… ▍ 2%\nUpdating… █ 100%\nWarning: space below 5%\nUpdates complete.", "│  pkg name\n│  Updating… █ 100%\n│  Warning: space below 5%\n│  Updates complete.\n"},
	} {
		for _, n := range []int{1, 2, 3, 1024} {
			var out bytes.Buffer
			s := NewStream(&Display{out: &out, verbose: true}, c.name)
			for i := 0; i < len(c.data); i += n {
				s.Write([]byte(c.data[i:min(len(c.data), i+n)]))
			}
			s.Close()
			if out.String() != c.want {
				t.Fatalf("%s chunk=%d: got %q, want %q", c.name, n, out.String(), c.want)
			}
		}
	}
}

func TestColorMarkers(t *testing.T) {
	var out bytes.Buffer
	s := stream{d: &Display{out: &out, verbose: true}, rail: paint("│", "task", true) + "  ", colors: true}
	io.WriteString(&s, "WARNING: apt\nline 2\nE: bad\nmise ✓ done\n")
	s.Close()
	rail := "\x1b[1;34m│\x1b[0m  "
	want := rail + "\x1b[33mWARNING:\x1b[0m apt\n" + rail + "line 2\n" + rail + "\x1b[31mE:\x1b[0m bad\n" + rail + "mise \x1b[32m✓\x1b[0m done\n"
	if out.String() != want {
		t.Fatalf("%q", out.String())
	}
}

func TestNativeRedraw(t *testing.T) {
	start := "\x1b[?2026h\x1b[?25l"
	clear := "\x1b[?2026l\x1b[?2026h\r\x1b[1A\x1b[2K\x1b[?25h\x1b[?2026l"
	result := "\x1b[2mmise\x1b[0m All tools are up to date\n"
	text := start + "◜ node\n" + clear + result + "\x1b[?2026h\x1b[?25h\x1b[?2026l"
	for _, n := range []int{1, 3, 12, 1024} {
		var out bytes.Buffer
		log := newTranscript()
		s := stream{d: &Display{out: &out, verbose: true, log: log}, native: true, rail: "│  "}
		for i := 0; i < len(text); i += n {
			s.Write([]byte(text[i:min(i+n, len(text))]))
		}
		s.Close()
		got := out.String()
		if strings.ReplaceAll(got, s.rail, "") != text || strings.Count(got, "│") != 2 || !strings.Contains(got, clear+s.rail+result) || strings.Contains(Plain(got), "\x1b") {
			t.Fatalf("chunk=%d: %q", n, got)
		}
		out.Reset()
		log.replay(&out, 0, 0)
		if got := out.String(); got != s.rail+result {
			t.Fatalf("replay: %q", got)
		}
	}
}
