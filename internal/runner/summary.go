package runner

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/biendo27/linux_maintain/internal/ui"
	"github.com/mattn/go-runewidth"
	"golang.org/x/term"
)

func (r *Run) changes() []string {
	var rows []string
	observed := map[string][][2]string{}
	aliases := map[string]string{"dotnet": ".net", "npm:@openai/codex": "codex cli", "npm:@anthropic-ai/claude-code": "claude code"}
	mise, _ := r.summary["mise"].(miseReport)
	for _, change := range mise.Changes {
		tool, a, b := change[0], change[1], change[2]
		rows = append(rows, fmt.Sprintf("#%02d  mise · %s", r.numbers["mise tools"], versionLine(tool, a, b)))
		label, ok := aliases[tool]
		if !ok {
			label = strings.ToLower(strings.TrimPrefix(tool, "npm:"))
		}
		observed[label] = append(observed[label], [2]string{a, b})
	}
	versions, _ := r.summary["versions"].(map[string][2]string)
	for _, name := range slices.Sorted(maps.Keys(versions)) {
		v := versions[name]
		pairs := observed[strings.ToLower(name)]
		if slices.Contains(pairs, v) || name == ".NET" && sameSDKChanges(v, pairs) {
			continue
		}
		rows = append(rows, versionLine(name, v[0], v[1]))
	}
	if m, ok := r.summary["mole"].(map[string]string); ok && m["before"] != m["after"] {
		if _, seen := versions["Mole"]; !seen {
			rows = append(rows, fmt.Sprintf("#%02d  %s", r.numbers["Mole update"], versionLine("Mole", m["before"], m["after"])))
		}
	}
	updates, _ := r.summary["deb_updates"].(map[string][2]string)
	debs := maps.Clone(updates)
	for _, name := range r.names {
		step := r.steps[name]
		if step["status"] != "ok" {
			continue
		}
		if step["reason"] == "upgraded" {
			pkg := strings.TrimPrefix(name, "App · ")
			v, ok := debs[pkg]
			if !ok {
				v[0], _ = step["before"].(string)
				v[1], _ = step["available"].(string)
			}
			delete(debs, pkg)
			rows = append(rows, fmt.Sprintf("#%02d  %s", r.numbers[name], versionLine(r.label(name), v[0], v[1])))
		}
		if m, ok := step["packages"].(map[string]int); ok {
			if totals := packageTotals(m, true); totals != "" {
				rows = append(rows, fmt.Sprintf("#%02d  npm global packages · %s", r.numbers[name], totals))
			}
		}
	}
	for i, name := range slices.Sorted(maps.Keys(debs)) {
		if i == 5 {
			rows = append(rows, fmt.Sprintf("… and %d more Debian packages in history.json", len(debs)-5))
			break
		}
		v := debs[name]
		rows = append(rows, versionLine(name, v[0], v[1]))
	}
	return rows
}

func sameSDKChanges(versions [2]string, pairs [][2]string) bool {
	if len(pairs) == 0 {
		return false
	}
	for i := 0; i < 2; i++ {
		other := strings.Split(versions[1-i], ",")
		diff := map[string]bool{}
		for _, s := range strings.Split(versions[i], ",") {
			if !slices.Contains(other, s) {
				diff[s] = true
			}
		}
		expected := map[string]bool{}
		for _, p := range pairs {
			if p[i] != "" {
				expected[p[i]] = true
			}
		}
		if !maps.Equal(diff, expected) {
			return false
		}
	}
	return true
}
func (r *Run) checks() []string {
	var rows []string
	if n, ok := r.summary["free_space_change_bytes"].(int64); ok {
		line := fmt.Sprintf("Free space change during cleanup · %+.1f MiB", float64(n)/(1<<20))
		if stats, ok := r.summary["storage"].(map[string]any); ok {
			if plan, ok := stats["planned_bytes"].(int64); ok {
				line = fmt.Sprintf("Storage · %.1f MiB planned · %+.1f MiB free space change overall", float64(plan)/(1<<20), float64(n)/(1<<20))
			}
		}
		rows = append(rows, line)
	}
	if info, ok := r.summary["mise"].(miseReport); ok {
		if !info.Complete {
			rows = append(rows, "mise · could not verify all versions")
		}
		if info.Unchecked > 0 {
			noun := "tools"
			if info.Unchecked == 1 {
				noun = "tool"
			}
			rows = append(rows, fmt.Sprintf("mise · could not check %d %s for updates", info.Unchecked, noun))
		}
	}
	if r.Status("AgentKit registry") == "ok" {
		verified, count := 0, 0
		for name, s := range r.steps {
			if strings.HasPrefix(name, "AgentKit project ") {
				count++
				if s["status"] == "ok" {
					verified++
				}
			}
		}
		if n, ok := r.steps["AgentKit registry"]["registered"].(int); ok {
			count = n
		}
		status := "AgentKit · no registered projects"
		if count > 0 {
			status = fmt.Sprintf("AgentKit · %d/%d projects verified", verified, count)
		}
		if r.Status("AgentKit telemetry") == "ok" {
			status += " · telemetry disabled"
		}
		rows = append(rows, status)
	}
	if m, ok := r.summary["codex_agents"].(map[string]int); ok {
		rows = append(rows, fmt.Sprintf("Codex agents · %d verified · %d upgraded", m["verified"], m["upgraded"]))
	}
	if r.Status("CLI health") == "ok" {
		rows = append(rows, "CLI health · "+r.details["CLI health"])
	}
	if r.summary["reboot_requested"] == false {
		rows = append(rows, "No reboot requested")
	}
	return rows
}

