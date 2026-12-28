package system

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
)

const flatpakCLI = "/usr/bin/flatpak"

// Most Flatpak updates coexist with running instances. Require an explicit
// failure for one app, never a generic repo lock, runtime or busy device.
var flatpakFailure = regexp.MustCompile(`(?i)^error: (?:failed to update|unable to update|error updating) (?:app/)?([a-z][a-z0-9_-]*(?:\.[a-z0-9_-]+){2,})(/[a-z0-9_]+/[a-z0-9_.-]+)?: (.+)$`)
var flatpakBusy = regexp.MustCompile(`(?i)^application(?: ([a-z0-9_.-]+))? is (?:still |already |currently )?running\.?$`)

func flatpakBlocker(r api.Run, output string) (blockedApp, bool) {
	return resolveFlatpak(r, output, "/proc", "/var/lib/flatpak")
}

func resolveFlatpak(r api.Run, output, proc, system string) (blockedApp, bool) {
	var id, suffix, reason string
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToLower(line), "error:") || strings.EqualFold(line, "error: There were one or more errors") {
			continue
		}
		m := flatpakFailure.FindStringSubmatch(line)
		if m == nil || id != "" {
			return blockedApp{}, false
		}
		id, suffix, reason = m[1], m[2], m[3]
	}
	busy := flatpakBusy.FindStringSubmatch(reason)
	if busy == nil || busy[1] != "" && busy[1] != id {
		return blockedApp{}, false
	}
	rows, err := flatpakInstances(r, id)
	if err != nil || len(rows) != 1 {
		return blockedApp{}, false
	}
	row := rows[0]
	pid, err := strconv.Atoi(row[3])
	if err != nil || pid <= 1 || suffix != "" && suffix != "/"+row[1]+"/"+row[2] {
		return blockedApp{}, false
	}

	installed, ok := r.Probe([]string{flatpakCLI, "list", "--app", "--columns=application:full,arch,branch,installation"}, 8, "LC_ALL=C")
	if !ok {
		return blockedApp{}, false
	}
	scope := ""
	for line := range strings.SplitSeq(installed, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != id {
			continue
		}
		if len(f) != 4 || scope != "" || f[1] != row[1] || f[2] != row[2] {
			return blockedApp{}, false
		}
		scope = f[3]
	}
	base := system
	if scope == "user" {
		base = filepath.Join(r.Home(), ".local/share/flatpak")
	} else if scope != "system" {
		return blockedApp{}, false
	}
	dir := filepath.Join(base, "app", id, row[1], row[2], "active")
	pid = flatpakMain(proc, pid, dir, id)
	if pid <= 1 {
		return blockedApp{}, false
	}
	return blockedApp{
		name: id, pid: pid,
		launch:  []string{flatpakCLI, "run", "--" + scope, "--arch=" + row[1], "--branch=" + row[2], id},
		running: func() (bool, error) { rows, err := flatpakInstances(r, id); return len(rows) != 0, err },
	}, true
}

var flatpakRefPart = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func flatpakInstances(r api.Run, id string) ([][]string, error) {
	out, ok := r.Probe([]string{flatpakCLI, "ps", "--columns=application:full,arch,branch,child-pid"}, 5, "LC_ALL=C")
	if !ok {
		return nil, errors.New("cannot query Flatpak sessions")
	}
	var matches [][]string
	for line := range strings.SplitSeq(out, "\n") {
		row := strings.Fields(line)
		if len(row) == 0 {
			continue
		}
		if len(row) != 4 || !flatpakRefPart.MatchString(row[1]) || !flatpakRefPart.MatchString(row[2]) {
			return nil, errors.New("unexpected Flatpak session list")
		}
		if row[0] == id {
			matches = append(matches, row)
		}
	}
	return matches, nil
}

func sameFlatpakFile(a, b string) bool {
	first, err := os.Stat(a)
	second, e := os.Stat(b)
	return err == nil && e == nil && os.SameFile(first, second)
}

// The sandbox PID may be a bubblewrap supervisor. Never signal it or a
// custom command. Verify both the deployed /app mount and the GUI executable.
func flatpakMain(proc string, pid int, dir, id string) int {
	desktop, err := os.ReadFile(filepath.Join(dir, "export/share/applications", id+".desktop"))
	if err != nil {
		return 0
	}
	entry, _, _ := strings.Cut(string(desktop), "\n[Desktop Action")
	lines := "\n" + entry + "\n"
	if !strings.HasPrefix(entry, "[Desktop Entry]\n") || !strings.Contains(lines, "\nType=Application\n") ||
		!strings.Contains(lines, "\nX-Flatpak="+id+"\n") || !strings.Contains(lines, "\nExec="+flatpakCLI+" run ") ||
		strings.Contains(lines, "\nTerminal=true\n") || strings.Contains(lines, "\nHidden=true\n") || strings.Contains(lines, "\nNoDisplay=true\n") {
		return 0
	}
	metadata, err := os.ReadFile(filepath.Join(dir, "metadata"))
	if err != nil {
		return 0
	}
	app, _, _ := strings.Cut(string(metadata), "\n[")
	_, command, ok := strings.Cut(app, "\ncommand=")
	command, _, _ = strings.Cut(command, "\n")
	if !ok || !strings.HasPrefix(app, "[Application]\n") || !strings.Contains(app+"\n", "\nname="+id+"\n") || !flatpakRefPart.MatchString(command) {
		return 0
	}
	exe := filepath.Join("bin", command)
	// These two launch scripts exec the actual application from /app.
	switch id + "/" + command {
	case "md.obsidian.Obsidian/obsidian.sh":
		exe = "obsidian"
	case "com.dbxio.dbx/dbx":
		exe = "extra/dbx"
	}
	current := filepath.Join(proc, strconv.Itoa(pid))
	if sameFlatpakFile(filepath.Join(current, "exe"), "/usr/bin/bwrap") {
		children, err := os.ReadFile(filepath.Join(current, "task", strconv.Itoa(pid), "children"))
		if err != nil {
			return 0
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(children)))
		if err != nil || pid <= 1 {
			return 0
		}
		current = filepath.Join(proc, strconv.Itoa(pid))
	}
	files := filepath.Join(dir, "files")
	if !sameFlatpakFile(filepath.Join(current, "root/app"), files) || !sameFlatpakFile(filepath.Join(current, "exe"), filepath.Join(files, exe)) {
		return 0
	}
	return pid
}
