package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

type agent struct {
	Agent, Status, Path   string
	Scope                 string `json:"install_scope"`
	Materialized, Desired map[string]any
}

type model struct {
	Slug, Visibility string
	Levels           []struct{ Effort string } `json:"supported_reasoning_levels"`
}

func (m model) supports(effort any) bool {
	if effort == nil || effort == "" {
		return true
	}
	for _, level := range m.Levels {
		if effort == level.Effort {
			return true
		}
	}
	return false
}

var slugPattern = regexp.MustCompile(`^gpt-([0-9]+(?:\.[0-9]+)*)-([a-z]+)$`)

func modelID(raw any) (string, []int) {
	slug, _ := raw.(string)
	match := slugPattern.FindStringSubmatch(slug)
	if match == nil {
		return "", nil
	}
	var version []int
	for _, part := range strings.Split(match[1], ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return "", nil
		}
		version = append(version, n)
	}
	return match[2], version
}

type catalog map[string][]model

func readCatalog(ctx context.Context) (catalog, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "codex", "debug", "models", "-c", "analytics.enabled=false")
	cmd.WaitDelay = 5 * time.Second
	raw, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var response struct{ Models []model }
	if err = json.Unmarshal(raw, &response); err != nil {
		return nil, err
	}
	families := catalog{}
	for _, item := range response.Models {
		if family, _ := modelID(item.Slug); family != "" && item.Visibility == "list" {
			families[family] = append(families[family], item)
		}
	}
	if len(families) == 0 {
		return nil, errors.New("Codex returned no selectable versioned models")
	}
	return families, nil
}

func (families catalog) upgrade(row agent) string {
	if row.Status != "in-sync" && row.Status != "pending" {
		return ""
	}
	family, current := modelID(row.Materialized["model"])
	desired, target := modelID(row.Desired["model"])
	effort := row.Materialized["reasoning_effort"]
	if family == "" || family != desired || slices.Compare(target, current) < 0 || !reflect.DeepEqual(effort, row.Desired["reasoning_effort"]) {
		return ""
	}
	var best []int
	var slug string
	for _, candidate := range families[family] {
		_, v := modelID(candidate.Slug)
		if slices.Compare(v, current) <= 0 || slices.Compare(v, target) < 0 || !candidate.supports(effort) {
			continue
		}
		// Finish a pending choice before selecting a newer release.
		if row.Status == "pending" && candidate.Slug != row.Desired["model"] {
			continue
		}
		if cmp := slices.Compare(v, best); cmp > 0 || cmp == 0 && candidate.Slug > slug {
			best = v
			slug = candidate.Slug
		}
	}
	return slug
}
func (families catalog) changes(rows map[string]agent) (map[string]string, error) {
	changes := map[string]string{}
	for name, row := range rows {
		if slug := families.upgrade(row); slug != "" {
			changes[name] = slug
			continue
		}
		if row.Status != "in-sync" {
			return nil, fmt.Errorf("resolve %s Codex agent before refresh: %s", row.Status, name)
		}
		slug := row.Materialized["model"]
		if family, _ := modelID(slug); family != "" {
			found := false
			for _, item := range families[family] {
				if item.Slug == slug && item.supports(row.Materialized["reasoning_effort"]) {
					found = true
					break
				}
			}
			if !found {
				return nil, fmt.Errorf("%s: %v unavailable, no compatible newer model", name, slug)
			}
		}
	}
	return changes, nil
}

func (p project) agents() (map[string]agent, error) {
	data, err := p.query("agents", "model", "list", "--runtime", "codex")
	if err != nil {
		return nil, err
	}
	rows := map[string]agent{}
	for _, row := range data.Agents {
		if row.Scope == "project" {
			rows[row.Agent] = row
		}
	}
	if len(rows) == 0 {
		return nil, errors.New("no project Codex agents reported by AgentKit")
	}
	return rows, nil
}

func (p project) installed() (map[string]string, error) {
	kits, err := p.kits("--local-only")
	if err != nil {
		return nil, err
	}
	installed := map[string]string{}
	validName := regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	for _, k := range kits {
		if k.Runtime != "codex" {
			continue
		}
		if !validName.MatchString(k.Kit) || k.Origin != "remote" || k.Channel != "beta" || k.Delivery != "native" || k.Registry == "" || k.Health != "ok" || (k.Emit != "complete" && k.Emit != "preserved") || k.Destination != filepath.Join(p.root, adapter, k.Kit) {
			return nil, fmt.Errorf("expected healthy native project Codex beta kit: %s", k.Kit)
		}
		installed[k.Kit] = k.Registry
	}
	data, err := p.query("doctor", "--check", "codex_kit_integrity", "--offline")
	if err != nil {
		return nil, err
	}
	for _, check := range data.Checks {
		if len(installed) > 0 && check.Name == "codex_kit_integrity" && check.Status == "ok" {
			return installed, nil
		}
	}
	return nil, errors.New("Codex kit integrity check failed")
}

type refresh struct {
	project
	kits     map[string]string
	rows     map[string]agent
	changes  map[string]string
	native   paths
	backup   snapshot
	expected []byte
}

