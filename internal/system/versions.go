package system

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/biendo27/linux_maintain/internal/api"
)

type tool struct {
	name string
	cmd  []string
}

var probes = []tool{
	{"APT", []string{"apt", "--version"}},
	{"Flatpak", []string{"flatpak", "--version"}},
	{"Snap", []string{"snap", "version"}},
	{"Node", []string{"node", "--version"}},
	{"npm", []string{"npm", "--version"}},
	{"uv", []string{"uv", "--version"}},
	{"Python", []string{"python3", "--version"}},
	{".NET", []string{"dotnet", "--list-sdks"}},
	{"Claude Code", []string{"claude", "--version"}},
	{"Codex CLI", []string{"codex", "--version"}},
	{"AgentKit", []string{"ak", "--no-telemetry", "--version"}},
	{"Flutter", []string{"flutter", "--no-version-check", "--version", "--machine"}},
	{"scrcpy", []string{"scrcpy", "--version"}},
	{"mise", []string{"mise", "--version"}},
	{"9Router", []string{"9router", "--version"}},
	{"Mole", []string{"mo", "--version"}},
}

var versionPattern = regexp.MustCompile(`(?:^|[^\pL\pN_.])v?(\d+\.\d+(?:\.\d+)*(?:[-+][0-9a-zA-Z.-]+)?)\b`)
var dotted = regexp.MustCompile(`^\d+(?:\.\d+)*$`)
var sdkLine = regexp.MustCompile(`(?m)^(\d+\.\d+\.\d+)\s+\[`)

func localProbe(r api.Run, cmd ...string) string {
	out, ok := r.Probe(cmd, 15, "MISE_OFFLINE=1", "MISE_AUTO_INSTALL=0", "CI=true", "COREPACK_ENABLE_NETWORK=0", "UV_OFFLINE=1", "NO_COLOR=1")
	if !ok {
		return ""
	}
	return out
}

func version(r api.Run, name string, cmd []string) string {
	// Avoid triggering Flutter SDK bootstrap or blocking on a build lock.
	if name == "Flutter" && available("mise") {
		if sdk := localProbe(r, "mise", "where", "flutter"); filepath.IsAbs(sdk) {
			if available(filepath.Join(sdk, "bin/flutter")) &&
				localProbe(r, filepath.Join(sdk, "bin/cache/dart-sdk/bin/dart"), "--version") != "" && dotted.MatchString(filepath.Base(sdk)) {
				return filepath.Base(sdk)
			}
			return ""
		}
	}
	out := localProbe(r, cmd...)
	if out == "" {
		return ""
	}
	switch name {
	case "Flutter":
		var data struct{ FrameworkVersion string }
		if json.Unmarshal([]byte(out), &data) != nil {
			return ""
		}
		out = data.FrameworkVersion
	case ".NET":
		return dotnet(r, out)
	}
	if m := versionPattern.FindStringSubmatch(out); m != nil {
		return m[1][:min(len(m[1]), 64)]
	}
	return ""
}

func dotnet(r api.Run, out string) string {
	var sdk []string
	for _, m := range sdkLine.FindAllStringSubmatch(out, -1) {
		sdk = append(sdk, m[1])
	}
	if available("mise") {
		var tools struct {
			Dotnet []struct {
				Path    string `json:"install_path"`
				Version string
			}
		}
		raw := localProbe(r, "mise", "ls", "--current", "--json")
		if raw != "" && json.Unmarshal([]byte(raw), &tools) != nil {
			return ""
		}
		for _, channel := range tools.Dotnet {
			if !filepath.IsAbs(channel.Path) || !dotted.MatchString(channel.Version) ||
				!strings.Contains(localProbe(r, filepath.Join(channel.Path, "dotnet"), "--list-sdks"), channel.Version) {
				return ""
			}
			sdk = append(sdk, channel.Version)
		}
	}
	parts := func(s string) []int {
		var nums []int
		for _, part := range strings.Split(s, ".") {
			n, _ := strconv.Atoi(part)
			nums = append(nums, n)
		}
		return nums
	}
	slices.SortFunc(sdk, func(a, b string) int { return slices.Compare(parts(a), parts(b)) })
	return strings.Join(slices.Compact(sdk), ",")
}

// Preserve probe order in the report and limit concurrent processes.
func versions(r api.Run, tools []tool) map[string]string {
	values := make([]string, len(tools))
	jobs := make(chan int, len(tools))
	for i := range tools {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for range min(3, len(tools)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				values[i] = version(r, tools[i].name, tools[i].cmd)
			}
		}()
	}
	wg.Wait()
	result := map[string]string{}
	for i, t := range tools {
		result[t.name] = values[i]
	}
	return result
}
