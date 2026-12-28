package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/biendo27/linux_maintain/internal/runner"
	"github.com/biendo27/linux_maintain/internal/state"
	"github.com/creack/pty"
)

func TestMain(m *testing.M) {
	if os.Getenv("MAINTAIN_CLI_TEST_CHILD") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

// Subprocesses have an isolated home, no DBus, and no real package managers.
type fixture struct{ home, bin, dir string }

func setup(t *testing.T) fixture {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "mo"), []byte(`#!/bin/sh
echo "$*" >> "$HOME/calls"
case "$*" in
  --version) echo 'Mole version 1.0.0' ;;
  clean\ --dry-run)
    echo FIRST
    printf '%070000d\n' 1
    echo LAST
    exit "${PREVIEW_EXIT:-0}"
  ;;
  optimize) echo '  ◎ 2 services failed' ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	return fixture{home, bin, filepath.Join(home, "state/update-all")}
}

func (f fixture) command(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Dir = f.home
	cmd.Env = []string{"MAINTAIN_CLI_TEST_CHILD=1", "HOME=" + f.home, "PATH=" + f.bin, "TERM=xterm", "NO_COLOR=1", "XDG_STATE_HOME=" + filepath.Join(f.home, "state"), "GORACE=atexit_sleep_ms=0"}
	return cmd
}

func read(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func (f fixture) invoke(t *testing.T, code int, args ...string) string {
	t.Helper()
	cmd := f.command(t, args...)
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
		t.Fatalf("%v: %v %.2000s", args, err, out)
	}
	return string(out)
}

func TestModes(t *testing.T) {
	for _, mode := range []string{"auto", "full", "clean", "update", "optimize", "check"} {
		t.Run(mode, func(t *testing.T) {
			args := []string{"--dry-run"}
			if mode != "auto" {
				args = append(args, "--"+mode)
			}
			f := setup(t)
			out := f.invoke(t, 0, args...)
			if !strings.Contains(out, "dry run · "+mode) {
				t.Fatal(out)
			}
			for label, want := range map[string]bool{
				"mo update":          mode == "auto" || mode == "full" || mode == "update",
				"mo clean --dry-run": mode == "clean",
				"Auto cleanup":       mode == "auto" || mode == "full",
				"mo optimize":        mode == "auto" || mode == "full" || mode == "optimize",
				"Health":             mode != "clean" && mode != "optimize",
				"Inventory":          false,
				"Firmware":           false,
				"APT review":         false,
			} {
				if strings.Contains(out, label) != want {
					t.Errorf("%s: %s", label, out)
				}
			}
			f.invoke(t, 0, "--history")
			for _, path := range []string{f.dir, filepath.Join(f.home, "calls")} {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("read-only mode wrote", path)
				}
			}
		})
	}
}

func TestDryRunWithRecentSchedule(t *testing.T) {
	f := setup(t)
	// Reuse Mole's call log to detect any execution during preview.
	for _, tool := range []string{"apt", "fwupdmgr"} {
		if err := os.Symlink("mo", filepath.Join(f.bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	// Storage previews can inventory installed apps but must never change them.
	for _, tool := range []string{"flatpak", "snap"} {
		body := `#!/bin/sh
case "$*" in
  list|"list --app --columns=application") exit 0 ;;
  *) echo "$*" >> "$HOME/calls"; exit 1 ;;
