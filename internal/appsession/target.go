// Package appsession identifies desktop sessions before a verified upgrade.
package appsession

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Target refers to one installation, never to an arbitrary process name.
type Target struct{ Name, Root, Proc string }

func AutoClose() bool {
	value := os.Getenv("MAINTAIN_CLOSE_APPS")
	return value == "" || value == "1"
}

func (t Target) Visible() bool {
	init, err := os.ReadFile(filepath.Join(t.Proc, "1/comm"))
	if err != nil || strings.TrimSpace(string(init)) != "systemd" {
		return false
	}
	mounts, err := os.ReadFile(filepath.Join(t.Proc, "mounts"))
	return err == nil && !strings.Contains(string(mounts), "hidepid=")
}

var discordVersion = regexp.MustCompile(`^app-[0-9]+\.[0-9]+\.[0-9]+$`)

func (t Target) mainExecutable(exe string) bool {
	switch t.Name {
	case "discord":
		if exe == filepath.Join(t.Root, "discord") || exe == filepath.Join(t.Root, "Discord") {
			return true
		}
		// The packaged launcher runs the stable Electron client from the user's profile.
		home, err := os.UserHomeDir()
		dir := filepath.Dir(exe)
		return err == nil && filepath.Base(exe) == "Discord" && discordVersion.MatchString(filepath.Base(dir)) &&
			filepath.Dir(dir) == filepath.Join(home, ".config/discord")
	case "antigravity":
		return exe == filepath.Join(t.Root, "antigravity") || exe == filepath.Join(t.Root, "antigravity-app")
	case "antigravity-ide", "orca-ide", "openscreen":
		return exe == filepath.Join(t.Root, t.Name)
	}
	return false
}

// Process names can block an update, but can never authorize a signal.
// Discord's post-install script matches names by substring across users.
func (t Target) matches(comm, exe string) bool {
	if strings.HasPrefix(exe, t.Root+"/") {
		return true
	}
	switch t.Name {
	case "discord":
		return strings.Contains(comm, "discord") || strings.Contains(exe, "/.config/discord/")
	case "vicinae":
		return comm == "vicinae" || strings.HasPrefix(comm, "vicinae-")
	case "antigravity", "antigravity-ide":
		// A different, visible installation can keep running.
		return exe == "" && (comm == t.Name || t.Name == "antigravity" && comm == "antigravity-app")
	}
	return comm == t.Name
}

type process struct {
	pid int
	exe string
}

func (t Target) processes() ([]process, error) {
	if !t.Visible() || t.Root == "" || t.Root == "/" || !filepath.IsAbs(t.Root) || filepath.Clean(t.Root) != t.Root {
		return nil, ErrUnsafe
	}
	entries, err := os.ReadDir(t.Proc)
	if err != nil {
		return nil, err
	}
	var matches []process
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		dir := filepath.Join(t.Proc, entry.Name())
		name, err := os.ReadFile(filepath.Join(dir, "comm"))
		if err != nil {
			if _, statErr := os.Stat(dir); errors.Is(statErr, os.ErrNotExist) || errors.Is(statErr, unix.ESRCH) {
				continue
			}
			return nil, err
		}
		exe, _ := os.Readlink(filepath.Join(dir, "exe"))
		if t.matches(strings.ToLower(strings.TrimSpace(string(name))), exe) {
			matches = append(matches, process{pid, exe})
		}
	}
	return matches, nil
}

func (t Target) Idle() bool {
	p, err := t.processes()
	return err == nil && len(p) == 0
}

// Check ownership and the actual kernel process even when the discovery
// directory uses a different mount. Only the main Electron process should
// receive SIGTERM. It owns the shutdown of renderers and extension hosts.
func (p process) main(t Target) (bool, error) {
	if p.pid <= 1 || p.pid == os.Getpid() || p.exe == "" {
		return false, ErrUnsafe
	}
	dir := filepath.Join("/proc", strconv.Itoa(p.pid))
	var st unix.Stat_t
	if unix.Stat(dir, &st) != nil || st.Uid != uint32(os.Geteuid()) {
		return false, ErrUnsafe
	}
	link := filepath.Join(dir, "exe")
	if path, err := os.Readlink(link); err != nil || path != p.exe {
		return false, ErrUnsafe
	}
	real, err := os.Stat(link)
	installed, readErr := os.Stat(p.exe)
	if err != nil || readErr != nil || !os.SameFile(real, installed) {
		return false, ErrUnsafe
	}
	if !t.mainExecutable(p.exe) {
		if strings.HasPrefix(p.exe, t.Root+"/") || (t.Name == "discord" && strings.Contains(p.exe, "/.config/discord/")) {
			return false, nil
		}
		return false, ErrUnsafe
	}
	raw, err := os.ReadFile(filepath.Join(dir, "cmdline"))
	if err != nil || len(raw) == 0 {
		return false, ErrUnsafe
	}
	for _, arg := range bytes.Split(raw, []byte{0}) {
		if bytes.HasPrefix(arg, []byte("--type=")) || bytes.Equal(arg, []byte("--node-ipc")) {
			return false, nil
		}
	}
	// An IDE extension host can run the exact same binary without --type.
	// Let Electron shut it down in order, along with the renderers.
	env, err := os.ReadFile(filepath.Join(dir, "environ"))
	if err != nil {
		return false, ErrUnsafe
	}
	for _, entry := range bytes.Split(env, []byte{0}) {
		if bytes.HasPrefix(entry, []byte("ELECTRON_RUN_AS_NODE=")) {
			return false, nil
		}
	}
	return true, nil
}

// Field 22 of /proc/PID/stat is the process start time in boot clock ticks.
func started(pid int) (uint64, error) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	pos := bytes.LastIndexByte(raw, ')')
	if err != nil || pos < 0 {
		return 0, ErrUnsafe
	}
	fields := strings.Fields(string(raw[pos+1:]))
	if len(fields) < 20 {
		return 0, ErrUnsafe
	}
	return strconv.ParseUint(fields[19], 10, 64)
}

// A shell installer spawns the Go helper only after downloading the bundle.
// Leave sessions launched during that download for the next update.
func (s *Session) PredatesInstaller(installer int) bool {
	if !s.Running() {
		return true
	}
	cutoff, err := started(installer)
	if err != nil {
		return false
	}
	for p := range s.handles {
		if start, err := started(p.pid); err != nil || start > cutoff {
			return false
		}
	}
	return true
}

// Never close the terminal or IDE hosting this maintenance run.
func isAncestor(pid int) bool {
	for current := os.Getppid(); current > 1; {
		if current == pid {
			return true
		}
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(current) + "/stat")
		pos := bytes.LastIndexByte(raw, ')')
		if err != nil || pos < 0 {
			return true
		}
		fields := strings.Fields(string(raw[pos+1:]))
		if len(fields) < 2 {
			return true
		}
		parent, err := strconv.Atoi(fields[1])
		if err != nil || parent == current {
			return true
		}
		current = parent
	}
	return false
}
