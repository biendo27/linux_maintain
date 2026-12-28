package system

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/biendo27/linux_maintain/internal/appsession"
)

func desktopFixture(t *testing.T, out *bytes.Buffer) app {
	t.Helper()
	t.Setenv("MAINTAIN_CLOSE_APPS", "")
	a := orca(t, out)
	data, err := os.ReadFile("/usr/bin/sleep")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.root, a.name), data, 0700); err != nil {
		t.Fatal(err)
	}
	return a
}

// Only the temporary copy of sleep can appear in this fixture's process list.
// Reap it promptly so the updater can observe that the desktop has exited.
func startDesktopFixture(t *testing.T, a app) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	path := filepath.Join(a.root, a.name)
	cmd := exec.Command(path, "45")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		<-done
	})
	pid := strconv.Itoa(cmd.Process.Pid)
	if err := os.Symlink("/proc/"+pid, filepath.Join(a.proc, pid)); err != nil {
		t.Fatal(err)
	}
	return cmd, done
}

func TestDesktopSessionUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name, tool, script, message string
		failure                     bool
	}{
		{"verified", "", "", "Verified installation: 2.0.0", false},
		{"check", "", "", "Check only", false},
		{"opt-out", "", "", "automatic app closing disabled", false},
		{"digest", "", "", "Release SHA-256 mismatch", true},
		{"wrong-architecture", "dpkg-deb", `echo 'orca-ide|2.0.0|arm64'`, "Unexpected package", true},
		{"unsafe-plan", "apt-get", `printf 'Inst orca-ide\nRemv other\n'`, "APT would change", false},
		{"expired-ticket", "sudo", `exit 1`, "sudo failed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			a := desktopFixture(t, &out)
			cmd, done := startDesktopFixture(t, a)
			t.Setenv("TEST_DESKTOP_PID", strconv.Itoa(cmd.Process.Pid))
			executable(t, a.bin, "sudo", `
if [ "$*" = "-n -v" ]; then
  [ -f "$FIXTURE/simulation" ] && [ -e "/proc/$TEST_DESKTOP_PID/exe" ] || exit 2
  exit 0
fi
[ ! -e "/proc/$TEST_DESKTOP_PID/exe" ]
echo "$*" > "$FIXTURE/install"`)
			if tc.tool != "" {
				executable(t, a.bin, tc.tool, tc.script)
			}
			if tc.name == "digest" {
				path := filepath.Join(a.bin, "curl")
				script, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, bytes.ReplaceAll(script, []byte("printf offline"), []byte("printf wrong")), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "opt-out" {
				t.Setenv("MAINTAIN_CLOSE_APPS", "0")
			}
			err := a.update(tc.name == "check")
			if (err != nil) != tc.failure || !strings.Contains(out.String()+fmt.Sprint(err), tc.message) {
				t.Fatalf("output %q, error %v", out.String(), err)
			}
			installed := file(filepath.Join(a.work, "install"))
			if tc.name != "verified" {
				if installed || cmd.Process.Signal(syscall.Signal(0)) != nil || strings.Contains(out.String(), "Closing ") {
					t.Fatalf("changed desktop or package: %s", out.String())
				}
				return
			}
			select {
			case <-done:
				if !installed || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGTERM {
					t.Fatalf("installed=%v, exit=%v", installed, cmd.ProcessState)
				}
			case <-time.After(time.Second):
				t.Fatal("desktop did not exit")
			}
		})
	}
}

func TestDesktopSessionLeavesNodeHostAlone(t *testing.T) {
	a := desktopFixture(t, &bytes.Buffer{})
	t.Setenv("ELECTRON_RUN_AS_NODE", "1")
	child, _ := startDesktopFixture(t, a)
	if s, err := a.desktopTarget().Prepare(); !errors.Is(err, appsession.ErrUnsafe) || s != nil {
		t.Fatal("extension host treated as a main window")
	}
	if err := child.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal(err)
	}
}

func TestDesktopSessionChangedOrCanceled(t *testing.T) {
	a := desktopFixture(t, &bytes.Buffer{})
	first, _ := startDesktopFixture(t, a)
	session, err := a.desktopTarget().Prepare()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Release()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := session.Shutdown(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	second, _ := startDesktopFixture(t, a)
	if err := session.Shutdown(t.Context()); !errors.Is(err, appsession.ErrChanged) {
		t.Fatalf("new session: %v", err)
	}
	for _, cmd := range []*exec.Cmd{first, second} {
		if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
			t.Fatalf("desktop closed: %v", err)
		}
	}
}
