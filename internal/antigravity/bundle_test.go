package antigravity

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/biendo27/linux_maintain/internal/api"
)

// Exercise the shell's helper protocol with this package's test executable.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "__antigravity" {
		if err := Helper(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func put(t *testing.T, path, content string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0755))
	must(t, os.WriteFile(path, []byte(content), 0755))
}
func archive(t *testing.T, dir, v string) {
	body := fmt.Sprintf(`{"version":%q}`, v)
	header := fmt.Sprintf(`{"files":{"package.json":{"offset":0,"size":%d},"icon.png":{"offset":"%d","size":4}}}`, len(body), len(body))
	var b bytes.Buffer
	must(t, binary.Write(&b, binary.LittleEndian, [4]uint32{0, uint32(len(header) + 8), 0, uint32(len(header))}))
	put(t, filepath.Join(dir, "resources/app.asar"), b.String()+header+body+"icon")
}
func hub(t *testing.T, dir string) {
	for _, name := range []string{"antigravity-app", "resources/bin/language_server"} {
		put(t, filepath.Join(dir, name), "#!/bin/sh\nexit 0\n")
	}
	must(t, os.Symlink("antigravity-app", filepath.Join(dir, "antigravity")))
	archive(t, dir, "1.0")
}
func ide(t *testing.T, dir string) {
	for _, name := range []string{"antigravity-ide", "bin/antigravity-ide", "resources/app/out/cli.js"} {
		put(t, filepath.Join(dir, name), "#!/bin/sh\nexit 0\n")
	}
	put(t, filepath.Join(dir, "resources/app/product.json"), `{"ideVersion":"2.1"}`)
	put(t, filepath.Join(dir, "resources/app/extensions/agy/vscode/extension.js"), `["--app_data_dir=antigravity"]`)
}

func TestExchange(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "antigravity")
	put(t, filepath.Join(dest, "old"), "keep")
	stage := dest + ".new.test"
	hub(t, stage)
	for _, test := range []string{"link", "incomplete", "running", "valid"} {
		switch test {
		case "link":
			link := filepath.Join(stage, "antigravity")
			must(t, os.Remove(link))
			must(t, os.Symlink("/usr/bin/true", link))
			if publish(stage, dest) == nil {
				t.Fatal("external launcher accepted")
			}
			must(t, os.Remove(link))
			must(t, os.Symlink("antigravity-app", link))
		case "incomplete":
			file := filepath.Join(stage, "resources/bin/language_server")
			must(t, os.Remove(file))
			if publish(stage, dest) == nil {
				t.Fatal("incomplete install accepted")
			}
			put(t, file, "#!/bin/sh")
		case "running":
			bin := filepath.Join(dest, "sleep")
			raw, err := os.ReadFile("/usr/bin/sleep")
			must(t, err)
			put(t, bin, string(raw))
			cmd := exec.CommandContext(t.Context(), bin, "20")
			must(t, cmd.Start())
			err = publish(stage, dest)
			cmd.Process.Kill()
			cmd.Wait()
			if err == nil || !strings.Contains(err.Error(), "close Antigravity") {
				t.Fatal(err)
			}
		case "valid":
			must(t, Helper(t.Context(), []string{"publish", stage, dest}))
			must(t, validate(dest, "Hub"))
			dest = stage
		}
		raw, err := os.ReadFile(filepath.Join(dest, "old"))
		must(t, err)
		if string(raw) != "keep" {
			t.Fatal("lost old installation")
		}
	}
}

func TestIDEGuard(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "antigravity-ide")
	stage := dest + ".new.fixture"
	ide(t, stage)
	ext := filepath.Join(stage, "resources/app/extensions/agy/vscode/extension.js")
	put(t, ext, `["--app_data_dir=antigravity-cli"]`)
	if err := publish(stage, dest); err == nil || !strings.Contains(err.Error(), "shared data directory") || isDir(dest) {
		t.Fatal(err)
	}
	put(t, ext, `["--app_data_dir=antigravity"]`)
	must(t, publish(stage, dest))
	must(t, validate(dest, "IDE"))
}

