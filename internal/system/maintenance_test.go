package system

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSnapRetention(t *testing.T) {
	for raw, want := range map[string]string{"": "default", "null\n": "default", "3\n": "3"} {
		if got, err := retainValue(raw, nil); err != nil || got != want {
			t.Fatal(raw, got, err)
		}
	}
	if _, err := retainValue("invalid", nil); err == nil {
		t.Fatal("invalid retention accepted")
	}
	const unset = `error: snap "core" has no "refresh.retain" configuration option`
	for _, tc := range []struct {
		code, stderr string
		ok           bool
	}{
		{"1", unset, true}, {"1", "sudo: a password is required", false}, {"1", strings.Replace(unset, "retain", "timer", 1), false}, {"1", unset + "\npermission denied", false}, {"124", unset, false},
	} {
		_, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", `echo "$1" >&2;exit "$2"`, "fixture", tc.stderr, tc.code).Output()
		value, got := retainValue("", err)
		if tc.ok && (value != "default" || got != nil) || !tc.ok && !errors.Is(got, err) {
			t.Errorf("%v: %s, %v", tc, value, got)
		}
	}
}

func TestWeeklyCheckOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PATH", home)
	t.Setenv("HOME", home)
	t.Setenv("DOCKER_CONTEXT", "remote")
	t.Setenv("DOCKER_HOST", "remote")
	executable(t, home, "snap", `[ "$*" = "list --all" ]
printf 'Name Notes\none disabled\none classic,disabled\ntwo disabled\nthree classic\n'`)
	executable(t, home, "systemctl", `[ "$*" = "is-active --quiet docker.service" ]`)
	executable(t, home, "docker", `[ -z "${DOCKER_CONTEXT-}${DOCKER_HOST-}" ]
[ "$1 $2" = "--host unix:///var/run/docker.sock" ]
printf 'Images|12.1GB|1.1GB (9%%)\nprivate|12GB|10GB\n'`)
	executable(t, home, "mise", `[ "$PWD" = "$HOME" ]
[ "$*" = "ls --installed --json" ]
[ "$MISE_OFFLINE" = 1 ] && [ "$MISE_AUTO_INSTALL" = 0 ] || exit 3
echo '{"ruby":[{"active":true},{"active":false}]}'`)
	for _, name := range []string{"ak", "npm", "uv", "pnpm"} {
		executable(t, home, name, `echo called > "$HOME/write";exit 1`)
	}
	var out, diag bytes.Buffer
	m := inventory{ctx: t.Context(), home: home, environment: maintenanceEnv(), out: &out, diagnostics: &diag}
	m.weekly(true, false, false)
	m.step("mise", "mise inventory", m.mise)
	if m.failed || diag.Len() != 0 || file(filepath.Join(home, "write")) || strings.Contains(out.String(), "private") {
		t.Fatal(out.String(), diag.String())
	}
	for _, want := range []string{"3 disabled revisions, 1 snaps", "Docker Images: 12.1GB, reclaimable 1.1GB (9%)", "AgentKit: cache preserved", "privileged Snap query skipped", "npm cache verify: skipped", "mise: 1/2"} {
		if !strings.Contains(out.String(), want) {
			t.Error(want, out.String())
		}
	}
}

func TestWeeklyDelegationAndFailureIsolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PATH", home)
	executable(t, home, "npm", `echo 'diagnostic' >&2;echo 'private' >&2;exit 42`)
	executable(t, home, "pnpm", `[ "$*" = "store prune" ]`)
	executable(t, home, "uv", `exit 2`)
	var out, diag bytes.Buffer
	m := inventory{ctx: t.Context(), home: home, environment: maintenanceEnv(), out: &out, diagnostics: &diag}
	m.weekly(false, true, true)
	if !m.failed || diag.String() != "npm cache verify: failed (exit 42) · diagnostic\n" || !strings.Contains(out.String(), "pnpm store prune: complete") || !strings.Contains(out.String(), "uv cache prune: delegated to Mole") {
		t.Fatal(out.String(), diag.String())
	}
}

func TestMonthlyInventory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	executable(t, home, "fwupdmgr", `[ "$*" = "get-updates --json --no-authenticate --no-unreported-check --no-metadata-check" ]
exit 2`)
	executable(t, home, "apt-get", `[ "$*" = "--simulate autoremove" ]
printf "Remv foo\nKeep bar\nRemv baz\n"`)
	executable(t, home, "apt-mark", `[ "$*" = "showmanual" ]
printf "foo\nbar\n"`)
	executable(t, home, "apt", `[ "$*" = "list ?obsolete" ]
echo "foo/now 1.0"`)
	if err := Maintenance(t.Context(), []string{"monthly"}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	m := inventory{ctx: t.Context(), home: home, environment: maintenanceEnv(), out: &out, diagnostics: os.Stderr}
	for _, query := range []func() error{m.firmware, m.orphans, m.manual} {
		if err := query(); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"0 devices", "2 autoremove candidates", "2 manually marked", "1 installed packages", "  foo"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(want, out.String())
		}
	}
	executable(t, home, "mise", "echo invalid")
	if err := Maintenance(t.Context(), []string{"monthly"}); err == nil {
		t.Fatal("ignored invalid response")
	}
}
