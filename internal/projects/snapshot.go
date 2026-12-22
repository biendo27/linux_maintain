package projects

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"

	"github.com/pelletier/go-toml/v2"
)

// Also inspect missing paths' ancestors, since rollback may recreate a file.
func regular(path string) (bool, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false, fmt.Errorf("unexpected path: %s", path)
	}
	for candidate := path; ; candidate = filepath.Dir(candidate) {
		st, err := os.Lstat(candidate)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		real, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return false, err
		}
		if real != candidate || st.Mode()&os.ModeSymlink != 0 || candidate == path && (!st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1) {
			return false, fmt.Errorf("refusing linked or special file: %s", path)
		}
		return candidate == path, nil
	}
}

func regularData(path string) ([]byte, error) {
	exists, err := regular(path)
	if err != nil || !exists {
		return nil, err
	}
	return os.ReadFile(path)
}

type paths map[string]bool

const adapter = ".agentkit/adapters/codex"
const settingsFile = ".agentkit/config.yaml"

func managedFiles(root string, kits map[string]string) (paths, error) {
	hashes := map[string][]string{}
	for name := range kits {
		index := filepath.Join(root, adapter, name, ".agentkit/native-skill-hashes.json")
		raw, err := regularData(index)
		if err != nil {
			return nil, err
		}
		var entries map[string]string
		if err = json.Unmarshal(raw, &entries); err != nil || entries == nil {
			return nil, fmt.Errorf("invalid native hash index %s", index)
		}
		for path, digest := range entries {
			allowed := false
			for _, prefix := range []string{".codex/agents", ".codex/hooks", ".codex/scripts", ".agents/skills"} {
				if strings.HasPrefix(path, filepath.Join(root, prefix)+"/") {
					allowed = true
					break
				}
			}
			if !allowed || path != filepath.Clean(path) {
				return nil, fmt.Errorf("unexpected native path: %s", path)
			}
			hashes[path] = append(hashes[path], digest)
		}
	}
	native := paths{}
	for path, accepted := range hashes {
		raw, err := regularData(path)
		if err != nil {
			return nil, err
		}
		if raw == nil || !slices.Contains(accepted, fmt.Sprintf("%x", sha256.Sum256(raw))) {
			return nil, fmt.Errorf("missing or locally edited native file: %s", path)
		}
		native[path] = true
	}
	return native, nil
}

func targets(root string, native paths) (paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	all := maps.Clone(native)
	digest := sha256.Sum256([]byte(root))
	key := fmt.Sprintf("%x", digest[:8])
	all[filepath.Join(akHome(home), "state/agent-models/codex", "project-"+key+".json")] = true
	for _, name := range []string{settingsFile, "AGENTS.md", ".codex/AGENTS.md", ".codex/config.toml", ".codex/hooks.json", ".agentkit/ownership.json", ".agentkit/created-dirs.json", ".agentkit/created-config-files.json", ".agentkit/script-audit.json"} {
		all[filepath.Join(root, name)] = true
	}
	err = filepath.WalkDir(filepath.Join(root, adapter), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			all[path] = true
		}
		return nil
	})
	return all, err
}

func copyFile(source, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(dest), ".restore-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = io.Copy(f, src)
	if err == nil {
		err = f.Chmod(info.Mode())
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Chtimes(f.Name(), info.ModTime(), info.ModTime()); err != nil {
		return err
	}
	return os.Rename(f.Name(), dest)
}

type snapshot struct {
	root, folder, conflicts string
	sources                 map[string]string
	existing                paths
}

// Inventory names, not contents, outside the set of explicitly owned files.
// A refresh can emit new paths before publishing its new hash index. They may
// also be concurrent user edits, so never delete them on a failed refresh.
func outputPaths(root string) (paths, error) {
	found := paths{}
	for _, area := range []string{adapter, ".codex/agents", ".codex/hooks", ".codex/scripts", ".agents/skills"} {
		dir := filepath.Join(root, area)
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				if path == dir && os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if !entry.IsDir() {
				found[path] = true
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return found, nil
}

func (s *snapshot) save(native paths) error {
	all, err := targets(s.root, native)
	if err != nil {
		return err
	}
	s.existing, err = outputPaths(s.root)
	if err != nil {
		return err
	}
	s.sources = map[string]string{}
	for path := range all {
		exists, err := regular(path)
		if err != nil {
			return err
		}
		source := ""
		if exists {
			source = filepath.Join(s.folder, path)
			if err = copyFile(path, source); err != nil {
				return err
			}
		}
		s.sources[path] = source
	}
	return nil
}

func (s *snapshot) conflict(path string) error {
	if s.conflicts == "" {
		state := os.Getenv("XDG_STATE_HOME")
		if state == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			state = filepath.Join(home, ".local/state")
		}
		dir := filepath.Join(state, "update-all")
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		var err error
		s.conflicts, err = os.MkdirTemp(dir, "conflict-")
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "Preserving changed runtime files before rollback in", s.conflicts)
	}
	return copyFile(path, filepath.Join(s.conflicts, strings.TrimPrefix(path, s.root+"/")))
}

func (s *snapshot) restoreOne(path, source string, expected []byte) error {
	current, err := regularData(path)
	if err != nil {
		return err
	}
	var before []byte
	if source != "" {
		before, err = os.ReadFile(source)
		if err != nil {
			return err
		}
	}
	cfg := filepath.Join(s.root, settingsFile)
	external := strings.HasPrefix(path, s.root+"/") && !strings.HasPrefix(path, filepath.Join(s.root, ".agentkit")+"/")
	if current != nil && !reflect.DeepEqual(current, before) && (external || path == cfg && !reflect.DeepEqual(current, expected)) {
		if err = s.conflict(path); err != nil {
			return err
		}
	}
	if source == "" {
		if current != nil {
			return os.Remove(path)
		}
		return nil
	}
	if current != nil && bytes.Equal(before, current) {
		a, e1 := os.Stat(path)
		b, e2 := os.Stat(source)
		if e1 == nil && e2 == nil && a.Mode() == b.Mode() {
			return nil
		}
	}
	return copyFile(source, path)
}

func (s *snapshot) restore(expected []byte) error {
	var failures []error
	for path, source := range s.sources {
		if err := s.restoreOne(path, source, expected); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(append(failures, s.verifyOutputs())...)
}

func (s *snapshot) verifyOutputs() error {
	var failures []error
	current, err := outputPaths(s.root)
	if err != nil {
		failures = append(failures, err)
	}
	for _, path := range slices.Sorted(maps.Keys(current)) {
		if !s.existing[path] {
			rel, _ := filepath.Rel(s.root, path)
			failures = append(failures, fmt.Errorf("new file left untouched for review: %s", rel))
		}
	}
	return errors.Join(failures...)
}

func (s *snapshot) verifySettings() error {
	for _, name := range []string{".codex/config.toml", ".codex/hooks.json"} {
		path := filepath.Join(s.root, name)
		source := s.sources[path]
		raw, err := regularData(path)
		if err != nil {
			return err
		}
		if source == "" && raw == nil {
			continue
		}
		if source == "" || raw == nil {
			return fmt.Errorf("unexpected settings change in %s", name)
		}
		original, err := os.ReadFile(source)
		if err != nil {
			return err
		}
		parse := toml.Unmarshal
		if strings.HasSuffix(name, ".json") {
			parse = json.Unmarshal
		}
		var before, after any
		if parse(original, &before) != nil || parse(raw, &after) != nil || !reflect.DeepEqual(before, after) {
			return fmt.Errorf("unexpected settings change in %s", name)
		}
	}
	return nil
}