func TestShellAndIcon(t *testing.T) {
	home := t.TempDir()
	bundle := filepath.Join(home, "Hub")
	hub(t, bundle)
	asarFile := filepath.Join(bundle, "resources/app.asar")
	icon := filepath.Join(home, "icon")
	must(t, Helper(t.Context(), []string{"icon", asarFile, icon}))
	data, err := os.ReadFile(icon)
	must(t, err)
	if string(data) != "icon" {
		t.Fatal(string(data))
	}
	must(t, os.Remove(filepath.Join(bundle, "antigravity")))
	tarball := filepath.Join(home, "hub.tar.gz")
	must(t, exec.CommandContext(t.Context(), "tar", "-czf", tarball, "-C", home, "Hub").Run())
	installer := "../../scripts/install-antigravity.sh"
	cmd := exec.CommandContext(t.Context(), installer, "--user", "-y", "--only-hub", "--hub-tarball", tarball)
	binary, err := os.Executable()
	must(t, err)
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "MAINTAIN_BIN=" + binary}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	must(t, validate(filepath.Join(home, ".local/opt/antigravity"), "Hub"))
	must(t, os.Truncate(asarFile, int64(lenMustRead(t, asarFile)-1)))
	if err := Helper(t.Context(), []string{"icon", asarFile, icon}); err == nil {
		t.Fatal("truncated icon accepted")
	}
}
func lenMustRead(t *testing.T, path string) int {
	data, err := os.ReadFile(path)
	must(t, err)
	return len(data)
}

type desktopRun struct {
	api.Run
	home   string
	t      *testing.T
	events []string
	system bool
	mixed  bool
}

func (r *desktopRun) Binary() string { return "/fixture/maintain" }
func (r *desktopRun) Home() string   { return r.home }
func (r *desktopRun) Root() string   { return "../.." }
func (r *desktopRun) Probe(cmd []string, _ int, _ ...string) (string, bool) {
	if cmd[0] == "dpkg" {
		return "", exec.CommandContext(r.t.Context(), cmd[0], cmd[1:]...).Run() == nil
	}
	system := r.system
	if r.mixed && slices.Contains(cmd, "--only-ide") {
		system = !system
	}
	if slices.Contains(cmd, "--user") == system || !slices.Contains(cmd, "--check") {
		r.t.Fatal(cmd)
	}
	return "Hub: 3.0.0\nIDE: 2.0.0", true
}
func (r *desktopRun) Step(name string, cmd []string, seconds int, opts ...api.Options) bool {
	if name == "Antigravity CLI" {
		if !slices.Equal(cmd, []string{r.Binary(), "__antigravity", "update-cli"}) || seconds != 540 || !opts[0].NoRetry {
			r.t.Fatal(cmd, seconds)
		}
		r.events = append(r.events, name)
		return true
	}
	want := []string{"-y", "--managed-update", "3.0.0", "--only-hub"}
	if !r.system {
		want = append(want, "--user")
	}
	if !slices.Equal(cmd[1:], want) || !opts[0].NoRetry {
		r.t.Fatal(cmd)
	}
	r.events = append(r.events, name)
	return true
}
func (r *desktopRun) Record(name, status, detail string, _ ...api.Fields) bool {
	r.events = append(r.events, name+" "+status)
	return status == "ok"
}
func TestDesktop(t *testing.T) {
	isolateSystemApps(t)
	home := t.TempDir()
	hub(t, filepath.Join(home, ".local/opt/antigravity"))
	ide(t, filepath.Join(home, ".local/opt/antigravity-ide"))
	if !Managed(home) {
		t.Fatal("missing launcher disabled checks")
	}
	for _, sudo := range []bool{true, false} {
		r := &desktopRun{t: t, home: home}
		Desktop(r, sudo)
		if !slices.Equal(r.events, []string{"Antigravity Hub", "Antigravity Hub failed", "Antigravity IDE ok"}) {
			t.Fatal(r.events)
		}
	}
}

func TestStandaloneDesktop(t *testing.T) {
	isolateSystemApps(t)
	home, _, _ := profile(t)
	r := &desktopRun{t: t, home: home}
	Desktop(r, false)
	if !slices.Equal(r.events, []string{"Antigravity CLI", "Antigravity Hub failed", "Antigravity IDE failed"}) {
		t.Fatal(r.events)
	}
}
