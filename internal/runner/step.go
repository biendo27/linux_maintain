package runner

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
	"github.com/biendo27/linux_maintain/internal/ui"
)

type task struct {
	name     string
	args     []string
	limit    int
	opts     api.Options
	attempt  int
	elapsed  time.Duration
	wake     time.Time
	npm      bool
	packages map[string]string
}

func (r *Run) Step(name string, cmd []string, seconds int, options ...api.Options) bool {
	if r.ctx.Err() != nil {
		return false
	}
	t := task{name: name, args: cmd, limit: seconds}
	if len(options) > 0 {
		t.opts = options[0]
	}
	if t.opts.Dir == "" {
		t.opts.Dir = r.home
	}
	if name == "Global packages · npm" || name == "Global packages" {
		if _, err := exec.LookPath("npm"); err == nil {
			t.npm = true
			t.packages = r.npmInventory()
		}
	}
	return r.perform(t)
}

type logWriter struct {
	r *Run
	n int
}

func (w logWriter) Write(data []byte) (int, error) { w.r.logs.Write(w.n, data); return len(data), nil }

func (r *Run) capture(t task) (int, string) {
	r.mu.Lock()
	n := r.number(t.name)
	r.mu.Unlock()
	var sink io.Writer = logWriter{r, n}
	if !t.opts.Hidden {
		stream := ui.NewLoggedStream(r.display, t.name, sink)
		defer stream.Close()
		sink = stream
	}
	var preview bytes.Buffer
	if t.name == "Mole preview" {
		sink = io.MultiWriter(sink, &preview)
	}
	code, tail := execute(r.ctx, t.args, t.opts, t.limit, sink)
	tail = ui.Plain(tail)
	if strings.HasPrefix(t.name, "Mole ") {
		r.mu.Lock()
		if t.name == "Mole preview" {
			r.tails[t.name] = ui.Plain(preview.String())
		} else {
			r.tails[t.name] = tail
		}
		r.mu.Unlock()
	}
	return code, tail
}

var warnings = regexp.MustCompile(`(?i)\b(warn(ing)?|error|failed)\b`)
var npmCounts = regexp.MustCompile(`\b(added|removed|changed) (\d{1,9}) packages?\b`)
var numericVersion = regexp.MustCompile(`^[0-9.]+$`)
var agentCounts = regexp.MustCompile(`Codex agents verified: (\d+), upgraded: (\d+)\s*$`)

