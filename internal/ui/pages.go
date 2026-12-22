package ui

import "strings"

type pages struct {
	log                     *transcript
	width, last, index, top int
	rows, tail              []string
	// Neighbouring pages frequently share a block while scrolling one row.
	cache [2]struct {
		index int
		rows  []string
	}
}

func newPages(log *transcript, width int) *pages {
	last := len(log.offsets) - 1
	tail := append([]string(nil), log.recent...)
	if s := clean(log.pending.String()); s != "" {
		tail = append(tail, s)
	}
	p := &pages{log: log, width: width, index: last, last: last, tail: tail}
	p.rows = p.load(last)
	p.top = len(p.rows)
	return p
}

func tabs(text string) string {
	if !strings.ContainsRune(text, '\t') {
		return text
	}
	var b strings.Builder
	col := 0
	for _, r := range text {
		if r == '\t' {
			pad := 4 - col%4
			b.WriteString("    "[:pad])
			col += pad
		} else {
			b.WriteRune(r)
			col++
		}
	}
	return b.String()
}

func (p *pages) load(index int) []string {
	slot := &p.cache[index%len(p.cache)]
	if slot.rows != nil && slot.index == index {
		return slot.rows
	}
	lines := p.tail
	if index != p.last {
		lines = strings.Split(strings.TrimSuffix(p.log.block(index), "\n"), "\n")
	}
	rows := make([]string, 0, len(lines))
	active := p.log.styles[index]
	for _, line := range lines {
		rows = appendRows(rows, line, p.width, &active)
	}
	slot.index, slot.rows = index, rows
	return rows
}

// A nil result means forward scrolling reached the live view.
func (p *pages) move(delta, page int, home bool) []string {
	if home {
		p.index, p.top = 0, 0
		p.rows = p.load(0)
	} else {
		p.top += delta
		for p.top < 0 && p.index > 0 {
			p.index--
			p.rows = p.load(p.index)
			p.top += len(p.rows)
		}
		p.top = max(0, p.top)
		for p.top >= len(p.rows) && p.index < p.last {
			p.top -= len(p.rows)
			p.index++
			p.rows = p.load(p.index)
		}
	}
	if p.top > len(p.rows) {
		return nil
	}
	index, rows := p.index, p.rows[p.top:]
	if len(rows) >= page && !(delta > 0 && index == p.last && len(rows) == page) {
		return rows[:page:page]
	}
	visible := make([]string, 0, page)
	for {
		need := page - len(visible)
		if delta > 0 && index == p.last && len(rows) <= need {
			return nil
		}
		visible = append(visible, rows[:min(need, len(rows))]...)
		if len(visible) == page || index == p.last {
			return visible
		}
		index++
		rows = p.load(index)
	}
}
