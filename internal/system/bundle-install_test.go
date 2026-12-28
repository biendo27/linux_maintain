package system

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Run the actual filesystem tools without sudo and only on temporary paths.
func bundleFixture(t *testing.T, name string, buf *bytes.Buffer) app {
	t.Helper()
	a := orca(t, buf)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(a.work, "cache"))
	a.name = name
	executable(t, a.bin, "mv", "echo --exchange --no-copy")
	a.root = filepath.Join(a.work, "prefix/lib", name)
	if err := os.MkdirAll(filepath.Dir(a.launcher()), 0755); err != nil {
		t.Fatal(err)
	}
	executable(t, a.bin, "sudo", `
[ "$1" = "-n" ]; shift
case "$1" in
 -v) exit 0;;
 systemctl) echo "$2" >> "$FIXTURE/events"
 case "$2" in
  stop) touch "$FIXTURE/stopped";;
  restart) unlink "$FIXTURE/stopped";;
  *) exit 2;;
 esac
 exit 0;;
esac
tool=$(basename "$1"); shift
for arg do
 case "$arg" in
  "$FIXTURE"/*) ;;
  /*) exit 123;;
 esac
done
case "$tool" in
 mv)
   case "$*" in
    *"/bin/ollama") if [ -e "$FIXTURE/fail" ];then exit 17;fi;;
   esac
   /usr/bin/mv "$@"
   if [ -e "$FIXTURE/after" ]; then unlink "$FIXTURE/after";exit 130;fi
   ;;
 cp|chmod|install|mktemp|rm) exec "/usr/bin/$tool" "$@";;
 *) exit 4;;
esac`)
	if name == "ollama" {
		stoppedOllama(t, a)
		executable(t, a.prefix(), "bin/ollama", "echo client version is 1.2.3")
		executable(t, a.root, "libggml-base.so", "echo old")
		executable(t, a.bin, "zstd", "exit 10")
	} else {
		vicinaeTree(t, a.root, "1.2.3")
		if err := os.Symlink(a.root+"/usr/bin/vicinae", a.launcher()); err != nil {
			t.Fatal(err)
		}
		executable(t, a.bin, "unsquashfs", "exit 10")
	}
	return a
}

func vicinaeTree(t *testing.T, dir, version string) {
	t.Helper()
	executable(t, dir, "AppRun", "exit 0")
	executable(t, dir, "usr/bin/vicinae-server", "exit 0")
	executable(t, dir, "usr/bin/vicinae", "echo Version v"+version)
	if err := os.Symlink("usr/bin/vicinae", filepath.Join(dir, "AppRun.wrapped")); err != nil {
		t.Fatal(err)
	}
}

func TestVicinaeSwap(t *testing.T) {
	for _, tc := range []string{"ok", "version", "after", "busy", "custom", "escape"} {
		t.Run(tc, func(t *testing.T) {
			var out bytes.Buffer
			a := bundleFixture(t, "vicinae", &out)
			dir := filepath.Join(a.work, "new")
			vicinaeTree(t, dir, "2.0.0")
			latest := "2.0.0"
			switch tc {
			case "version":
				latest = "2.1.0"
			case "after":
				executable(t, a.work, "after", "exit 1")
			case "busy":
				executable(t, a.proc, "32/comm", "exit 1")
				if err := os.WriteFile(filepath.Join(a.proc, "32/comm"), []byte("vicinae-server"), 0600); err != nil {
					t.Fatal(err)
				}
			case "custom":
				executable(t, a.root, "usr/bin/vicinae", "echo Version v1.3.0")
			case "escape":
				if err := os.Symlink("/etc/hosts", filepath.Join(dir, "escape")); err != nil {
					t.Fatal(err)
				}
			}
			err := a.installBundle(dir, "", installed{version: "1.2.3"}, latest, []string{vicinaeFilename()}, false)
			if (err != nil) != (tc == "version" || tc == "after" || tc == "escape") {
				t.Fatal(err, out.String())
			}
			want := "1.2.3"
			if tc == "ok" {
				want = latest
			}
			if tc == "custom" {
				want = "1.3.0"
			}
			if err := a.verifyBinary(a.launcher(), want); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "Verified installation:") != (tc == "ok") {
				t.Fatal(out.String())
			}
			if !a.vicinaeLayout(a.prefix()) {
				t.Fatal("broken launcher")
			}
			assertCleanBundle(t, a)
		})
	}
}

func assertCleanBundle(t *testing.T, a app) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(a.prefix(), "lib/.maintain-*"))
	if err != nil || len(files) > 0 {
		t.Fatal(files, err)
	}
}

func TestOllamaSwap(t *testing.T) {
	for _, tc := range []string{"inactive", "active", "partial", "health", "state-change"} {
		t.Run(tc, func(t *testing.T) {
			var out bytes.Buffer
			a := bundleFixture(t, "ollama", &out)
			active := tc != "inactive" && tc != "state-change"
			if active || tc == "state-change" {
				activeOllama(t, a)
				executable(t, a.bin, "systemctl", ollamaProperties+`
if [ -e "$FIXTURE/stopped" ]; then echo 'MainPID=0
ActiveState=inactive
SubState=dead'
else echo 'MainPID=42
ActiveState=active
SubState=running'
fi`)
				if tc != "health" {
					executable(t, a.bin, "curl", `
for arg do url=$arg;done
case "$url" in
 */version) v=$("$FIXTURE/prefix/bin/ollama" --version | awk '{print $NF}');printf '{"version":"%s"}' "$v";;
 */ps) echo '{"models":[]}';;
 *) exit 2;;
esac`)
				}
			}
			if tc == "partial" {
				executable(t, a.work, "fail", "exit 1")
			}
			names, err := a.bundleNames()
			if err != nil {
				t.Fatal(err)
			}
			lib, exe := filepath.Join(a.work, "new/lib"), filepath.Join(a.work, "new/ollama")
			executable(t, lib, "libggml-base.so", "echo new")
			executable(t, a.work, "new/ollama", "echo client version is 2.0.0")
			err = a.installBundle(lib, exe, installed{version: "1.2.3"}, "2.0.0", names, active)
			if (err != nil) != (tc == "partial" || tc == "health") {
				t.Fatal(err, out.String())
			}
			want, marker, wantEvents := "2.0.0", "echo new", ""
			if tc != "inactive" && tc != "active" {
				want, marker = "1.2.3", "echo old"
			}
			if active {
				wantEvents = "stop\nrestart\n"
			}
			if tc == "health" {
				wantEvents += wantEvents
			}
			if err := a.verifyBinary(a.launcher(), want); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(a.root, "libggml-base.so"))
			if err != nil || !strings.Contains(string(data), marker) {
				t.Fatal(err, string(data))
			}
			calls, _ := os.ReadFile(filepath.Join(a.work, "events"))
			if string(calls) != wantEvents || file(filepath.Join(a.work, "stopped")) {
				t.Fatal(string(calls), wantEvents)
			}
			assertCleanBundle(t, a)
		})
	}
}
