package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// Read just the two profile files, without logging any values.
func checkConfig(home string) error {
	for _, name := range []string{"config.json", "mcp_config.json"} {
		path := filepath.Join(home, ".gemini/config", name)
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			continue
		}
		st, err := os.Stat(path)
		if err != nil || !st.Mode().IsRegular() || unix.Access(path, unix.R_OK|unix.W_OK) != nil {
			return fmt.Errorf("cannot read or write ~/.gemini/config/%s", name)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
		if !utf8.Valid(raw) || !json.Valid(raw) {
			return fmt.Errorf("invalid JSON in ~/.gemini/config/%s", name)
		}
		var doc map[string]json.RawMessage
		if json.Unmarshal(raw, &doc) != nil || doc == nil {
			return fmt.Errorf("expected a JSON object in ~/.gemini/config/%s", name)
		}
		if servers, ok := doc["mcpServers"]; name == "mcp_config.json" && ok {
			var entries map[string]json.RawMessage
			if json.Unmarshal(servers, &entries) != nil || entries == nil {
				return errors.New("invalid mcpServers map in ~/.gemini/config/mcp_config.json")
			}
		}
	}
	return nil
}

// Parse the first shell-quoted word without evaluating manager-provided text.
func pathWord(raw string) (string, error) {
	var out strings.Builder
	var quote rune
	escaped := false
	for _, r := range strings.TrimSpace(raw) {
		switch {
		case escaped:
			if quote == '"' && r != '"' && r != '\\' {
				out.WriteRune('\\')
			}
			out.WriteRune(r)
			escaped = false
		case r == '\\' && quote != '\'':
			escaped = true
		case r == quote:
			quote = 0
		case quote != 0:
			out.WriteRune(r)
		case r == '\'' || r == '"':
			quote = r
		case r == ' ' || r == '\t':
			return out.String(), nil
		default:
			out.WriteRune(r)
		}
	}
	if quote != 0 || escaped {
		return "", errors.New("invalid desktop service PATH")
	}
	return out.String(), nil
}

func managerPath(ctx context.Context) (string, bool, error) {
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		return "", false, nil
	}
	if _, err := os.Stat(filepath.Join(runtime, "systemd/private")); os.IsNotExist(err) {
		return "", false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", "--user", "show-environment")
	out, err := cmd.Output()
	if err != nil {
		return "", false, errors.New("could not check the desktop service environment")
	}
	for line := range bytes.SplitSeq(out, []byte("\n")) {
		if path, ok := bytes.CutPrefix(line, []byte("PATH=")); ok {
			value, err := pathWord(string(path))
			return value, true, err
		}
	}
	return "", true, nil
}

func checkCommands(home, opt, path, label string) error {
	hub := filepath.Join(opt, "antigravity/antigravity")
	ide := filepath.Join(opt, "antigravity-ide/bin/antigravity-ide")
	for _, cmd := range [][2]string{{"agy", filepath.Join(home, launchers, "agy")}, {"agy-ide", ide}, {"agy-hub", hub}, {"antigravity", hub}, {"antigravity-ide", ide}} {
		var actual os.FileInfo
		for _, dir := range filepath.SplitList(path) {
			// Preserve ".." after symlink components for kernel resolution.
			if dir == "" {
				dir = "."
			}
			candidate := dir + "/" + cmd[0]
			if executable(candidate) {
				actual, _ = os.Stat(candidate)
				break
			}
		}
		expected, err := os.Stat(cmd[1])
		if err != nil || actual == nil || !os.SameFile(actual, expected) {
			return fmt.Errorf("%s resolves outside the shared installation, check %s PATH", cmd[0], label)
		}
		public, err := os.Stat(filepath.Join(home, ".local/bin", cmd[0]))
		if err != nil || !os.SameFile(public, expected) {
			return fmt.Errorf("unexpected ~/.local/bin/%s launcher", cmd[0])
		}
	}
	return nil
}

func restoreLinks(home string) error {
	root := filepath.Join(home, launchers)
	if st, err := os.Stat(filepath.Join(root, "agy")); err != nil || !st.Mode().IsRegular() {
		return errors.New("shared CLI launcher missing")
	}
	destRoot := ".."
	opt, err := desktopRoot(home)
	if err != nil {
		return err
	}
	if opt == systemOpt {
		destRoot = systemOpt
	}
	links := [][2]string{
		{filepath.Join(root, "agy-ide"), filepath.Join(destRoot, "antigravity-ide/bin/antigravity-ide")},
		{filepath.Join(root, "agy-hub"), filepath.Join(destRoot, "antigravity/antigravity")},
		{filepath.Join(root, "antigravity-ide"), "agy-ide"},
		{filepath.Join(root, "antigravity"), "agy-hub"},
	}
	for _, name := range []string{"agy", "agy-ide", "agy-hub", "antigravity-ide", "antigravity"} {
		links = append(links, [2]string{filepath.Join(home, ".local/bin", name), "../opt/antigravity-bin/" + name})
	}
	for _, pair := range links {
		link, dest := pair[0], pair[1]
		if _, err := os.Lstat(link); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return err
		}
		// Preserve kernel resolution of .. when a parent directory is a symlink.
		candidate := dest
		if !filepath.IsAbs(dest) {
			candidate = filepath.Dir(link) + "/" + dest
		}
		if st, err := os.Stat(candidate); err == nil && st.Mode().IsRegular() {
			if err := os.Symlink(dest, link); err != nil {
				return err
			}
		}
	}
	return nil
}
