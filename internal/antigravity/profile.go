package antigravity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
	"golang.org/x/sys/unix"
)

const active = ".gemini/bin/agy"
const mise = ".local/share/mise/installs/agy"

func probe(ctx context.Context, program, home string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("CLI probe failed (%s): %w", args[len(args)-1], err)
	}
	return strings.TrimSpace(string(out)), nil
}

type release [3]int

func cliVersion(ctx context.Context, program, home string) (release, error) {
	raw, err := probe(ctx, program, home, "--version")
	var v release
	if err != nil {
		return v, err
	}
	if !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(raw) {
		return v, errors.New("unrecognized CLI version")
	}
	for i, s := range strings.Split(raw, ".") {
		v[i], err = strconv.Atoi(s)
		if err != nil {
			return v, err
		}
	}
	return v, nil
}

// Probe in a disposable home with no real credentials, sessions or MCP servers.
func verifyCLI(ctx context.Context, home, binary string) (release, error) {
	tmp, err := os.MkdirTemp("", "check-agy-")
	if err != nil {
		return release{}, err
	}
	defer os.RemoveAll(tmp)
	const sample = "31ccff99-0c47-4bd0-b3bf-25b67c955d37"
	conv := filepath.Join(tmp, ".gemini/antigravity/conversations")
	config := filepath.Join(tmp, ".gemini/config")
	for _, dir := range []string{filepath.Dir(filepath.Join(tmp, active)), conv, config} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return release{}, err
		}
	}
	if err := os.Symlink(binary, filepath.Join(tmp, active)); err != nil {
		return release{}, err
	}
	if err := os.WriteFile(filepath.Join(conv, sample+".pb"), nil, 0600); err != nil {
		return release{}, err
	}
	if err := os.WriteFile(filepath.Join(config, "mcp_config.json"), []byte(`{"mcpServers":{"profile-check":{"command":"/bin/false","disabled":true}}}`), 0600); err != nil {
		return release{}, err
	}
	launcher := filepath.Join(home, launchers, "agy")
	v, err := cliVersion(ctx, launcher, tmp)
	if err != nil {
		return v, err
	}
	for _, test := range []struct {
		args          []string
		want, message string
	}{
		{[]string{"conversations", "list"}, sample, "CLI no longer finds the shared conversations directory"},
		{[]string{"mcp", "list"}, "profile-check", "CLI no longer finds the shared MCP config"},
		{[]string{"--help"}, "--hub ", "CLI Hub flag unavailable"},
	} {
		out, err := probe(ctx, launcher, tmp, test.args...)
		if err != nil {
			return v, err
		}
		if !strings.Contains(out, test.want) {
			return v, errors.New(test.message)
		}
	}
	return v, nil
}

func executable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && unix.Access(path, unix.X_OK) == nil
}
func activate(ctx context.Context, home string) (bool, error) {
	target := filepath.Join(home, active)
	base := filepath.Join(home, mise)
	source, err := filepath.EvalSymlinks(filepath.Join(base, "global/agy"))
	if err != nil {
		return false, err
	}
	if !strings.HasPrefix(source, base+"/") {
		return false, errors.New("unexpected mise CLI path")
	}
	initial, err := os.Lstat(target)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	linked := initial != nil && initial.Mode()&os.ModeSymlink != 0
	if linked {
		if dest, err := filepath.EvalSymlinks(target); err != nil || dest != source {
			return false, errors.New("unrecognized IDE CLI link left untouched")
		}
	}
	if !executable(source) {
		return false, errors.New("missing mise executable")
	}
	st, err := os.Stat(source)
	if err != nil {
		return false, err
	}
	if initial != nil && os.SameFile(st, initial) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return false, err
	}
	dir, err := os.MkdirTemp(filepath.Dir(target), ".agy-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	// Pin the exact release tested, including when mise later prunes its copy.
	staged := filepath.Join(dir, "agy")
	if err := os.Link(source, staged); err != nil {
		return false, err
	}
	version, err := verifyCLI(ctx, home, staged)
	if err != nil {
		return false, err
	}
	if initial != nil && !linked {
		tmp, err := os.MkdirTemp("", "check-agy-")
		if err != nil {
			return false, err
		}
		defer os.RemoveAll(tmp)
		current, err := cliVersion(ctx, target, tmp)
		if err != nil {
			return false, err
		}
		if slices.Compare(current[:], version[:]) >= 0 {
			return false, nil
		}
	}
	now, err := os.Lstat(target)
	if (initial == nil && !os.IsNotExist(err)) || (initial != nil && (err != nil || !os.SameFile(initial, now) || initial.ModTime() != now.ModTime())) {
		return false, errors.New("IDE changed its CLI during verification, retry later")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := os.Rename(staged, target); err != nil {
		return false, err
	}
	return true, nil
}

func checkHistory(home string) error {
	shared, err := os.Stat(filepath.Join(home, ".gemini/antigravity/conversations"))
	if err != nil {
		return err
	}
	for _, name := range []string{"antigravity-cli", "antigravity-ide"} {
		other := filepath.Join(home, ".gemini", name, "conversations")
		st, err := os.Stat(other)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !st.IsDir() || os.SameFile(st, shared) {
			continue
		}
		entries, err := os.ReadDir(other)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if ext := filepath.Ext(entry.Name()); ext == ".db" || ext == ".pb" {
				return fmt.Errorf("separate conversations in %s, files left untouched", name)
			}
		}
	}
	return nil
}

