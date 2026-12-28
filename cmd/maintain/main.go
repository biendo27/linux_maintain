// Command maintain coordinates Linux maintenance and the update-all alias.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	assets "github.com/biendo27/linux_maintain"
	"github.com/biendo27/linux_maintain/internal/antigravity"
	"github.com/biendo27/linux_maintain/internal/api"
	"github.com/biendo27/linux_maintain/internal/projects"
	"github.com/biendo27/linux_maintain/internal/runner"
	"github.com/biendo27/linux_maintain/internal/state"
	"github.com/biendo27/linux_maintain/internal/system"
	"github.com/biendo27/linux_maintain/internal/ui"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code := run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}
func fail(err error) int { fmt.Fprintln(os.Stderr, err); return 1 }

func environment(binary string) {
	for k, v := range map[string]string{
		"MAINTAIN_BIN": binary, "AK_NO_AUTO_UPDATE": "1", "DO_NOT_TRACK": "1", "DISABLE_TELEMETRY": "1",
		"DOTNET_CLI_TELEMETRY_OPTOUT": "1", "DART_SUPPRESS_ANALYTICS": "true", "FLUTTER_SUPPRESS_ANALYTICS": "true",
		"MISE_TELEMETRY": "0", "npm_config_update_notifier": "false", "PYTHONUNBUFFERED": "1",
	} {
		os.Setenv(k, v)
	}
	os.Unsetenv("AGENTKIT_KITS_DIR")
	os.Unsetenv("AGENTKIT_REGISTRY_URL")
}
func run(ctx context.Context, args []string) int {
	binary, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	environment(binary)
	// Run helper tasks in killable process groups, with their own deadlines.
	if len(args) > 0 {
		switch args[0] {
		case "__models":
			err = projects.Models(ctx, args[1:])
		case "__maintenance":
			err = system.Maintenance(ctx, args[1:])
		case "__extra-app":
			err = system.ExtraApp(ctx, args[1:])
		case "__antigravity":
			err = antigravity.Helper(ctx, args[1:])
		default:
			return command(ctx, binary, args)
		}
		if ctx.Err() != nil {
			return 130
		}
		if err != nil {
			return fail(err)
		}
		return 0
	}
	return command(ctx, binary, args)
}

func command(ctx context.Context, binary string, args []string) int {
	o, err := parse(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "maintain:", err, "\nSee maintain --help.")
		return 2
	}
	if o.help {
		fmt.Println(help)
		return 0
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	dir := state.Directory(home)
	if o.mode == "history" {
		return ui.History(dir, o.index)
	}
	root := ""
	if !o.dry {
		lock, err := state.Lock(dir)
		if err != nil {
			return fail(err)
		}
		defer lock.Close()
		root, err = assets.Materialize()
		if err != nil {
			return fail(err)
		}
		defer os.RemoveAll(root)
	}
	r, err := runner.New(ctx, home, root, binary, dir, o.mode)
	if err != nil {
		return fail(err)
	}
	_, low, err := disks(home)
	if err != nil {
		return fail(err)
	}
	p := schedule(r, low)
	if o.dry {
		p.preview(r)
		return 0
	}
	p.perform(r, o.verbose)
	return r.Finish()
}

func (p plan) stages(mode string) []string {
	var out []string
	if mode != "check" {
		label := map[string]string{"update": "CLI", "optimize": "Maintenance", "clean": "Storage"}[mode]
		if label == "" {
			label = "CLI & maintenance"
		}
		out = append(out, label)
	}
	if p.update {
		out = append(out, "System", "Applications", "Developer tools", "Projects", "Shell")
	}
	if p.health || p.firmware {
		out = append(out, "Health")
	}
	return out
}

func (p plan) perform(r *runner.Run, verbose bool) {
	stages := p.stages(r.Mode())
	r.Start(stages, verbose)
	defer r.Finish()
	sudo := false
	if p.privileged() {
		sudo = r.Authenticate()
		if sudo {
			stopRenewal := r.KeepSudo()
			defer stopRenewal()
			r.Record("sudo authentication", "ok", "")
		} else {
			r.Record("sudo authentication", "failed", "privileged steps will be skipped", api.Fields{"reason": "sudo_required"})
		}
	}
	var before *system.Snapshot
	var afterRetry func()
	managed := antigravity.Managed(r.Home())
	if p.health && r.Context().Err() == nil {
		before = system.Baseline(r)
	}
	report := func(r api.Run) {
		if managed && r.Context().Err() == nil {
			antigravity.Report(r)
		}
	}
	for _, name := range stages {
		if r.Context().Err() != nil {
			return
		}
		r.SetGroup(name)
		if sudo && (name == "System" || name == "Applications") && !r.Renew() {
			sudo = false
			r.Record("sudo renewal", "failed", "further privileged steps skipped")
		}
		if r.Context().Err() != nil {
			return
		}
		switch name {
		case "System":
			afterRetry = system.Packages(r, sudo)
		case "Applications":
			system.Desktop(r, sudo, antigravity.Desktop)
		case "Developer tools":
			system.Runtimes(r, before)
		case "Projects":
			projects.Update(r)
		case "Shell":
			system.Shell(r)
		case "Health":
			r.RetryLater()
			if afterRetry != nil && r.Context().Err() == nil {
				afterRetry()
			}
			if p.health && r.Context().Err() == nil {
				system.Health(r, before, report)
			}
			if p.firmware && r.Context().Err() == nil {
				system.Firmware(r)
			}
		default:
			p.maintain(r, sudo)
		}
		r.Complete()
	}
}
