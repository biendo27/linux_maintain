package projects

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
	"golang.org/x/sys/unix"
)

func TestConfig(t *testing.T) {
	before := []byte("# custom\nagent_models:\n  codex:\n    agents:\n      writer:\n        model: 'gpt-6-luna' # careful\n        reasoning_effort: max\nother: true\n")
	edits := map[string]string{"writer": "gpt-6.10-luna"}
	after, err := editConfig(before, edits)
	must(t, err)
	if string(after) != strings.Replace(string(before), "gpt-6-luna", "gpt-6.10-luna", 1) {
		t.Fatal(string(after))
	}
	template, err := editConfig([]byte("# template\n"), edits)
	must(t, err)
	if !strings.HasPrefix(string(template), "# template\n\nagent_models:") {
		t.Fatal(string(template))
	}
	alias := []byte("agent_models:\n  codex:\n    agents:\n      writer: &settings {model: gpt-6-luna}\nother: *settings\n")
	if _, err = editConfig(alias, edits); err == nil {
		t.Fatal("alias altered unrelated settings")
	}
	for _, raw := range []string{"telemetry: {enabled: true}", "telemetry: {enabled: 'false'}", "telemetry: {enabled: null}"} {
		settings, err := prefs([]byte(raw))
		must(t, err)
		if disabled(settings, true) || disabled(settings, false) {
			t.Fatal(raw)
		}
	}
	if disabled(nil, true) || !disabled(nil, false) {
		t.Fatal("implicit user telemetry accepted")
	}
}

func TestRestoreConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	original := []byte("x: {foo: 1}\n")
	values, err := prefs(original)
	must(t, err)
	extra := "x: {foo: 1, bar: 2}\n"
	put(t, path, extra)
	must(t, restoreConfig(path, original, values))
	if read(t, path) != extra {
		t.Fatal("lost additive setting")
	}
	for _, conflict := range []string{"x: {foo: true}\n", "x: [bad", ""} {
		put(t, path, conflict)
		if err = restoreConfig(path, original, values); err == nil || !strings.Contains(err.Error(), "restored") {
			t.Fatal(err)
		}
		if read(t, path) != string(original) {
			t.Fatal("lost original")
		}
	}
	files, err := filepath.Glob(filepath.Join(filepath.Dir(path), "config-conflict-*"))
	must(t, err)
	if len(files) != 3 {
		t.Fatal(files)
	}
}

func TestModels(t *testing.T) {
	for _, fail := range []string{"", "refresh", "config", "settings", "hooks", "native"} {
		t.Run("failure-"+fail, func(t *testing.T) {
			home, root := fixture(t)
			t.Setenv("FAIL", fail)
			before := map[string]string{}
			for _, name := range []string{agentFile, settingsFile, indexFile, ".codex/config.toml", ".codex/hooks.json"} {
				before[name] = read(t, filepath.Join(root, name))
			}
			err := Models(t.Context(), []string{root})
			if fail == "" {
				must(t, err)
				for _, name := range []string{agentFile, settingsFile} {
					if !strings.Contains(read(t, filepath.Join(root, name)), "gpt-6.10-luna") {
						t.Fatal(name)
					}
				}
				must(t, Models(t.Context(), []string{root}))
				return
			}
			if err == nil {
				t.Fatal("failure missed")
			}
			for name, want := range before {
				if read(t, filepath.Join(root, name)) != want {
					t.Fatalf("rollback failed for %s", name)
				}
			}
			copies, err := filepath.Glob(filepath.Join(home, "state/update-all/conflict-*", agentFile))
			must(t, err)
			if len(copies) != 1 || !strings.Contains(read(t, copies[0]), "gpt-6.10-luna") {
				t.Fatal(copies)
			}
		})
	}
}