func (f *refresh) verifyAgents() error {
	after, err := f.agents()
	if err != nil {
		return err
	}
	if len(after) != len(f.rows) {
		return errors.New("Codex agent roster changed during refresh")
	}
	for name, row := range f.rows {
		actual, ok := after[name]
		if !ok {
			return errors.New("Codex agent roster changed during refresh")
		}
		expected := maps.Clone(row.Materialized)
		var settings, updated map[string]any
		raw, err := os.ReadFile(f.backup.sources[row.Path])
		if err != nil {
			return err
		}
		if err = toml.Unmarshal(raw, &settings); err != nil {
			return err
		}
		if slug, changed := f.changes[name]; changed {
			expected["model"] = slug
			settings["model"] = slug
		}
		raw, err = regularData(row.Path)
		if err != nil {
			return err
		}
		if actual.Status != "in-sync" || actual.Path != row.Path || !reflect.DeepEqual(actual.Materialized, expected) || raw == nil || toml.Unmarshal(raw, &updated) != nil || !reflect.DeepEqual(updated, settings) {
			return fmt.Errorf("could not verify Codex settings for %s", name)
		}
	}
	return f.ctx.Err()
}

func (f *refresh) apply(tmp, path string) error {
	if err := f.ctx.Err(); err != nil {
		return err
	}
	if tmp != "" {
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(f.kits)) {
		if _, err := f.query("kit", "refresh", name, "--target", "codex", "--channel", "beta", "--version", f.kits[name], "--remote", "--yes", "--no-backup"); err != nil {
			return err
		}
	}
	newKits, err := f.installed()
	if err != nil {
		return err
	}
	native, err := managedFiles(f.root, f.kits)
	if err != nil {
		return err
	}
	if !maps.Equal(f.kits, newKits) || !maps.Equal(f.native, native) {
		return errors.New("installed kits or managed paths changed during refresh")
	}
	now, err := regularData(path)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(now, f.expected) {
		return errors.New("project config changed during refresh")
	}
	if err = f.backup.verifySettings(); err != nil {
		return err
	}
	if err = f.verifyAgents(); err != nil {
		return err
	}
	return f.backup.verifyOutputs()
}

func (f *refresh) update() error {
	native, err := managedFiles(f.root, f.kits)
	if err != nil {
		return err
	}
	f.native = native
	for _, row := range f.rows {
		if !native[row.Path] {
			return errors.New("untracked Codex agent")
		}
	}
	edits := map[string]string{}
	for name, slug := range f.changes {
		if f.rows[name].Desired["model"] != slug {
			edits[name] = slug
		}
	}
	folder, err := os.MkdirTemp("", "update-all-codex-")
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(folder)
		}
	}()
	f.backup = snapshot{root: f.root, folder: folder}
	if err = f.backup.save(native); err != nil {
		return err
	}
	path := filepath.Join(f.root, settingsFile)
	if source := f.backup.sources[path]; source != "" {
		f.expected, err = os.ReadFile(source)
		if err != nil {
			return err
		}
	}
	tmp := ""
	if len(edits) > 0 {
		before := f.expected
		f.expected, err = editConfig(before, edits)
		if err != nil {
			return err
		}
		tmp, err = f.prepare(path, before, f.expected)
		if err != nil {
			return err
		}
		defer os.Remove(tmp)
	}
	if err = f.apply(tmp, path); err != nil {
		if errors.Is(err, errGroupActive) {
			keep = true
			return fmt.Errorf("%w; rollback unsafe, files in %s", err, folder)
		}
		if failure := f.backup.restore(f.expected); failure != nil {
			keep = true
			return fmt.Errorf("%w; incomplete rollback, files in %s: %v", err, folder, failure)
		}
		fmt.Fprintln(os.Stderr, f.root, "· Rolled back Codex model refresh")
		return err
	}
	releases := map[string]bool{}
	for _, slug := range f.changes {
		releases[slug] = true
	}
	fmt.Printf("%s · Updated %d Codex agents → %s\n", f.root, len(f.changes), strings.Join(slices.Sorted(maps.Keys(releases)), ", "))
	return nil
}

func syncProject(ctx context.Context, dir string, families catalog) (int, int, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return 0, 0, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return 0, 0, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return 0, 0, err
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return 0, 0, err
	}
	if root == home || !directory(filepath.Join(root, adapter)) {
		return 0, 0, errors.New("expected a project Codex installation")
	}
	f := refresh{project: project{ctx: ctx, root: root, models: true}}
	f.kits, err = f.installed()
	if err != nil {
		return 0, 0, err
	}
	f.rows, err = f.agents()
	if err != nil {
		return 0, 0, err
	}
	f.changes, err = families.changes(f.rows)
	if err != nil {
		return 0, 0, err
	}
	if len(f.changes) == 0 {
		fmt.Println(root, "· No eligible Codex model upgrades")
	} else if err = f.update(); err != nil {
		return 0, 0, err
	}
	return len(f.rows), len(f.changes), nil
}

func Models(ctx context.Context, args []string) error {
	families, err := readCatalog(ctx)
	if err != nil {
		return fmt.Errorf("Cannot read Codex model catalog: %w", err)
	}
	verified, upgraded := 0, 0
	var failure error
	for _, dir := range args {
		if err := ctx.Err(); err != nil {
			return err
		}
		total, changed, err := syncProject(ctx, dir, families)
		if err != nil {
			fmt.Fprintln(os.Stderr, dir, "·", err)
			failure = errors.New("Codex model refresh failed")
			continue
		}
		verified += total
		upgraded += changed
	}
	fmt.Printf("Codex agents verified: %d, upgraded: %d\n", verified, upgraded)
	return failure
}
