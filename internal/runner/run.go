// Package runner owns a single maintenance session and its ordered results.
package runner

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
	"github.com/biendo27/linux_maintain/internal/state"
	"github.com/biendo27/linux_maintain/internal/ui"
	"golang.org/x/term"
)

type Run struct {
	ctx                           context.Context
	home, root, binary, dir, mode string
	display                       *ui.Display
	logs                          *state.Logs
	logErr                        error
	started                       time.Time
	mu                            sync.Mutex
	dates, summary                api.Fields
	steps                         map[string]api.Fields
	names                         []string
	numbers                       map[string]int
	labels, details, tails        map[string]string
	opened                        map[string]time.Time
	group                         string
	deferred                      []task
	once                          sync.Once
	result                        int
}

var _ api.Run = (*Run)(nil)

func New(ctx context.Context, home, root, binary, dir, mode string) (*Run, error) {
	dates, err := state.Schedule(dir)
	if err != nil {
		return nil, fmt.Errorf("could not read schedule: %w", err)
	}
	steps := make(map[string]api.Fields)
	return &Run{ctx: ctx, home: home, root: root, binary: binary, dir: dir, mode: mode, dates: dates, started: time.Now(), steps: steps, group: "Setup",
		summary: api.Fields{"started": time.Now().UTC().Format("2006-01-02T15:04:05-07:00"), "mode": mode, "steps": steps},
		numbers: map[string]int{}, labels: map[string]string{}, details: map[string]string{}, tails: map[string]string{}, opened: map[string]time.Time{}}, nil
}
func (r *Run) Start(stages []string, verbose bool) {
	r.logs, r.logErr = state.NewLogs(r.dir)
	if r.logs != nil {
		r.summary["log_id"] = r.logs.ID
	}
	r.display = ui.New(stages, verbose)
	r.Heading("Maintain · " + time.Now().Format("2006-01-02 15:04"))
}
func (r *Run) Context() context.Context  { return r.ctx }
func (r *Run) Home() string              { return r.home }
func (r *Run) Root() string              { return r.root }
func (r *Run) Binary() string            { return r.binary }
func (r *Run) Mode() string              { return r.mode }
func (r *Run) Verbose() bool             { return r.display.Verbose() }
func (r *Run) Pause(fn func())           { r.display.Pause(fn) }
func (r *Run) SetGroup(name string)      { r.group = name; r.display.SetGroup(name) }
func (r *Run) Complete()                 { r.display.Complete(r.group) }
func (r *Run) Summary(key string, v any) { r.mu.Lock(); defer r.mu.Unlock(); r.summary[key] = v }
func (r *Run) Label(name, label string)  { r.mu.Lock(); defer r.mu.Unlock(); r.labels[name] = label }
func (r *Run) Status(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, _ := r.steps[name]["status"].(string)
	return s
}
func (r *Run) Tail(name string) string { r.mu.Lock(); defer r.mu.Unlock(); return r.tails[name] }
func (r *Run) Renew() bool {
	_, ok := r.Probe([]string{"sudo", "-n", "-v"}, 10)
	return ok
}

