package runner

import (
	"fmt"
	"github.com/biendo27/linux_maintain/internal/api"
	"regexp"
	"strconv"
	"strings"
)

var appResults = map[string][3]string{
	"Skipped (Vicinae app running or process visibility limited)": {"notice", "in_use", "could not safely restart Vicinae, check its user service and restart settings"},
	"Skipped (automatic app closing disabled)":                    {"notice", "in_use", "automatic app closing disabled"},
	"Skipped (app did not close)":                                 {"notice", "in_use", "app did not close in time"},
	"No eligible installation":                                    {"skipped", "not_installed", "no eligible installation"},
	"Skipped (package held)":                                      {"skipped", "held", "package held by APT"},
	"Skipped (unrecognized installation)":                         {"skipped", "unknown_install", "unrecognized installation"},
	"Skipped (unsupported Discord architecture)":                  {"skipped", "unsupported_arch", "unsupported architecture"},
	"Skipped (app running)":                                       {"notice", "in_use", "close the app before updating"},
	"Skipped (app running or process visibility limited)":         {"notice", "in_use", "close the app and check process visibility"},
	"Skipped (Ollama in use)":                                     {"notice", "in_use", "Ollama has active clients or models"},
	"Skipped (installation or service state changed)":             {"notice", "state_changed", "app or service state changed"},
	"Skipped (app running or package state changed)":              {"notice", "state_changed", "app or package state changed"},
	"Skipped (no matching .deb with upstream SHA-256)":            {"skipped", "no_digest", "no matching .deb with a published SHA-256"},
	"Skipped (APT would change other packages or skip upgrade)":   {"skipped", "apt_plan", "APT could not upgrade just this package"},
	"Check only (matching .deb and SHA-256 published)":            {"notice", "check_only", "checked only, installation needs sudo"},
	"Check only (official Discord .deb available)":                {"notice", "check_only", "checked only, installation needs sudo"},
	"Check only (matching bundle and SHA-256 published)":          {"notice", "check_only", "checked only, installation needs sudo"},
}
var available = regexp.MustCompile(`(?m)^Update available: ([0-9.]+) → ([0-9.]+)$`)

func appResult(tail string) (string, string, api.Fields) {
	lines := strings.Split(strings.TrimSpace(tail), "\n")
	last := lines[len(lines)-1]
	for _, s := range lines {
		if s == "Skipped (package held)" {
			last = s
		}
	}
	v := available.FindStringSubmatch(tail)
	m := api.Fields{}
	versions := ""
	if v != nil {
		m["before"] = v[1]
		m["available"] = v[2]
		versions = v[1] + " → " + v[2]
	}
	row, ok := appResults[last]
	switch {
	case strings.HasPrefix(last, "Manual update via "):
		row = [3]string{"notice", "manual_update", last}
	case ok:
	case strings.HasSuffix(last, " is current or newer"):
		return "ok", last, api.Fields{"reason": "current"}
	case v != nil && last == "Verified installation: "+v[2]:
		m["reason"] = "upgraded"
		return "ok", "installed " + versions, m
	default:
		return "notice", "could not determine installation status", api.Fields{"reason": "unknown_result"}
	}
	m["reason"] = row[1]
	if versions != "" {
		row[2] = versions + " available · " + row[2]
	}
	return row[0], row[2], m
}

var errorsByType = [][3]string{
	{"sudo_required", `sudo: .+password|no new privileges|sudo: .+not allowed`, "sudo authorization required"},
	{"permission", `permission denied|access denied`, "permission denied"},
	{"disk_full", `no space left`, "disk full"},
	{"package_lock", `could not get lock|unable to acquire.+lock`, "package manager busy"},
	{"apt_local_path", `pathname to install is not absolute`, "APT could not open the local package"},
	{"checksum", `(SHA-256|hash) mismatch`, "checksum mismatch"},
	{"auth", `unauthorized|authentication failed|login required`, "authentication failed"},
	{"network", `could not resolve|timed out|network is unreachable|EAI_AGAIN|ETIMEDOUT`, "network unavailable or timed out"},
	{"rate_limit", `too many requests|rate limit exceeded|HTTP\S* 429`, "rate limited"},
	{"certificate", `certificate verify failed|SSL certificate problem`, "certificate verification failed"},
}

var componentError = regexp.MustCompile(`(?m)^(Flatpak|Snap|Snap retention|Docker|APT autoclean|npm cache verify|pnpm store prune|uv cache prune|mise inventory): (failed \(exit -?\d+\)|unavailable or invalid response)(.*)$`)
var toolError = regexp.MustCompile(`(?m)^(?:orca-ide|openscreen|ollama|vicinae|discord): (apt-get|curl|dpkg-deb|dpkg-query|sudo|unsquashfs|zstd|ss|systemctl) failed \(exit (-?\d{1,3})\)$`)
var hint = regexp.MustCompile(`(?i)^(E:|sudo:|curl:|dpkg:)|\berror\b|denied|cannot|failed`)

func failure(name string, code int, tail string, limit int) (string, api.Fields) {
	switch code {
	case 124:
		return fmt.Sprintf("timed out after %ds", limit), api.Fields{"reason": "timeout"}
	case 126, 127:
		return fmt.Sprintf("command unavailable or not executable (exit %d)", code), api.Fields{"reason": "launch"}
	case 130:
		return "run cancelled before completion", api.Fields{"reason": "interrupted"}
	}
	if name == "Weekly maintenance" {
		var failed, parts []string
		for _, row := range componentError.FindAllStringSubmatch(tail, -1) {
			parts = append(parts, row[1])
			failed = append(failed, fmt.Sprintf("%s %.150s", row[1], row[2]+row[3]))
		}
		if len(parts) > 0 {
			return strings.Join(failed, "\n"), api.Fields{"reason": "maintenance", "components": parts}
		}
	}
	m := api.Fields{"reason": "command_failed"}
	outcome := fmt.Sprintf("exit %d", code)
	if tool := toolError.FindStringSubmatch(tail); tool != nil {
		m["tool"] = tool[1]
		m["tool_exit"], _ = strconv.Atoi(tool[2])
		outcome = tool[1] + " exited " + tool[2]
		tail = strings.ReplaceAll(tail, tool[0], "")
	}
	for _, row := range errorsByType {
		if ok, _ := regexp.MatchString("(?i)"+row[1], tail); ok {
			m["reason"] = row[0]
			return row[2] + " · " + outcome, m
		}
	}
	last, best := "", ""
	for _, row := range strings.Split(tail, "\n") {
		line := strings.Join(strings.Fields(row), " ")
		if line == "" {
			continue
		}
		last = line
		if hint.MatchString(line) {
			best = line
		}
	}
	if best == "" {
		best = last
	}
	if best != "" {
		outcome = fmt.Sprintf("%.180s · %s", best, outcome)
	}
	return outcome, m
}
