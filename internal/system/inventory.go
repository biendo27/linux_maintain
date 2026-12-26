package system

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
)

func (m *inventory) flatpak() error {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		base = filepath.Join(m.home, ".local/share")
	}
	for _, install := range []struct{ scope, root string }{{"user", filepath.Join(base, "flatpak")}, {"system", "/var/lib/flatpak"}} {
		if !file(filepath.Join(install.root, "repo/config")) {
			continue
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		raw, err := m.run(45, exe, "__maintenance", "flatpak-"+install.scope)
		if err != nil {
			return err
		}
		count, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return err
		}
		fmt.Fprintf(m.out, "Flatpak (%s): %d unused refs, review only\n", install.scope, count)
	}
	return nil
}

func (m *inventory) snaps() error {
	out, err := m.run(45, "snap", "list", "--all")
	if err != nil {
		return err
	}
	counts := map[string]int{}
	total, multiple := 0, 0
	_, rows, _ := strings.Cut(out, "\n")
	for line := range strings.SplitSeq(rows, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && strings.Contains(","+fields[len(fields)-1]+",", ",disabled,") {
			total++
			counts[fields[0]]++
			if counts[fields[0]] == 2 {
				multiple++
			}
		}
	}
	fmt.Fprintf(m.out, "Snap: %d disabled revisions, %d snaps with multiple disabled revisions. Retention managed by snapd, revision data preserved.\n", total, multiple)
	return nil
}

func retainValue(raw string, err error) (string, error) {
	if err != nil {
		const unset = `error: snap "core" has no "refresh.retain" configuration option`
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || strings.TrimSpace(string(exit.Stderr)) != unset {
			return "", err
		}
		return "default", nil
	}
	value := strings.TrimSpace(raw)
	if value == "" || value == "null" {
		return "default", nil
	}
	n, err := strconv.Atoi(value)
	return strconv.Itoa(n), err
}

func (m *inventory) retention() error {
	value, err := retainValue(m.run(45, "/usr/bin/sudo", "-n", "/usr/bin/snap", "get", "-t", "system", "refresh.retain"))
	if err != nil {
		return err
	}
	fmt.Fprintln(m.out, "Snap: refresh.retain = "+value)
	return nil
}

var dockerRow = regexp.MustCompile(`^(Images|Containers|Local Volumes|Build Cache)\|([0-9.kMGTPEiB]+)\|([0-9.kMGTPEiB]+(?: \([0-9.]+%\))?)$`)

func (m *inventory) docker() error {
	active := false
	if available("systemctl") {
		_, err := m.run(45, "systemctl", "is-active", "--quiet", "docker.service")
		if err != nil && exitCode(err) != 3 && exitCode(err) != 4 {
			return err
		}
		active = err == nil
	}
	if !active {
		fmt.Fprintln(m.out, "Docker: local service inactive, skipped")
		return nil
	}
	out, err := m.run(45, "docker", "--host", "unix:///var/run/docker.sock", "system", "df", "--format", "{{.Type}}|{{.Size}}|{{.Reclaimable}}")
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(out, "\n") {
		if match := dockerRow.FindStringSubmatch(line); match != nil {
			fmt.Fprintf(m.out, "Docker %s: %s, reclaimable %s (report only)\n", match[1], match[2], match[3])
		}
	}
	return nil
}

func (m *inventory) mise() error {
	out, err := m.run(45, "mise", "ls", "--installed", "--json")
	if err != nil {
		return err
	}
	var tools map[string][]struct{ Active *bool }
	if json.Unmarshal([]byte(out), &tools) != nil || tools == nil {
		return errors.New("invalid mise inventory")
	}
	inactive, total := 0, 0
	for _, versions := range tools {
		for _, v := range versions {
			if v.Active == nil {
				return errors.New("missing active flag")
			}
			if !*v.Active {
				inactive++
			}
			total++
		}
	}
	fmt.Fprintf(m.out, "mise: %d/%d installed versions inactive at HOME. Projects may still need them. Review with mise ls --installed.\n", inactive, total)
	return nil
}

// Firmware reads local fwupd metadata only. Device identifiers stay out of logs.
func Firmware(r api.Run) {
	r.Begin("Firmware")
	m := inventory{ctx: r.Context(), home: r.Home(), environment: maintenanceEnv()}
	out, err := m.run(45, "fwupdmgr", "get-updates", "--json", "--no-authenticate", "--no-unreported-check", "--no-metadata-check")
	var data struct{ Devices []json.RawMessage }
	if r.Context().Err() != nil {
		return
	}
	switch {
	case exitCode(err) == 2: // fwupdmgr found nothing to do.
	case err != nil:
		r.Record("Firmware", "notice", "could not check local metadata · review with fwupdmgr get-updates", api.Fields{"reason": "check_failed"})
		return
	case json.Unmarshal([]byte(out), &data) != nil || data.Devices == nil:
		r.Record("Firmware", "notice", "invalid device list from fwupdmgr", api.Fields{"reason": "invalid_response"})
		return
	}
	count := len(data.Devices)
	status, detail := "ok", "no updates in local metadata"
	if count > 0 {
		status = "notice"
		devices := "devices"
		if count == 1 {
			devices = "device"
		}
		detail = fmt.Sprintf("updates available for %d %s · review with fwupdmgr get-updates", count, devices)
	}
	r.Record("Firmware", status, detail, api.Fields{"devices_with_updates": count})
}

// Keep both queries read-only and preserve either result if the other fails.
func reviewAPT(r api.Run) {
	r.Begin("APT review")
	metrics := api.Fields{}
	var parts []string
	status := "ok"
	if out, ok := r.Probe([]string{"apt-get", "--simulate", "autoremove"}, 45, "LC_ALL=C.UTF-8", "NO_COLOR=1"); ok {
		count := strings.Count("\n"+out, "\nRemv ")
		metrics["autoremove_candidates"] = count
		parts = append(parts, fmt.Sprintf("%d autoremove candidates", count))
		if count > 0 {
			r.Detail("Review with apt-get --simulate autoremove")
		}
	} else {
		status = "notice"
		parts = append(parts, "could not simulate autoremove")
	}
	if out, ok := r.Probe([]string{"apt", "list", "?obsolete"}, 45, "LC_ALL=C.UTF-8", "NO_COLOR=1"); ok {
		var names []string
		for line := range strings.SplitSeq(out, "\n") {
			if name, _, found := strings.Cut(line, "/now "); found {
				names = append(names, name)
			}
		}
		metrics["obsolete"] = len(names)
		parts = append(parts, fmt.Sprintf("%d without a current source", len(names)))
		if len(names) > 0 {
			list := strings.Join(names[:min(20, len(names))], ", ")
			if len(names) > 20 {
				list += " …"
			}
			r.Detail("Packages without a current source · " + list)
		}
	} else {
		status = "notice"
		parts = append(parts, "could not list packages without a current source")
	}
	r.Record("APT review", status, strings.Join(parts, " · "), metrics)
}
