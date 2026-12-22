package ui

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

const (
	enter       = "\x1b[?1049h"
	reset       = "\x1b[?2026l\x1b[0m\x1b[?25h"
	leave       = reset + "\x1b[?1049l"
	clearScreen = reset + "\x1b[H\x1b[2J"
)

func size() (int, int) {
	w, h, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || w < 1 || h < 1 {
		return 80, 24
	}
	return w, h
}

type keyboard struct {
	fd          int
	old, active unix.Termios
	pending     string
}

func startKeyboard(foreground bool) *keyboard {
	fd := int(os.Stdin.Fd())
	if foreground {
		pg, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
		if err != nil || pg != unix.Getpgrp() {
			return nil
		}
	}
	attrs, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return nil
	}
	k := &keyboard{fd: fd, old: *attrs, active: *attrs}
	// Preserve ISIG for Ctrl+C. A concurrent handoff must never leave a
	// blocked read waiting for input intended for sudo or confirmation.
	k.active.Lflag &^= unix.ECHO | unix.ICANON
	k.active.Cc[unix.VMIN] = 0
	k.active.Cc[unix.VTIME] = 0
	if k.resume() != nil {
		return nil
	}
	return k
}

func (k *keyboard) resume() error { return unix.IoctlSetTermios(k.fd, unix.TCSETS, &k.active) }
func (k *keyboard) restore()      { unix.IoctlSetTermios(k.fd, unix.TCSETS, &k.old) }

func (k *keyboard) read() (keys []string, ok bool) {
	var buf [128]byte
	n, err := unix.Read(k.fd, buf[:])
	if err != nil {
		return nil, err == unix.EINTR || err == unix.EAGAIN
	}
	if n == 0 {
		// A prompt may consume the byte between poll and a resumed cbreak read.
		// VMIN=0 permits an empty read. The caller checks POLLHUP separately.
		return nil, true
	}
	data := k.pending + string(buf[:n])
	k.pending = ""
	for len(data) > 0 {
		count := 1
		if data[0] == '\x1b' {
			if len(data) == 1 {
				k.pending = data
				break
			}
			if data[1] == '[' || data[1] == 'O' {
				count = 2
				for count < len(data) && data[count] < '@' {
					count++
				}
				if count == len(data) {
					if count < 32 {
						k.pending = data
					}
					break
				}
				count++
			}
		}
		key := strings.Replace(data[:count], "\x1bO", "\x1b[", 1)
		keys = append(keys, key)
		data = data[count:]
	}
	return keys, true
}
