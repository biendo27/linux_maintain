package system

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
)

type blockerRun struct {
	*stageRun
	ctx        context.Context
	authorized bool
}

func (r *blockerRun) Context() context.Context { return r.ctx }
func (r *blockerRun) Renew() bool              { return r.authorized }

func TestClosePackageBlocker(t *testing.T) {
	for _, tc := range []string{"snap", "flatpak", "disabled", "expired", "new session", "changed", "headless", "already reopened", "failed launch", "cancelled"} {
		t.Run(tc, func(t *testing.T) {
			a := desktopFixture(t, &bytes.Buffer{})
			t.Setenv("DISPLAY", ":1")
			t.Setenv("WAYLAND_DISPLAY", "")
			if tc == "headless" {
				t.Setenv("DISPLAY", "")
			}
			if tc == "new session" {
				time.Sleep(30 * time.Millisecond)
			}
			child, done := startDesktopFixture(t, a)
			if tc == "disabled" {
				t.Setenv("MAINTAIN_CLOSE_APPS", "0")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc == "cancelled" {
				cancel()
			}
			r := &blockerRun{newStage(t), ctx, tc != "expired"}
			launches, resolutions := 0, 0
			tool := "snap"
			if tc == "flatpak" {
				tool = "flatpak"
			}
			name := "fixture"
			launch := []string{"/usr/bin/" + tool, "run", name}
			reopened := false
			r.probe = func(args, env []string) (string, bool) {
				if args[0] == "/usr/bin/systemctl" {
					return "257", true
				}
				if args[0] != "/usr/bin/systemd-run" || !slices.Contains(args, "--user") || !slices.Contains(args, "--no-ask-password") || !slices.Equal(args[len(args)-3:], launch) {
					t.Fatal(args)
				}
				launches++
				reopened = tc != "failed launch"
				return "", reopened
			}
			resolve := func(api.Run, string) (blockedApp, bool) {
				resolutions++
				b := blockedApp{name, child.Process.Pid, launch, func() (bool, error) {
					select {
					case <-done:
						return reopened, nil
					default:
						return true, nil
					}
				}}
				return b, tc != "changed" || resolutions == 1
			}
			// The inert child is the only PID the fake resolver can return. Using
			// its start time as the cutoff makes it an eligible preexisting app.
			cutoff := child.Process.Pid
			if tc == "new session" {
				cutoff = os.Getpid()
			}
			restore := handleBlocker(r, tool, "fixture", resolve, cutoff)
			switch tc {
			case "disabled", "expired", "headless", "new session", "changed", "cancelled":
				if restore != nil || child.Process.Signal(syscall.Signal(0)) != nil || launches != 0 {
					t.Fatal("unsafe close")
				}
			default:
				if restore == nil || launches != 0 {
					t.Fatal("no restore or premature launch")
				}
				<-done
				if child.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGTERM {
					t.Fatal("not graceful")
				}
				if tc == "already reopened" {
					reopened = true
				}
				restore()
				if tc == "already reopened" && launches != 0 || tc != "already reopened" && launches != 1 {
					t.Fatal(launches)
				}
				if (r.records["Reopen "+name] == "notice") != (tc == "failed launch") {
					t.Fatal(r.records)
				}
			}
		})
	}
}

func TestMultipleBlockers(t *testing.T) {
	t.Setenv("DISPLAY", ":1")
	a := desktopFixture(t, &bytes.Buffer{})
	targets := map[string]blockedApp{}
	var messages []string
	var cutoff int
	reopened := map[string]bool{}
	for _, name := range []string{"rider", "telegram-desktop"} {
		child, done := startDesktopFixture(t, a)
		cutoff = child.Process.Pid
		message := fmt.Sprintf(`error: cannot refresh "%s": snap "%s" has running apps (%s), pids: %d`, name, name, name, cutoff)
		messages = append(messages, message)
		targets[message] = blockedApp{name, cutoff, []string{"/usr/bin/snap", "run", name}, func() (bool, error) {
			select {
			case <-done:
				return reopened[name], nil
			default:
				return true, nil
			}
		}}
	}
	r := &blockerRun{newStage(t), t.Context(), true}
	r.probe = func(cmd, env []string) (string, bool) {
		if cmd[0] == "/usr/bin/systemctl" {
			return "257", true
		}
		if cmd[0] != "/usr/bin/systemd-run" {
			t.Fatal(cmd)
		}
		reopened[cmd[len(cmd)-1]] = true
		return "", true
	}
	resolve := func(_ api.Run, line string) (blockedApp, bool) { app, ok := targets[line]; return app, ok }
	valid := strings.Join(messages, "\n")
	for _, invalid := range []string{valid + "\nerror: network unavailable", valid + "\n" + messages[0], valid + "\n" + snapDiagnostic} {
		if handleBlockers(r, "snap", invalid, resolve, cutoff) != nil {
			t.Fatal("unsafe batch")
		}
	}
	restore := handleBlockers(r, "snap", valid, resolve, cutoff)
	if restore == nil || len(reopened) != 0 {
		t.Fatal("unexpected retry state", reopened)
	}
	restore()
	if !reopened["rider"] || !reopened["telegram-desktop"] {
		t.Fatal(reopened)
	}
}

func TestOnlyNativeManagersMayCloseApps(t *testing.T) {
	r := newStage(t, "flatpak", "snap")
	t.Setenv("MAINTAIN_CLOSE_APPS", "")
	for _, tool := range []string{"flatpak", "snap"} {
		if packageOptions(tool, snapBlocker).ResolveBlocker != nil {
			t.Fatal("untrusted launcher")
		}
	}
	t.Setenv("PATH", "/usr/bin")
	for _, tc := range []struct {
		tool, label string
		resolve     blockerResolver
	}{{"snap", "Snap", snapBlocker}, {"flatpak", "Flatpak", flatpakBlocker}} {
		if _, err := exec.LookPath(tc.tool); err != nil {
			continue
		}
		refreshManager(r, tc.tool, tc.resolve)
		if r.opts[tc.label].ResolveBlocker == nil || !strings.Contains(r.cmds[tc.label], "LC_ALL=C /usr/bin/"+tc.tool+" ") {
			t.Fatal(r.cmds)
		}
	}
}
