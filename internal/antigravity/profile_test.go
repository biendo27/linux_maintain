package antigravity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const releaseScript = `#!/bin/sh
if [ "$1" = --app_data_dir=antigravity ]; then shift; else [ "$1" = --version ] || exit 9; fi
case "$1" in
 --version) echo VERSION ;;
 --help) echo '--hub   start hub' ;;
 --hub) echo "hub VERSION" ;;
 conversations) for file in "$HOME"/.gemini/antigravity/conversations/*.pb; do basename "$file" .pb; done ;;
 mcp) cat "$HOME/.gemini/config/mcp_config.json" ;;
 *) exit 1 ;;
esac
`

func installRelease(t *testing.T, path, v string, script string) {
	t.Helper()
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	put(t, path, strings.ReplaceAll(script, "VERSION", v))
}

func profile(t *testing.T) (string, string, string) {
	home := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", "")
	target := filepath.Join(home, active)
	installRelease(t, target, "1.0.0", releaseScript)
	launcher := filepath.Join(home, launchers, "agy")
	put(t, launcher, `#!/bin/sh
if [ ! -x "$HOME/.gemini/bin/agy" ]; then echo "maintain --update" >&2; exit 1; fi
if [ "$1" = hub ]; then set -- --hub; fi
exec "$HOME/.gemini/bin/agy" --app_data_dir=antigravity "$@"
`)
	must(t, os.MkdirAll(filepath.Join(home, ".local/bin"), 0755))
	return home, launcher, target
}

func TestSharedProfile(t *testing.T) {
	isolateSystemApps(t)
	home, _, _ := profile(t)
	bin := filepath.Join(home, launchers)
	hubDir := filepath.Join(home, ".local/opt/antigravity")
	ideDir := filepath.Join(home, ".local/opt/antigravity-ide")
	hub(t, hubDir)
	ide(t, ideDir)
	app := filepath.Join(hubDir, "antigravity")
	editor := filepath.Join(ideDir, "bin/antigravity-ide")
	must(t, restoreLinks(home))
	opt := filepath.Join(home, ".local/opt")
	must(t, checkCommands(home, opt, bin, "shell"))
	alias := filepath.Join(home, "nested")
	must(t, os.Symlink(ideDir, alias))
	must(t, checkCommands(home, opt, alias+"/../antigravity-bin", "shell"))
	if err := checkCommands(home, opt, filepath.Dir(filepath.Join(home, active)), "desktop service"); err == nil || !strings.Contains(err.Error(), "desktop service PATH") {
		t.Fatal(err)
	}
	for name, cmd := range map[string]string{"antigravity": app + " %U", "antigravity-ide": editor + " %F", "antigravity-url-handler": app + " --open-url %U"} {
		put(t, filepath.Join(home, ".local/share/applications", name+".desktop"), "Exec="+cmd+"\n")
	}
	for _, name := range []string{"antigravity/conversations", "config", "antigravity-ide"} {
		must(t, os.MkdirAll(filepath.Join(home, ".gemini", name), 0700))
	}
	other := filepath.Join(home, ".gemini/antigravity-cli")
	put(t, filepath.Join(other, "conversation_summaries.db"), "index")
	t.Setenv("PATH", bin)
	if v, err := check(t.Context(), home); v != "1.0.0" || err != nil {
		t.Fatal(v, err)
	}
	put(t, filepath.Join(other, "conversations/sample.db"), "intact")
	if err := checkHistory(home); err == nil || !strings.Contains(err.Error(), "separate conversations") {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	if _, err := check(t.Context(), home); err == nil || !strings.Contains(err.Error(), "PATH") {
		t.Fatal(err)
	}
}

func TestSymlinkedPublicBinDoesNotGetDanglingLinks(t *testing.T) {
	isolateSystemApps(t)
	home, _, _ := profile(t)
	public := filepath.Join(home, ".local/bin")
	must(t, os.Remove(public))
	must(t, os.Symlink(t.TempDir(), public))
	must(t, restoreLinks(home))
	if _, err := os.Lstat(filepath.Join(public, "agy")); !os.IsNotExist(err) {
		t.Fatalf("unexpected public link, lstat error %v", err)
	}
}

func TestLinks(t *testing.T) {
	isolateSystemApps(t)
	home, launcher, _ := profile(t)
	hubDir := filepath.Join(home, ".local/opt/antigravity")
	hub(t, hubDir)
	public := filepath.Join(home, ".local/bin")
	custom := filepath.Join(public, "antigravity")
	put(t, custom, "custom")
	must(t, os.Symlink("unrelated", filepath.Join(public, "agy-ide")))
	for range 2 {
		must(t, restoreLinks(home))
		for name, expected := range map[string]string{"agy": launcher, "agy-hub": filepath.Join(hubDir, "antigravity")} {
			a, err := os.Stat(filepath.Join(public, name))
			must(t, err)
			b, err := os.Stat(expected)
			must(t, err)
			if !os.SameFile(a, b) {
				t.Fatal(name)
			}
		}
		if b, err := os.ReadFile(custom); err != nil || string(b) != "custom" {
			t.Fatal(err, string(b))
		}
		if v, err := os.Readlink(filepath.Join(public, "agy-ide")); err != nil || v != "unrelated" {
			t.Fatal(err, v)
		}
	}
	must(t, os.Remove(launcher))
	if restoreLinks(home) == nil {
		t.Fatal("accepted missing agy")
	}
}

func TestCheckConfig(t *testing.T) {
	home := t.TempDir()
	folder := filepath.Join(home, ".gemini/config")
	project := filepath.Join(folder, "projects/untouched.json")
	put(t, project, "unrelated")
	must(t, checkConfig(home))
	for _, name := range []string{"config.json", "mcp_config.json"} {
		path := filepath.Join(folder, name)
		for _, bad := range []string{"{", "null", "[]", "\xff", `{"sensitive":}`} {
			put(t, path, bad)
			if err := checkConfig(home); err == nil || strings.Contains(err.Error(), "sensitive") {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != bad {
				t.Fatal(err, string(b))
			}
		}
		put(t, path, "\xef\xbb\xbf"+`{"mcpServers":{}}`)
		must(t, checkConfig(home))
	}
	for _, bad := range []string{"null", "[]", "false"} {
		put(t, filepath.Join(folder, "mcp_config.json"), `{"mcpServers":`+bad+"}")
		if checkConfig(home) == nil {
			t.Fatal(bad)
		}
	}
	if b, err := os.ReadFile(project); err != nil || string(b) != "unrelated" {
		t.Fatal(err, string(b))
	}
}

func TestDesktopPath(t *testing.T) {
	for _, input := range []string{`'/path with spaces:/bin'`, `"/path with spaces:/bin"`, `/path\ with\ spaces:/bin`} {
		if path, err := pathWord(input); err != nil || path != "/path with spaces:/bin" {
			t.Fatal(path, err)
		}
	}
	if _, err := pathWord("'bad"); err == nil {
		t.Fatal("unclosed quote")
	}
}
