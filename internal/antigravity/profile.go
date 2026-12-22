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
	if err != nil {
		return release{}, err
	}
	return parseRelease(raw)
}
func parseRelease(raw string) (release, error) {
	var err error
	var v release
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

// Match desktop lookup order. A broken user override must not be hidden
// by a working system entry further down the search path.
func desktopEntry(home, name string) (string, error) {
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(home, ".local/share")
	}
	dirs := os.Getenv("XDG_DATA_DIRS")
	if dirs == "" {
		dirs = "/usr/local/share:/usr/share"
	}
	for _, dir := range append([]string{data}, filepath.SplitList(dirs)...) {
		if !filepath.IsAbs(dir) {
			continue
		}
		entry := filepath.Join(dir, "applications", name+".desktop")
		if _, err := os.Lstat(entry); err == nil {
			return entry, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
	}
	return "", fmt.Errorf("missing desktop launcher for %s", name)
}

func check(ctx context.Context, home string) (string, error) {
	opt, err := desktopRoot(home)
	if err != nil {
		return "", err
	}
	if err := validate(filepath.Join(opt, "antigravity"), "Hub"); err != nil {
		return "", err
	}
	if err := validate(filepath.Join(opt, "antigravity-ide"), "IDE"); err != nil {
		return "", err
	}
	hub := filepath.Join(opt, "antigravity/antigravity")
	ide := filepath.Join(opt, "antigravity-ide/bin/antigravity-ide")
	if err := checkCommands(home, opt, os.Getenv("PATH"), "shell"); err != nil {
		return "", err
	}
	pathValue, available, err := managerPath(ctx)
	if err != nil {
		return "", err
	}
	if available {
		if err := checkCommands(home, opt, pathValue, "desktop service"); err != nil {
			return "", err
		}
	}
	if err := checkConfig(home); err != nil {
		return "", err
	}
	for _, cmd := range [][2]string{{"antigravity", hub + " %U"}, {"antigravity-ide", ide + " %F"}, {"antigravity-url-handler", hub + " --open-url %U"}} {
		entry, err := desktopEntry(home, cmd[0])
		if err != nil {
			return "", err
		}
		data, err := os.ReadFile(entry)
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

func Report(r api.Run) {
	const label = "Antigravity shared profile"
	version, err := check(r.Context(), r.Home())
	if err != nil {
		r.Record(label, "failed", err.Error())
		return
	}
	r.Record(label, "ok", "CLI "+version+" · IDE · Hub · shared chat and MCP paths")
}
