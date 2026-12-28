package system

import (
	"os"
	"path/filepath"
	"testing"
)

func flatpakRepoFixture(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "repo"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "repo/config"), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestFlatpakUnusedScopes(t *testing.T) {
	for _, key := range []string{"FLATPAK_SYSTEM_DIR", "FLATPAK_USER_DIR", "XDG_DATA_HOME"} {
		t.Setenv(key, "")
	}
	const user, system = "Flatpak unused (user)", "Flatpak unused (system)"
	r := newStage(t, "flatpak")
	root := filepath.Join(t.TempDir(), "flatpak")
	cleanFlatpakScopes(r, true, root)
	if len(r.names) != 0 || len(r.records) != 0 {
		t.Fatal("missing repositories", r.names, r.records)
	}
	flatpakRepoFixture(t, filepath.Join(r.Home(), ".local/share/flatpak"))
	flatpakRepoFixture(t, root)
	cleanFlatpakScopes(r, false, root)
	if len(r.names) != 1 || r.cmds[user] != "flatpak uninstall --user --unused --noninteractive -y" || !r.opts[user].NoRetry || r.records[system] != "skipped" {
		t.Fatal(r.names, r.cmds, r.opts, r.records)
	}
	cleanFlatpakScopes(r, true, root)
	if len(r.names) != 3 || r.cmds[system] != "sudo -n /usr/bin/flatpak uninstall --system --unused --noninteractive -y" || !r.opts[system].NoRetry {
		t.Fatal(r.names, r.cmds, r.opts)
	}
	t.Setenv("FLATPAK_SYSTEM_DIR", t.TempDir())
	t.Setenv("FLATPAK_USER_DIR", t.TempDir())
	cleanFlatpakScopes(r, true, root)
	t.Setenv("FLATPAK_USER_DIR", "")
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	cleanFlatpakScopes(r, true, root)
	if len(r.names) != 3 {
		t.Fatal("custom repositories", r.names)
	}
}

func TestFlatpakUnusedAfterUpdate(t *testing.T) {
	t.Setenv("FLATPAK_SYSTEM_DIR", t.TempDir())
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("FLATPAK_USER_DIR", "")
	r := newStage(t, "flatpak")
	flatpakRepoFixture(t, filepath.Join(r.Home(), ".local/share/flatpak"))
	r.fail = "Flatpak"
	Packages(r, true)
	if len(r.names) != 1 || r.names[0] != "Flatpak" {
		t.Fatal("cleanup after failure", r.names)
	}
	r.fail = ""
	Packages(r, true)
	if len(r.names) != 3 || r.names[1] != "Flatpak" || r.names[2] != "Flatpak unused (user)" {
		t.Fatal("cleanup order", r.names)
	}
}