func (r *Run) perform(t task) bool {
	start := time.Now()
	name := t.name
	if !t.opts.Hidden {
		r.Begin(name)
	}
	var before inventory
	displayed := map[string]bool{}
	if name == "mise tools" {
		before = r.miseInventory()
	}
	for {
		code, tail := r.capture(t)
		if code == 1 && t.opts.ResolveBlocker != nil && r.ctx.Err() == nil {
			if restore := t.opts.ResolveBlocker(recoveryRun{r}, tail); restore != nil {
				// Keep the update and its retry in one log and publish one
				// final status. Never defer or repeat a desktop shutdown.
				t.opts.NoRetry = true
				t.attempt++
				code, tail = r.capture(t)
				restore()
			}
		}
		delay, retry := api.RetryDelay(tail, t.attempt)
		retry = retry && !t.opts.NoRetry && code != 0 && code != 124 && code != 126 && code != 127 && code != 130 && r.ctx.Err() == nil
		duration := t.elapsed + time.Since(start)
		metrics := api.Fields{"attempts": t.attempt + 1, "seconds": math.Round(duration.Seconds()*10) / 10}
		detail := ""
		if name == "mise tools" {
			for _, line := range strings.Split(tail, "\n") {
				if strings.Contains(line, "→") {
					displayed[strings.Join(strings.Fields(line), " ")] = true
				}
			}
			if !retry {
				info := r.compareMise(before, r.miseInventory(), displayed, tail, code)
				metrics["changed"] = len(info.Changes) > 0
				if info.Complete {
					detail = fmt.Sprintf("%d installed · %d changes", info.Installed, len(info.Changes))
				}
			}
		}
		if name == "Codex agent models" {
			if m := agentCounts.FindStringSubmatch(tail); m != nil {
				verified, _ := strconv.Atoi(m[1])
				upgraded, _ := strconv.Atoi(m[2])
				r.Summary("codex_agents", map[string]int{"verified": verified, "upgraded": upgraded})
				metrics["changed"] = upgraded > 0
				detail = fmt.Sprintf("%d verified · %d upgraded", verified, upgraded)
			}
		}
		if t.npm && !retry {
			metrics["changed"] = r.compareNPM(name, t.packages, r.npmInventory())
		}
		if t.opts.Hidden && name != "Mole preview" && tail != "" {
			r.diagnostics(name, tail, code)
		}
		if code == 0 {
			if t.opts.VerifyLater {
				return true
			}
			return r.success(t, detail, tail, metrics)
		}
		if !retry {
			message, info := failure(name, code, tail, t.limit)
			if name == "App · discord" && strings.Contains(tail, "Manual update via https://discord.com/download ") {
				message += " · https://discord.com/download"
			}
			metrics["code"] = code
			return r.Record(name, "failed", message, metrics, info)
		}
		t.attempt++
		if t.opts.Defer && t.attempt == 3 {
			t.elapsed = duration
			t.wake = time.Now().Add(delay)
			r.mu.Lock()
			r.deferred = append(r.deferred, t)
			r.mu.Unlock()
			return r.Record(name, "retry", "final retry queued", metrics)
		}
		r.detail(name, fmt.Sprintf("↻ %s · temporary network error · retry %d/3 in %s", name, t.attempt, delay), "retry")
		if !waitFor(r.ctx, delay) {
			return r.Record(name, "failed", "run cancelled before completion", api.Fields{"reason": "interrupted"})
		}
	}
}

func (r *Run) diagnostics(name, tail string, code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	printed := false
	for _, line := range strings.Split(strings.TrimSpace(tail), "\n") {
		if code == 0 && !warnings.MatchString(line) {
			continue
		}
		if !printed {
			fmt.Fprintln(r.display, ui.Paint(fmt.Sprintf("   #%02d  %s", r.number(name), r.label(name)), "task"))
			printed = true
		}
		fmt.Fprintln(r.display, ui.Detail(line, ""))
	}
}

func (r *Run) success(t task, detail, tail string, metrics api.Fields) bool {
	status := "ok"
	info := api.Fields{}
	switch {
	case t.opts.Classify:
		status, detail, info = appResult(tail)
	case t.name == "Global packages · npm":
		counts := map[string]int{}
		for _, m := range npmCounts.FindAllStringSubmatch(tail, -1) {
			counts[m[1]], _ = strconv.Atoi(m[2])
		}
		if len(counts) > 0 {
			info["packages"] = counts
			detail = packageTotals(counts, false)
			if packageTotals(counts, true) != "" {
				metrics["changed"] = true
			}
		}
	case t.name == "Local Docker health" && numericVersion.MatchString(strings.TrimSpace(tail)):
		detail = "server " + strings.TrimSpace(tail)
	case t.name == "Global packages · yarn" && strings.Contains(tail, "skip yarn global update"):
		status = "skipped"
		detail = "Yarn Classic required"
		info["reason"] = "yarn_modern"
	}
	if key := t.opts.Schedule; key != "" && status == "ok" {
		r.Done(key)
	}
	return r.Record(t.name, status, detail, metrics, info)
}

func packageTotals(counts map[string]int, positive bool) string {
	var parts []string
	for _, key := range []string{"added", "removed", "changed"} {
		if n, ok := counts[key]; ok && (!positive || n > 0) {
			parts = append(parts, fmt.Sprintf("%d %s", n, key))
		}
	}
	return strings.Join(parts, ", ")
}
func (r *Run) RetryLater() {
	if len(r.deferred) > 0 {
		r.Heading("Retry independent downloads")
	}
	for _, t := range r.deferred {
		if !waitFor(r.ctx, time.Until(t.wake)) {
			break
		}
		r.perform(t)
	}
	r.deferred = nil
}
