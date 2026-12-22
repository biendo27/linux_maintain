package ui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

type Display struct {
	mu                           sync.Mutex
	out                          io.Writer
	tty, verbose, closed, paused bool
	keys                         *keyboard
	wake                         int
	done                         chan struct{}
	log                          *transcript
	scroll                       *pages
	transient                    string
	lines                        int

	started  time.Time
	stages   []string
	group    string
	steps    map[string]step
	finished map[string]row
}

func New(stages []string, verbose bool) *Display {
	d := &Display{out: os.Stdout, verbose: verbose, started: time.Now(), stages: stages,
		steps: map[string]step{}, finished: map[string]row{}, wake: -1,
		tty: term.IsTerminal(int(os.Stdout.Fd())) && os.Getenv("TERM") != "dumb"}
	if d.tty {
		d.done = make(chan struct{})
		if fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK); err == nil {
			d.wake = fd
		}
		d.keys = startKeyboard(true)
		if d.keys != nil {
			d.log = newTranscript()
			fmt.Fprint(d.out, enter)
			d.redraw()
		}
		go d.tick()
	}
	return d
}

func (d *Display) TTY() bool     { return d.tty }
func (d *Display) Verbose() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.verbose }

func (d *Display) Write(data []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return d.out.Write(data)
	}
	if d.log != nil {
		d.log.write(string(data))
	}
	if d.verbose && d.scroll == nil && !d.paused {
		return d.out.Write(data)
	}
	return len(data), nil
}

func (d *Display) Brief(line string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.clear()
	fmt.Fprintln(d.out, line)
}

func (d *Display) clear() {
	if d.lines != 0 {
		fmt.Fprintf(d.out, "\r\x1b[%dA\x1b[J", d.lines)
		d.lines = 0
	}
}

func (d *Display) progress(text string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.verbose && !d.tty && text == "" && d.transient != "" {
		fmt.Fprintln(d.out, Detail(d.transient, ""))
	}
	d.transient = text
	d.showProgress()
}

func (d *Display) showProgress() {
	if !d.tty || !d.verbose || d.scroll != nil || d.paused {
		return
	}
	d.clear()
	if w, _ := size(); d.transient != "" && w > 4 {
		fmt.Fprintln(d.out, Detail(fit(d.transient, w-4), ""))
		d.lines = 1
	}
}

func (d *Display) Pause(fn func()) {
	d.mu.Lock()
	d.paused = true
	d.clear()
	if d.keys != nil {
		fmt.Fprint(d.out, leave)
		d.keys.restore()
	}
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.paused = false
		if d.keys != nil && !d.closed {
			if d.keys.resume() != nil {
				d.keys = nil
				return
			}
			fmt.Fprint(d.out, enter)
			d.redraw()
		}
	}()
	fn()
}

func (d *Display) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	if d.wake >= 0 {
		unix.Write(d.wake, []byte{1, 0, 0, 0, 0, 0, 0, 0})
	}
	d.mu.Unlock()
	if d.done == nil {
		return
	}
	<-d.done
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.wake >= 0 {
		unix.Close(d.wake)
	}
	d.clear()
	if d.keys != nil && !d.paused {
		fmt.Fprint(d.out, leave)
		d.keys.restore()
		if d.verbose {
			d.replay(0, 0)
		}
	}
	if d.log != nil {
		d.log.close()
	}
}

func (d *Display) replay(limit, cols int) {
	if d.log != nil && d.log.err == nil {
		d.log.replay(d.out, limit, cols)
	}
	if d.log == nil || d.log.err != nil {
		fmt.Fprintln(d.out, "Live replay unavailable. Check maintain --history after this run.")
	}
}

func (d *Display) redraw() {
	d.scroll = nil
	d.lines = 0
	fmt.Fprint(d.out, clearScreen)
	if d.verbose {
		fmt.Fprintln(d.out, "━━ Live log · [v] progress · PgUp scroll")
		w, h := size()
		d.replay(2*h, w)
		d.showProgress()
	} else {
		d.render()
	}
}

func (d *Display) navigate(key string) {
	if key == "v" || key == "V" {
		d.verbose = !d.verbose
		d.redraw()
		return
	}
	if !d.verbose || d.log == nil || d.log.err != nil {
		return
	}
	w, h := size()
	width, page := max(1, w-1), max(1, h-2)
	delta := 0
	switch key {
	case "\x1b[F":
		if d.scroll != nil {
			d.redraw()
		}
		return
	case "\x1b[H":
	case "\x1b[A":
		delta = -1
	case "\x1b[B":
		delta = 1
	case "\x1b[5~":
		delta = -page
	case "\x1b[6~":
		delta = page
	default:
		return
	}
	if d.scroll == nil || d.scroll.width != width {
		if delta > 0 {
			d.redraw()
			return
		}
		d.scroll = newPages(d.log, width)
		if delta < 0 {
			delta -= page
		}
	}
	rows := d.scroll.move(delta, page, key == "\x1b[H")
	if rows == nil || d.log.err != nil {
		d.redraw()
		return
	}
	d.lines = 0
	// Present a complete page in one write, including the screen clear.
	fmt.Fprint(d.out, clearScreen, fit("━━ Log · PgUp/PgDn scroll · End live · [v] progress", width), "\n", strings.Join(rows, "\n"), "\n")
}

func (d *Display) tick() {
	defer close(d.done)
	watch := true
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return
		}
		fd := -1
		if watch && d.keys != nil && !d.paused {
			fd = d.keys.fd
		}
		d.mu.Unlock()
		poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}, {Fd: int32(d.wake), Events: unix.POLLIN}}
		_, err := unix.Poll(poll, 160)
		if err == unix.EINTR {
			continue
		}
		if err != nil || poll[1].Revents != 0 {
			return
		}
		d.mu.Lock()
		if !d.closed && !d.paused {
			if poll[0].Revents != 0 && d.keys != nil {
				keys, ok := d.keys.read()
				watch = ok && poll[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) == 0
				for _, key := range keys {
					d.navigate(key)
				}
			} else if !d.verbose {
				d.render()
			}
		}
		d.mu.Unlock()
	}
}
