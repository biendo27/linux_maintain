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
	opt, apps := systemOpt, systemApplications
	t.Cleanup(func() { systemOpt, systemApplications = opt, apps })
	systemOpt, systemApplications = t.TempDir(), t.TempDir()
}

func TestSystemDesktopWithPersonalCLI(t *testing.T) {
	isolateSystemApps(t)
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
