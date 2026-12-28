package appsession

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

var (
	ErrUnsafe  = errors.New("cannot safely identify the running app")
	ErrOptOut  = errors.New("automatic app closing is disabled")
	ErrChanged = errors.New("application session changed during update")
	ErrBusy    = errors.New("application did not finish closing")
)

// Hold PID descriptors instead of signaling numeric PIDs after a download.
// They cannot be redirected to another process if a PID gets reused.
type Session struct {
	target  Target
	handles map[process]int
}

func (s *Session) Release() {
	for proc, fd := range s.handles {
		unix.Close(fd)
		delete(s.handles, proc)
	}
}

func (s *Session) Running() bool { return len(s.handles) != 0 }

// Prepare only observes processes. The caller must verify the release and
// installation plan before asking Shutdown to close anything.
func (t Target) Prepare() (*Session, error) {
	procs, err := t.processes()
	if err != nil {
		return nil, err
	}
	s := &Session{target: t, handles: make(map[process]int)}
	if len(procs) == 0 {
		return s, nil
	}
	if !AutoClose() {
		return nil, ErrOptOut
	}
	for _, p := range procs {
		fd, err := unix.PidfdOpen(p.pid, 0)
		if err != nil {
			s.Release()
			return nil, ErrUnsafe
		}
		main, err := p.main(t)
		if err != nil || (main && isAncestor(p.pid)) {
			unix.Close(fd)
			s.Release()
			return nil, ErrUnsafe
		}
		if main {
			s.handles[p] = fd
		} else {
			unix.Close(fd)
		}
	}
	if !s.Running() {
		return nil, ErrUnsafe
	}
	return s, nil
}

func (s *Session) Shutdown(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now, err := s.target.Prepare()
	if err != nil {
		return ErrChanged
	}
	defer now.Release()
	if !now.Running() {
		return nil
	}
	for p := range now.handles {
		fd, exists := s.handles[p]
		if !exists || unix.PidfdSendSignal(fd, 0, nil, 0) != nil {
			return ErrChanged
		}
	}
	for p := range now.handles {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := unix.PidfdSendSignal(s.handles[p], unix.SIGTERM, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
			return err
		}
	}
	return s.waitIdle(ctx, 12*time.Second)
}

func (s *Session) waitIdle(ctx context.Context, grace time.Duration) error {
	timer := time.NewTimer(grace)
	defer timer.Stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for !s.target.Idle() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return ErrBusy
		case <-tick.C:
		}
	}
	return ctx.Err()
}
