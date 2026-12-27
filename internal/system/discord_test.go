package system

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func discordFixture(t *testing.T, out *bytes.Buffer) app {
	t.Helper()
	a := orca(t, out)
	a.name, a.root = "discord", filepath.Join(a.work, "discord")
	executable(t, a.root, a.name, "exit 1")
	if err := os.MkdirAll(filepath.Join(a.proc, "1"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"1/comm": "systemd", "mounts": "proc /proc proc rw 0 0",
	} {
		if err := os.WriteFile(filepath.Join(a.proc, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	executable(t, a.bin, "dpkg-query", `
if [ "$1" = -S ];then echo "discord: $2"
elif [ -f "$FIXTURE/install" ];then echo "ii |2.0.0|amd64"
else echo "ii |1.0.0|amd64";fi`)
	executable(t, a.bin, "apt-get", `echo 'Inst discord [1.0.0] (2.0.0 local [amd64])'`)
	executable(t, a.bin, "curl", `
url=https://stable.dl2.discordapp.net/distro/app/stable/linux/x64/2.0.0/Discord.deb
[ "$1 $2 $3 $4" = "-q -fsS --proto =https" ]
case "$*" in
  *-L*|*--location*) exit 1;;
  *-I*) echo "$url"; exit;;
esac
while [ "$1" != -o ];do shift; done
[ "$5" = "$url" ]
cp "$FIXTURE/fixture.deb" "$2"
echo "${STATUS:-200}|$url|md5=$CHECKSUM"`)
	return a
}

func TestDiscordUpgrade(t *testing.T) {
	// Build a tiny, inert package to exercise the real archive parser.
	deb, err := exec.LookPath("dpkg-deb")
	if err != nil {
		t.Skip("dpkg-deb unavailable")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "DEBIAN"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "DEBIAN"), 0755); err != nil {
		t.Fatal(err)
	}
	control := "Package: discord\nVersion: 2.0.0\nArchitecture: amd64\nMaintainer: Test <test@example.org>\nDescription: fixture\n"
	if err := os.WriteFile(filepath.Join(root, "DEBIAN/control"), []byte(control), 0644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "fixture.deb")
	if output, err := exec.Command(deb, "--build", root, path).CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, message string }{
		{"install", "Verified installation: 2.0.0"},
		{"check", "Check only"},
		{"redirect", "Unexpected Discord download response"},
		{"checksum", "checksum mismatch"},
		{"corrupt", "dpkg-deb failed"},
		{"metadata", "Unexpected package"},
		{"active", "Skipped (app running"},
		{"restricted", "process visibility limited"},
		{"race", "Skipped (app running or package state changed)"},
		{"failed", "apt-get failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			a := discordFixture(t, &out)
			payload := data
			t.Setenv("STATUS", "200")
			executable(t, a.bin, "dpkg-deb", `exec "`+deb+`" "$@"`)
			switch tc.name {
			case "redirect":
				t.Setenv("STATUS", "302")
			case "corrupt":
				payload = data[:len(data)-16]
			case "metadata":
				executable(t, a.bin, "dpkg-deb", "echo 'discord|1.0.0|amd64'")
			case "active":
				executable(t, a.proc, "42/comm", "DiscordCanary")
			case "restricted":
				executable(t, a.proc, "mounts", "hidepid=2")
			case "race":
				executable(t, a.bin, "apt-get", `echo 'Inst discord'
mkdir "$FIXTURE/proc/42"
echo discord > "$FIXTURE/proc/42/comm"`)
			case "failed":
				executable(t, a.bin, "sudo", "exit 100")
			}
			sum := md5.Sum(payload)
			t.Setenv("CHECKSUM", base64.StdEncoding.EncodeToString(sum[:]))
			if tc.name == "checksum" {
				t.Setenv("CHECKSUM", "invalid")
			}
			if err := os.WriteFile(filepath.Join(a.work, "fixture.deb"), payload, 0600); err != nil {
				t.Fatal(err)
			}
			err := a.upgradeDiscord(installed{"1.0.0", "amd64"}, "2.0.0", tc.name == "check")
			if !strings.Contains(out.String()+fmt.Sprint(err), tc.message) || file(filepath.Join(a.work, "install")) != (tc.name == "install") {
				t.Fatalf("output %q, err %v", out.String(), err)
			}
			switch tc.name {
			case "redirect", "checksum", "corrupt", "metadata":
				if err == nil || !strings.Contains(out.String(), "Manual update via https://discord.com/download") {
					t.Fatalf("missing fallback: %v %s", err, out.String())
				}
			case "check", "active", "restricted":
				if file(filepath.Join(a.work, "Discord.deb")) {
					t.Fatal("unexpected download")
				}
			}
		})
	}
}

func TestDiscordRejectsUntrustedRedirect(t *testing.T) {
	var out bytes.Buffer
	a := discordFixture(t, &out)
	executable(t, a.bin, "curl", "echo https://example.org/Discord.deb")
	if err := a.update(true); err == nil {
		t.Fatal("accepted unrelated redirect")
	}
}
