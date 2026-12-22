package ui

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/mattn/go-runewidth"
	"golang.org/x/sys/unix"
)

type browser struct {
	run                   run
	folder                *os.File
	opened                selection
	lines                 []historyRow
	cursor, width, height int
}

func (b *browser) selectRun(r run, state *os.File) {
	b.close()
	*b = browser{run: r, folder: r.folder(state), opened: selection{}}
	for _, g := range r.groups {
		for _, e := range g.entries {
			if len(r.groups) == 1 || e.data["changed"] == true || e.status == "failed" || e.status == "notice" {
				b.opened[g.name] = map[string]bool{}
				break
			}
		}
	}
}

func (b *browser) close() {
	if b.folder != nil {
		b.folder.Close()
	}
}

func (b *browser) wrap(line historyRow) {
	width := max(1, b.width-1)
	indent := ""
	if b.width > 8 {
		indent = "    "
	}
	text := line.text
	prefix := ""
	for {
		remaining := width - len(prefix)
		cut, space := len(text), 0
		for i, r := range text {
			if r == ' ' {
				space = i
			}
			remaining -= runewidth.RuneWidth(r)
			if remaining < 0 {
				if i == 0 {
					continue
				}
				cut = i
				if space > 0 && strings.TrimSpace(text[:space]) != "" {
					cut = space
				}
				break
			}
		}
		line.text = prefix + strings.TrimRight(text[:cut], " ")
		b.lines = append(b.lines, line)
		text = strings.TrimLeft(text[cut:], " ")
		if text == "" {
			break
		}
		prefix = indent
	}
}

func (b *browser) layout(w, h int) {
	b.height = h
	if w != b.width {
		b.width = w
		b.lines = nil
		b.run.rows(b.folder, b.opened, b.wrap)
		if len(b.lines) == 0 {
			b.lines = []historyRow{{text: "No recorded steps."}}
		}
	}
	b.cursor = max(0, min(b.cursor, len(b.lines)-1))
}

func (b *browser) key(key string) {
	page := max(1, b.height-3)
	switch key {
	case "a":
		expand := len(b.opened) != len(b.run.groups)
		b.opened = selection{}
		if expand {
			for _, g := range b.run.groups {
				b.opened[g.name] = map[string]bool{}
			}
		}
		b.cursor, b.width = 0, 0
	case " ", "\r", "\n", "\x1b[M":
		if len(b.run.groups) == 0 {
			return
		}
		k := b.lines[b.cursor].key
		steps, ok := b.opened[k.group]
		if k.step {
			steps[k.name] = !steps[k.name]
		} else if ok {
			delete(b.opened, k.group)
		} else {
			b.opened[k.group] = map[string]bool{}
		}
		for b.cursor > 0 && b.lines[b.cursor-1].key == k {
			b.cursor--
		}
		b.width = 0
	case "k", "\x1b[A":
		b.cursor--
	case "j", "\x1b[B":
		b.cursor++
	case "\x1b[5~":
		b.cursor -= page
	case "\x1b[6~":
		b.cursor += page
	case "\x1b[H", "\x1b[1~":
		b.cursor = 0
	case "\x1b[F", "\x1b[4~":
		b.cursor = len(b.lines) - 1
	}
}

func (b *browser) draw(out io.Writer, current, total int) {
	var frame strings.Builder
	frame.WriteString("\x1b[H\x1b[2J")
	enabled := colorEnabled()
	put := func(n int, value string) {
		if n <= b.height {
			fmt.Fprintf(&frame, "\x1b[%d;1H%s", n, value)
		}
	}
	put(1, "\x1b[1m"+fit(fmt.Sprintf("Run %d/%d · %s", current+1, total, b.run.title()), b.width)+"\x1b[0m")
	source := "History only"
	if b.folder != nil {
		source = "Step output"
	}
	put(2, fit(source+" · "+summary(b.run.groups...), b.width))
	page := max(1, b.height-3)
	top := max(0, min(b.cursor-page/2, len(b.lines)-page))
	for i := top; i < min(len(b.lines), top+page); i++ {
		line := b.lines[i]
		text := paint(line.text, line.role, enabled)
		if i == b.cursor {
			text = "\x1b[7m" + text + "\x1b[0m"
		}
		put(i-top+3, text)
	}
	action := "show all"
	if len(b.opened) == len(b.run.groups) {
		action = "collapse"
	}
	help := "q quit  ←→ run  ↑↓ scroll  Enter toggle  a " + action + "  PgUp/PgDn"
	if runewidth.StringWidth(help) >= b.width {
		help = "q quit  ←→ run  ↵ toggle  a all  ↑↓"
	}
	put(b.height, "\x1b[1m"+fit(help, b.width)+"\x1b[0m")
	fmt.Fprint(out, frame.String())
}

func browse(state *os.File, runs []run, current int, out io.Writer) int {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	k := startKeyboard(false)
	if k == nil {
		return -1
	}
	defer k.restore()
	fmt.Fprint(out, enter, "\x1b[?25l")
	defer fmt.Fprint(out, leave)
	var b browser
	b.selectRun(runs[current], state)
	defer b.close()
	dirty := true
	for {
		select {
		case <-stop:
			return 130
		default:
		}
		w, h := size()
		if dirty || w != b.width || h != b.height {
			b.layout(w, h)
			b.draw(out, current, len(runs))
			dirty = false
		}
		fds := []unix.PollFd{{Fd: int32(k.fd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 100)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return 1
		}
		if n == 0 {
			if k.pending == "\x1b" {
				return 0
			}
			continue
		}
		keys, ok := k.read()
		if fds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
			return 0
		}
		if !ok {
			return 0
		}
		for _, key := range keys {
			switch key {
			case "q", "\x1b", "\x04":
				return 0
			case "h", "l", "\x1b[D", "\x1b[C":
				direction := 1
				if key == "h" || key == "\x1b[D" {
					direction = -1
				}
				current = (current + direction + len(runs)) % len(runs)
				b.selectRun(runs[current], state)
			default:
				b.key(key)
			}
			b.layout(w, h)
			dirty = true
		}
	}
}
