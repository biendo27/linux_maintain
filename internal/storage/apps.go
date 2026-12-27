package storage

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
)

// Store IDs with different names need explicit matches. Never infer an app
// from a partial package name (e.g. code-insiders, libvlc, or a locale).
var appAliases = map[string]string{
	"com.visualstudio.code": "code", "com.vscodium.codium": "codium",
	"com.getpostman.postman": "postman", "com.discordapp.discord": "discord",
	"com.slack.slack": "slack", "slack-desktop": "slack",
	"com.spotify.client": "spotify", "spotify-client": "spotify",
	"com.google.chrome": "google-chrome", "google-chrome-stable": "google-chrome",
	"org.mozilla.firefox": "firefox", "org.mozilla.thunderbird": "thunderbird",
	"org.chromium.chromium": "chromium", "chromium-browser": "chromium",
	"com.brave.browser": "brave-browser", "brave": "brave-browser",
	"org.videolan.vlc": "vlc", "org.gimp.gimp": "gimp",
	"org.telegram.desktop": "telegram-desktop", "org.signal.signal": "signal-desktop",
	"md.obsidian.obsidian": "obsidian", "com.obsproject.studio": "obs-studio",
	"com.github.ismaelmartinez.teams_for_linux": "teams-for-linux",
	"rest.insomnia.insomnia":                    "insomnia", "us.zoom.zoom": "zoom", "org.kde.krita": "krita",
	"org.inkscape.inkscape": "inkscape", "org.blender.blender": "blender",
	"com.sublimetext.three": "sublime-text", "subl": "sublime-text",
}

var appID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,99}$`)

func knownApp(id string) bool {
	if desktopApps[id] != "" {
		return true
	}
	for _, name := range appAliases {
		if id == name {
			return true
		}
	}
	return false
}

func appName(id string) string {
	id = strings.ToLower(id)
	if alias := appAliases[id]; alias != "" {
		return alias
	}
	return id
}

type appInventory struct {
	apt, snap, flat map[string]bool
}

func appPackages(r api.Run) appInventory {
	var inv appInventory
	if out, ok := r.Probe([]string{"dpkg-query", "-W", "-f", `${Package}\t${db:Status-Status}\t${Version}\n`}, 6, "LC_ALL=C"); ok && out != "" {
		inv.apt = map[string]bool{}
		for line := range strings.SplitSeq(out, "\n") {
			f := strings.Fields(line)
			if len(f) < 2 || !appID.MatchString(f[0]) || (f[1] == "installed" && len(f) != 3) {
				inv.apt = nil
				break
			}
			// Ubuntu ships transitional browser packages that just launch a Snap.
			if f[1] == "installed" && !strings.Contains(f[2], "snap") {
				inv.apt[appName(f[0])] = true
			}
		}
	}
	if out, ok := r.Probe([]string{"snap", "list"}, 6, "LC_ALL=C"); ok {
		inv.snap = map[string]bool{}
		for line := range strings.SplitSeq(out, "\n") {
			f := strings.Fields(line)
			if len(f) == 0 || f[0] == "Name" {
				continue
			}
			if len(f) < 3 || !appID.MatchString(f[0]) {
				inv.snap = nil
				break
			}
			inv.snap[f[0]] = true
		}
	}
	if out, ok := r.Probe([]string{"flatpak", "list", "--app", "--columns=application"}, 6, "LC_ALL=C"); ok {
		inv.flat = map[string]bool{}
		for line := range strings.SplitSeq(out, "\n") {
			if line == "" {
				continue
			}
			if !appID.MatchString(line) || strings.Count(line, ".") < 2 {
				inv.flat = nil
				break
			}
			inv.flat[line] = true
		}
	}
	return inv
}

func appItems(r api.Run) []Item {
	inv := appPackages(r)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	return inv.items(ctx, r.Home(), "/")
}

func (inv appInventory) items(ctx context.Context, home, root string) []Item {
	sources := map[string][]string{}
	add := func(id, source string) {
		name := appName(id)
		if !slices.Contains(sources[name], source) {
			sources[name] = append(sources[name], source)
		}
	}
	for id := range inv.apt {
		if ctx.Err() != nil {
			return nil
		}
		// Require an executable or a recognized desktop package. Most
		// installed dpkg entries are dependencies, not independent apps.
		if knownApp(id) || executableApp(filepath.Join(root, "usr/bin", id)) {
			add(id, "APT")
		}
	}
	for id := range inv.snap {
		if ctx.Err() != nil {
			return nil
		}
		if knownApp(appName(id)) || executableApp(filepath.Join(root, "snap/bin", id)) {
			add(id, "Snap")
		}
	}
	for id := range inv.flat {
		add(id, "Flatpak")
	}
	for id := range sources {
		if ctx.Err() != nil {
			break
		}
		if manualApp(home, root, id, inv.apt[id]) {
			add(id, "binary")
		}
	}
	var items []Item
	for id, stores := range sources {
		if len(stores) > 1 {
			items = append(items, Item{Key: "dup-" + id, Label: id, Detail: "Possible duplicate · " + strings.Join(stores, ", ")})
		}
	}
	items = append(items, inv.profiles(ctx, home, root, sources)...)
	slices.SortFunc(items, func(a, b Item) int { return strings.Compare(a.Key, b.Key) })
	return items
}

func executableApp(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

func manualApp(home, root, id string, packaged bool) bool {
	paths := []string{filepath.Join(home, ".local/bin", id), filepath.Join(home, "bin", id), filepath.Join(root, "usr/local/bin", id)}
	if knownApp(id) {
		for _, name := range []string{id, desktopApps[id]} {
			if name == "" {
				continue
			}
			paths = append(paths, filepath.Join(home, ".local/opt", name, name), filepath.Join(root, "opt", name, name))
		}
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			continue
		}
		if installed, err := os.Stat(filepath.Join(root, "usr/bin", id)); err == nil && os.SameFile(installed, info) {
			continue
		}
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		// Exclude launchers linked to packaged binaries, including snap's
		// /usr/bin/snap dispatcher and Flatpak export links.
		if strings.Contains(target, "/flatpak/") || strings.Contains(target, "/snap/") {
			continue
		}
		for _, dir := range []string{filepath.Join(home, ".local/bin"), filepath.Join(home, ".local/opt"), filepath.Join(home, "bin"), filepath.Join(root, "usr/local"), filepath.Join(root, "opt")} {
			if strings.HasPrefix(target, dir+"/") && !(packaged && dir == filepath.Join(root, "opt")) {
				return true
			}
		}
	}
	return false
}
