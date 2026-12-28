package antigravity

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
	"github.com/biendo27/linux_maintain/internal/appsession"
)

const launchers = ".local/opt/antigravity-bin"

var systemOpt = "/opt"

func desktopPair(root string) bool {
	return isDir(filepath.Join(root, "antigravity")) && isDir(filepath.Join(root, "antigravity-ide"))
}

// SystemInstalled includes standalone IDE installations that also need sudo.
func SystemInstalled() bool {
	return isDir(filepath.Join(systemOpt, "antigravity")) || isDir(filepath.Join(systemOpt, "antigravity-ide"))
}

// Keep the explicit installation choice even while one bundle is missing.
// A broken personal link must not redirect an update into /opt.
func desktopRoot(home string) (string, error) {
	local := filepath.Join(home, ".local/opt")
	selected := ""
	for _, app := range []struct{ alias, path string }{
		{"agy-ide", "antigravity-ide/bin/antigravity-ide"},
		{"agy-hub", "antigravity/antigravity"},
	} {
		link := filepath.Join(home, launchers, app.alias)
		dest, err := os.Readlink(link)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		var root string
		switch dest {
		case filepath.Join(systemOpt, app.path):
			root = systemOpt
		case filepath.Join("..", app.path), filepath.Join(local, app.path):
			root = local
		default:
			// Accept equivalent links through distribution-provided aliases.
			actual, err := os.Stat(link)
			if err != nil {
				return "", err
			}
			for _, candidate := range []string{local, systemOpt} {
				expected, err := os.Stat(filepath.Join(candidate, app.path))
				if err == nil && os.SameFile(actual, expected) {
					root = candidate
					break
				}
			}
			if root == "" {
				return "", fmt.Errorf("unexpected target for %s", app.alias)
			}
		}
		if selected != "" && selected != root {
			return "", fmt.Errorf("agy-hub and agy-ide point to different installations")
		}
		selected = root
	}
	if selected != "" {
		return selected, nil
	}
	// Without explicit links a complete system installation wins over
	// leftover personal copies. A standalone app still selects its own root.
	if desktopPair(systemOpt) {
		return systemOpt, nil
	}
	if isDir(filepath.Join(local, "antigravity")) || isDir(filepath.Join(local, "antigravity-ide")) {
		return local, nil
	}
	return systemOpt, nil
}

func Managed(home string) bool {
	return isDir(filepath.Join(home, launchers)) || desktopPair(systemOpt) || desktopPair(filepath.Join(home, ".local/opt"))
}

func Desktop(r api.Run, sudo bool) {
	root, err := desktopRoot(r.Home())
	if err != nil {
		r.Record("Antigravity Hub", "failed", err.Error())
		r.Record("Antigravity IDE", "failed", err.Error())
		return
	}
	managed := Managed(r.Home())
	if isDir(filepath.Join(r.Home(), launchers)) {
		r.Step("Antigravity CLI", []string{r.Binary(), "__antigravity", "update-cli"}, 540, api.Options{NoRetry: true})
	}
	installer := filepath.Join(r.Root(), "scripts/install-antigravity.sh")
	for _, app := range []struct{ kind, dir string }{{"Hub", "antigravity"}, {"IDE", "antigravity-ide"}} {
		label := "Antigravity " + app.kind
		dir := filepath.Join(root, app.dir)
		user := root != systemOpt
		// Independent installs used to select the available copy per app.
		if !managed && user && !isDir(dir) {
			dir = filepath.Join(systemOpt, app.dir)
			user = false
		}
		if !isDir(dir) {
			if managed {
				r.Record(label, "failed", "missing application at "+dir)
			}
			continue
		}
		if st, err := os.Stat(installer); err != nil || !st.Mode().IsRegular() {
			r.Record(label, "failed", "missing Antigravity installer")
			continue
		}
		flags := []string{"--only-" + strings.ToLower(app.kind)}
		if user {
			flags = append(flags, "--user")
		} else if !sudo {
			r.Record(label, "skipped", "no sudo")
			continue
		}
		listing, ok := r.Probe(append([]string{installer, "--check"}, flags...), 45)
		found := regexp.MustCompile(app.kind + ":\\s+([0-9.]+)").FindStringSubmatch(listing)
		current, err := version(dir, app.kind)
		if !ok || found == nil || err != nil {
			r.Record(label, "failed", "unable to compare versions")
			continue
		}
		recent := func(v string) bool {
			_, ok := r.Probe([]string{"dpkg", "--compare-versions", v, "ge", found[1]}, 15)
			return ok
		}
		if recent(current) {
			r.Record(label, "ok", current+" current")
			continue
		}
		target := appsession.Target{Name: app.dir, Root: dir, Proc: "/proc"}
		if !appsession.AutoClose() && !target.Idle() {
			r.Record(label, "notice", "automatic app closing disabled")
			continue
		}
		if r.Step(label, append([]string{installer, "-y", "--managed-update", found[1]}, flags...), 1600, api.Options{NoRetry: true}) {
			if installed, err := version(dir, app.kind); err != nil || !recent(installed) {
				r.Record(label, "failed", "updated version could not be verified")
			}
		}
	}
}
