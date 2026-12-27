package system

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func executable(t *testing.T, dir, name, script string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
}

// All subprocesses are confined to fixture commands. The sudo fixture only
// records the requested arguments and switches the dpkg-query response.
func orca(t *testing.T, output *bytes.Buffer) app {
	t.Helper()
	work := t.TempDir()
	t.Setenv("FIXTURE", work)
	a := app{t.Context(), "orca-ide", work, filepath.Join(work, "bin"), filepath.Join(work, "Orca"), filepath.Join(work, "proc"), output}
	executable(t, a.root, a.name, "exit 1")
	if err := os.MkdirAll(filepath.Join(a.proc, "1"), 0700); err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string]string{"1/comm": "systemd\n", "mounts": "proc /proc proc rw 0 0\n"} {
		if err := os.WriteFile(filepath.Join(a.proc, path), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	executable(t, a.bin, "dpkg-query", `
if [ "$1" = -S ];then echo "orca-ide: $2"
elif [ -f "$FIXTURE/install" ];then echo "ii |2.0.0|amd64"
else echo "ii |1.0.0|amd64";fi`)
	executable(t, a.bin, "dpkg", `[ "$*" = "--compare-versions 1.0.0 ge 2.0.0" ] || exit 3
exit 1`)
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("offline")))
	executable(t, a.bin, "curl", `
[ "$1 $2 $3 $4" = "-q -fsSL --proto =https" ]
while [ "$1" != -o ];do shift; done
case "$3" in
https://api.github.com/repos/stablyai/orca/releases/latest)
echo '{"tag_name":"v2.0.0","draft":false,"prerelease":false,"assets":[{"browser_download_url":"https://github.com/stablyai/orca/releases/download/v2.0.0/orca-ide_2.0.0_amd64.deb","digest":"`+digest+`"}]}' > "$2";;
https://github.com/stablyai/orca/releases/download/v2.0.0/orca-ide_2.0.0_amd64.deb)
printf offline > "$2";;
*) exit 3;;
esac`)
	executable(t, a.bin, "dpkg-deb", `echo "orca-ide|2.0.0|amd64"`)
	executable(t, a.bin, "apt-get", `echo "$*" > "$FIXTURE/simulation"
echo 'Inst orca-ide [1.0.0] (2.0.0 local [amd64])'`)
	executable(t, a.bin, "sudo", `echo "$*" > "$FIXTURE/install"`)
	return a
}

func TestLocalUpgrade(t *testing.T) {
	var out bytes.Buffer
	a := orca(t, &out)
	if err := a.update(false); err != nil {
		t.Fatal(err)
	}
	if out.String() != "Update available: 1.0.0 → 2.0.0\nVerified installation: 2.0.0\n" {
		t.Fatal(out.String())
	}
	args := fmt.Sprintf("-o Dir::Etc::sourcelist=%s/empty.list -o Dir::Etc::sourceparts=%s/empty.d --only-upgrade --no-remove -y install %s/orca-ide_2.0.0_amd64.deb", a.work, a.work, a.work)
	for name, want := range map[string]string{"empty.list": "", "simulation": args + " --simulate\n", "install": "-n env DEBIAN_FRONTEND=noninteractive apt-get " + args + "\n"} {
		data, err := os.ReadFile(filepath.Join(a.work, name))
		if err != nil || string(data) != want {
			t.Errorf("%s = %q, %v", name, data, err)
		}
	}
	if files, err := os.ReadDir(filepath.Join(a.work, "empty.d")); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

func TestLocalUpgradeGuards(t *testing.T) {
	for _, tc := range []struct {
		name, tool, script, message string
		failure                     bool
	}{
		{"held", "dpkg-query", `echo 'hi |1.0.0|amd64'`, "Skipped (package held)\nNo eligible installation", false},
		{"unrecognized", "dpkg-query", `echo 'ii |1.0.0|amd64'`, "unrecognized installation", false},
		{"check", "", "", "Check only (matching .deb and SHA-256 published)", false},
		{"running", "", "", "Skipped (app running or process visibility limited)", false},
		{"digest", "", "", "Release SHA-256 mismatch", true},
		{"arch", "dpkg-deb", `echo 'orca-ide|2.0.0|arm64'`, "Unexpected package", true},
		{"extra", "apt-get", `printf 'Inst orca-ide\nInst other\n'`, "APT would change other packages", false},
		{"configure", "apt-get", `printf 'Inst orca-ide\nConf other\n'`, "APT would change other packages", false},
		{"remove", "apt-get", `printf 'Inst orca-ide\nRemv other\n'`, "APT would change other packages", false},
		{"none", "apt-get", `exit 0`, "APT would change other packages", false},
		{"changed", "apt-get", `echo 'Inst orca-ide'
echo '#!/bin/sh
echo "ii |1.1.0|amd64"' > "$FIXTURE/bin/dpkg-query"`, "package state changed", false},
		{"install", "sudo", `exit 100`, "apt-get failed (exit 100)", true},
		{"verify", "sudo", `exit 0`, "Cannot verify installed version", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			a := orca(t, &out)
			if tc.tool != "" {
				executable(t, a.bin, tc.tool, tc.script)
			}
			if tc.name == "running" {
				dir := filepath.Join(a.proc, "42")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "comm"), []byte("helper"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(a.root, a.name), filepath.Join(dir, "exe")); err != nil {
					t.Fatal(err)
				}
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
			err := a.update(tc.name == "check")
			if (err != nil) != tc.failure || !strings.Contains(out.String()+fmt.Sprint(err), tc.message) || file(filepath.Join(a.work, "install")) {
				t.Fatalf("result %q, error %v", out.String(), err)
			}
			if tc.name == "check" && file(filepath.Join(a.work, "orca-ide_2.0.0_amd64.deb")) {
				t.Fatal("check-only downloaded package")
			}
		})
	}
}

