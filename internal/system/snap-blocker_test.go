package system

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const snapDiagnostic = `error: cannot refresh "telegram-desktop": snap "telegram-desktop" has running apps (telegram-desktop), pids: 118, 253`

func TestSnapBlocker(t *testing.T) {
	snap, proc, slice := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	name := "telegram-desktop"
	install := filepath.Join(snap, name)
	write(filepath.Join(install, "12/usr/bin/telegram-desktop"), "app")
	if err := os.Symlink("12", filepath.Join(install, "current")); err != nil {
		t.Fatal(err)
	}
	for id, arg := range map[string]string{"118": "", "253": "--type=renderer"} {
		write(filepath.Join(proc, id, "cmdline"), "telegram\x00"+arg+"\x00")
		if err := os.Symlink(filepath.Join(install, "12/usr/bin/telegram-desktop"), filepath.Join(proc, id, "exe")); err != nil {
			t.Fatal(err)
		}
	}
	scope := filepath.Join(slice, "snap.telegram-desktop.telegram-desktop-89e3fc54-b10b-48a1-96b3-9703df76976c.scope", "cgroup.procs")
	write(scope, "253\n118\n")
	// A sibling executable name with the same prefix is a different command.
	write(strings.Replace(scope, "-89e3fc54", "-server-89e3fc54", 1), "77\n")
	for _, out := range []string{snapDiagnostic, strings.Replace(snapDiagnostic, " apps (", " apps\n       (", 1),
		`error: cannot perform the following tasks:
- Ensure snap "telegram-desktop" is ready (snap "telegram-desktop" has running apps (telegram-desktop), pids: 118,253)`} {
		got, ok := resolveSnapBlocker(out, snap, proc, slice)
		if !ok || got.name != name || got.pid != 118 || !slices.Equal(got.launch, []string{"/usr/bin/snap", "run", name}) {
			t.Fatalf("wrong target for %q: %+v", out, got)
		}
		if open, err := got.running(); err != nil || !open {
			t.Fatal(open, err)
		}
	}
	for _, invalid := range []string{
		"running apps (telegram-desktop), pids: 118",
		strings.Replace(snapDiagnostic, "118, ", "", 1),
		strings.Replace(snapDiagnostic, "253", "777", 1),
		strings.Replace(snapDiagnostic, "telegram-desktop", "rider", 1),
		strings.Replace(snapDiagnostic, "(telegram-desktop)", "(daemon)", 1),
		strings.Replace(snapDiagnostic, "apps", "hooks", 1),
		strings.Replace(snapDiagnostic, "apps", "apps or hooks", 1),
		snapDiagnostic + "\n" + snapDiagnostic,
		snapDiagnostic + "\n" + strings.Replace(snapDiagnostic, "apps", "apps or hooks", 1),
		snapDiagnostic + "; unexpected",
	} {
		if got, ok := resolveSnapBlocker(invalid, snap, proc, slice); ok {
			t.Fatal("unverified target", invalid, got)
		}
	}
	original, ok := resolveSnapBlocker(snapDiagnostic, snap, proc, slice)
	if !ok {
		t.Fatal("lost original")
	}
	write(filepath.Join(proc, "253/cmdline"), "telegram\x00")
	if _, ok := resolveSnapBlocker(snapDiagnostic, snap, proc, slice); ok {
		t.Fatal("accepted multiple mains")
	}
	write(filepath.Join(proc, "253/cmdline"), "telegram\x00--type=renderer\x00")
	if err := os.Remove(filepath.Join(install, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("13", filepath.Join(install, "current")); err != nil {
		t.Fatal(err)
	}
	if _, ok := resolveSnapBlocker(snapDiagnostic, snap, proc, slice); ok {
		t.Fatal("accepted stale revision")
	}
	write(scope, "")
	if open, err := original.running(); open || err != nil {
		t.Fatal(open, err)
	}
	newScope := strings.Replace(scope, "89e3fc54", "89e3fc55", 1)
	write(newScope, "584\n")
	if open, err := original.running(); !open || err != nil {
		t.Fatal("missed new session", open, err)
	}
	if err := os.Remove(newScope); err != nil {
		t.Fatal(err)
	}
	if _, err := original.running(); err == nil {
		t.Fatal("missing proc list treated as idle")
	}
}

func TestSnapBlockerMain(t *testing.T) {
	for _, tc := range []struct {
		app, path, args string
		main            bool
	}{
		{"android-studio", "bin/studio", "", true},
		{"android-studio", "jbr/bin/java", "com.android.tools.idea.MainWrapper", true},
		{"rider", "bin/rider", "", true},
		{"rider", "jbr/bin/java", "org.gradle.launcher.daemon.bootstrap.GradleDaemon", false},
		{"zoom-client", "zoom/zoom", "", true},
		{"zoom-client", "zoom/zoom", "--transcoding", false},
		{"xmind", "xmind", "", true},
		{"xmind", "xmind", "--type=renderer", false},
		{"telegram-desktop", "usr/bin/telegram-desktop", "-quit", false},
		{"other", "usr/bin/telegram-desktop", "", false},
	} {
		if got := snapDesktopMain(tc.app, tc.path, []byte(tc.path+"\x00"+tc.args+"\x00")); got != tc.main {
			t.Fatal(tc, got)
		}
	}
}