func TestUpgradeRules(t *testing.T) {
	fixture(t)
	families, err := readCatalog(t.Context())
	must(t, err)
	for _, c := range [][4]string{{"gpt-6-luna", "gpt-6-luna", "in-sync", "gpt-6.10-luna"}, {"gpt-6-luna", "gpt-6.9-luna", "pending", "gpt-6.9-luna"}, {"gpt-6-luna", "gpt-6-sol", "in-sync", ""}, {"gpt-6-luna", "gpt-6-luna", "drift", ""}, {"gpt-6.10-luna", "gpt-6.10-luna", "in-sync", ""}, {"gpt-9-luna", "gpt-9-luna", "in-sync", ""}} {
		row := agent{Status: c[2], Materialized: map[string]any{"model": c[0], "reasoning_effort": "max"}, Desired: map[string]any{"model": c[1], "reasoning_effort": "max"}}
		if got := families.upgrade(row); got != c[3] {
			t.Fatal(c, got)
		}
	}
}
func TestLinkedOrEditedFiles(t *testing.T) {
	home, root := fixture(t)
	path := filepath.Join(root, agentFile)
	must(t, os.Link(path, filepath.Join(home, "linked")))
	if _, err := regular(path); err == nil {
		t.Fatal("accepted hardlink")
	}
	must(t, os.Remove(path))
	must(t, os.Symlink(home, path))
	if _, err := regular(filepath.Join(path, "missing")); err == nil {
		t.Fatal("accepted symlink parent")
	}
	must(t, os.Remove(path))
	put(t, path, "edited")
	if err := Models(t.Context(), []string{root}); err == nil || read(t, path) != "edited" {
		t.Fatal("edited agent overwritten")
	}
}

type run struct {
	api.Run
	t      *testing.T
	home   string
	status map[string]string
	steps  []string
	fail   bool
}

func (r *run) Context() context.Context { return r.t.Context() }
func (r *run) Home() string             { return r.home }
func (r *run) Binary() string           { return "/test/maintain" }
func (r *run) Heading(string)           {}
func (r *run) Begin(string)             {}
func (r *run) Label(string, string)     {}
func (r *run) Detail(string, ...string) {}
func (r *run) Record(name, status, detail string, _ ...api.Fields) bool {
	r.status[name] = status
	return status == "ok"
}
func (r *run) Step(name string, cmd []string, _ int, opts ...api.Options) bool {
	r.steps = append(r.steps, name)
	if name == "AgentKit project 1" && !opts[0].VerifyLater {
		r.t.Fatal("premature success")
	}
	if name == "Codex agent models" {
		if !slices.Equal(cmd, []string{r.Binary(), "__models", os.Getenv("PROJECT")}) {
			r.t.Fatal(cmd)
		}
		return !r.fail
	}
	return true
}
func TestUpdate(t *testing.T) {
	home, _ := fixture(t)
	for _, mode := range []string{"success", "models", "integrity"} {
		r := &run{home: home, t: t, status: map[string]string{}, fail: mode == "models"}
		if mode == "integrity" {
			t.Setenv("STATE", "outdated")
			t.Setenv("FAIL", "integrity")
		}
		Update(r)
		if mode == "integrity" {
			if r.status["AgentKit project 1"] != "failed" {
				t.Fatal(r.status)
			}
		} else if !slices.Contains(r.steps, "Codex agent models") {
			t.Fatal(r.steps, r.status)
		}
		if mode == "success" {
			if !slices.Equal(r.steps, []string{"AgentKit CLI", "Codex agent models", "AgentKit snapshot retention"}) {
				t.Fatal(r.steps, r.status)
			}
		} else if r.status["AgentKit snapshot retention"] != "skipped" {
			t.Fatal(r.steps, r.status)
		}
	}
}

func TestProcessGone(t *testing.T) {
	for _, tc := range []struct {
		op   string
		err  error
		gone bool
	}{
		{"open", unix.ENOENT, true},
		{"read", unix.ESRCH, true},
		{"read", unix.EIO, false},
		{"open", unix.EACCES, false},
	} {
		err := &os.PathError{Op: tc.op, Path: "/proc/123/stat", Err: tc.err}
		if processGone(err) != tc.gone {
			t.Errorf("wrong process state for %v", err)
		}
	}
}

func TestCancelRefreshStopsDelayedWriter(t *testing.T) {
	_, root := fixture(t)
	t.Setenv("FAIL", "delayed")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Models(ctx, []string{root}) }()
	for {
		if _, err := os.Stat(filepath.Join(root, "writer-ready")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("refresh exited before starting its writer: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled refresh succeeded")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("canceled refresh did not stop promptly")
	}
	path := filepath.Join(root, agentFile)
	if read(t, path) != initialAgent {
		t.Fatal("rollback did not restore the agent")
	}
	time.Sleep(1800 * time.Millisecond)
	if read(t, path) != initialAgent {
		t.Fatal("child overwrote the restored agent")
	}
}
