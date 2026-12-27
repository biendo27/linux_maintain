package storage

import (
	"os"
	"path/filepath"

	"github.com/biendo27/linux_maintain/internal/api"
)

func flatpakItems(r api.Run) []Item {
	if !filepath.IsAbs(r.Home()) || r.Context().Err() != nil {
		return nil
	}
	base := filepath.Join(r.Home(), ".local/share/flatpak")
	if location := os.Getenv("FLATPAK_USER_DIR"); location != "" && filepath.Clean(location) != base ||
		os.Getenv("XDG_DATA_HOME") != "" && filepath.Join(os.Getenv("XDG_DATA_HOME"), "flatpak") != base {
		return []Item{{Key: "flatpak-custom", Label: "Flatpak objects (user)", Detail: "Custom repository location · preserved"}}
	}
	objects := filepath.Join(base, "repo/objects")
	if resolved, err := filepath.EvalSymlinks(objects); err != nil || resolved != objects {
		return nil
	}
	item := Item{Key: "flatpak-objects", Label: "Flatpak objects (user)"}
	if !previewFlatpak(r, base, &item) {
		bytes, err := treeSize(r.Context(), objects)
		if err != nil || bytes == 0 {
			return nil
		}
		item.Bytes = bytes
		item.Detail = "Repository usage only · unreferenced objects could not be verified"
	}
	if r.Context().Err() != nil {
		return nil
	}
	return []Item{item}
}
