package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

func legacyGroup(name string) string {
	for _, rule := range []struct {
		name     string
		prefixes []string
	}{
		{"Setup", []string{"sudo "}},
		{"Storage", []string{"Weekly maintenance", "Monthly inventory", "Mole "}},
		{"System", []string{"APT ", "Snap", "Flatpak"}},
		{"Applications", []string{"App · ", "Antigravity ", "scrcpy", "Claude Code"}},
		{"Developer tools", []string{"mise ", "9Router version", "Global packages", "AgentKit CLI"}},
		{"Projects", []string{"AgentKit ", "Codex agent"}},
		{"Shell", []string{"Zim ", "Zsh "}},
		{"Health", []string{"CLI health", "9Router HTTP", "Local Docker", "System services", "User services", "Firmware", "Reboot"}},
	} {
		for _, prefix := range rule.prefixes {
			if strings.HasPrefix(name, prefix) {
				return rule.name
			}
		}
	}
	return "Steps"
}

func summary(groups ...group) string {
	counts := map[string]int{}
	var labels []string
	for _, g := range groups {
		for _, e := range g.entries {
			if counts[e.status] == 0 {
				labels = append(labels, e.status)
			}
			counts[e.status]++
		}
	}
	for i, key := range labels {
		label := key
		if key == "ok" {
			label = "OK"
		}
		labels[i] = fmt.Sprintf("%d %s", counts[key], label)
	}
	return strings.Join(labels, " · ")
}

func (r run) details(e entry, hasResult bool) string {
	var parts []string
	if e.name == "Storage review" {
		storage, _ := r.fields["storage"].(fields)
		if planned, ok := integer(storage["planned_bytes"]); ok {
			parts = append(parts, fmt.Sprintf("%.1f MiB planned", float64(planned)/(1<<20)))
		}
		if delta, ok := integer(r.fields["free_space_change_bytes"]); ok {
			parts = append(parts, fmt.Sprintf("%+.1f MiB free space change overall", float64(delta)/(1<<20)))
		}
	}
	if !hasResult {
		for _, count := range [][2]string{
			{"devices_with_updates", "devices with firmware updates"},
			{"autoremove_candidates", "autoremove candidates"},
			{"obsolete", "without a current source"},
		} {
			if n, ok := integer(e.data[count[0]]); ok {
				parts = append(parts, fmt.Sprintf("%d %s", n, count[1]))
			}
		}
	}
	for _, key := range []string{"reason", "code", "attempts", "before", "available", "new_failures", "previous_failures"} {
		if key == "attempts" && e.data[key] == json.Number("1") {
			continue
		}
		switch e.data[key].(type) {
		case string, json.Number:
			parts = append(parts, strings.ReplaceAll(key, "_", " ")+" "+field(e.data, key, ""))
		}
	}
	packages, _ := e.data["packages"].(fields)
	var actions []string
	for action := range packages {
		actions = append(actions, action)
	}
	sort.Strings(actions)
	for _, action := range actions {
		if n, ok := integer(packages[action]); ok {
			parts = append(parts, fmt.Sprintf("%d packages %s", n, printable(action)))
		}
	}
	if n, ok := integer(e.data["registered"]); ok && e.name == "AgentKit registry" {
		parts = append(parts, fmt.Sprintf("%d registered", n))
	}
	if components, ok := e.data["components"].([]any); ok {
		var items []string
		for _, v := range components {
			items = append(items, printable(fmt.Sprint(v)))
		}
		parts = append(parts, strings.Join(items, ", "))
	}
	if e.name == "Reboot" && r.fields["reboot_requested"] == false {
		parts = append(parts, "No reboot requested")
	}
	if e.name == "mise tools" {
		mise, _ := r.fields["mise"].(fields)
		if changes, ok := mise["changes"].([]any); ok {
			parts = append(parts, fmt.Sprintf("%d version changes recorded", len(changes)))
		}
		if mise["complete"] == false {
			parts = append(parts, "Inventory incomplete")
		}
	}
	tool := strings.TrimSuffix(e.name, " CLI")
	if tool == "Mole update" || tool == "Claude Code update" {
		tool = strings.TrimSuffix(tool, " update")
	}
	versions, _ := r.fields["versions"].(fields)
	if pair, ok := versions[tool].([]any); ok && len(pair) == 2 {
		parts = append(parts, printable(fmt.Sprintf("%v → %v", pair[0], pair[1])))
	}
	if e.name == "Codex agent models" {
		agents, _ := r.fields["codex_agents"].(fields)
		for _, key := range []string{"verified", "upgraded"} {
			if n, ok := integer(agents[key]); ok {
				parts = append(parts, fmt.Sprintf("%s %d", key, n))
			}
		}
	}
	return strings.Join(parts, " · ")
}

type selection map[string]map[string]bool
type historyKey struct {
	group, name string
	step        bool
}
type historyRow struct {
	key        historyKey
	role, text string
}

func (r run) rows(folder *os.File, opened selection, emit func(historyRow)) {
	for _, g := range r.groups {
		steps, open := opened[g.name]
		marker := "-"
		if !open && opened != nil {
			marker = "+"
		}
		emit(historyRow{historyKey{group: g.name}, "group", marker + " " + g.name + " · " + summary(g)})
		if !open && opened != nil {
			continue
		}
		for _, e := range g.entries {
			expanded := opened == nil || steps[e.name]
			label := e.status
			if label == "ok" && (e.data["changed"] == true || e.data["reason"] == "upgraded") {
				label = "changed"
			}
			key := historyKey{g.name, e.name, true}
			text := fmt.Sprintf("  - #%d %s  %s", e.number, label, printable(e.name))
			if opened != nil {
				arrow := "▸"
				if expanded {
					arrow = "▾"
				}
				text = fmt.Sprintf("  %s #%02d %-7s  %s", arrow, e.number, strings.ToUpper(label), printable(e.name))
			}
			if _, ok := e.data["seconds"]; ok {
				text += " · " + field(e.data, "seconds", "") + "s"
			}
			path := strconv.Itoa(e.number)
			result := strings.TrimSpace(printable(Plain(readFile(folder, path+".result"))))
			detail := r.details(e, result != "")
			hint := result
			if hint == "" {
				hint = detail
			}
			if hint != "" {
				text += " · " + hint
			}
			emit(historyRow{key, label, text})
			if !expanded {
				continue
			}
			if result != "" && detail != "" {
				emit(historyRow{key, "", "      " + detail})
			}
			if folder == nil && opened == nil {
				continue
			}
			output := readFile(folder, path+".log")
			if output == "" {
				if hint != "" {
					continue
				}
				output = "No console output saved."
			}
			output = strings.ReplaceAll(strings.ReplaceAll(output, "\r\n", "\n"), "\r", "\n")
			rows := commandRows{name: e.name}
			for line := range strings.SplitSeq(strings.TrimSuffix(output, "\n"), "\n") {
				line = Plain(line)
				if !rows.keep(line, false) {
					continue
				}
				emit(historyRow{key, "", "      " + printable(tabs(line))})
			}
			if rows.progress != "" && e.name != "Flatpak" {
				emit(historyRow{key, "", "      " + printable(tabs(rows.progress))})
			}
		}
	}
}
