package projects

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const agentFile = ".codex/agents/writer.toml"
const indexFile = ".agentkit/adapters/codex/engineer/.agentkit/native-skill-hashes.json"
const initialAgent = "model = \"gpt-6-luna\"\nreasoning_effort = \"max\"\n"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func put(t *testing.T, path, content string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0755))
	must(t, os.WriteFile(path, []byte(content), 0700))
}
func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	return string(b)
}

func digest(root, contents string) string {
	return fmt.Sprintf(`{"%s":"%x"}`, filepath.Join(root, agentFile), sha256.Sum256([]byte(contents)))
}

func fixture(t *testing.T) (string, string) {
	home := t.TempDir()
	root := filepath.Join(home, "project with spaces")
	t.Setenv("HOME", home)
	t.Setenv("PROJECT", root)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("AGENTKIT_HOME", filepath.Join(home, ".agentkit"))
	t.Setenv("PATH", home+":/usr/bin:/bin")
	t.Setenv("STATE", "current")
	t.Setenv("FAIL", "")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	bin, err := os.Executable()
	must(t, err)
	must(t, os.Symlink(bin, filepath.Join(home, "ak")))
	must(t, os.Symlink(bin, filepath.Join(home, "codex")))
	put(t, filepath.Join(home, settingsFile), "telemetry: {enabled: false}\n")
	put(t, filepath.Join(root, settingsFile), "# existing\ncoding_level: 2\n")
	put(t, filepath.Join(root, ".codex/config.toml"), "a = 1\n")
	put(t, filepath.Join(root, ".codex/hooks.json"), `{"hooks":[]}`)
	put(t, filepath.Join(root, agentFile), initialAgent)
	put(t, filepath.Join(root, indexFile), digest(root, initialAgent))
	return home, root
}

// Subprocess fixtures exercise cwd, JSON decoding, verification and rollback.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "codex":
		fmt.Println(`{"models":[{"slug":"gpt-6.9-luna","visibility":"list","supported_reasoning_levels":[{"effort":"max"}]},{"slug":"gpt-6.10-luna","visibility":"list","supported_reasoning_levels":[{"effort":"max"}]},{"slug":"gpt-7-luna","visibility":"list","supported_reasoning_levels":[{"effort":"low"}]}]}`)
	case "ak":
		if os.Getenv("AK_NO_AUTO_UPDATE") != "1" {
			os.Exit(1)
		}
		args := os.Args[1:]
		if args[0] == "--no-telemetry" {
			args = args[1:]
		}
		root := os.Getenv("PROJECT")
		cwd, err := os.Getwd()
		if err != nil || root == "" || args[0] != "projects" && cwd != root {
			os.Exit(1)
		}
		if err = json.NewEncoder(os.Stdout).Encode(map[string]any{"data": responseFor(root, args)}); err != nil {
			os.Exit(1)
		}
	default:
		os.Exit(m.Run())
	}
}

func responseFor(root string, args []string) any {
	fail := os.Getenv("FAIL")
	switch args[0] {
	case "projects":
		return map[string]any{"projects": []map[string]string{{"dir": root}, {"dir": root}}}
	case "versions":
		return map[string]any{"kits": []map[string]string{{"scope": "project", "kit": "engineer", "runtime": "codex", "health": "ok", "channel": "beta", "version_state": os.Getenv("STATE"), "delivery_mode": "native", "registry_version": "1.0", "last_emit": "complete", "origin": "remote", "destination": filepath.Join(root, adapter, "engineer")}}}
	case "config":
		if args[3] == "--file" {
			raw, err := os.ReadFile(args[4])
			if err != nil || !strings.Contains(string(raw), "gpt-6.10-luna") {
				os.Exit(1)
			}
		}
		return map[string]any{"files": []map[string]any{{"findings": []string{}}}}
	case "doctor":
		if fail == "integrity" {
			os.Exit(1)
		}
		return map[string]any{"healthy": true, "summary": map[string]int{"fail": 0}, "checks": []map[string]string{{"status": "ok", "name": "codex_kit_integrity"}}}
	case "agents":
		raw, err := os.ReadFile(agentFile)
		if err != nil {
			os.Exit(1)
		}
		data := map[string]string{"model": strings.Split(string(raw), "\"")[1], "reasoning_effort": "max"}
		return map[string]any{"agents": []map[string]any{{"agent": "writer", "status": "in-sync", "path": filepath.Join(root, agentFile), "install_scope": "project", "materialized": data, "desired": data}}}
	case "kit":
		if args[1] != "refresh" || args[2] != "engineer" || args[8] != "1.0" {
			os.Exit(2)
		}
		contents := strings.Replace(initialAgent, "gpt-6-luna", "gpt-6.10-luna", 1)
		write := func(path, value string) {
			if os.WriteFile(path, []byte(value), 0700) != nil {
				os.Exit(1)
			}
		}
		write(agentFile, contents)
		write(indexFile, digest(root, contents))
		switch fail {
		case "delayed":
			child := exec.Command("/bin/sh", "-c", `trap "" TERM; echo ready > writer-ready; sleep 1.6; echo late > .codex/agents/writer.toml`)
			if child.Run() != nil {
				os.Exit(1)
			}
		case "refresh":
			os.Exit(3)
		case "config":
			write(settingsFile, "other: false\n")
		case "settings":
			write(".codex/config.toml", "x = 4\n")
		case "hooks":
			write(".codex/hooks.json", "{}")
		case "native":
			write(agentFile, contents+"extra")
		case "unindexed":
			write(".codex/agents/new.toml", "unindexed")
		}
		return map[string]string{}
	}
	os.Exit(1)
	return nil
}
