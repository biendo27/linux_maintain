package runner

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
	"github.com/biendo27/linux_maintain/internal/state"
)

func (r *Run) counts() map[string]int {
	counts := map[string]int{"ok": 0, "failed": 0, "skipped": 0, "notice": 0}
	for _, step := range r.steps {
		if status, ok := step["status"].(string); ok {
			counts[status]++
		}
	}
	r.summary["counts"] = counts
	return counts
}

func (r *Run) Finish() int {
	r.once.Do(func() { r.result = r.finish() })
	return r.result
}

// Finalize each interrupted step exactly once and write the history entry
// before reporting success. Diagnostics are only kept in private step logs.
func (r *Run) finish() int {
	cancelled := r.ctx.Err() != nil
	reported := false
	for _, name := range r.names {
		if r.steps[name]["reason"] == "interrupted" {
			reported = true
		}
		if _, ok := r.opened[name]; ok {
			if cancelled {
				r.Record(name, "failed", "run cancelled before completion", api.Fields{"reason": "interrupted"})
				reported = true
			} else {
				r.Record(name, "failed", "step ended without a result")
			}
		}
		if r.Status(name) == "retry" {
			r.Record(name, "skipped", "interrupted before the final retry", api.Fields{"reason": "retry_interrupted"})
		}
	}
	if cancelled && !reported {
		r.Record("Interrupted", "failed", "run cancelled before completion", api.Fields{"reason": "interrupted"})
	}
	versions, _ := r.summary["versions"].(map[string][2]string)
	for label, name := range map[string]string{"AgentKit": "AgentKit CLI", "Claude Code": "Claude Code update", "scrcpy": "scrcpy", "Mole": "Mole update"} {
		if _, found := versions[label]; found && r.steps[name] != nil {
			r.steps[name]["changed"] = true
		}
	}
	if err := r.logs.Close(); err != nil {
		r.logErr = err
	}
	r.logs = nil
	if r.logErr != nil {
		r.Record("Step logs", "failed", r.logErr.Error())
	}
	elapsed := int(time.Since(r.started).Seconds())
	r.summary["elapsed_s"] = elapsed
	counts := r.counts()
	err := state.Append(r.dir, r.summary)
	if err != nil {
		r.Record("Local history", "failed", "could not write history")
		counts = r.counts()
	}
	r.display.Close()
	msg := r.showSummary(counts, elapsed, cancelled)
	if err == nil {
		fmt.Println("\nView step log  ›  maintain --history")
	}
	if cancelled {
		return 130
	}
	if _, err := exec.LookPath("gdbus"); err == nil && os.Getenv("DBUS_SESSION_BUS_ADDRESS") != "" {
		title := "Maintain"
		if counts["failed"] > 0 {
			title += " · errors"
		} else if counts["notice"] > 0 {
			title += " · needs attention"
		}
		r.Probe([]string{"gdbus", "call", "--session", "--dest", "org.freedesktop.Notifications", "--object-path", "/org/freedesktop/Notifications", "--method", "org.freedesktop.Notifications.Notify", "maintain", "0", "system-software-update", title, strings.TrimSpace(msg), "[]", "{}", "8000"}, 4)
	}
	if counts["failed"] > 0 {
		return 1
	}
	return 0
}
