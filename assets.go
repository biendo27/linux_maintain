// Package assets bundles the shell entry points and the two native shell
// integrations. A copied binary needs no checkout or scripting-language modules.
package assets

import (
	"embed"
	"os"
	"path/filepath"
)

//go:embed functions/update/maintain functions/update/update-all scripts/install-antigravity.sh scripts/update-scrcpy.zsh
var files embed.FS

// Materialize provides a private, version-matched tree for shell checks and
// installers. Only compiled-in files are executed, never files beside a copied binary.
func Materialize() (string, error) {
	dir, err := os.MkdirTemp("", "maintain-")
	if err != nil {
		return "", err
	}
	for _, sub := range []string{"functions/update", "scripts"} {
		if err = os.MkdirAll(filepath.Join(dir, sub), 0700); err != nil {
			break
		}
		entries, e := files.ReadDir(sub)
		if e != nil {
			err = e
			break
		}
		for _, entry := range entries {
			path := filepath.Join(sub, entry.Name())
			data, e := files.ReadFile(path)
			if e != nil {
				err = e
				break
			}
			if err = os.WriteFile(filepath.Join(dir, path), data, 0700); err != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}
