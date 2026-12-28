package antigravity

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/biendo27/linux_maintain/internal/appsession"
)

func TestManagedUpdateGuards(t *testing.T) {
	for _, tc := range []string{"same", "older", "wrong release", "invalid", "unknown destination", "incomplete"} {
		t.Run(tc, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			dest := filepath.Join(home, ".local/opt/antigravity-ide")
			if tc == "unknown destination" {
				dest = filepath.Join(home, "other/antigravity-ide")
			}
			stage := dest + ".new.test"
			ide(t, dest)
			ide(t, stage)
			put(t, filepath.Join(dest, "resources/app/product.json"), `{"ideVersion":"2.1.0"}`)
			next := "2.2.0"
			switch tc {
			case "same":
				next = "2.1.0"
			case "older":
				next = "2.0.0"
			case "invalid":
				next = "broken"
			case "incomplete":
				must(t, os.Remove(filepath.Join(stage, "resources/app/out/cli.js")))
			}
			put(t, filepath.Join(stage, "resources/app/product.json"), `{"ideVersion":"`+next+`"}`)
			if tc == "wrong release" {
				next = "3.0.0"
			}
			if err := Helper(t.Context(), []string{"publish", stage, dest, next}); err == nil {
				t.Fatal("unexpected replacement")
			}
			got, err := version(dest, "IDE")
			if err != nil || got != "2.1.0" {
				t.Fatal(got, err)
			}
		})
	}
}

func TestManagedUpdateClosesOnlySelectedHub(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dest := filepath.Join(home, ".local/opt/antigravity")
	if !(appsession.Target{Root: dest, Name: "antigravity", Proc: "/proc"}).Visible() {
		t.Skip("requires full systemd process visibility")
	}
	hub(t, dest)
	archive(t, dest, "1.0.0")
	binary, err := os.Executable()
	must(t, err)
	sleep, err := os.ReadFile("/usr/bin/sleep")
	must(t, err)
	start := func(name string) <-chan struct{} {
		put(t, name, string(sleep))
		c := exec.CommandContext(t.Context(), name, "60")
		must(t, c.Start())
		done := make(chan struct{})
		go func() { _ = c.Wait(); close(done) }()
		t.Cleanup(func() { _ = c.Process.Kill(); <-done })
		return done
	}
	other := start(filepath.Join(home, ".local/opt/antigravity-ide/antigravity-ide"))
	exited := start(filepath.Join(dest, "antigravity-app"))
	bundle := filepath.Join(home, "Hub")
	hub(t, bundle)
	archive(t, bundle, "2.0.0")
	tarball := filepath.Join(home, "hub.tar.gz")
	must(t, exec.CommandContext(t.Context(), "tar", "-czf", tarball, "-C", home, "Hub").Run())
	put(t, filepath.Join(home, "bin/curl"), `#!/bin/sh
case "$*" in
 *--compressed*) echo https://storage.googleapis.com/antigravity-public/antigravity-hub/2.0.0/linux-x64/Antigravity.tar.gz ;;
 *-fsSLI*) exit 0 ;;
 *) while [ "$1" != -o ];do shift;done;cp "$HOME/hub.tar.gz" "$2" ;;
esac
`)
	for _, mode := range []string{"standalone", "disabled", "default"} {
		args := []string{"--user", "-y", "--only-hub"}
		if mode != "standalone" {
			args = append(args, "--managed-update", "2.0.0")
		}
		c := exec.CommandContext(t.Context(), "../../scripts/install-antigravity.sh", args...)
		c.Env = []string{"HOME=" + home, "PATH=" + home + "/bin:/usr/bin:/bin", "MAINTAIN_BIN=" + binary, "GORACE=atexit_sleep_ms=0"}
		if mode == "disabled" {
			c.Env = append(c.Env, "MAINTAIN_CLOSE_APPS=0")
		}
		data, err := c.CombinedOutput()
		if mode == "default" {
			if err != nil {
				t.Fatal(string(data), err)
			}
			select {
			case <-exited:
			case <-time.After(time.Second):
				t.Fatal("old session still active")
			}
		} else {
			if err == nil || !strings.Contains(string(data), "running sessions were left untouched") && mode == "standalone" {
				t.Fatal(string(data), err)
			}
			select {
			case <-exited:
				t.Fatal("session stopped too early")
			default:
			}
		}
	}
	if got, err := version(dest, "Hub"); err != nil || got != "2.0.0" {
		t.Fatal(got, err)
	}
	select {
	case <-other:
		t.Fatal("other application interrupted")
	default:
	}
}
