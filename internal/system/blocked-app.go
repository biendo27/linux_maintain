package system

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
	"github.com/biendo27/linux_maintain/internal/appsession"
)

// blockedApp is a single GUI session identified by both the package
// manager and the running process. Reopen only a session we actually closed.
type blockedApp struct {
	name    string
	pid     int
	launch  []string
	running func() (bool, error)
}

type blockerResolver func(api.Run, string) (blockedApp, bool)

func refreshManager(r api.Run, tool string, resolve blockerResolver) bool {
	opts := packageOptions(tool, resolve)
	command := tool
	if opts.ResolveBlocker != nil {
		command = "/usr/bin/" + tool
	}
	if tool == "snap" {
		return r.Step("Snap", []string{"/usr/bin/sudo", "-n", "/usr/bin/env", "LC_ALL=C", command, "refresh"}, 1800, opts)
	}
	return r.Step("Flatpak", []string{"/usr/bin/env", "LC_ALL=C", command, "update", "--noninteractive", "-y"}, 1800, opts)
}

func packageOptions(tool string, resolve blockerResolver) api.Options {
	opts := api.Options{Defer: true}
	// Only trust diagnostics from the native package manager. Custom
	// wrappers can still update normally without controlling sessions.
	if path, err := exec.LookPath(tool); err != nil || path != "/usr/bin/"+tool || !appsession.AutoClose() {
		return opts
	}
	opts.ResolveBlocker = func(r api.Run, output string) func() {
		return handleBlockers(r, tool, output, resolve, os.Getpid())
	}
	return opts
}

// Some managers report one explicit failure per application. Only split
// batches made entirely of recognized diagnostics. Validate the full set
// before closing anything and reject duplicate or ambiguous identities.
func handleBlockers(r api.Run, tool, output string, resolve blockerResolver, installer int) func() {
	var messages []string
	for line := range strings.SplitSeq(strings.ReplaceAll(strings.TrimSpace(output), "\n       ", " "), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "error: cannot perform the following tasks:" || strings.EqualFold(line, "error: There were one or more errors") {
			continue
		}
		if tool == "snap" && snapBusy.MatchString(line) || tool == "flatpak" && flatpakFailure.MatchString(line) {
			messages = append(messages, line)
		} else if strings.HasPrefix(strings.ToLower(line), "error:") || strings.HasPrefix(line, "- ") || strings.Contains(line, "has running apps") {
			return nil
		}
	}
	if len(messages) < 2 {
		return handleBlocker(r, tool, output, resolve, installer)
	}
	if len(messages) > 8 || !appsession.AutoClose() {
		return nil
	}
	seen := map[string]bool{}
	var apps []blockedApp
	for _, line := range messages {
		app, ok := resolve(r, line)
		if !ok || seen[app.name] || slices.ContainsFunc(apps, func(a blockedApp) bool { return a.pid == app.pid }) {
			return nil
		}
		seen[app.name] = true
		apps = append(apps, app)
	}
	var closed []func()
	restore := func() {
		for _, reopen := range closed {
			reopen()
		}
	}
	for i, line := range messages {
		verified := func(r api.Run, out string) (blockedApp, bool) {
			now, ok := resolve(r, out)
			return now, ok && now.name == apps[i].name && now.pid == apps[i].pid && slices.Equal(now.launch, apps[i].launch)
		}
		reopen := handleBlocker(r, tool, line, verified, installer)
		if reopen == nil {
			restore()
			return nil
		}
		closed = append(closed, reopen)
	}
	return restore
}

func handleBlocker(r api.Run, tool, output string, resolve blockerResolver, installer int) func() {
	if !appsession.AutoClose() || r.Context().Err() != nil ||
		os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return nil
	}
	app, ok := resolve(r, output)
	if !ok || app.running == nil || len(app.launch) < 3 || app.launch[0] != "/usr/bin/"+tool || app.launch[1] != "run" || app.launch[len(app.launch)-1] != app.name {
		return nil
	}
	// Require a usable user manager before closing an app. Reopening via a
	// transient user service detaches it from the updater's terminal and logs.
	if !file("/usr/bin/systemd-run") || tool == "snap" && !r.Renew() {
		return nil
	}
	if v, ok := r.Probe([]string{"/usr/bin/systemctl", "--user", "show", "--property=Version", "--value"}, 5); !ok || v == "" {
		return nil
	}
	if err := appsession.CloseBlocker(r.Context(), app.pid, installer, func() bool {
		now, ok := resolve(r, output)
		return ok && now.pid == app.pid && now.name == app.name && slices.Equal(now.launch, app.launch)
	}); err != nil {
		r.Detail("Could not close "+app.name+" safely · "+err.Error(), "notice")
		return nil
	}
	// Renderers may outlive their main process briefly. A new instance or
	// an uncertain result must prevent both a retry and a duplicate launch.
	if !app.waitFor(false, 8*time.Second) {
		r.Record("Reopen "+app.name, "notice", "session still active or uncertain, check before reopening")
		return nil
	}
	r.Detail("Closed " + app.name + " · retrying " + tool + " update")
	return func() { app.restore(r) }
}

func (a blockedApp) waitFor(want bool, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for {
		open, err := a.running()
		if err == nil && open == want {
			return true
		}
		if err != nil || time.Now().After(deadline) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (a blockedApp) restore(r api.Run) {
	open, err := a.running()
	if err == nil && open {
		return
	}
	if err == nil {
		cmd := append([]string{"/usr/bin/systemd-run", "--user", "--quiet", "--no-ask-password", "--collect", "--service-type=exec", "--"}, a.launch...)
		if _, ok := r.Probe(cmd, 10); ok && a.waitFor(true, 6*time.Second) {
			r.Detail("Reopened " + a.name)
			return
		}
	}
	r.Record("Reopen "+a.name, "notice", "could not confirm application restart")
}
