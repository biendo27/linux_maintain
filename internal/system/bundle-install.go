package system

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

func (a app) privileged(tool string, args ...string) error {
	cmd := a.command(append([]string{"sudo", "-n", filepath.Join(a.bin, tool)}, args...)...)
	cmd.Stderr = os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	if tool == "mv" {
		// The parent sends SIGINT to the whole helper group on cancellation.
		// Finish this one rename before testing which inode needs restoration.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	return toolError("sudo", cmd.Run())
}

var privateSuffix = regexp.MustCompile("^[A-Za-z0-9]{10}$")

// Keep the backup in a root-only directory on the target filesystem. Each
// exchange is an atomic rename. Older mv implementations fail before writing.
func (a app) prepareSwap() (string, error) {
	prefix := filepath.Join(filepath.Dir(a.root), ".maintain-"+a.name+".")
	dir, err := a.output("sudo", "-n", filepath.Join(a.bin, "mktemp"), "-d", "--", prefix+"XXXXXXXXXX")
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(dir, prefix) || !privateSuffix.MatchString(strings.TrimPrefix(dir, prefix)) {
		return "", errors.New("invalid private staging directory")
	}
	return dir, nil
}

type swapEntry struct {
	next, live string
	old        os.FileInfo
}

func (a app) exchange(e swapEntry) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 5*time.Second)
	defer cancel()
	a.ctx = ctx
	return a.privileged("mv", "-T", "--exchange", "--no-copy", "--", e.next, e.live)
}

func (a app) installBundle(dir, exe string, local installed, latest string, names []string, active bool) (result error) {
	if err := a.validBundle(dir); err != nil {
		return err
	}
	backup, err := a.prepareSwap()
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if keep {
			result = fmt.Errorf("installation recovery incomplete, inspect %s: %w", backup, result)
			return
		}
		clean, cancel := a.recovery()
		defer cancel()
		if err := clean.privileged("rm", "-rf", "--", backup); err != nil {
			result = errors.Join(result, fmt.Errorf("cannot clean staging directory %s: %w", backup, err))
		}
	}()
	lib := filepath.Join(backup, "lib")
	if err := a.privileged("cp", "-RP", "--no-preserve=ownership", "--", dir, lib); err != nil {
		return err
	}
	if err := a.privileged("chmod", "-R", "u=rwX,go=rX", "--", lib); err != nil {
		return err
	}
	entries := []swapEntry{{next: lib, live: a.root}}
	if a.name == "ollama" {
		bin := filepath.Join(backup, "bin")
		if err := a.privileged("install", "-m", "0755", "--", exe, bin); err != nil {
			return err
		}
		entries = append(entries, swapEntry{next: bin, live: a.launcher()})
	}
	for i := range entries {
		entries[i].old, err = os.Lstat(entries[i].live)
		if err != nil {
			return err
		}
	}
	if !a.unchanged(local, names, active) {
		return a.ctx.Err()
	}
	if err := a.ctx.Err(); err != nil {
		return err
	}
	// If the group is interrupted just as mv exits, the process status alone
	// cannot tell us whether it exchanged the files. Inspect each live inode.
	attempted := 0
	stopped, restarted := false, false
	defer func() {
		if result == nil {
			return
		}
		restore, cancel := a.recovery()
		defer cancel()
		if restarted {
			if err := restore.stopBundleService(); err != nil {
				keep = true
				result = errors.Join(result, err)
				return
			}
		}
		for i := attempted - 1; i >= 0; i-- {
			entry := entries[i]
			current, err := os.Lstat(entry.live)
			if err == nil && os.SameFile(current, entry.old) {
				continue
			}
			if err == nil {
				err = restore.exchange(entry)
			}
			if err == nil {
				current, err = os.Lstat(entry.live)
				if err == nil && !os.SameFile(current, entry.old) {
					err = errors.New("restored file does not match original")
				}
			}
			if err != nil {
				keep = true
				result = errors.Join(result, err)
			}
		}
		if !keep && stopped {
			if err := restore.startBundleService(local.version); err != nil {
				result = errors.Join(result, fmt.Errorf("previous %s service failed to restart: %w", a.name, err))
			}
		}
	}()
	if active {
		// Prevent new requests between the two exchanges. A previously
		// inactive installation never receives a stop or start command.
		if err := a.stopBundleService(); err != nil {
			// A failed client may have left a queued stop job in systemd.
			stopped = true
			if a.name == "ollama" {
				inspect, cancel := a.recovery()
				pid, checkErr := inspect.ollamaUnit()
				cancel()
				stopped = checkErr != nil || pid == 0
			}
			return err
		}
		stopped = true
	}
	for i, entry := range entries {
		if err := a.ctx.Err(); err != nil {
			return err
		}
		attempted = i + 1
		if err := a.exchange(entry); err != nil {
			return err
		}
	}
	if err := a.verifyBinary(a.launcher(), latest); err != nil {
		return err
	}
	if active {
		restarted = true
		if err := a.startBundleService(latest); err != nil {
			return err
		}
	}
	if err := a.ctx.Err(); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Verified installation: "+latest)
	return nil
}
