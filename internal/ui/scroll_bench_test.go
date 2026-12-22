package ui

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

// Match the mixed styles, reset sequences and wide characters emitted by tools.
func BenchmarkColor100K(b *testing.B) {
	log := newTranscript()
	b.Cleanup(log.close)
	for i := 0; i < 100000; i++ {
		log.write(fmt.Sprintf("\x1b[1;34m│\x1b[0m  \x1b[33mWARN\x1b[0m row-%06d · Việt Nam · \x1b[38;2;10;120;0m更新\x1b[0m\n", i))
	}
	if log.err != nil || log.file == nil {
		b.Fatal("spool failed", log.err)
	}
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
	b.Run("arrows", func(b *testing.B) {
		p := newPages(log, 100)
		for b.Loop() {
			if p.top == 0 && p.index == 0 {
				p = newPages(log, 100)
			}
			strings.Join(p.move(-1, 28, false), "\n")
		}
	})
}
