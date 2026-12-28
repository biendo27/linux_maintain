package system

import (
	"os"
	"path/filepath"

	"github.com/biendo27/linux_maintain/internal/api"
)

// Let Flatpak decide what is unused at transaction time, including its pin
// and dependency checks. Never elevate a per-user transaction.
func cleanUnusedFlatpak(r api.Run, sudo bool) {
	cleanFlatpakScopes(r, sudo, "/var/lib/flatpak")
}

func cleanFlatpakScopes(r api.Run, sudo bool, system string) {
	data := filepath.Join(r.Home(), ".local/share")
	user := filepath.Join(data, "flatpak")
	defaultPath := func(key, path string) bool {
		value := os.Getenv(key)
		return value == "" || filepath.Clean(value) == path
	}
	installed := func(root string) bool {
		config := filepath.Join(root, "repo/config")
		resolved, err := filepath.EvalSymlinks(config)
		return err == nil && resolved == config && file(config)
	}
	if filepath.IsAbs(user) && defaultPath("XDG_DATA_HOME", data) && defaultPath("FLATPAK_USER_DIR", user) && installed(user) {
		r.Step("Flatpak unused (user)", []string{"flatpak", "uninstall", "--user", "--unused", "--noninteractive", "-y"}, 300, api.Options{NoRetry: true})
	}
	if !defaultPath("FLATPAK_SYSTEM_DIR", system) || !installed(system) {
		return
	}
	if !sudo {
		r.Record("Flatpak unused (system)", "skipped", "no sudo")
		return
	}
	r.Step("Flatpak unused (system)", []string{"sudo", "-n", "/usr/bin/flatpak", "uninstall", "--system", "--unused", "--noninteractive", "-y"}, 300, api.Options{NoRetry: true})
}
