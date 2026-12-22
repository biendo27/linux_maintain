package antigravity

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
)

const launchers = ".local/opt/antigravity-bin"

// A personal CLI launcher can point at a system-wide IDE and Hub.
// Prefer explicit system links, including when old user bundles still exist.
var systemOpt = "/opt"
var systemApplications = "/usr/share/applications"

func desktopRoot(home string) string {
	local := filepath.Join(home, ".local/opt")
	for _, alias := range []string{"agy-ide", "agy-hub"} {
		dest, err := os.Readlink(filepath.Join(home, launchers, alias))
		if err == nil && (dest == filepath.Join(systemOpt, "antigravity/antigravity") || dest == filepath.Join(systemOpt, "antigravity-ide/bin/antigravity-ide")) {
			return systemOpt
		}
	}
	if isDir(filepath.Join(local, "antigravity")) || isDir(filepath.Join(local, "antigravity-ide")) {
		return local
	}
	return systemOpt
}

func Managed(home string) bool {
	return isDir(filepath.Join(home, launchers)) || isDir(filepath.Join(home, ".local/opt/antigravity")) && isDir(filepath.Join(home, ".local/opt/antigravity-ide"))
}

func Desktop(r api.Run, sudo bool) {
	if isDir(filepath.Join(r.Home(), launchers)) {
		r.Step("Antigravity CLI", []string{r.Binary(), "__antigravity", "update-cli"}, 540, api.Options{NoRetry: true})
	}
	installer := filepath.Join(r.Root(), "scripts/install-antigravity.sh")
	root := desktopRoot(r.Home())
	for _, app := range []struct{ kind, dir string }{{"Hub", "antigravity"}, {"IDE", "antigravity-ide"}} {
		label := "Antigravity " + app.kind
		dir := filepath.Join(root, app.dir)
		user := root != systemOpt
		if !isDir(dir) {
			if Managed(r.Home()) {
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
		if r.Step(label, append([]string{installer, "-y"}, flags...), 1600, api.Options{NoRetry: true}) {
			if installed, err := version(dir, app.kind); err != nil || !recent(installed) {
				r.Record(label, "failed", "updated version could not be verified")
			}
		}
	}
}