func TestInstallCancellationAllowsSudoToStop(t *testing.T) {
	var out bytes.Buffer
	a := orca(t, &out)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a.ctx = ctx
	executable(t, a.bin, "sudo", `
trap 'echo stopped > "$FIXTURE/stopped"; exit 143' TERM
echo ready > "$FIXTURE/ready"
while :; do sleep 0.05; done`)
	done := make(chan error, 1)
	go func() { done <- a.update(false) }()
	for !file(filepath.Join(a.work, "ready")) {
		select {
		case err := <-done:
			t.Fatalf("premature return %v", err)
		case <-ctx.Done():
			t.Fatal("sudo fixture did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err == nil || !file(filepath.Join(a.work, "stopped")) {
		t.Fatalf("missing graceful stop, error %v", err)
	}
}

func TestAntigravityToolsUpgrade(t *testing.T) {
	var out bytes.Buffer
	a := orca(t, &out)
	a.name, a.root = "antigravity-tools", filepath.Join(a.work, "usr/bin")
	executable(t, a.root, a.name, "exit 1")
	for _, name := range []string{"curl", "dpkg-query", "dpkg-deb", "apt-get"} {
		path := filepath.Join(a.bin, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		script := strings.NewReplacer("orca-ide_", "Antigravity.Tools_", "orca-ide", "antigravity-tools", "stablyai/orca", "lbjlaq/Antigravity-Manager").Replace(string(raw))
		if err := os.WriteFile(path, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.update(false); err != nil || !strings.Contains(out.String(), "Verified installation: 2.0.0") {
		t.Fatal(err, out.String())
	}
}

func TestDesktopIdle(t *testing.T) {
	for _, tc := range []struct {
		app, comm, exe string
		idle           bool
	}{
		{"antigravity-tools", "bash", "/usr/bin/bash", true},
		{"antigravity-tools", "antigravity-too", "", false},
		{"antigravity-tools", "service", "/usr/bin/antigravity-tools (deleted)", false},
		{"vicinae", "vicinae-server", "", false},
		{"vicinae", "node", "/usr/local/lib/vicinae/usr/bin/node", false},
		{"discord", "DiscordCanary", "", false},
		{"openscreen", "Openscreen", "", false},
		{"orca-ide", "Orca-IDE", "", false},
		{"orca-ide", "orca", "/usr/bin/orca", true},
	} {
		t.Run(tc.app+"-"+tc.comm, func(t *testing.T) {
			a := orca(t, &bytes.Buffer{})
			a.name, a.root = tc.app, roots[tc.app]
			dir := filepath.Join(a.proc, "42")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(tc.comm+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.exe != "" {
				if err := os.Symlink(tc.exe, filepath.Join(dir, "exe")); err != nil {
					t.Fatal(err)
				}
			}
			if a.desktopIdle() != tc.idle {
				t.Fatalf("want idle=%v", tc.idle)
			}
		})
	}
}
