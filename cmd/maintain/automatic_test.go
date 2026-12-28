package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/biendo27/linux_maintain/internal/runner"
	"github.com/biendo27/linux_maintain/internal/storage"
	"github.com/creack/pty"
)

// Exercise just the maintenance stage in a real terminal. Never run the
// desktop updaters or package managers, even if installed on the host.
func TestUnattendedWeekly(t *testing.T) {
	if mode := os.Getenv("TEST_WEEKLY_MODE"); mode != "" {
		home := os.Getenv("HOME")
		r, err := runner.New(t.Context(), home, home, filepath.Join(home, "bin/mo"), filepath.Join(home, "state"), mode)
		if err != nil {
			t.Fatal(err)
		}
		p := schedule(r, true)
		if !p.weekly {
			t.Fatal("weekly maintenance not scheduled")
		}
		r.Start(p.stages(mode), true)
		r.SetGroup("CLI & maintenance")
		item := storage.Item{Label: "test choice", Apply: func() error { t.Fatal("optional action executed"); return nil }}
		if got := selectStorage(r, storage.Report{Choices: []storage.Item{item}}); len(got) != 0 {
			t.Fatal(got)
		}
		p.maintain(r, false)
		if r.Finish() != 0 {
			t.Fatal("maintenance failed")
		}
		return
	}
	for _, mode := range []string{"auto", "full"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUnattendedWeekly$")
			cmd.Env = []string{"HOME=" + f.home, "PATH=" + f.bin, "TERM=xterm", "NO_COLOR=1", "GORACE=atexit_sleep_ms=0", "TEST_WEEKLY_MODE=" + mode}
			master, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 25, Cols: 100})
			if err != nil {
				t.Fatal(err)
			}
			defer master.Close()
			output, _ := io.ReadAll(master)
			if err := cmd.Wait(); err != nil {
				t.Fatalf("%v: %.1400s", err, output)
			}
			calls := read(t, filepath.Join(f.home, "calls"))
			if strings.Contains(calls, "clean") || !strings.Contains(calls, "__maintenance weekly --updating --no-sudo") || strings.Contains(string(output), "Enter to skip") {
				t.Fatal(calls, string(output))
			}
		})
	}
}
