// Package projects updates AgentKit installations and verifies project-local Codex models.
package projects

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
)

type kit struct {
	Kit, Runtime, Scope, Health, Channel, Origin, Destination string
	State                                                     string `json:"version_state"`
	Delivery                                                  string `json:"delivery_mode"`
	Registry                                                  string `json:"registry_version"`
	Emit                                                      string `json:"last_emit"`
}

type response struct {
	Projects []struct{ Dir string }
	Kits     []kit
	Files    []struct{ Findings json.RawMessage }
	Checks   []struct{ Name, Status string }
	Healthy  bool
	Summary  struct{ Fail *int }
	Agents   []agent
}

func (d response) valid() bool {
	if len(d.Files) == 0 {
		return false
	}
	for _, file := range d.Files {
		var findings []any
		if json.Unmarshal(file.Findings, &findings) != nil || len(findings) > 0 {
			return false
		}
	}
	return true
}

type project struct {
	ctx    context.Context
	root   string
	models bool
}

func (p project) query(args ...string) (response, error) {
	var out response
	timeout := 90 * time.Second
	cmdArgs := append([]string{"--no-telemetry"}, args...)
	if p.models {
		timeout = 300 * time.Second
		cmdArgs = append(args, "--no-telemetry")
	}
	cmdArgs = append(cmdArgs, "--no-interactive", "--json")
	for attempt := 0; ; attempt++ {
		ctx, cancel := context.WithTimeout(p.ctx, timeout)
		cmd := exec.CommandContext(ctx, "ak", cmdArgs...)
		cmd.WaitDelay = 5 * time.Second
		cmd.Dir = p.root
		cmd.Env = append(cmd.Environ(), "AK_NO_AUTO_UPDATE=1")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		raw, err := cmd.Output()
		cancel()
		if err == nil {
			var result struct{ Data map[string]json.RawMessage }
			if err = json.Unmarshal(raw, &result); err != nil {
				return out, err
			}
			if result.Data == nil {
				return out, errors.New("missing AgentKit response data")
			}
			if key := map[string]string{"projects": "projects", "versions": "kits", "agents": "agents", "config": "files"}[args[0]]; key != "" && result.Data[key] == nil {
				return out, fmt.Errorf("missing AgentKit %s", key)
			}
			if args[0] == "kit" {
				return out, nil
			}
			var decoded struct{ Data response }
			err = json.Unmarshal(raw, &decoded)
			if err == nil && args[0] == "versions" && decoded.Data.Kits == nil {
				return out, errors.New("invalid AgentKit kit list")
			}
			return decoded.Data, err
		}
		delay, retry := api.RetryDelay(stderr.String()+string(raw), attempt)
		if p.models || attempt >= 3 || !retry || p.ctx.Err() != nil {
			return out, fmt.Errorf("ak %s failed (%w)", args[0], err)
		}
		select {
		case <-p.ctx.Done():
			return out, p.ctx.Err()
		case <-time.After(delay):
		}
	}
}

