package antigravity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const releaseScript = `#!/bin/sh
case "$1" in
 --version) echo VERSION ;;
 --help) echo '--hub   start hub' ;;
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
	source := filepath.Join(home, mise, "global/agy")
	target := filepath.Join(home, active)
	installRelease(t, source, "1.0.0", releaseScript)
	must(t, os.MkdirAll(filepath.Dir(target), 0755))
	must(t, os.Symlink(source, target))
	put(t, filepath.Join(home, launchers, "agy"), `#!/bin/sh
exec "$HOME/.gemini/bin/agy" "$@"
`)
	return home, source, target
}
func TestActivate(t *testing.T) {
	home, source, target := profile(t)
	ctx := t.Context()
	changed, err := activate(ctx, home)
	must(t, err)
	if !changed {
		t.Fatal("did not activate")
	}
	changed, err = activate(ctx, home)
	must(t, err)
	if changed {
		t.Fatal("activated twice")
	}
	must(t, os.Remove(source))
	if v, err := cliVersion(ctx, target, home); err != nil || v != (release{1, 0, 0}) {
		t.Fatal(v, err)
	}
	for _, script := range []string{
		strings.ReplaceAll(releaseScript, "/antigravity/", "/antigravity-cli/"),
		strings.ReplaceAll(releaseScript, "mcp)", "disabled-mcp)"),
		strings.ReplaceAll(releaseScript, "--hub ", "--other "),
	} {
		installRelease(t, source, "2.0.0", script)
		if _, err := activate(ctx, home); err == nil {
			t.Fatal("incompatible upgrade accepted")
		}
		if v, err := cliVersion(ctx, target, home); err != nil || v != (release{1, 0, 0}) {
			t.Fatal(v, err)
		}
	}
	if isDir(filepath.Join(home, ".gemini/antigravity")) {
		t.Fatal("launcher probed live home")
	}
	installRelease(t, source, "2.0.0", releaseScript)
	changed, err = activate(ctx, home)
	must(t, err)
	if !changed {
		t.Fatal("upgrade missed")
	}
	installRelease(t, target, "2.1.0", releaseScript)
	changed, err = activate(ctx, home)
	must(t, err)
	if changed {
		t.Fatal("downgraded IDE-managed CLI")
	}
	must(t, os.Remove(target))
	must(t, os.Symlink("unrelated", target))
	if _, err = activate(ctx, home); err == nil || !strings.Contains(err.Error(), "unrecognized") {
		t.Fatal(err)
	}
	must(t, os.Remove(target))
	changed, err = activate(ctx, home)
	must(t, err)
	if !changed {
		t.Fatal("missing target not restored")
	}
}
func TestConcurrentIDEUpdate(t *testing.T) {
	home, source, target := profile(t)
	script := strings.Replace(releaseScript, "--version)", fmt.Sprintf("--version) rm -f %q; echo newer > %q;", target, target), 1)
	installRelease(t, source, "2.1.0", script)
	if _, err := activate(t.Context(), home); err == nil || !strings.Contains(err.Error(), "changed its CLI") {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(target)
	must(t, err)
	if string(raw) != "newer\n" {
		t.Fatal(string(raw))
	}
}

func TestSharedProfile(t *testing.T) {
	home, _, _ := profile(t)
	bin := filepath.Join(home, launchers)
	hubDir := filepath.Join(home, ".local/opt/antigravity")
	ideDir := filepath.Join(home, ".local/opt/antigravity-ide")
	hub(t, hubDir)
	ide(t, ideDir)
	app := filepath.Join(hubDir, "antigravity")
	editor := filepath.Join(ideDir, "bin/antigravity-ide")
	for name, dest := range map[string]string{"antigravity": app, "agy-hub": app, "antigravity-ide": editor, "agy-ide": editor} {
		must(t, os.Symlink(dest, filepath.Join(bin, name)))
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
