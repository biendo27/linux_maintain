package system

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/biendo27/linux_maintain/internal/api"
)

type stageRun struct {
	api.Run
	mu               sync.Mutex
	home, mode       string
	names            []string
	cmds             map[string]string
	opts             map[string]api.Options
	records, details map[string]string
	metrics          map[string]api.Fields
	summary          api.Fields
	fail             string
	probe            func([]string, []string) (string, bool)
}

func newStage(t *testing.T, tools ...string) *stageRun {
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	t.Setenv("PATH", bin)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("ZIM_HOME", filepath.Join(home, ".zim"))
	for _, name := range tools {
		executable(t, bin, name, "exit 13")
	}
	return &stageRun{home: home, mode: "auto", cmds: map[string]string{}, opts: map[string]api.Options{}, records: map[string]string{}, details: map[string]string{}, metrics: map[string]api.Fields{}, summary: api.Fields{}}
}

func (r *stageRun) Home() string                  { return r.home }
func (r *stageRun) Root() string                  { return r.home }
func (r *stageRun) Binary() string                { return filepath.Join(r.home, "maintain") }
func (r *stageRun) Mode() string                  { return r.mode }
func (r *stageRun) Due(key string, days int) bool { return days == 7 }
func (r *stageRun) Heading(string)                {}
func (r *stageRun) Begin(string)                  {}
func (r *stageRun) Label(string, string)          {}
func (r *stageRun) Detail(string, ...string)      {}
func (r *stageRun) Step(name string, cmd []string, seconds int, options ...api.Options) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names = append(r.names, name)
	r.cmds[name] = strings.Join(cmd, " ")
	if len(options) > 0 {
		r.opts[name] = options[0]
	}
	return name != r.fail
}

func (r *stageRun) Record(name, status, detail string, metrics ...api.Fields) bool {
	r.records[name] = status
	r.details[name] = detail
	if len(metrics) > 0 {
		r.metrics[name] = metrics[0]
	}
	return status == "ok"
}

func (r *stageRun) Status(name string) string                               { return r.records[name] }
func (r *stageRun) Summary(key string, value any)                           { r.summary[key] = value }
func (r *stageRun) Probe(cmd []string, _ int, env ...string) (string, bool) { return r.probe(cmd, env) }

func TestPackages(t *testing.T) {
	r := newStage(t, "apt", "snap", "flatpak")
	Packages(r, false)
	if !slices.Equal(r.names, []string{"Flatpak"}) || r.records["APT"] != "skipped" || r.records["Snap"] != "skipped" {
		t.Fatal(r.names, r.records)
	}
	r.fail = "APT update"
	Packages(r, true)
	if r.records["APT upgrade"] != "skipped" || r.cmds["APT upgrade"] != "" {
		t.Fatal(r.cmds)
	}
	r.fail = ""
	Packages(r, true)
	if !r.opts["APT update"].TerminalOutput || !r.opts["APT upgrade"].TerminalOutput || !strings.Contains(r.cmds["APT upgrade"], "Dpkg::Progress-Fancy=0") {
		t.Fatal(r.cmds, r.opts)
	}
	if !r.opts["APT upgrade"].NoRetry || !r.opts["Snap"].Defer || !r.opts["Flatpak"].Defer || !strings.Contains(r.cmds["APT upgrade"], "Acquire::Retries=3") {
		t.Fatal(r.cmds, r.opts)
	}
}

func TestDesktopOrderAndSchedule(t *testing.T) {
	for _, sudo := range []bool{false, true} {
		r := newStage(t, "claude")
		Desktop(r, sudo, func(_ api.Run, allow bool) {
			if allow != sudo {
				t.Fatal("sudo mismatch")
			}
			r.names = append(r.names, "callback")
		})
		if !slices.Equal(r.names[3:], []string{"App · orca-ide", "App · openscreen", "callback", "Claude Code update"}) {
			t.Fatal(r.names)
		}
		for _, name := range []string{"ollama", "vicinae", "discord", "orca-ide", "openscreen"} {
			label := "App · " + name
			opts := r.opts[label]
			check := !sudo || roots[name] == ""
			if !opts.Classify || opts.Hidden != check || opts.Defer != check || strings.HasSuffix(r.cmds[label], "--check-only") != check || (opts.Schedule == "app-"+name) != (sudo || roots[name] == "") {
				t.Fatal(name, opts, r.cmds[label])
			}
		}
	}
}