func check(ctx context.Context, home string) (string, error) {
	opt := filepath.Join(home, ".local/opt")
	if err := validate(filepath.Join(opt, "antigravity"), "Hub"); err != nil {
		return "", err
	}
	if err := validate(filepath.Join(opt, "antigravity-ide"), "IDE"); err != nil {
		return "", err
	}
	hub := filepath.Join(opt, "antigravity/antigravity")
	ide := filepath.Join(opt, "antigravity-ide/bin/antigravity-ide")
	for _, cmd := range [][2]string{{"agy", filepath.Join(home, launchers, "agy")}, {"agy-ide", ide}, {"agy-hub", hub}, {"antigravity", hub}, {"antigravity-ide", ide}} {
		actual, e := exec.LookPath(cmd[0])
		a, e1 := os.Stat(actual)
		b, e2 := os.Stat(cmd[1])
		if e != nil || e1 != nil || e2 != nil || !os.SameFile(a, b) {
			return "", fmt.Errorf("%s resolves outside the shared installation, check PATH", cmd[0])
		}
	}
	for _, cmd := range [][2]string{{"antigravity", hub + " %U"}, {"antigravity-ide", ide + " %F"}, {"antigravity-url-handler", hub + " --open-url %U"}} {
		data, err := os.ReadFile(filepath.Join(home, ".local/share/applications", cmd[0]+".desktop"))
		if err != nil {
			return "", err
		}
		if !slices.Contains(strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n"), "Exec="+cmd[1]) {
			return "", fmt.Errorf("unexpected desktop launcher for %s", cmd[0])
		}
	}
	for _, folder := range []string{"config", "antigravity", "antigravity/conversations", "antigravity-ide"} {
		path := filepath.Join(home, ".gemini", folder)
		if !isDir(path) || unix.Access(path, unix.R_OK|unix.W_OK|unix.X_OK) != nil {
			return "", fmt.Errorf("missing or inaccessible ~/.gemini/%s", folder)
		}
	}
	path := filepath.Join(home, active)
	if !executable(path) {
		return "", errors.New("missing IDE CLI, run maintain --update")
	}
	v, err := verifyCLI(ctx, home, path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]), checkHistory(home)
}

func Report(r api.Run, update bool) {
	if update {
		const label = "Antigravity CLI activation"
		changed, err := activate(r.Context(), r.Home())
		if err != nil {
			r.Record(label, "failed", err.Error())
			return
		}
		msg := "current"
		if changed {
			msg = "verified release activated"
		}
		r.Record(label, "ok", msg, api.Fields{"changed": changed})
		return
	}
	const label = "Antigravity shared profile"
	version, err := check(r.Context(), r.Home())
	if err != nil {
		r.Record(label, "failed", err.Error())
		return
	}
	r.Record(label, "ok", "CLI "+version+" · IDE · Hub · shared chat and MCP paths")
}
