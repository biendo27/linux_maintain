package ui

import (
	"bytes"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	blockSize      = 128
	segment        = 4096
	spillThreshold = 1 << 20
)

// The last one to two blocks stay editable for mise redraws. Older blocks
// have stable offsets, so a page can read them as new output arrives.
type transcript struct {
	mem     bytes.Buffer
	file    *os.File
	offsets []int64
	styles  []string // SGR state at each block offset, including the editable tail
	styled  bool
	recent  []string
	pending strings.Builder
	runes   int
	err     error
}

func newTranscript() *transcript { return &transcript{offsets: []int64{0}, styles: []string{""}} }

func (t *transcript) close() {
	if t.file != nil {
		t.file.Close()
		t.file = nil
	}
}

func (t *transcript) store(text string) {
	if t.err != nil {
		return
	}
	if t.file == nil && t.mem.Len()+len(text) > spillThreshold {
		t.file, t.err = os.CreateTemp("", "maintain-*")
		if t.err != nil {
			return
		}
		// Anonymous spool, removed by the kernel even after an abrupt exit.
		if t.err = os.Remove(t.file.Name()); t.err != nil {
			return
		}
		if _, t.err = t.mem.WriteTo(t.file); t.err != nil {
			return
		}
		t.mem = bytes.Buffer{}
	}
	if t.file != nil {
		_, t.err = t.file.WriteString(text)
	} else {
		t.mem.WriteString(text)
	}
	t.offsets = append(t.offsets, t.offsets[len(t.offsets)-1]+int64(len(text)))
	next := styleAfter(t.styles[len(t.styles)-1], text)
	t.styles = append(t.styles, strings.Clone(next))
}

func (t *transcript) block(index int) string {
	if t.err != nil {
		return ""
	}
	start, end := t.offsets[index], t.offsets[index+1]
	if t.file == nil {
		return string(t.mem.Bytes()[start:end])
	}
	data := make([]byte, end-start)
	_, t.err = t.file.ReadAt(data, start)
	return string(data)
}

func (t *transcript) archive(count int) {
	t.store(strings.Join(t.recent[:count], "\n") + "\n")
	t.recent = t.recent[:copy(t.recent, t.recent[count:])]
}

var (
	replayControl = regexp.MustCompile(ansiPattern + `|[\r\x1b]`)
	cursorUp      = regexp.MustCompile(`\x1b\[(\d{0,6})A`)
)

func clean(text string) string {
	// Colored logs usually contain only SGR. Keep them without the regular
	// expression scan and allocation required for terminal control sequences.
	for remaining := text; ; {
		i := strings.IndexAny(remaining, "\r\x1b")
		if i < 0 {
			return text
		}
		n := sgrLen(remaining[i:])
		if n == 0 {
			break
		}
		remaining = remaining[i+n:]
	}
	return replayControl.ReplaceAllStringFunc(text, func(seq string) string {
		if sgrLen(seq) == len(seq) {
			return seq
		}
		return ""
	})
}

func (t *transcript) replaceFrame(line string) {
	for _, m := range cursorUp.FindAllStringSubmatch(line, -1) {
		count, err := strconv.Atoi(m[1])
		if err != nil {
			count = 1
		}
		for count > 0 && len(t.recent) > 0 {
			last := len(t.recent) - 1
			if !strings.HasPrefix(Plain(t.recent[last]), "│") {
				break
			}
			t.recent = t.recent[:last]
			count--
		}
	}
}