func TestRuntimeAndShell(t *testing.T) {
	r := newStage(t, "mise", "ossetup", "npm", "pipx")
	executable(t, r.home, "lib/runners/update-globals.sh", "# OSSETUP_UPDATE_MANAGER")
	executable(t, r.home, ".zim/zimfw.zsh", "exit 13")
	r.probe = func(cmd, env []string) (string, bool) { return "9Router v1.2.3", true }
	before := &Snapshot{router: "active", versions: map[string]string{"9Router": "1.2.2"}}
	Runtimes(r, before)
	if !r.opts["mise tools"].TerminalOutput || r.opts["mise cache"].TerminalOutput {
		t.Fatal(r.opts)
	}
	if !slices.Equal(r.names, []string{"mise tools", "mise cache", "9Router conditional restart", "Global packages · npm", "Global packages · pipx"}) || r.cmds["mise tools"] != "mise upgrade --global --yes --prune" || !r.opts["9Router conditional restart"].NoRetry {
		t.Fatal(r.names, r.cmds)
	}
	r.mode = "update"
	before.versions["9Router"] = "1.2.3"
	r.names = nil
	Runtimes(r, before)
	if r.cmds["mise tools"] != "mise upgrade --global --yes" || len(r.names) != 3 || r.records["9Router version"] != "ok" {
		t.Fatal(r.names, r.records)
	}
	r.fail = "Zim modules"
	Shell(r)
	if r.records["Zim framework"] != "skipped" {
		t.Fatal(r.records)
	}
}

func TestHealthChangesAndServiceHistory(t *testing.T) {
	r := newStage(t, "node", "codex", "docker", "dpkg-query")
	after := false
	r.probe = func(cmd, env []string) (string, bool) {
		switch cmd[0] {
		case "node", "codex":
			if cmd[1] == "debug" {
				return "{}", true
			}
			if !slices.Contains(env, "MISE_OFFLINE=1") {
				t.Error("missing offline flag")
			}
			if after {
				return "v2.0.0", true
			}
			return "v1.0.0", true
		case "dpkg-query":
			if after {
				return "pkg\t2\nadded\t1", true
			}
			return "pkg\t1\nremoved\t1", true
		case "systemctl":
			if slices.Contains(cmd, "show") {
				return "active", true
			}
			if slices.Contains(cmd, "--user") {
				if after {
					return "new.service failed", true
				}
				return "", true
			}
			return "old.service failed", true
		case "zsh":
			return "", true
		}
		return "", false
	}
	before := Baseline(r)
	after = true
	called := false
	Health(r, before, func(api.Run) { called = true })
	if !called {
		t.Fatal("missing profile health check")
	}
	if r.records["CLI health"] != "failed" || r.details["CLI health"] != "Codex catalog" || r.records["Zsh syntax and autoload"] != "ok" {
		t.Fatal(r.records, r.details)
	}
	if r.records["System services"] != "notice" || r.records["User services"] != "failed" || r.metrics["User services"]["new_failures"] != 1 || r.metrics["System services"]["previous_failures"] != 1 {
		t.Fatal(r.records, r.metrics)
	}
	if !r.opts["9Router HTTP health"].Hidden || !strings.Contains(r.cmds["Local Docker health"], "unix:///var/run/docker.sock") {
		t.Fatal(r.cmds)
	}
	deb := r.summary["deb_updates"].(map[string][2]string)
	if len(deb) != 1 || deb["pkg"] != [2]string{"1", "2"} || r.summary["versions"].(map[string][2]string)["Node"] != [2]string{"1.0.0", "2.0.0"} {
		t.Fatal(r.summary)
	}
}

func TestVersionChannels(t *testing.T) {
	r := newStage(t, "mise")
	sdk := filepath.Join(r.home, "3.20.3")
	executable(t, sdk, "bin/flutter", "exit 13")
	r.probe = func(cmd, env []string) (string, bool) {
		switch strings.Join(cmd, " ") {
		case "mise where flutter":
			return sdk, true
		case filepath.Join(sdk, "bin/cache/dart-sdk/bin/dart") + " --version":
			return "ok", true
		case "dotnet --list-sdks":
			return "10.0.100 [/sdk]\n8.0.101 [/sdk]", true
		case "mise ls --current --json":
			return fmt.Sprintf(`{"dotnet":[{"install_path":%q,"version":"9.0.100"}]}`, r.home), true
		case filepath.Join(r.home, "dotnet") + " --list-sdks":
			return "9.0.100 [/sdk]", true
		}
		t.Errorf("unexpected command %v", cmd)
		return "", false
	}
	if got := version(r, "Flutter", []string{"flutter"}); got != "3.20.3" {
		t.Error(got)
	}
	if got := version(r, ".NET", []string{"dotnet", "--list-sdks"}); got != "8.0.101,9.0.100,10.0.100" {
		t.Error(got)
	}
	if err := os.Remove(filepath.Join(sdk, "bin/flutter")); err != nil {
		t.Fatal(err)
	}
	if got := version(r, "Flutter", []string{"flutter"}); got != "" {
		t.Error(got)
	}
}
