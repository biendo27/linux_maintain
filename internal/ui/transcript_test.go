package ui

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func fullLog(tb testing.TB) *transcript {
	tb.Helper()
	log := newTranscript()
	tb.Cleanup(log.close)
	for i := 0; i < 100000; i++ {
		log.write(fmt.Sprintf("row-%06d · Việt Nam\n", i))
	}
	if log.file == nil || log.err != nil || len(log.recent) >= 2*blockSize {
		tb.Fatalf("spill: err=%v recent=%d", log.err, len(log.recent))
	}
	return log
}

func TestReplayWindow(t *testing.T) {
	log := fullLog(t)
	var out bytes.Buffer
	log.replay(&out, 60, 120)
	if strings.Count(out.String(), "\n") != 60 || !strings.HasPrefix(out.String(), "row-099940") {
		t.Fatal(out.String())
	}
	p := newPages(log, 100)
	if got := p.move(-56, 28, false)[0]; got != "row-099944 · Việt Nam" {
		t.Fatal(got)
	}
	if got := p.move(0, 28, true)[0]; got != "row-000000 · Việt Nam" {
		t.Fatal(got)
	}
	if stats, err := os.ReadFile("/proc/self/status"); err == nil {
		for line := range strings.SplitSeq(string(stats), "\n") {
			if strings.HasPrefix(line, "VmRSS:") || strings.HasPrefix(line, "VmHWM:") {
				t.Log(line)
			}
		}
	}
	// Closing the spool simulates an unavailable archive. Recent views still
	// render without reading even one old block.
	log.file.Close()
	out.Reset()
	log.replay(&out, 60, 120)
	if !strings.HasPrefix(out.String(), "row-099940") || log.err != nil {
		t.Fatal("read archive while toggling")
	}
	newPages(log, 100).move(-56, 28, false)
	if log.err != nil {
		t.Fatal(log.err)
	}
}

func TestFrozenPages(t *testing.T) {
	var lines []string
	for i := 0; i < 1509; i++ {
		lines = append(lines, fmt.Sprintf("row %d · Việt Nam", i))
	}
	log := newTranscript()
	log.write(strings.Join(lines, "\n") + "\n")
	p := newPages(log, 80)
	log.write(strings.Repeat("live\n", 400))
	top := len(lines)
	for _, delta := range []int{-56, -1, -28, -308, -28, -400, -28, -1, -80, -999, 1, 112, 28, 347, 512, 470} {
		top = max(0, top+delta)
		if got := p.move(delta, 28, false); !slices.Equal(got, lines[top:top+28]) {
			t.Fatalf("top=%d: %v", top, got)
		}
	}
	if p.move(28, 28, false) != nil {
		t.Fatal("end did not return to live view")
	}
}

func TestPageWrappingAndFrames(t *testing.T) {
	log := newTranscript()
	log.write(strings.Repeat("head\n", 127) + "\x1b[35m001122334455\x1b[0m\n\n" + strings.Repeat("tail\n", 200))
	p := newPages(log, 4)
	p.move(0, 6, true)
	if got := p.move(126, 6, false); !slices.Equal(got, []string{"head", "\x1b[35m0011\x1b[0m", "\x1b[35m2233\x1b[0m", "\x1b[35m4455\x1b[0m", "", "tail"}) {
		t.Fatal(got)
	}
	log.write("│ old 1\n│ old 2\n\r\x1b[")
	log.write("2A\x1b[2K│ done\npartial")
	var out bytes.Buffer
	log.replay(&out, 180, 80)
	if out.String() != strings.Repeat("tail\n", 179)+"│ done\npartial" {
		t.Fatal(out.String())
	}
}

func TestLongRows(t *testing.T) {
	log := newTranscript()
	defer log.close()
	chunk := strings.Repeat("a", 8191) + "ệ"
	log.write("first\n")
	for range 256 {
		log.write(chunk)
		if log.runes > segment {
			t.Fatalf("pending %d", log.runes)
		}
	}
	var out bytes.Buffer
	log.replay(&out, 60, 120)
	if !utf8.Valid(out.Bytes()) || out.Len() > 10000 || !strings.HasSuffix(out.String(), chunk) {
		t.Fatal("bad window")
	}
	log.write(" done\nnext\n" + chunk + "\nlast\n")
	out.Reset()
	log.replay(&out, 0, 0)
	if out.String() != "first\n"+strings.Repeat(chunk, 256)+" done\nnext\n"+chunk+"\nlast\n" {
		t.Fatal("incomplete replay")
	}
}

func TestReplayFailure(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir()+"/unavailable")
	var out bytes.Buffer
	d := &Display{out: &out, log: newTranscript()}
	if _, err := io.WriteString(d, strings.Repeat("x", 2<<20)); err != nil {
		t.Fatal(err)
	}
	d.navigate("v")
	io.WriteString(d, "still running")
	if !strings.Contains(out.String(), "replay unavailable") || !strings.Contains(out.String(), "still running") {
		t.Fatal("unable to recover from spool failure")
	}
}

func BenchmarkTranscript100K(b *testing.B) {
	log := fullLog(b)
	b.Run("toggle", func(b *testing.B) {
		for b.Loop() {
			log.replay(io.Discard, 60, 120)
		}
	})
	b.Run("page", func(b *testing.B) {
		for b.Loop() {
			newPages(log, 100).move(-56, 28, false)
		}
	})
	b.Run("home", func(b *testing.B) {
		for b.Loop() {
			newPages(log, 100).move(0, 28, true)
		}
	})
}
