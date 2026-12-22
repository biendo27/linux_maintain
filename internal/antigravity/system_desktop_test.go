package antigravity

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func isolateSystemApps(t *testing.T) {
	t.Helper()
	opt := systemOpt
	t.Cleanup(func() { systemOpt = opt })
	systemOpt = t.TempDir()
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_DATA_DIRS", t.TempDir())
}

func TestSystemDesktopWithPersonalCLI(t *testing.T) {
	isolateSystemApps(t)
	systemApplications := filepath.Join(os.Getenv("XDG_DATA_DIRS"), "applications")
	home, _, _ := profile(t)
	bin := filepath.Join(home, launchers)
	hubDir := filepath.Join(systemOpt, "antigravity")
	ideDir := filepath.Join(systemOpt, "antigravity-ide")
	hub(t, hubDir)
	ide(t, ideDir)
	must(t, restoreLinks(home))
	app := filepath.Join(hubDir, "antigravity")
	editor := filepath.Join(ideDir, "bin/antigravity-ide")
	for name, cmd := range map[string]string{"antigravity": app + " %U", "antigravity-ide": editor + " %F", "antigravity-url-handler": app + " --open-url %U"} {
		put(t, filepath.Join(systemApplications, name+".desktop"), "Exec="+cmd+"\n")
	}
	for _, name := range []string{"antigravity/conversations", "config", "antigravity-ide"} {
		must(t, os.MkdirAll(filepath.Join(home, ".gemini", name), 0700))
	}
	// A leftover local install must not take over a configured system launcher.
	hub(t, filepath.Join(home, ".local/opt/antigravity"))
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	if got, err := check(t.Context(), home); got != "1.0.0" || err != nil {
		t.Fatal(got, err)
	}
	for _, sudo := range []bool{true, false} {
		r := &desktopRun{home: home, t: t, system: true}
		Desktop(r, sudo)
		want := []string{"Antigravity CLI", "Antigravity Hub skipped", "Antigravity IDE skipped"}
		if sudo {
			want = []string{"Antigravity CLI", "Antigravity Hub", "Antigravity Hub failed", "Antigravity IDE ok"}
		}
		if !slices.Equal(r.events, want) {
			t.Fatal(r.events)
		}
	}
	put(t, filepath.Join(home, ".local/share/applications/antigravity.desktop"), "Exec=/old/hub %U\n")
	if _, err := check(t.Context(), home); err == nil || !strings.Contains(err.Error(), "unexpected desktop") {
		t.Fatal(err)
	}
}

func TestDanglingLocalLaunchersDoNotSelectSystem(t *testing.T) {
	isolateSystemApps(t)
	home, _, _ := profile(t)
	bin := filepath.Join(home, launchers)
	hub(t, filepath.Join(systemOpt, "antigravity"))
	ide(t, filepath.Join(systemOpt, "antigravity-ide"))
	must(t, os.Symlink("../antigravity/antigravity", filepath.Join(bin, "agy-hub")))
	must(t, restoreLinks(home))
	if _, err := os.Lstat(filepath.Join(bin, "agy-ide")); !os.IsNotExist(err) {
		t.Fatal("unexpected system IDE link on a local profile")
	}
	r := &desktopRun{home: home, t: t}
	Desktop(r, true)
	if !slices.Equal(r.events, []string{"Antigravity CLI", "Antigravity Hub failed", "Antigravity IDE failed"}) {
		t.Fatal(r.events)
	}
	must(t, os.Symlink(filepath.Join(systemOpt, "antigravity-ide/bin/antigravity-ide"), filepath.Join(bin, "agy-ide")))
	if err := restoreLinks(home); err == nil {
		t.Fatal("inconsistent launchers should not be repaired automatically")
	}
	r.events = nil
	Desktop(r, true)
	if !slices.Equal(r.events, []string{"Antigravity Hub failed", "Antigravity IDE failed"}) {
		t.Fatal("unexpected action for conflicting launchers", r.events)
	}
}

func TestStandaloneMixedInstallations(t *testing.T) {
	for _, localHub := range []bool{true, false} {
		isolateSystemApps(t)
		home := t.TempDir()
		local := filepath.Join(home, ".local/opt")
		hubRoot, ideRoot := local, systemOpt
		if !localHub {
			hubRoot, ideRoot = ideRoot, hubRoot
		}
		hub(t, filepath.Join(hubRoot, "antigravity"))
		ide(t, filepath.Join(ideRoot, "antigravity-ide"))
		r := &desktopRun{home: home, t: t, mixed: true, system: !localHub}
		Desktop(r, true)
		if !slices.Equal(r.events, []string{"Antigravity Hub", "Antigravity Hub failed", "Antigravity IDE ok"}) {
			t.Fatal(r.events)
		}
	}
}

func TestSystemPairWithoutLaunchers(t *testing.T) {
	isolateSystemApps(t)
	home := t.TempDir()
	if SystemInstalled() || Managed(home) {
		t.Fatal("empty installation")
	}
	ide(t, filepath.Join(systemOpt, "antigravity-ide"))
	if !SystemInstalled() || Managed(home) {
		t.Fatal("standalone IDE should require sudo without a shared profile")
	}
	hub(t, filepath.Join(systemOpt, "antigravity"))
	if !Managed(home) {
		t.Fatal("lost launcher disabled shared profile checks")
	}

	local := filepath.Join(home, ".local/opt")
	hub(t, filepath.Join(local, "antigravity"))
	ide(t, filepath.Join(local, "antigravity-ide"))
	r := &desktopRun{t: t, home: home, system: true}
	Desktop(r, false)
	if !slices.Equal(r.events, []string{"Antigravity Hub skipped", "Antigravity IDE skipped"}) {
		t.Fatal("system apps must not fall back to unprivileged local copies", r.events)
	}
	r.events = nil
	Desktop(r, true)
	if !slices.Equal(r.events, []string{"Antigravity Hub", "Antigravity Hub failed", "Antigravity IDE ok"}) {
		t.Fatal(r.events)
	}
	bin := filepath.Join(home, launchers)
	must(t, os.MkdirAll(bin, 0755))
	must(t, os.Symlink("../antigravity/antigravity", filepath.Join(bin, "agy-hub")))
	if root, err := desktopRoot(home); err != nil || root != local {
		t.Fatal("explicit local choice ignored", root, err)
	}
}

func TestDesktopEntrySearchOrder(t *testing.T) {
	home, user, first, second := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("XDG_DATA_HOME", user)
	t.Setenv("XDG_DATA_DIRS", "relative:"+first+":"+second)
	entry := func(dir string) string { return filepath.Join(dir, "applications/antigravity.desktop") }
	expect := func(dir string) {
		t.Helper()
		got, err := desktopEntry(home, "antigravity")
		if err != nil || got != entry(dir) {
			t.Fatal(got, err)
		}
	}
	if _, err := desktopEntry(home, "antigravity"); err == nil {
		t.Fatal("missing desktop entry accepted")
	}
	put(t, entry(second), "system")
	expect(second)
	put(t, entry(first), "higher priority")
	expect(first)
	must(t, os.MkdirAll(filepath.Dir(entry(user)), 0755))
	must(t, os.Symlink("missing", entry(user)))
	expect(user)
	t.Setenv("XDG_DATA_HOME", "")
	data := filepath.Join(home, ".local/share")
	put(t, entry(data), "default user")
	expect(data)
}