func summaryLine(text, prefix string, width int) {
	indent := strings.Repeat(" ", runewidth.StringWidth(prefix))
	if strings.HasPrefix(prefix, "  #") {
		prefix = "  " + ui.Paint(strings.TrimSpace(prefix), "task") + "  "
	}
	parts := strings.Split(text, " · ")
	var line string
	for _, part := range parts {
		if line != "" && runewidth.StringWidth(indent+line+" · "+part) > width {
			fmt.Println(prefix + line)
			prefix = indent
			line = ""
		}
		if line != "" {
			line += " · "
		}
		line += part
	}
	fmt.Println(prefix + line)
}

func (r *Run) showSummary(counts map[string]int, elapsed int, cancelled bool) string {
	groups := map[string][]string{}
	for _, n := range r.names {
		key := r.Status(n)
		if r.steps[n]["reason"] == "manual_update" {
			key = "manual"
		}
		groups[key] = append(groups[key], n)
	}
	outcome, role := "Done", "ok"
	if counts["failed"] > 0 {
		outcome, role = "Done with errors", "failed"
	}
	if cancelled {
		outcome = "Interrupted"
	}
	tty := r.display.TTY()
	if tty {
		if role == "ok" {
			outcome = "✓ Completed"
		} else {
			outcome = "× " + outcome
		}
	}
	timing := fmt.Sprintf("%d steps in %dm %02ds", len(r.names), elapsed/60, elapsed%60)
	r.Heading("Maintain · Summary")
	fmt.Println(ui.Paint(outcome, role) + " · " + timing)
	var totals, printed []string
	for _, f := range [][3]string{{"ok", "OK", "ok"}, {"failed", "Failed", "failed"}, {"notice", "Attention", "notice"}, {"manual", "Manual", "notice"}, {"skipped", "Skipped", "skipped"}} {
		n := len(groups[f[0]])
		field := fmt.Sprintf("%s %d", f[1], n)
		totals = append(totals, field)
		if tty && f[0] == "manual" && n == 0 {
			continue
		}
		if n != 0 {
			field = ui.Paint(field, f[2])
		}
		printed = append(printed, field)
	}
	fmt.Println(strings.Join(printed, " · "))
	width, _, err := term.GetSize(1)
	if err != nil {
		width = 80
	}
	width = max(40, min(110, width))
	for _, g := range [][3]string{{"failed", "Failed", "failed"}, {"notice", "Needs attention", "notice"}, {"manual", "Manual updates", "notice"}, {"skipped", "Skipped", "skipped"}} {
		names := groups[g[0]]
		if len(names) == 0 {
			continue
		}
		fmt.Println("\n" + ui.Paint(fmt.Sprintf("%s (%d)", g[1], len(names)), g[2]))
		for _, name := range names {
			d := r.description(name)
			link := ""
			if name == "Mole optimize" && runewidth.StringWidth(d) > width {
				d = name + " · see findings in maintain --history"
			}
			if g[0] == "manual" {
				d, link, _ = strings.Cut(d, " · Manual update via ")
				d = strings.TrimSuffix(d, " available")
			}
			prefix := fmt.Sprintf("  #%02d  ", r.numbers[name])
			for _, row := range strings.Split(d, "\n") {
				summaryLine(row, prefix, width)
				prefix = "       "
			}
			if link != "" {
				summaryLine(link, prefix, width)
			}
		}
	}
	for _, section := range []struct {
		title, role string
		rows        []string
	}{{"Changes", "ok", r.changes()}, {"Checks and maintenance", "task", r.checks()}} {
		rows := section.rows
		if len(rows) == 0 {
			continue
		}
		fmt.Println("\n" + ui.Paint(section.title, section.role))
		if !r.Verbose() && len(rows) > 6 {
			rows = append(rows[:5], fmt.Sprintf("… %d more in maintain --history", len(rows)-5))
		}
		for _, row := range rows {
			summaryLine(row, "  ", width)
		}
	}
	msg := timing + " · " + strings.Join(totals, " · ")
	if r.summary["reboot_requested"] == true {
		msg += " · reboot requested"
	}
	return msg
}