func akHome(home string) string {
	path := os.Getenv("AGENTKIT_HOME")
	if path == "" {
		path = filepath.Join(home, ".agentkit")
	}
	path, _ = filepath.Abs(path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}
func directory(path string) bool { st, err := os.Stat(path); return err == nil && st.IsDir() }
func linked(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode()&os.ModeSymlink != 0
}

func registry(r api.Run) ([]string, error) {
	data, err := (project{ctx: r.Context(), root: r.Home()}).query("projects", "list")
	if err != nil {
		return nil, err
	}
	var roots []string
	seen := map[string]bool{}
	for _, row := range data.Projects {
		if !filepath.IsAbs(row.Dir) || !directory(row.Dir) {
			r.Detail(fmt.Sprintf("Missing AgentKit project, registration retained: %q", row.Dir))
			roots = append(roots, "")
			continue
		}
		root, err := filepath.EvalSymlinks(row.Dir)
		if err != nil {
			return nil, err
		}
		if !seen[root] {
			roots = append(roots, root)
			seen[root] = true
		}
	}
	return roots, nil
}

func (p project) kits(flags ...string) ([]kit, error) {
	data, err := p.query(append([]string{"versions"}, flags...)...)
	return slices.DeleteFunc(data.Kits, func(k kit) bool { return k.Scope != "project" }), err
}
func (p project) verify() ([]kit, error) {
	data, err := p.query("config", "prefs", "validate")
	if err != nil {
		return nil, err
	}
	if !data.valid() {
		return nil, errors.New("project or user config validation failed")
	}
	kits, err := p.kits("--local-only")
	if err != nil {
		return nil, err
	}
	for _, k := range kits {
		if k.Health != "ok" {
			return nil, errors.New("unhealthy project kit")
		}
	}
	data, err = p.query("doctor", "--offline", "--check", "kit_integrity,codex_kit_integrity")
	if err != nil {
		return nil, err
	}
	if !data.Healthy || data.Summary.Fail == nil || *data.Summary.Fail != 0 {
		return nil, errors.New("AgentKit doctor failed")
	}
	return kits, nil
}

func updateProject(r api.Run, name, root string) (bool, bool, error) {
	if root == r.Home() || root == "/" || root == akHome(r.Home()) || linked(filepath.Join(root, ".agentkit")) || linked(filepath.Join(root, ".agentkit/adapters")) || linked(filepath.Join(root, "kits")) {
		return false, false, errors.New("refusing non-project or linked AgentKit root")
	}
	r.Begin(name)
	r.Detail("Checking project settings and installed kits…")
	tracked := directory(filepath.Join(root, "kits"))
	if !directory(filepath.Join(root, ".agentkit")) && !tracked {
		return r.Record(name, "skipped", "project no longer initialized"), false, nil
	}
	path := filepath.Join(root, ".agentkit/config.yaml")
	original, err := config(path)
	if err != nil {
		return false, false, err
	}
	settings, err := prefs(original)
	if err != nil {
		return false, false, err
	}
	if !disabled(settings, false) {
		return false, false, errors.New("project telemetry must be disabled")
	}
	p := project{ctx: r.Context(), root: root}
	kits, err := p.kits("--cache-ttl", "0s")
	if err != nil {
		return false, false, err
	}
	if len(kits) == 0 && !tracked {
		r.Record(name, "skipped", "no installed kits")
		return true, false, nil
	}
	fresh := !tracked
	for _, k := range kits {
		fresh = fresh && k.Health == "ok" && k.Channel == "beta" && (k.State == "current" || k.State == "ahead")
	}
	result := "kits current"
	if !fresh {
		ok := r.Step(name, []string{"ak", "--no-telemetry", "update", root, "--channel", "beta", "--yes", "--no-interactive"}, 1200, api.Options{Dir: root, NoRetry: true, VerifyLater: true})
		if original != nil {
			if err := restoreConfig(path, original, settings); err != nil {
				return false, false, err
			}
		}
		if !ok {
			return false, false, nil
		}
		result = "kit update verified"
	}
	r.Detail("Validating configuration and kit integrity…")
	verified, err := p.verify()
	if err != nil {
		return false, false, err
	}
	seen := map[[2]string]bool{}
	codex := false
	for _, k := range verified {
		if k.Channel != "beta" {
			return false, false, errors.New("a project kit did not resolve to beta")
		}
		seen[[2]string{k.Kit, k.Runtime}] = true
		codex = codex || k.Runtime == "codex"
	}
	for _, k := range kits {
		if !seen[[2]string{k.Kit, k.Runtime}] {
			return false, false, errors.New("a project kit disappeared during update")
		}
	}
	slices.SortFunc(verified, func(a, b kit) int { return strings.Compare(a.Kit+"\x00"+a.Runtime, b.Kit+"\x00"+b.Runtime) })
	for _, k := range verified {
		r.Detail(strings.Join([]string{k.Kit, k.Runtime, k.Channel, k.Health}, " · "))
	}
	r.Record(name, "ok", result+", config and integrity checked")
	return true, codex, nil
}

func Update(r api.Run) {
	if _, err := exec.LookPath("ak"); err != nil {
		return
	}
	r.Heading("AgentKit · beta and project models")
	success := r.Step("AgentKit CLI", []string{"ak", "--no-telemetry", "self-update", "--channel", "beta", "--yes", "--no-interactive"}, 360)
	roots, err := registry(r)
	if err != nil {
		r.Record("AgentKit registry", "failed", err.Error())
		success = false
	} else {
		r.Record("AgentKit registry", "ok", fmt.Sprintf("%d registered", len(roots)), api.Fields{"registered": len(roots)})
	}
	var codex []string
	for i, root := range roots {
		if r.Context().Err() != nil {
			return
		}
		name := fmt.Sprintf("AgentKit project %d", i+1)
		if root == "" {
			r.Record(name, "skipped", "missing directory")
			success = false
			continue
		}
		r.Label(name, name+" · "+root)
		ok, models, err := updateProject(r, name, root)
		if err != nil {
			r.Record(name, "failed", err.Error())
		}
		success = success && ok
		if ok && models {
			codex = append(codex, root)
		}
	}
	if len(codex) > 0 && !r.Step("Codex agent models", append([]string{r.Binary(), "__models"}, codex...), 120+1200*len(codex), api.Options{NoRetry: true}) {
		success = false
	}
	raw, err := config(filepath.Join(akHome(r.Home()), "config.yaml"))
	if err == nil {
		var settings map[string]any
		settings, err = prefs(raw)
		if err == nil && !disabled(settings, true) {
			err = errors.New("telemetry.enabled is not explicitly false in the user config")
		}
	}
	if err != nil {
		r.Record("AgentKit telemetry", "failed", err.Error())
		success = false
	} else {
		r.Record("AgentKit telemetry", "ok", "disabled")
	}
	if success && r.Context().Err() == nil {
		r.Step("AgentKit snapshot retention", []string{"ak", "--no-telemetry", "backups", "prune", "--keep-last", "1", "--yes", "--no-interactive"}, 180, api.Options{NoRetry: true})
	} else {
		r.Record("AgentKit snapshot retention", "skipped", "preserving recovery points after failure")
	}
}
