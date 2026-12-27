package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// These are observations, never deletion targets. Some tools have their own
// maintenance commands and some caches contain executables, accounts or models.
type location struct{ key, label, path string }

var locations = []location{
	{"chrome", "Chrome", ".cache/google-chrome"},
	{"agy-ide", "Antigravity IDE", ".config/Antigravity IDE/Cache"},
	{"agy", "Antigravity", ".config/Antigravity/Cache"},
	{"claude", "Claude", ".config/Claude/Cache"},
	{"orca", "Orca updater", ".cache/orca-updater"},
	{"go", "Go build", ".cache/go-build"},
	{"npm", "npm", ".npm/_cacache"},
	{"pnpm-meta", "pnpm metadata", ".cache/pnpm"},
	{"pnpm", "pnpm store", ".local/share/pnpm/store"},
	{"uv", "uv", ".cache/uv"},
	{"mise", "mise", ".cache/mise"},
	{"discover", "KDE Discover", ".cache/discoverupdate"},
	{"nvidia", "NVIDIA", ".cache/nvidia"},
	{"aube", "Aube tools", ".cache/aube"},
	{"codex", "Codex", ".cache/Codex"},
	{"codex-runtimes", "Codex runtimes", ".cache/codex-runtimes"},
	{"huggingface", "Hugging Face models", ".cache/huggingface"},
	{"ollama", "Ollama models", ".ollama/models"},
	{"playwright", "Playwright browsers", ".cache/ms-playwright"},
	{"playwright-mcp", "Playwright MCP", ".cache/ms-playwright-mcp"},
	{"puppeteer", "Puppeteer", ".cache/puppeteer"},
	{"google", "Google tools", ".cache/Google"},
	{"copilot", "Copilot", ".cache/copilot"},
	{"pub", "Dart Pub", ".pub-cache"},
	{"jetbrains", "JetBrains data", ".local/share/JetBrains"},
	{"avd", "Android emulators", ".android/avd"},
	{"kio", "KDE KIO", ".cache/kioexec"},
	{"flatpak-data", "Flatpak app data", ".var/app"},
	{"downloads", "Downloads", "Downloads"},
}

var versionedTool = regexp.MustCompile("^(@openai[+]codex|@github[+]copilot|opencode-ai)@([0-9]+[.][0-9]+[.][0-9]+)-[0-9a-f]+$")

func toolVersions(path string) string {
	entries, err := os.ReadDir(filepath.Join(path, "virtual-store"))
	if err != nil {
		return ""
	}
	versions := make(map[string]map[string]bool)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		m := versionedTool.FindStringSubmatch(entry.Name())
		if m == nil {
			continue
		}
		if versions[m[1]] == nil {
			versions[m[1]] = make(map[string]bool)
		}
		versions[m[1]][m[2]] = true
	}
	var counts []string
	for _, tool := range []string{"@openai+codex", "@github+copilot", "opencode-ai"} {
		if n := len(versions[tool]); n > 1 {
			_, name, ok := strings.Cut(tool, "+")
			if !ok {
				name = tool
			}
			counts = append(counts, fmt.Sprintf("%s × %d", name, n))
		}
	}
	return strings.Join(counts, ", ")
}

func growing(before, now int64) bool {
	const mib = 1 << 20
	delta := now - before
	return before >= 0 && delta >= 512*mib && (delta >= before/2 || delta >= 2048*mib)
}

// Only completed downloads belong in the estimate. APT's private partial/
// directory is intentionally inaccessible to unprivileged users.
func archiveSize(ctx context.Context, path string) (int64, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return 0, err
	}
	var n int64
	for _, e := range entries {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if !strings.HasSuffix(e.Name(), ".deb") || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return 0, err
		}
		n += info.Sys().(*syscall.Stat_t).Blocks * 512
	}
	return n, nil
}

func observe(ctx context.Context, home string, previous map[string]int64, targets []location) ([]Item, map[string]int64, int) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var items []Item
	var alerts int
	values := make(map[string]int64)
	for _, loc := range targets {
		if ctx.Err() != nil {
			items = append(items, Item{Key: "incomplete", Label: "Usage scan", Detail: "Scan interrupted · some locations omitted"})
			break
		}
		path := loc.path
		if !filepath.IsAbs(path) {
			path = filepath.Join(home, path)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if os.IsNotExist(err) {
			values[loc.key] = 0
			continue
		}
		if err != nil || resolved != path {
			continue
		}
		measure := treeSize
		if loc.key == "apt" {
			measure = archiveSize
		}
		n, err := measure(ctx, path)
		if err != nil {
			items = append(items, Item{Key: "unreadable-" + loc.key, Label: loc.label, Detail: "Size unavailable"})
			continue
		}
		values[loc.key] = n
		if n == 0 {
			continue
		}
		item := Item{Key: "usage-" + loc.key, Label: loc.label, Bytes: n}
		if loc.key == "aube" {
			item.Detail = toolVersions(path)
		}
		if before, ok := previous[loc.key]; ok && growing(before, n) {
			item.Detail = strings.TrimSpace("Fast growth +" + Size(n-before) + "  " + item.Detail)
			alerts++
		}
		items = append(items, item)
	}
	return items, values, alerts
}
