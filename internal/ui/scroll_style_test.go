package ui

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPageColorWrap(t *testing.T) {
	const rgb = "\x1b[1;38;2;0;80;200m"
	const indexed = "\x1b[48;5;120m"
	const colon = "\x1b[38:2::33:0:44m"
	for _, tc := range []struct {
		label string
		width int
		text  string
		want  []string
	}{
		{"no width for SGR", 6, rgb + "cảnh" + sgrReset + " ✓", []string{rgb + "cảnh" + sgrReset + " ✓"}},
		{"tab stops", 4, indexed + "界\tXY" + sgrReset, []string{indexed + "界  " + sgrReset, indexed + "XY" + sgrReset}},
		{"combining marks", 2, colon + "aê\u0323bc" + sgrReset, []string{colon + "aê\u0323" + sgrReset, colon + "bc" + sgrReset}},
		{"emoji", 3, rgb + "A👨‍💻xy" + sgrReset, []string{rgb + "A👨‍💻" + sgrReset, rgb + "xy" + sgrReset}},
		{"controls", 80, "\x1b[?25m\x1b[2J\x1b[2A\x1b]0;hidden\a\x07" + rgb + "ok" + sgrReset, []string{rgb + "ok" + sgrReset}},
		{"bad utf8", 80, rgb + "a\xffb" + sgrReset, []string{rgb + "a�b" + sgrReset}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			log := newTranscript()
			defer log.close()
			log.write(tc.text + "\n")
			p := newPages(log, tc.width)
			if got := p.move(0, 9, true); !slices.Equal(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestScrollColorsCrossBlocks(t *testing.T) {
	const fg = "\x1b[38;5;210m"
	log := newTranscript()
	defer log.close()
	log.write(strings.Repeat("plain\n", blockSize-1) + fg + "start\n")
	log.write(strings.Repeat("colored\n", blockSize*2+3))
	log.write("stop" + sgrReset + "\nplain\nend\n")
	p := newPages(log, 80)
	p.move(0, 2, true)
	log.write(strings.Repeat("new\n", blockSize*3))
	for _, delta := range []int{blockSize, blockSize, -blockSize, blockSize} {
		got := p.move(delta, 2, false)
		if len(got) != 2 || got[0] != fg+"colored"+sgrReset {
			t.Fatalf("delta %d, got %q", delta, got)
		}
	}
	if got := p.move(blockSize+2, 3, false); !slices.Equal(got, []string{fg + "colored" + sgrReset, fg + "stop" + sgrReset, "plain"}) {
		t.Fatalf("style crossed reset or snapshot changed: %q", got)
	}
	if p.move(1, 3, false) != nil {
		t.Fatal("expected live view when reaching the bottom of the frozen page")
	}
}

func TestEndRestoresColorBeforeWindow(t *testing.T) {
	log := newTranscript()
	defer log.close()
	log.write("\x1b[33mstart\n" + strings.Repeat("more\n", 310))
	var out bytes.Buffer
	log.replay(&out, 30, 80)
	if out.String() != "\x1b[33m"+strings.Repeat("more\n", 30) {
		t.Fatalf("replay: %q", out.String())
	}
}

func TestScrollAtSegmentBoundary(t *testing.T) {
	const rgb = "\x1b[38;2;0;80;200m"
	for _, tokens := range []string{rgb + "ệ" + sgrReset, "ệ"} {
		for split := 1; split < len(tokens); split++ {
			log := newTranscript()
			start := strings.Repeat("a", segment-1)
			log.write(start + tokens[:split])
			log.write(tokens[split:] + "\n")
			var replay bytes.Buffer
			log.replay(&replay, 0, 0)
			if replay.String() != start+tokens+"\n" {
				t.Fatalf("split %d: damaged replay", split)
			}
			p := newPages(log, segment+32)
			rows := p.move(0, 3, true)
			log.close()
			for _, row := range rows {
				if !utf8.ValidString(row) || strings.Contains(Plain(row), "\x1b") {
					t.Fatalf("split %d: unsafe row", split)
				}
			}
			if Plain(strings.Join(rows, "")) != start+"ệ" {
				t.Fatalf("split %d: damaged text", split)
			}
			if strings.HasPrefix(tokens, rgb) && !strings.Contains(strings.Join(rows, ""), rgb+"ệ") {
				t.Fatalf("split %d: missing RGB", split)
			}
		}
	}
}

func TestCompactLongColorHistory(t *testing.T) {
	const foreground = "\x1b[38;2;10;0;80m"
	attrs := "\x1b[1m" + foreground + strings.Repeat("\x1b[44m\x1b[45m", 200)
	state := styleAfter("", attrs)
	if len(state) > 512 || !strings.Contains(state, foreground) || !strings.Contains(state, "\x1b[1m") || !strings.HasSuffix(state, "\x1b[45m") {
		t.Fatalf("lost style: %q", state)
	}
	if got := compactStyle("\x1b[1;31;4;48;5;0m\x1b[39;22m"); got != "\x1b[4m\x1b[48;5;0m" {
		t.Fatalf("partial reset: %q", got)
	}
	if got := compactStyle("\x1b[6;38;02;0;80;0m\x1b[25m"); got != "\x1b[38;02;0;80;0m" {
		t.Fatalf("blink reset or zero-padded RGB: %q", got)
	}
}