// Authenticate is the only interactive sudo request. An expired or revoked
// ticket later in the run skips privileged work instead of prompting again.
func (r *Run) Authenticate() bool {
	if _, err := exec.LookPath("sudo"); err != nil {
		return false
	}
	ok := r.Renew()
	if ok || !term.IsTerminal(0) {
		return ok
	}
	r.Pause(func() {
		ctx, cancel := context.WithTimeout(r.ctx, 100*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sudo", "-v")
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		ok = cmd.Run() == nil
	})
	return ok
}

// Keep the session's cached sudo ticket alive only while maintenance runs.
func (r *Run) KeepSudo() func() {
	return r.keepSudo(time.Minute)
}

func (r *Run) keepSudo(interval time.Duration) func() {
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				probe, stop := context.WithTimeout(ctx, 10*time.Second)
				err := exec.CommandContext(probe, "sudo", "-n", "-v").Run()
				stop()
				if err != nil {
					return
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (r *Run) Due(key string, days int) bool {
	if r.mode == "full" {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	stamp, ok := r.dates[key].(float64)
	age := float64(time.Now().Unix()) - stamp
	return !ok || age < 0 || age >= float64(days*86400)
}
func (r *Run) Done(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dates[key] = float64(time.Now().Unix())
	if err := state.SaveSchedule(r.dir, r.dates); err != nil {
		r.record("Local schedule", "failed", err.Error(), api.Fields{})
	}
}

func (r *Run) Heading(title string) {
	width, _, err := term.GetSize(1)
	if err != nil {
		width = 80
	}
	text := "━━ " + title + " "
	fmt.Fprintln(r.display, "\n"+ui.Paint(text+strings.Repeat("━", max(0, min(78, width-1)-len([]rune(text)))), "section"))
}
func (r *Run) Detail(text string, roles ...string) {
	role := ""
	if len(roles) > 0 {
		role = roles[0]
	}
	r.detail("", text, role)
}
func (r *Run) detail(name, text, role string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if name == "" {
		for _, n := range r.names {
			if _, ok := r.opened[n]; ok {
				name = n
				break
			}
		}
	}
	if name != "" {
		r.logs.Write(r.number(name), []byte(text+"\n"))
	}
	fmt.Fprintln(r.display, ui.Detail(text, role))
}

func (r *Run) number(name string) int {
	if n := r.numbers[name]; n != 0 {
		return n
	}
	r.names = append(r.names, name)
	r.numbers[name] = len(r.names)
	return len(r.names)
}
func (r *Run) label(name string) string {
	if label := r.labels[name]; label != "" {
		return label
	}
	return name
}
func (r *Run) Begin(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.opened[name]; ok {
		return
	}
	r.opened[name] = time.Now()
	n := r.number(name)
	r.display.Update(name, r.label(name), "running", n, "")
	fmt.Fprintln(r.display, ui.Paint(fmt.Sprintf("╭─ #%02d  %s", n, r.label(name)), "task"))
}
func (r *Run) description(name string) string {
	d := r.details[name]
	sep := " · "
	if d == "" {
		sep = ""
	} else if strings.Contains(d, "\n") {
		sep = "\n"
	}
	return r.label(name) + sep + d
}
func (r *Run) Record(name, status, detail string, metrics ...api.Fields) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := api.Fields{}
	for _, fields := range metrics {
		for k, v := range fields {
			m[k] = v
		}
	}
	return r.record(name, status, detail, m)
}

func (r *Run) record(name, status, detail string, m api.Fields) bool {
	n := r.number(name)
	started, opened := r.opened[name]
	delete(r.opened, name)
	if opened && m["seconds"] == nil {
		m["seconds"] = math.Round(time.Since(started).Seconds()*10) / 10
	}
	if m["reason"] == "upgraded" {
		m["changed"] = true
	}
	if group := r.steps[name]["group"]; group != nil {
		m["group"] = group
	} else {
		m["group"] = r.group
	}
	m["status"] = status
	m["number"] = n
	r.steps[name] = m
	if m["components"] == nil {
		detail = strings.Join(strings.Fields(detail), " ")
	}
	r.details[name] = detail
	r.logs.Result(n, detail)
	if r.display == nil {
		return status == "ok"
	}
	r.display.Update(name, r.label(name), status, n, detail)
	sign := map[string]string{"ok": "OK", "failed": "FAIL", "skipped": "SKIP", "notice": "NOTE", "retry": "WAIT"}[status]
	if status == "ok" && m["changed"] == true {
		sign = "CHANGED"
	}
	if !r.Verbose() && (!r.display.TTY() || status == "failed") {
		r.display.Brief(fmt.Sprintf("#%02d %-8s %s", n, ui.Paint(sign, status), r.description(name)))
		if !r.display.TTY() {
			return status == "ok"
		}
	}
	prefix := ui.Paint(fmt.Sprintf("   #%02d", n), "task") + "  "
	body := r.description(name)
	if opened {
		prefix = ui.Paint("╰─", "task") + " "
		body = detail
		if parts, ok := m["components"].([]string); ok {
			body = strings.Join(parts, ", ") + " failed"
		}
	}
	if m["reason"] == "manual_update" {
		body, _, _ = strings.Cut(body, " · Manual update via ")
		body += " · manual update"
	}
	line := prefix + ui.Paint("["+sign+"]", status)
	if body != "" {
		line += "  " + body
	}
	var timing []string
	if count, ok := m["attempts"].(int); ok && count > 1 {
		timing = append(timing, fmt.Sprintf("%d attempts", count))
	}
	if seconds, ok := m["seconds"].(float64); ok {
		timing = append(timing, fmt.Sprintf("%.1fs", seconds))
	}
	if len(timing) > 0 {
		line += "  " + strings.Join(timing, " · ")
	}
	fmt.Fprintln(r.display, line)
	return status == "ok"
}