func (t *transcript) write(text string) {
	for len(text) > 0 && t.err == nil {
		line, rest, complete := strings.Cut(text, "\n")
		text = rest
		if !complete || t.pending.Len() > 0 {
			t.pending.WriteString(line)
			t.runes += utf8.RuneCountInString(line)
			if !complete && t.runes <= segment {
				return
			}
			line = t.pending.String()
			t.pending.Reset()
			t.runes = 0
		}
		if strings.Contains(line, "\x1b[") {
			t.styled = true
			if complete {
				t.replaceFrame(line)
			}
		}
		// A read can end partway through an escape on an oversized line.
		// Hold that suffix until the next write rather than dropping its ESC.
		var fragment string
		if !complete {
			// A read may also end inside a UTF-8 rune.
			i := len(line) - 1
			for i > 0 && !utf8.RuneStart(line[i]) && len(line)-i < utf8.UTFMax {
				i--
			}
			if i >= 0 && !utf8.FullRuneInString(line[i:]) {
				line, fragment = line[:i], line[i:]
			}
			if i := strings.LastIndexByte(line, '\x1b'); i >= 0 && len(line)-i < maxSGR && sgrLen(line[i:]) == 0 {
				line, fragment = line[:i], line[i:]+fragment
			}
		}
		line = clean(line)
		if len(line) > segment {
			count := 0
			start := 0
			for i := range line {
				if count == segment {
					if len(t.recent) > 0 {
						t.archive(len(t.recent))
					}
					cut := sgrBoundary(line, i)
					t.store(line[start:cut])
					count = i - cut // a partial SGR consists entirely of ASCII
					start = cut
				}
				count++
			}
			line = line[start:]
		}
		if complete {
			t.recent = append(t.recent, strings.Clone(line))
			if len(t.recent) >= 2*blockSize {
				t.archive(blockSize)
			}
		} else {
			t.pending.WriteString(line)
			t.pending.WriteString(fragment)
			t.runes = utf8.RuneCountInString(line) + utf8.RuneCountInString(fragment)
		}
	}
}

func (t *transcript) replay(out io.Writer, limit, columns int) {
	if limit == 0 {
		for i := 0; i < len(t.offsets)-1 && t.err == nil; i++ {
			io.WriteString(out, t.block(i))
		}
		for _, row := range t.recent {
			io.WriteString(out, row+"\n")
		}
		io.WriteString(out, clean(t.pending.String()))
		return
	}
	budget := max(segment, limit*(columns+24))
	start := max(0, len(t.recent)-limit)
	rows := t.recent[start:]
	active := t.styles[len(t.styles)-1]
	// Scan only up to the last styled line before the visible window.
	for j := start - 1; t.styled && j >= 0; j-- {
		i := strings.LastIndexByte(t.recent[j], '\x1b')
		if i < 0 {
			continue
		}
		if strings.HasPrefix(t.recent[j][i:], sgrReset) {
			active = ""
			break
		}
		for _, row := range t.recent[:j+1] {
			active = styleAfter(active, row)
		}
		break
	}
	tail := clean(t.pending.String())
	if len(rows) > 0 {
		var buf strings.Builder
		size := len(tail) + len(rows)
		for _, row := range rows {
			size += len(row)
		}
		buf.Grow(size)
		for _, row := range rows {
			buf.WriteString(row)
			buf.WriteByte('\n')
		}
		buf.WriteString(tail)
		tail = buf.String()
	}
	need := limit - len(rows)
	for i := len(t.offsets) - 2; i >= 0 && need > 0 && t.err == nil && utf8.RuneCountInString(tail) < budget; i-- {
		block := t.block(i)
		active = t.styles[i]
		n := strings.Count(block, "\n")
		for n > need {
			var skipped string
			skipped, block, _ = strings.Cut(block, "\n")
			active = styleAfter(active, skipped)
			n--
		}
		tail = block + tail
		need -= n
	}
	if len(tail) > budget {
		remaining := budget
		pos := len(tail)
		for remaining > 0 && pos > 0 {
			_, n := utf8.DecodeLastRuneInString(tail[:pos])
			pos -= n
			remaining--
		}
		pos = sgrBoundary(tail, pos)
		active = styleAfter(active, tail[:pos])
		tail = tail[pos:]
	}
	if active != "" {
		io.WriteString(out, active)
	}
	io.WriteString(out, tail)
}
