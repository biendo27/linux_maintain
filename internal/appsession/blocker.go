package appsession

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// CloseBlocker only accepts an already identified desktop PID. Pin the process
// before asking the package manager's resolver to check the identity again.
func CloseBlocker(ctx context.Context, pid, installer int, confirm func() bool) error {
	if !AutoClose() || pid <= 1 || pid == os.Getpid() || isAncestor(pid) {
		return ErrUnsafe
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return ErrUnsafe
	}
	defer unix.Close(fd)
	start, e1 := started(pid)
	limit, e2 := started(installer)
	dir := "/proc/" + strconv.Itoa(pid)
	var st unix.Stat_t
	if e1 != nil || e2 != nil || start > limit || unix.Stat(dir, &st) != nil || st.Uid != uint32(os.Geteuid()) {
		return ErrUnsafe
	}
	exe := dir + "/exe"
	link, err := os.Readlink(exe)
	if err != nil || strings.HasSuffix(link, " (deleted)") {
		return ErrUnsafe
	}
	old, err := os.Stat(exe)
	if err != nil || !old.Mode().IsRegular() || !confirm() {
		return ErrChanged
	}
	current, err := os.Stat(exe)
	if err != nil || !os.SameFile(old, current) {
		return ErrChanged
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0); err != nil {
		return err
	}
	// Once signalled, observe the actual exit even if the user cancels the
	// update, so the caller can restore the closed app. Never escalate.
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	until := time.Now().Add(12 * time.Second)
	for time.Now().Before(until) {
		n, err := unix.Poll(fds, 200)
		if err != nil && err != unix.EINTR {
			return err
		}
		if n > 0 && fds[0].Revents&unix.POLLIN != 0 {
			return nil
		}
	}
	return ErrBusy
}
