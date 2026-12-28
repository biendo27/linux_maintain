package runner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
	"github.com/creack/pty"
	"golang.org/x/term"
)

func (r *Run) Probe(args []string, seconds int, env ...string) (string, bool) {
	return probe(r.ctx, r.home, args, seconds, env...)
}

// The package transaction still sees the original cancellation. Only the
// bounded probes that check and restore a desktop session can outlive it.
type recoveryRun struct{ api.Run }

func (r recoveryRun) Probe(args []string, seconds int, env ...string) (string, bool) {
	return probe(context.WithoutCancel(r.Context()), r.Home(), args, min(seconds, 10), env...)
}

func probe(parent context.Context, home string, args []string, seconds int, env ...string) (string, bool) {
	if parent.Err() != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(seconds)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = home
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	data, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(strings.ToValidUTF8(string(data), "�")), true
}

// Let transactional helpers roll back before escalating to termination.
func stop(pid int, done <-chan error) {
	for _, s := range []struct {
		sig   syscall.Signal
		grace time.Duration
	}{
		{syscall.SIGINT, 45 * time.Second}, {syscall.SIGTERM, 10 * time.Second}, {syscall.SIGKILL, 5 * time.Second},
	} {
		_ = syscall.Kill(-pid, s.sig)
		select {
		case <-done:
			// A failed wrapper may have exited before its grandchildren.
			if syscall.Kill(-pid, 0) == nil {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
			return
		case <-time.After(s.grace):
		}
	}
}

func outputPair(native bool) (*os.File, *os.File, func(), error) {
	if !native {
		r, w, e := os.Pipe()
		return r, w, func() {}, e
	}
	master, slave, err := pty.Open()
	if err != nil {
		return nil, nil, nil, err
	}
	if _, err := term.MakeRaw(int(slave.Fd())); err != nil {
		master.Close()
		slave.Close()
		return nil, nil, nil, err
	}
	resize := func() {
		cols, rows, err := term.GetSize(int(os.Stdout.Fd()))
		if err != nil {
			cols, rows = 80, 24
		}
		_ = pty.Setsize(master, &pty.Winsize{Rows: uint16(max(1, rows)), Cols: uint16(max(1, cols-3))})
	}
	resize()
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	off := make(chan struct{})
	go func() {
		defer close(off)
		for range ch {
			resize()
		}
	}()
	return master, slave, func() { signal.Stop(ch); close(ch); <-off }, nil
}

const maxTail = 65536

type tailBuffer struct{ data []byte }

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.data = append(b.data, p...)
	if len(b.data) > maxTail {
		b.data = b.data[len(b.data)-maxTail:]
	}
	return len(p), nil
}

// Stream to independent consumers. Classification keeps only the final 64 KiB,
// while a cleanup preview must be presented in its entirety.
func execute(ctx context.Context, args []string, opts api.Options, seconds int, out io.Writer) (int, string) {
	if ctx.Err() != nil {
		return 130, "interrupted"
	}
	native := opts.TerminalOutput && term.IsTerminal(1) && term.IsTerminal(2) && os.Getenv("TERM") != "dumb"
	reader, writer, cleanup, err := outputPair(native)
	if err != nil && native {
		// A missing PTY should only cost us color. Fall back before starting
		// the child so a package transaction can never run twice.
		reader, writer, cleanup, err = outputPair(false)
	}
	if err != nil {
		return 127, err.Error()
	}
	defer reader.Close()
	defer cleanup()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = opts.Dir
	cmd.Stdout = writer
	cmd.Stderr = writer
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err = cmd.Start()
	writer.Close()
	if err != nil {
		return 127, fmt.Sprintf("Cannot launch %s: %s", args[0], err)
	}
	var tail tailBuffer
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		// A closed Linux PTY returns EIO instead of EOF.
		_, _ = io.Copy(io.MultiWriter(&tail, out), reader)
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(time.Duration(seconds) * time.Second)
	defer timer.Stop()
	code := 0
	select {
	case err := <-done:
		if err != nil {
			code = cmd.ProcessState.ExitCode()
			if code < 0 {
				code = 128 + int(cmd.ProcessState.Sys().(syscall.WaitStatus).Signal())
			}
		}
	case <-ctx.Done():
		stop(cmd.Process.Pid, done)
		code = 130
	case <-timer.C:
		stop(cmd.Process.Pid, done)
		code = 124
	}
	select {
	case <-drained:
	case <-time.After(time.Second):
		// A detached child can keep the pipe open after the command exits.
		reader.Close()
		<-drained
	}
	return code, string(bytes.ToValidUTF8(tail.data, []byte("�")))
}

func waitFor(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}
