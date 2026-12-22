package antigravity

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
)

const launchers = ".local/opt/antigravity-bin"

func Managed(home string) bool {
	return isDir(filepath.Join(home, launchers)) || isDir(filepath.Join(home, ".local/opt/antigravity")) && isDir(filepath.Join(home, ".local/opt/antigravity-ide"))
}

func Desktop(r api.Run, sudo bool) {
	if isDir(filepath.Join(r.Home(), launchers)) {
		r.Step("Antigravity CLI", []string{r.Binary(), "__antigravity", "update-cli"}, 540, api.Options{NoRetry: true})
	}
	installer := filepath.Join(r.Root(), "scripts/install-antigravity.sh")
	local := filepath.Join(r.Home(), ".local/opt")
	for _, app := range []struct{ kind, dir string }{{"Hub", "antigravity"}, {"IDE", "antigravity-ide"}} {
		label := "Antigravity " + app.kind
		dir := filepath.Join(local, app.dir)
		user := isDir(dir)
		if !user {
			if Managed(r.Home()) {
				r.Record(label, "failed", "local application missing, /opt left alone")
				continue
			}
			dir = filepath.Join("/opt", app.dir)
		}
		if st, err := os.Stat(installer); err != nil || !st.Mode().IsRegular() || !isDir(dir) {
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
