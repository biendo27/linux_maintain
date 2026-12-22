package runner

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type channel struct{ tool, request string }
type inventory map[channel]string
type miseReport struct {
	Changes   [][3]string `json:"changes"`
	Installed int         `json:"installed"`
	Complete  bool        `json:"complete"`
	Unchecked int         `json:"unchecked,omitempty"`
}

func (r *Run) miseInventory() inventory {
	raw, _ := r.Probe([]string{"mise", "ls", "--global", "--json"}, 15, "MISE_OFFLINE=1", "MISE_AUTO_INSTALL=0", "NO_COLOR=1")
	return parseMise(raw)
}
func parseMise(raw string) inventory {
	var data map[string][]map[string]any
	if json.Unmarshal([]byte(raw), &data) != nil || data == nil {
		return nil
	}
	out := inventory{}
	for tool, rows := range data {
		if len(rows) == 0 {
			return nil
		}
		for _, row := range rows {
			installed, ok := row["installed"].(bool)
			if !ok {
				return nil
			}
			request, ok := row["requested_version"].(string)
			if _, present := row["requested_version"]; present && !ok {
				return nil
			}
			key := channel{tool, request}
			if _, seen := out[key]; seen {
				return nil
			}
			value, _ := row["version"].(string)
			if installed && value == "" {
				return nil
			}
			if !installed {
				value = ""
			}
			out[key] = value
		}
	}
	return out
}

var validTool = regexp.MustCompile(`^(?:[\w.-]+:)?@?[\w.+-]+(?:/[\w.+-]+)*$`)
var validVersion = regexp.MustCompile(`^[\w.+~-]{1,100}$`)
var unchecked = regexp.MustCompile(`Could not check (\d+) tools? for updates`)

func versionLine(tool, old, next string) string {
	if old == "" {
		return tool + " · installed " + next
	}
	return tool + " · " + old + " → " + next
}

func (r *Run) compareMise(before, after inventory, displayed map[string]bool, tail string, code int) miseReport {
	report := miseReport{Changes: [][3]string{}, Complete: before != nil && after != nil && len(before) == len(after)}
	if hit := unchecked.FindStringSubmatch(tail); hit != nil {
		report.Unchecked, _ = strconv.Atoi(hit[1])
	}
	keys := slices.SortedFunc(maps.Keys(after), func(a, b channel) int {
		if a.tool == b.tool {
			return strings.Compare(a.request, b.request)
		}
		return strings.Compare(a.tool, b.tool)
	})
	for _, key := range keys {
		next := after[key]
		old, ok := before[key]
		if next != "" {
			report.Installed++
		}
		if !ok || next == "" {
			report.Complete = false
			continue
		}
		if old == next {
			continue
		}
		if !validTool.MatchString(key.tool) || !validVersion.MatchString(next) || old != "" && !validVersion.MatchString(old) {
			report.Complete = false
			continue
		}
		report.Changes = append(report.Changes, [3]string{key.tool, old, next})
		if !displayed[key.tool+" "+old+" → "+next] {
			r.Detail(versionLine(key.tool, old, next))
		}
	}
	if !report.Complete {
		r.Detail("Could not verify all mise versions", "notice")
	} else if code == 0 && len(report.Changes) == 0 && !strings.Contains(tail, "All tools are up to date") {
		noun := "versions"
		if report.Installed == 1 {
			noun = "version"
		}
		if len(after) == 0 {
			r.Detail("No global tools configured")
		} else {
			r.Detail(fmt.Sprintf("%d installed %s unchanged", report.Installed, noun))
		}
	}
	r.Summary("mise", report)
	return report
}

var packageName = regexp.MustCompile(`^(?:@[\w~-][\w.~-]*/)?[\w~-][\w.~-]*$`)
var packageVersion = regexp.MustCompile(`^v?\d+\.\d+\.\d+(?:-[\w.-]+)?(?:\+[\w.-]+)?$`)
var privateValue = regexp.MustCompile(`(?i)(npm_|gh[pousr]_|github_pat_|sk-)[\w-]{16,}`)

func (r *Run) npmInventory() map[string]string {
	raw, _ := r.Probe([]string{"npm", "ls", "--global", "--depth=0", "--json", "--offline"}, 15, "npm_config_logs_max=0", "npm_config_update_notifier=false")
	return parseNPM(raw)
}
func parseNPM(raw string) map[string]string {
	var data map[string]any
	if json.Unmarshal([]byte(raw), &data) != nil || data["error"] != nil || problems(data["problems"]) {
		return nil
	}
	out := map[string]string{}
	if len(data) == 1 && data["name"] == "lib" {
		return out
	}
	packages, ok := data["dependencies"].(map[string]any)
	if !ok {
		return nil
	}
	for name, dep := range packages {
		row, _ := dep.(map[string]any)
		v, _ := row["version"].(string)
		if row["missing"] == true || problems(row["problems"]) || len(name) > 214 || !packageName.MatchString(name) || !packageVersion.MatchString(v) || privateValue.MatchString(v) || privateValue.MatchString(name) {
			return nil
		}
		out[name] = v
	}
	return out
}
func problems(v any) bool {
	if values, ok := v.([]any); ok {
		return len(values) > 0
	}
	return v != nil
}
func (r *Run) compareNPM(name string, before, after map[string]string) bool {
	if before == nil || after == nil {
		r.detail(name, "Could not verify individual global npm versions", "notice")
		return false
	}
	all := maps.Clone(before)
	maps.Copy(all, after)
	changed := false
	for _, pkg := range slices.Sorted(maps.Keys(all)) {
		a, b := before[pkg], after[pkg]
		if a == b {
			continue
		}
		if a == "" {
			a = "not installed"
		}
		if b == "" {
			b = "removed"
		}
		changed = true
		r.detail(name, versionLine(pkg, a, b), "")
	}
	if !changed {
		r.detail(name, "No top-level npm version changes observed", "")
	}
	return changed
}
