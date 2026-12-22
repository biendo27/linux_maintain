package projects

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

var errGroupActive = errors.New("cannot confirm AgentKit process group stopped")

// A process can disappear before /proc/<pid>/stat opens (ENOENT) or
// after it opens but before the read finishes (ESRCH).
func processGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH)
}

// A killed grandchild may remain a zombie until its new parent reaps it.
// Only live group members can still modify the project.
func groupActive(group int) (bool, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		pgid, err := unix.Getpgid(pid)
		if err != nil && !processGone(err) {
			return false, err
		}
		if err != nil || pgid != group {
			continue
		}
		data, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if processGone(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		// The command name in parentheses may itself contain spaces or ')'.
		fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
		if len(fields) < 3 {
			return false, errors.New("malformed process status")
		}
		if fields[2] == strconv.Itoa(group) && fields[0] != "Z" && fields[0] != "X" {
			return true, nil
		}
	}
	return false, nil
}

func stopGroup(group int) error {
	forceAt := time.Now().Add(time.Second)
	deadline := forceAt.Add(time.Second)
	if err := unix.Kill(-group, unix.SIGTERM); err != nil && !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("%w: %v", errGroupActive, err)
	}
	// A process can fork and exit while /proc is being enumerated. A quiet
	// scan only ends the grace period. Always signal the entire pinned group
	// with SIGKILL before relying on a fresh scan to allow rollback.
	for time.Now().Before(forceAt) {
		if active, err := groupActive(group); err != nil || !active {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for {
		if err := unix.Kill(-group, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
			return fmt.Errorf("%w: %v", errGroupActive, err)
		}
		active, err := groupActive(group)
		if err != nil {
			return fmt.Errorf("%w: %v", errGroupActive, err)
		}
		if !active {
			return nil
		}
		if time.Now().After(deadline) {
			return errGroupActive
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Keep the leader unreaped while signaling its private group so its PID
// cannot be recycled as an unrelated group ID. Stop leftover writers even
// if the refresh leader exits before cancellation reaches us.
func runAK(ctx context.Context, cmd *exec.Cmd, refresh bool) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	pid := cmd.Process.Pid
	exited := make(chan error, 1)
	go func() {
		var info unix.Siginfo
		for {
			err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
			if err != unix.EINTR {
				exited <- err
				return
			}
		}
	}()
	var cause error
	select {
	case cause = <-exited:
	case <-ctx.Done():
		cause = ctx.Err()
	}
	if cause != nil || refresh {
		if err := stopGroup(pid); err != nil {
			// Preserve the snapshot instead of racing an unconfirmed writer.
			go cmd.Wait()
			return nil, "", err
		}
	}
	err := cmd.Wait()
	if cause != nil {
		err = cause
	}
	return stdout.Bytes(), stderr.String(), err
}
