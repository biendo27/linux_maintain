package antigravity

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSystemInstallerRejectsUnsafeBundle(t *testing.T) {
	// Run only the installer's helper and extraction functions. The test
	// shell performs ordinary filesystem operations inside a disposable HOME.
	source, err := os.ReadFile("../../scripts/install-antigravity.sh")
	must(t, err)
	functions := regexp.MustCompile(`(?ms)^(?:helper|extract_to)\(\) \{.*?^\}$`).FindAllString(string(source), -1)
	if len(functions) != 2 {
		t.Fatal("installer functions missing")
	}
	binary, err := os.Executable()
	must(t, err)
	const harness = `
set -euo pipefail
USER_INSTALL=0
log() { :; }
die() { echo "$*" >&2; exit 1; }
sudo() {
  case "$1" in
    chown) return 0 ;;
    mktemp|tar|test|chmod|rm) "$@" ;;
    *) echo "unexpected operation $1" >&2; exit 2 ;;
  esac
}
extract_to "$HOME/ide.tar.gz" "$HOME/antigravity-ide" bin/antigravity-ide
`
	for _, tc := range []struct{ name, want string }{
		{"incomplete", "Antigravity install refused"},
		{"redirected", "refusing redirected chrome-sandbox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			dest := filepath.Join(home, "antigravity-ide")
			put(t, filepath.Join(dest, "original"), "keep")
			bundle := filepath.Join(home, "IDE")
			ide(t, bundle)
			if tc.name == "incomplete" {
				must(t, os.Remove(filepath.Join(bundle, "resources/app/out/cli.js")))
			} else {
				must(t, os.Symlink("antigravity-ide", filepath.Join(bundle, "chrome-sandbox")))
			}
			must(t, exec.CommandContext(t.Context(), "tar", "-czf", filepath.Join(home, "ide.tar.gz"), "-C", home, "IDE").Run())
			script := filepath.Join(home, "extract.sh")
			put(t, script, strings.Join(functions, "\n")+harness)
			cmd := exec.CommandContext(t.Context(), "/bin/bash", script)
			cmd.Dir = home
			cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "MAINTAIN_BIN=" + binary}
			if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), tc.want) {
				t.Fatalf("expected %q, got %s (%v)", tc.want, out, err)
			}
			data, err := os.ReadFile(filepath.Join(dest, "original"))
			must(t, err)
			staged, err := filepath.Glob(dest + ".new.*")
			must(t, err)
			if string(data) != "keep" || len(staged) != 0 {
				t.Fatalf("original changed or staging left behind: %q %v", data, staged)
			}
		})
	}
}
