package main

import (
	"fmt"
	"os/exec"
	"strings"
	"syscall"

	"github.com/biendo27/linux_maintain/internal/antigravity"
	"github.com/biendo27/linux_maintain/internal/api"
	"github.com/biendo27/linux_maintain/internal/appsession"
	"github.com/biendo27/linux_maintain/internal/state"
	"github.com/biendo27/linux_maintain/internal/storage"
	"github.com/biendo27/linux_maintain/internal/system"
)

type plan struct{ update, weekly, optimize, health, firmware, low bool }

func schedule(r api.Run, low bool) plan {
	mode := r.Mode()
	auto := mode == "auto" || mode == "full"
	return plan{
		update:   auto || mode == "update",
		weekly:   mode == "clean" || auto && (low || r.Due("weekly", 7)),
		optimize: mode == "optimize" || auto && r.Due("optimize", 7),
		health:   auto || mode == "check" || mode == "update",
		firmware: installed("fwupdmgr"),
		low:      low,
	}
}
func disks(home string) (int64, bool, error) {
	devices := map[uint64]bool{}
	var free int64
	low := false
	for _, path := range []string{"/", home} {
		var st syscall.Stat_t
		if err := syscall.Stat(path, &st); err != nil {
			return 0, false, err
		}
		if devices[uint64(st.Dev)] {
			continue
		}
		devices[uint64(st.Dev)] = true
		var d syscall.Statfs_t
		if err := syscall.Statfs(path, &d); err != nil {
			return 0, false, err
		}
		free += int64(d.Bavail) * int64(d.Bsize)
		if float64(d.Bavail) < float64(d.Blocks)/10 {
			low = true
		}
	}
	return free, low, nil
}
func installed(tool string) bool { _, err := exec.LookPath(tool); return err == nil }
func tools(names ...string) string {
	var list []string
	for _, name := range names {
		if installed(name) {
			list = append(list, name)
		}
	}
	return strings.Join(list, " · ")
}

func (p plan) privileged() bool {
	return (p.weekly || p.update) && (installed("apt") || installed("snap")) ||
		p.update && (installed("scrcpy") || installed("ollama") || installed("vicinae") || antigravity.SystemInstalled())
}
func (p plan) preview(r api.Run) {
	fmt.Printf("Maintain · dry run · %s · no changes\n", r.Mode())
	row := func(label, text string) { fmt.Printf("  %-17s %s\n", label, text) }
	mole := func(cmd string) string {
		if installed("mo") {
			return "mo " + cmd
		}
		return "Mole not installed · skip"
	}
	if p.update {
		row("CLI", mole("update"))
	}
	if p.weekly {
		if r.Mode() == "clean" && installed("mo") {
			row("Cleanup", "mo clean --dry-run · mo clean only after typing yes")
		}
		row("Storage", "npm verify · pnpm and uv prune · local inventory")
		if !p.update && installed("apt") {
			row("APT cache", "APT autoclean")
		}
		if r.Mode() == "clean" {
			for _, line := range storage.Scan(r, state.Directory(r.Home()), true).Lines() {
				fmt.Println("  " + line)
			}
		} else {
			row("Auto cleanup", "Verified old kernels, unused Flatpak objects and stale installers · no prompts")
			if r.Mode() == "full" {
				report := storage.Scan(r, state.Directory(r.Home()), true)
				for _, line := range (storage.Report{Auto: report.Auto}).Lines() {
					fmt.Println("  " + line)
				}
			}
		}
	} else if r.Mode() == "auto" {
		row("Storage", "Weekly maintenance not due")
	}
	if p.optimize {
		row("Maintenance", mole("optimize"))
	}
	if p.update {
		managers := tools("apt", "flatpak", "snap")
		if managers == "" {
			managers = "No supported package managers"
		}
		row("System", managers)
		if installed("apt") {
			row("APT upgrade", "Includes installed apt, snapd and flatpak packages · autoclean after success")
			row("APT review", "After upgrade succeeds · unused dependencies and packages without a source")
		}
		if installed("flatpak") {
			row("Flatpak cleanup", "Remove unused runtimes after update · keep app data")
		}
		if installed("snap") {
			row("Snap cleanup", "After refresh remove idle older disabled revisions and their revision data")
		}
		row("Applications", "Antigravity · scrcpy · Claude Code · "+strings.Join(system.ExtraApps(), " · "))
		if appsession.AutoClose() {
			row("App sessions", "Close supported apps for verified updates · save your work first")
			if installed("flatpak") || installed("snap") {
				row("Blocked updates", "Close a verified Snap or Flatpak blocker, retry and reopen it")
			}
		} else {
			row("App sessions", "Automatic closing disabled")
		}
		dev := tools("mise", "npm", "pnpm", "yarn", "pipx", "dart")
		if dev == "" {
			dev = "No tools found"
		}
		row("Developer tools", dev)
		if installed("ak") {
			row("Projects", "AgentKit beta · registered kits · Codex models · keep newest snapshot")
		}
		row("Shell", "Zim modules and framework if installed")
	}
	if p.health {
		row("Health", "CLI versions · Zsh · services · reboot status")
		if antigravity.Managed(r.Home()) {
			row("Antigravity", "Shared CLI · IDE · Hub · chat and MCP paths")
		}
	}
	if p.firmware {
		row("Firmware", "Check local metadata for updates · report only")
	}
	fmt.Println("  Only installed tools run. No sudo, updates, cleanup or history writes in dry run.")
}

func (p plan) maintain(r api.Run, sudo bool) {
	if p.update {
		r.Heading("Command-line updates")
		updateMole(r)
	}
	if p.weekly && r.Context().Err() == nil {
		r.Heading("Storage and maintenance")
		before, _, err := disks(r.Home())
		if p.low {
			r.Detail("Below 10% free space. Running cache maintenance now.", "notice")
		}
		reviewStorage(r, sudo)
		if r.Context().Err() != nil {
			return
		}
		if r.Mode() == "clean" {
			cleanMole(r)
		}
		cmd := []string{r.Binary(), "__maintenance", "weekly"}
		if p.update {
			cmd = append(cmd, "--updating")
		}
		if !sudo {
			cmd = append(cmd, "--no-sudo")
		}
		if r.Status("Mole clean") == "ok" {
			cmd = append(cmd, "--mole-cleaned")
		}
		r.Step("Weekly maintenance", cmd, 1400, api.Options{NoRetry: true, Schedule: "weekly"})
		if after, _, e := disks(r.Home()); err == nil && e == nil {
			r.Summary("free_space_change_bytes", after-before)
		}
	}
	if p.optimize && r.Context().Err() == nil {
		r.Heading("Maintenance")
		optimizeMole(r)
		if s := r.Status("Mole optimize"); s == "ok" || s == "notice" {
			r.Done("optimize")
		}
	}
}
