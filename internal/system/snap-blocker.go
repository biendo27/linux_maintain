package system

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
)

// snapd also reports hooks, daemons and mixed app/hook failures. Only accept
// the single desktop-app diagnostic, with its own explicit list of PIDs.
var snapBusy = regexp.MustCompile(`(?m)^(?:error: )?(?:cannot refresh (?:snap )?"([a-z0-9-]+)": |cannot refresh some snaps: |- [^\n]+ \()?snap "([a-z0-9-]+)" has running apps \(([a-z0-9-]+)\), pids: ([1-9][0-9]*(?:, ?[1-9][0-9]*)*)\)?$`)
var snapRevNumber = regexp.MustCompile(`^[1-9][0-9]*$`)
var snapSession = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\.scope$`)

func snapBlocker(_ api.Run, output string) (blockedApp, bool) {
	uid := strconv.Itoa(os.Geteuid())
	slice := "/sys/fs/cgroup/user.slice/user-" + uid + ".slice/user@" + uid + ".service/app.slice"
	return resolveSnapBlocker(output, "/snap", "/proc", slice)
}

func resolveSnapBlocker(output, root, proc, slice string) (blockedApp, bool) {
	// The CLI may wrap the message and indent the continuation.
	lines := strings.ReplaceAll(strings.TrimSpace(output), "\n       ", " ")
	m := snapBusy.FindAllStringSubmatch(lines, 2)
	if len(m) != 1 || strings.Count(lines, "has running apps") != 1 {
		return blockedApp{}, false
	}
	name := m[0][2]
	if m[0][1] != "" && m[0][1] != name || m[0][3] != name {
		return blockedApp{}, false
	}
	dir := filepath.Join(root, name)
	rev, err := os.Readlink(filepath.Join(dir, "current"))
	if err != nil || !snapRevNumber.MatchString(rev) {
		return blockedApp{}, false
	}
	pids, err := snapScopePIDs(slice, name)
	if err != nil || len(pids) == 0 {
		return blockedApp{}, false
	}
	listed := strings.Split(strings.ReplaceAll(m[0][4], " ", ""), ",")
	for _, pid := range listed {
		if !slices.Contains(pids, pid) {
			return blockedApp{}, false
		}
	}
	var main int
	for _, pid := range pids {
		path := filepath.Join(proc, pid)
		exe, err := os.Readlink(filepath.Join(path, "exe"))
		if err != nil {
			return blockedApp{}, false
		}
		relative, err := filepath.Rel(filepath.Join(dir, rev), exe)
		if err != nil || !filepath.IsLocal(relative) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(path, "cmdline"))
		if err != nil {
			return blockedApp{}, false
		}
		if !snapDesktopMain(name, relative, raw) {
			continue
		}
		if main != 0 || !slices.Contains(listed, pid) {
			return blockedApp{}, false
		}
		main, err = strconv.Atoi(pid)
		if err != nil || main <= 1 {
			return blockedApp{}, false
		}
	}
	if main == 0 {
		return blockedApp{}, false
	}
	return blockedApp{name: name, pid: main, launch: []string{"/usr/bin/snap", "run", name},
		running: func() (bool, error) {
			now, err := snapScopePIDs(slice, name)
			return len(now) != 0, err
		}}, true
}

// Only the user's snap.<instance>.<app>-UUID.scope can own the desktop.
// Read the kernel's membership list again after exit, including new scopes.
func snapScopePIDs(slice, name string) ([]string, error) {
	entries, err := os.ReadDir(slice)
	if err != nil {
		return nil, err
	}
	prefix := "snap." + name + "." + name + "-"
	var pids []string
	for _, entry := range entries {
		suffix, match := strings.CutPrefix(entry.Name(), prefix)
		if !match || !entry.IsDir() || !snapSession.MatchString(suffix) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(slice, entry.Name(), "cgroup.procs"))
		if err != nil {
			return nil, err
		}
		if len(pids) > 0 && len(raw) > 0 {
			return nil, errors.New("multiple Snap application sessions")
		}
		pids = append(pids, strings.Fields(string(raw))...)
	}
	return pids, nil
}

// A snap can ship many other programs, including IDE build tools.
func snapDesktopMain(name, exe string, raw []byte) bool {
	if len(raw) == 0 || bytes.Contains(raw, []byte("\x00--type=")) || bytes.Contains(raw, []byte("\x00--transcoding")) {
		return false
	}
	switch name {
	case "telegram-desktop":
		return exe == "usr/bin/telegram-desktop" && !bytes.Contains(raw, []byte("\x00-quit\x00"))
	case "android-studio":
		return exe == "bin/studio" || exe == "jbr/bin/java" && bytes.Contains(raw, []byte("\x00com.android.tools.idea.MainWrapper\x00"))
	case "rider":
		return exe == "bin/rider" || exe == "jbr/bin/java" && bytes.Contains(raw, []byte("\x00com.intellij.idea.Main\x00"))
	case "xmind":
		return exe == "xmind"
	case "zoom-client":
		return exe == "zoom/zoom"
	}
	return false
}
