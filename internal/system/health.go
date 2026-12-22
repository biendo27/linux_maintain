package system

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
)

const router = "9router.service"

type Snapshot struct {
	tools              []tool
	versions, packages map[string]string
	system, user       map[string]bool
	router, docker     string
}

func systemctl(r api.Run, user bool, args ...string) (string, bool) {
	cmd := []string{"systemctl"}
	if user {
		cmd = append(cmd, "--user")
	}
	return r.Probe(append(cmd, args...), 10)
}

func service(r api.Run, user bool, unit string) string {
	out, ok := systemctl(r, user, "show", "-p", "ActiveState", "--value", unit)
	if !ok {
		return "None"
	}
	return out
}

func failedUnits(r api.Run, user bool) map[string]bool {
	out, ok := systemctl(r, user, "--failed", "--plain", "--no-legend", "--no-pager")
	if !ok {
		return nil
	}
	units := map[string]bool{}
	for line := range strings.SplitSeq(out, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 {
			units[fields[0]] = true
		}
	}
	return units
}

func packages(r api.Run) map[string]string {
	if !available("dpkg-query") {
		return nil
	}
	out, ok := r.Probe([]string{"dpkg-query", "-W", "-f", `${binary:Package}\t${Version}\n`}, 30)
	if !ok {
		return nil
	}
	pkgs := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		if name, v, ok := strings.Cut(line, "\t"); ok {
			pkgs[name] = v
		}
	}
	return pkgs
}

func Baseline(r api.Run) *Snapshot {
	var tools []tool
	for _, t := range probes {
		if available(t.cmd[0]) {
			tools = append(tools, t)
		}
	}
	return &Snapshot{
		tools: tools, versions: versions(r, tools), packages: packages(r),
		system: failedUnits(r, false), user: failedUnits(r, true),
		router: service(r, true, router), docker: service(r, false, "docker.service"),
	}

}

func healthyCatalog(r api.Run) bool {
	raw, ok := r.Probe([]string{"codex", "debug", "models", "--bundled", "-c", "analytics.enabled=false"}, 25)
	var data struct{ Models []json.RawMessage }
	return ok && json.Unmarshal([]byte(raw), &data) == nil && len(data.Models) > 0
}

func cliHealth(r api.Run, before *Snapshot) {
	r.Begin("CLI health")
	current := versions(r, before.tools)
	var broken []string
	changes := map[string][2]string{}
	for _, tool := range before.tools {
		name := tool.name
		old, value := before.versions[name], current[name]
		switch {
		case value == "":
			broken = append(broken, name)
			r.Detail(name+" · version check failed", "failed")
		case old != "" && old != value:
			changes[name] = [2]string{old, value}
			r.Detail(name + " · " + old + " → " + value)
		default:
			r.Detail(name + " · " + value)
		}
	}
	if _, ok := current["Codex CLI"]; ok && r.Status("Codex agent models") != "ok" && !healthyCatalog(r) {
		broken = append(broken, "Codex catalog")
	}
	r.Summary("versions", changes)
	if now := packages(r); len(before.packages) > 0 && len(now) > 0 {
		updated := map[string][2]string{}
		for k, v := range now {
			if old, ok := before.packages[k]; ok && old != v {
				updated[k] = [2]string{old, v}
			}
		}
		r.Summary("deb_updates", updated)
		r.Detail(fmt.Sprintf("Debian packages with changed versions: %d", len(updated)))
		for _, name := range slices.Sorted(maps.Keys(updated)) {
			pair := updated[name]
			r.Detail(name + " · " + pair[0] + " → " + pair[1])
		}
	}
	if len(broken) > 0 {
		r.Record("CLI health", "failed", strings.Join(broken, ", "))
	} else {
		r.Record("CLI health", "ok", fmt.Sprintf("%d tools, %d version changes", len(current), len(changes)))
	}
}

func validShell(r api.Run) bool {
	dir := filepath.Join(r.Root(), "functions/update")
	files := []string{filepath.Join(dir, "update-all"), filepath.Join(dir, "maintain"), filepath.Join(r.Root(), "scripts/update-scrcpy.zsh")}
	if rc := filepath.Join(envOr("ZDOTDIR", r.Home()), ".zshrc"); file(rc) {
		files = append(files, rc)
	}
	for _, f := range files {
		if _, ok := r.Probe([]string{"zsh", "-fn", f}, 15); !ok {
			return false
		}
	}
	_, ok := r.Probe([]string{"zsh", "-fc", `fpath=("$1" $fpath); autoload -Uz +X update-all maintain`, "update-health", dir}, 15)
	return ok
}

func compareServices(r api.Run, label string, earlier, after map[string]bool) {
	if earlier == nil || after == nil {
		r.Record(label, "notice", "could not compare service states")
		return
	}
	var fresh, old, parts []string
	for _, unit := range slices.Sorted(maps.Keys(after)) {
		if earlier[unit] {
			old = append(old, unit)
		} else {
			fresh = append(fresh, unit)
		}
	}
	status := "ok"
	if len(fresh) > 0 {
		status = "failed"
		parts = append(parts, "new failures · "+strings.Join(fresh, ", "))
	} else if len(old) > 0 {
		status = "notice"
	} else {
		parts = append(parts, "no failures")
	}
	if len(old) > 0 {
		parts = append(parts, "already failing before update · "+strings.Join(old, ", "))
	}
	r.Record(label, status, strings.Join(parts, " · "), api.Fields{"new_failures": len(fresh), "previous_failures": len(old)})
}

func Health(r api.Run, before *Snapshot, agReport func(api.Run, bool)) {
	r.Heading("Health checks")
	cliHealth(r, before)
	agReport(r, false)
	status := "failed"
	if validShell(r) {
		status = "ok"
	}
	r.Record("Zsh syntax and autoload", status, "")
	options := api.Options{NoRetry: true, Hidden: true}
	if before.router == "active" {
		state := service(r, true, router)
		switch state {
		case "active":
			r.Step("9Router HTTP health", []string{filepath.Join(r.Home(), ".local/libexec/9router-service"), "ready"}, 40, options)
		case "failed":
			r.Record("9Router health", "failed", state)
		default:
			r.Record("9Router health", "notice", state)
		}
	}
	if before.docker == "active" && available("docker") {
		r.Step("Local Docker health", []string{"docker", "--host", "unix:///var/run/docker.sock", "info", "--format", "{{.ServerVersion}}"}, 25, options)
	}
	compareServices(r, "System services", before.system, failedUnits(r, false))
	compareServices(r, "User services", before.user, failedUnits(r, true))
	_, err := os.Stat("/run/reboot-required")
	r.Summary("reboot_requested", err == nil)
	if err == nil {
		r.Record("Reboot", "notice", "requested by system")
	} else {
		r.Record("Reboot", "ok", "no reboot flag")
	}
}