esac
`
		if err := os.WriteFile(filepath.Join(f.bin, tool), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(f.dir, 0700); err != nil {
		t.Fatal(err)
	}
	apps := []string{"ollama", "vicinae", "discord", "orca-ide", "openscreen"}
	now := time.Now().Unix()
	dates := map[string]any{"weekly": now, "monthly": now, "optimize": now}
	for _, name := range apps {
		dates["app-"+name] = now
	}
	if err := state.SaveSchedule(f.dir, dates); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.dir, "schedule.json")
	before := read(t, path)
	for _, mode := range []string{"auto", "update", "full", "check", "clean", "optimize"} {
		t.Run(mode, func(t *testing.T) {
			args := []string{"--dry-run"}
			if mode != "auto" {
				args = append(args, "--"+mode)
			}
			want := mode == "auto" || mode == "update" || mode == "full"
			for run := 1; run <= 2; run++ {
				out := f.invoke(t, 0, args...)
				if strings.Contains(out, "antigravity-tools") {
					t.Fatal("unexpected application in preview", out)
				}
				for _, item := range []string{"App sessions", "Flatpak cleanup", "Snap cleanup", "APT upgrade"} {
					if strings.Contains(out, item) != want {
						t.Errorf("%s missing or unexpected for %s", item, mode)
					}
				}
				if strings.Count(out, "Firmware") != 1 || strings.Contains(out, "APT review") != want {
					t.Errorf("run %d: unexpected firmware or APT preview\n%s", run, out)
				}
				if _, err := os.Stat(filepath.Join(f.home, "calls")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("run %d: dry run executed a tool", run)
				}
				fields := strings.Fields(out)
				for _, name := range apps {
					if slices.Contains(fields, name) != want {
						t.Errorf("run %d: want %s present=%t\n%s", run, name, want, out)
					}
				}
				if read(t, path) != before {
					t.Fatalf("run %d changed the schedule", run)
				}
			}
		})
	}
}

func TestFirmwareReport(t *testing.T) {
	f := setup(t)
	for i, tc := range []struct{ mode, response, want string }{
		{"--optimize", `echo '{"Devices":[{"DeviceId":"PRIVATE"},{"DeviceId":"PRIVATE"}]}'`, "updates available for 2 devices"},
		{"--check", `echo '{"Devices":[]}'`, "no updates in local metadata"},
		{"--optimize", "exit 2", "no updates in local metadata"},
		{"--optimize", `echo '{}'`, "invalid device list"},
		{"--optimize", "exit 1", "could not check local metadata"},
	} {
		script := `#!/bin/sh
