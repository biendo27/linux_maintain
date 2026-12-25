// Package system implements package, application, runtime and health tasks.
package system

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/biendo27/linux_maintain/internal/api"
)

func available(name string) bool { _, err := exec.LookPath(name); return err == nil }
func file(path string) bool      { st, err := os.Stat(path); return err == nil && st.Mode().IsRegular() }
func envOr(name, fallback string) string {
	if value, ok := os.LookupEnv(name); ok {
		return value
	}
	return fallback
}

func Packages(r api.Run, sudo bool) {
	r.Heading("System packages")
	if available("apt") {
		if !sudo {
			r.Record("APT", "skipped", "no sudo")
		} else if r.Step("APT update", []string{
			"sudo", "-n", "apt-get", "-o", "APT::Update::Error-Mode=any",
			"-o", "Acquire::https::Timeout=30", "-o", "Acquire::http::Timeout=30", "update",
		}, 600, api.Options{TerminalOutput: true}) {
			// Let APT retry downloads. Never replay an interrupted dpkg transaction.
			r.Step("APT upgrade", []string{
				"sudo", "-n", "env", "DEBIAN_FRONTEND=noninteractive", "apt",
				// The live log owns the screen. Disable APT's pinned footer only.
				"-o", "Dpkg::Progress-Fancy=0", "-o", "Dpkg::Options::=--force-confold", "-o", "Acquire::Retries=3",
				"-o", "Acquire::https::Timeout=45", "-o", "Acquire::http::Timeout=45", "upgrade", "-y",
			}, 7200, api.Options{NoRetry: true, TerminalOutput: true})
		} else {
			r.Record("APT upgrade", "skipped", "index refresh failed")
		}
	}
	if available("flatpak") {
		r.Step("Flatpak", []string{"flatpak", "update", "-y"}, 1800, api.Options{Defer: true})
	}
	if available("snap") {
		if sudo {
			r.Step("Snap", []string{"sudo", "-n", "snap", "refresh"}, 90, api.Options{Defer: true})
		} else {
			r.Record("Snap", "skipped", "no sudo")
		}
	}
}

func extraApp(r api.Run, name string, sudo bool) {
	label := "App · " + name
	title := strings.ToUpper(name[:1]) + name[1:]
	if name == "orca-ide" {
		title = "Orca IDE"
	}
	r.Label(label, title)
	cmd := []string{r.Binary(), "__extra-app", name}
	check := !sudo || roots[name] == ""
	if check {
		cmd = append(cmd, "--check-only")
	}
	key := "app-" + name
	if !sudo && roots[name] != "" {
		key = ""
	}
	r.Step(label, cmd, 600, api.Options{Classify: true, Schedule: key, Defer: check, Hidden: check})
}

func Desktop(r api.Run, sudo bool, antigravity func(api.Run, bool)) {
	r.Heading("Desktop and command-line apps")
	var checks, installs []string
	for _, name := range []string{"ollama", "vicinae", "discord", "orca-ide", "openscreen"} {
		if !r.Due("app-"+name, 7) {
			continue
		}
		if roots[name] == "" {
			checks = append(checks, name)
		} else {
			installs = append(installs, name)
		}
	}
	if len(checks) > 0 {
		r.Detail("Checking releases · " + strings.Join(checks, ", "))
	} else if len(installs) == 0 {
		r.Detail("Weekly app checks are not due.")
	}
	var wg sync.WaitGroup
	for _, name := range checks {
		wg.Add(1)
		go func() { defer wg.Done(); extraApp(r, name, sudo) }()
	}
	wg.Wait()
	// Serialize package writers after all independent queries.
	for _, name := range installs {
		extraApp(r, name, sudo)
	}
	antigravity(r, sudo)
	if st, err := os.Stat(filepath.Join(r.Home(), ".scrcpy/.git")); err == nil && st.IsDir() {
		if path, _ := exec.LookPath("scrcpy"); path == "/usr/local/bin/scrcpy" {
			if sudo && r.Renew() {
				r.Step("scrcpy", []string{"zsh", "-f", filepath.Join(r.Root(), "scripts/update-scrcpy.zsh")}, 1200)
			} else {
				r.Record("scrcpy", "skipped", "no sudo")
			}
		}
	}
	if available("claude") {
		r.Step("Claude Code update", []string{"claude", "update"}, 360, api.Options{Defer: true})
	}
}

func Runtimes(r api.Run, before *Snapshot) {
	r.Heading("Runtimes and global tools")
	if available("mise") {
		cmd := []string{"mise", "upgrade", "--global", "--yes"}
		if r.Mode() != "update" {
			cmd = append(cmd, "--prune")
		}
		if r.Step("mise tools", cmd, 2400, api.Options{TerminalOutput: true}) && r.Mode() != "update" {
			r.Step("mise cache", []string{"mise", "cache", "prune"}, 180, api.Options{NoRetry: true})
		}
		if before.router == "active" {
			old, current := before.versions["9Router"], version(r, "9Router", []string{"9router", "--version"})
			switch {
			case old == "" || current == "":
				r.Record("9Router version", "failed", "could not compare versions, service left alone")
			case old != current:
				r.Step("9Router conditional restart", []string{"systemctl", "--user", "try-restart", router}, 90, api.Options{NoRetry: true})
			default:
				r.Record("9Router version", "ok", current+" unchanged")
			}
		}
	}
	var managers []string
	for _, m := range []string{"npm", "pnpm", "yarn", "pipx", "dart"} {
		if available(m) {
			managers = append(managers, m)
		}
	}
	if len(managers) == 0 {
		return
	}
	cli, err := exec.LookPath("ossetup")
	if err != nil {
		cli = filepath.Join(envOr("OSSETUP_REPO_ROOT", filepath.Join(r.Home(), "Data/Projects/Program/Scripts/OSSetup")), "bin/ossetup")
		if !available(cli) {
			r.Record("Global packages", "failed", "OSSetup not installed")
			return
		}
	}
	resolved, _ := filepath.EvalSymlinks(cli)
	runner := filepath.Join(filepath.Dir(filepath.Dir(resolved)), "lib/runners/update-globals.sh")
	if file(runner) {
		data, err := os.ReadFile(runner)
		if err != nil {
			r.Record("Global packages", "failed", err.Error())
			return
		}
		if strings.Contains(string(data), "OSSETUP_UPDATE_MANAGER") {
			for _, m := range managers {
				r.Step("Global packages · "+m, []string{"env", "OSSETUP_UPDATE_MANAGER=" + m, cli, "update-globals", "-y"}, 1200, api.Options{Defer: true})
			}
			return
		}
	}
	r.Step("Global packages", []string{cli, "update-globals", "-y"}, 2400, api.Options{NoRetry: true})
}

func Shell(r api.Run) {
	zim := filepath.Join(envOr("ZIM_HOME", filepath.Join(r.Home(), ".zim")), "zimfw.zsh")
	if !file(zim) {
		return
	}
	r.Heading("Zim")
	if r.Step("Zim modules", []string{"zsh", "-f", zim, "update"}, 600) {
		r.Step("Zim framework", []string{"zsh", "-f", zim, "upgrade"}, 300)
	} else {
		r.Record("Zim framework", "skipped", "module update failed")
	}
}
