package storage

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// Limit native profile checks to known desktop config directories.
var desktopApps = map[string]string{
	"postman": "Postman", "discord": "discord", "slack": "Slack", "code": "Code",
	"codium": "VSCodium", "spotify": "spotify", "google-chrome": "google-chrome",
	"chromium": "chromium", "signal-desktop": "Signal", "obsidian": "obsidian",
	"obs-studio": "obs-studio", "vlc": "vlc", "gimp": "GIMP", "teams-for-linux": "teams-for-linux",
	"sublime-text": "sublime-text", "insomnia": "Insomnia", "zoom": "zoom",
}

func (inv appInventory) profiles(ctx context.Context, home, root string, sources map[string][]string) []Item {
	var items []Item
	report := func(path, store, id, detail string) {
		if ctx.Err() != nil {
			return
		}
		// Reject linked parents as well as symlinks at the profile root.
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || resolved != path {
			return
		}
		if info, err := os.Lstat(path); err != nil || !info.IsDir() {
			return
		}
		if n, err := treeSize(ctx, path); err == nil && n > 0 {
			items = append(items, Item{Key: "profile-" + store + "-" + id, Label: id + " (" + store + ")", Detail: detail, Bytes: n})
		}
	}
	for _, store := range []struct {
		name, dir string
		installed map[string]bool
	}{{"Snap", "snap", inv.snap}, {"Flatpak", ".var/app", inv.flat}} {
		base := filepath.Join(home, store.dir)
		if resolved, err := filepath.EvalSymlinks(base); err != nil || resolved != base || store.installed == nil {
			continue
		}
		entries, _ := os.ReadDir(base)
		for _, e := range entries {
			if ctx.Err() != nil {
				return items
			}
			id := e.Name()
			if !e.IsDir() || !appID.MatchString(id) || store.installed[id] || (store.name == "Flatpak" && strings.Count(id, ".") < 2) {
				continue
			}
			report(filepath.Join(base, id), store.name, id, "Possible leftover profile · absent from "+store.name+" inventory")
		}
	}
	if inv.apt != nil {
		for id, dir := range desktopApps {
			if ctx.Err() != nil {
				return items
			}
			if len(sources[id]) == 0 && !manualApp(home, root, id, false) {
				detail := "Possible leftover profile · no matching app detected"
				if inv.snap == nil || inv.flat == nil {
					detail = "Profile usage · application inventory incomplete"
				}
				report(filepath.Join(home, ".config", dir), "native", id, detail)
			}
		}
	}
	return items
}