echo "$*" >> "$HOME/firmware-calls"
` + tc.response + "\n"
		if err := os.WriteFile(filepath.Join(f.bin, "fwupdmgr"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		// The isolated PATH has no Zsh. Other health failures must not suppress firmware checks.
		code := 0
		if tc.mode == "--check" {
			code = 1
		}
		out := f.invoke(t, code, tc.mode)
		if tc.mode == "--check" && !strings.Contains(strings.Join(strings.Fields(out), " "), "FAIL Zsh syntax and autoload") {
			t.Fatal(out)
		}
		if !strings.Contains(out, tc.want) || strings.Contains(out, "PRIVATE") {
			t.Fatal(out)
		}
		if i == 0 {
			_, summary, _ := strings.Cut(out, "Maintain · Summary")
			if !strings.Contains(summary, tc.want) || !strings.Contains(summary, "fwupdmgr get-updates") {
				t.Fatal(summary)
			}
		}
		history := f.invoke(t, 0, "--history", "1")
		if !strings.Contains(history, tc.want) || strings.Contains(history, "PRIVATE") || strings.Contains(read(t, filepath.Join(f.dir, "history.json")), "PRIVATE") {
			t.Fatal(history)
		}
		const query = "get-updates --json --no-authenticate --no-unreported-check --no-metadata-check\n"
		if got := read(t, filepath.Join(f.home, "firmware-calls")); got != strings.Repeat(query, i+1) {
			t.Fatal(got)
		}
	}
}

func TestInvalidFlags(t *testing.T) {
	for _, args := range []string{"--history --update", "--check --clean", "--history -v", "--history --dry-run", "--history -y", "--history 0", "--history=bad", "--history -1", "--opt", "--clean=yes", "--full --update", "--not-a-flag"} {
		if _, err := parse(strings.Fields(args)); err == nil {
			t.Errorf("accepted %s", args)
		}
	}
	if o, err := parse([]string{"-vy", "--full"}); err != nil || !o.yes || !o.verbose || o.mode != "full" {
		t.Fatal(o, err)
	}
}

func TestDueAndOrder(t *testing.T) {
	f := setup(t)
	if err := os.MkdirAll(f.dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := state.SaveSchedule(f.dir, map[string]any{"weekly": time.Now().Unix(), "optimize": time.Now().Unix(), "monthly": time.Now().Add(-31 * 24 * time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"auto", "full", "check", "clean", "optimize", "update"} {
		r, err := runner.New(t.Context(), f.home, "", "", f.dir, mode)
		if err != nil {
			t.Fatal(err)
		}
		p := schedule(r, false)
		if p.weekly != (mode == "clean" || mode == "full") || p.optimize != (mode == "full" || mode == "optimize") {
			t.Error(mode, p)
		}
		if mode == "auto" && (!schedule(r, true).weekly || !slices.Equal(p.stages(mode), []string{"CLI & maintenance", "System", "Applications", "Developer tools", "Projects", "Shell", "Health"})) {
			t.Fatal("order or low storage")
		}
	}
}

func TestCompatibilityState(t *testing.T) {
	f := setup(t)
	lock, err := state.Lock(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.invoke(t, 1, "--clean"), "already active") {
		t.Fatal("lock not honored")
	}
	lock.Close()
	path := filepath.Join(f.dir, "history.json")
	old := `[{"started":"Earlier","steps":{"AgentKit CLI":{"status":"ok"}},"versions":{"AgentKit":["1","2"]}}]`
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.invoke(t, 0, "--history", "1"), "1 → 2") || read(t, path) != old {
		t.Fatal("history changed")
	}
	out := f.invoke(t, 0, "--optimize")
	if !strings.Contains(out, "2 services failed") || strings.Count(out, "Maintain · Summary") != 1 {
		t.Fatal(out)
	}
	if !strings.Contains(f.invoke(t, 0, "--history=2"), "Earlier") {
		t.Fatal("lost history")
	}
	if !strings.Contains(f.invoke(t, 0, "--history", "1"), "2 services failed") {
		t.Fatal("lost step result")
	}
	dates, err := state.Schedule(f.dir)
	if err != nil || dates["optimize"] == nil {
		t.Fatal(dates, err)
	}
}

func TestNonInteractiveMole(t *testing.T) {
	f := setup(t)
	out := f.invoke(t, 0, "--clean", "-y", "-v")
	if !strings.Contains(out, "FIRST") || !strings.Contains(out, "LAST") || !strings.Contains(out, "interactive confirmation required") {
		t.Fatal("incomplete preview or missing guard")
	}
	if got := read(t, filepath.Join(f.home, "calls")); got != "clean --dry-run\n" {
		t.Fatal(got)
	}
	if strings.Contains(read(t, filepath.Join(f.dir, "history.json")), "FIRST") {
		t.Error("preview leaked into index")
	}
}

func TestInteractiveMole(t *testing.T) {
	for _, answer := range []string{"yes", "no", "changed", "interrupt"} {
		t.Run(answer, func(t *testing.T) {
			f := setup(t)
			cmd := f.command(t, "--clean", "-y")
			master, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 90, Rows: 25})
			if err != nil {
				t.Fatal(err)
			}
			defer master.Close()
			in := bufio.NewReaderSize(master, 128*1024)
			var output strings.Builder
			for !strings.HasSuffix(output.String(), "[no]: ") {
				b, err := in.ReadByte()
				if err != nil {
					t.Fatalf("before prompt: %v %.300s", err, output.String())
				}
				output.WriteByte(b)
			}
			if !strings.Contains(output.String(), "FIRST") || !strings.Contains(output.String(), "LAST") || !strings.Contains(output.String(), "Trash") {
				t.Fatal("incomplete prompt")
			}
			switch answer {
			case "changed":
				dir := filepath.Join(f.home, ".config/mole")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "whitelist"), []byte("Trash"), 0600); err != nil {
					t.Fatal(err)
				}
				fmt.Fprintln(master, "yes")
			case "interrupt":
				fmt.Fprint(master, "\x03")
			default:
				fmt.Fprintln(master, answer)
			}
			rest, _ := io.ReadAll(in)
			err = cmd.Wait()
			if answer == "interrupt" {
				if cmd.ProcessState.ExitCode() != 130 {
					t.Fatalf("interrupt: %v %s", err, rest)
				}
			} else if err != nil {
				t.Fatalf("%v %s", err, rest)
			}
			want := "clean --dry-run\n"
			if answer == "yes" {
				want += "clean\n"
			}
			if calls := read(t, filepath.Join(f.home, "calls")); calls != want {
				t.Fatal(calls)
			}
		})
	}
}

func TestInvalidWhitelist(t *testing.T) {
	f := setup(t)
	dir := filepath.Join(f.home, ".config/mole")
	os.MkdirAll(dir, 0700)
	if err := os.Symlink("missing", filepath.Join(dir, "whitelist")); err != nil {
		t.Fatal(err)
	}
	f.invoke(t, 1, "--clean")
	if _, err := os.Stat(filepath.Join(f.home, "calls")); !os.IsNotExist(err) {
		t.Fatal("unexpected Mole launch")
	}
}

func TestFailedPreview(t *testing.T) {
	f := setup(t)
	cmd := f.command(t, "--clean", "-y")
	cmd.Env = append(cmd.Env, "PREVIEW_EXIT=1")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "preview failed") {
		t.Fatalf("%v %.300s", err, out)
	}
	var runs []struct {
		Steps map[string]struct{ Status string }
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(f.dir, "history.json"))), &runs); err != nil || len(runs) != 1 || runs[0].Steps["Mole clean"].Status != "skipped" {
		t.Fatal(err, runs)
	}
}
