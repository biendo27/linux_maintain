package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

type step struct {
	group, label, status string
	number               int
	start                time.Time
}

type row struct{ icon, note, role string }

func (d *Display) SetGroup(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.group = name
}

func (d *Display) Update(name, label, status string, number int, _ string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	item, exists := d.steps[name]
	if !exists {
		item.group = d.group
	}
	if label == "" {
		label = name
	}
	if status == "running" && item.status != "running" {
		item.start = time.Now()
	}
	item.label, item.status, item.number = label, status, number
	d.steps[name] = item
}

func (d *Display) Complete(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	counts := map[string]int{}
	total := 0
	for _, s := range d.steps {
		if s.group == name && s.status != "running" {
			counts[s.status]++
			total++
		}
	}
	note := fmt.Sprintf("%d steps", total)
	if total == 1 {
		note = "1 step"
	}
	switch {
	case total == 0:
		d.finished[name] = row{"·", "Nothing due", "skipped"}
	case counts["failed"] > 0:
		d.finished[name] = row{"×", fmt.Sprintf("%s · %d failed", note, counts["failed"]), "failed"}
	case counts["notice"]+counts["retry"] > 0:
		d.finished[name] = row{"!", fmt.Sprintf("%s · %d to review", note, counts["notice"]+counts["retry"]), "notice"}
	case counts["skipped"] == total:
		d.finished[name] = row{"–", "Skipped", "skipped"}
	default:
		if counts["skipped"] > 0 {
			note += fmt.Sprintf(" · %d skipped", counts["skipped"])
		}
		d.finished[name] = row{"✓", note, "ok"}
	}
}

func (d *Display) render() {
	w, h := size()
	w = min(90, w-2)
	d.clear()
	if w < 20 || h < 5 {
		return
	}
	now := time.Now()
	elapsed := int(now.Sub(d.started).Seconds())
	stage, active := d.group, d.group
	if stage == "" {
		stage, active = "Setup", "Checking environment…"
	}
	var first time.Time
	for _, s := range d.steps {
		if s.status == "running" && (first.IsZero() || s.start.Before(first)) {
			first = s.start
			active = fmt.Sprintf("#%02d %s · %.0fs", s.number, s.label, now.Sub(first).Seconds())
		}
	}
	counter := ""
	if index := slices.Index(d.stages, stage); index >= 0 {
		counter = fmt.Sprintf("%d/%d ", index+1, len(d.stages))
	}
	var frame strings.Builder
	enabled := colorEnabled()
	add := func(text, role string) {
		fmt.Fprintln(&frame, paint(fit(text, w), role, enabled))
		d.lines++
	}
	add(fmt.Sprintf("Maintain  ·  %s%s  ·  %dm %02ds", counter, stage, elapsed/60, elapsed%60), "section")
	if h >= len(d.stages)+5 && w >= 42 {
		for _, name := range d.stages {
			r, ok := d.finished[name]
			if !ok {
				if name == stage {
					r = row{"›", "Running", "task"}
				} else {
					r = row{"·", "Waiting", "skipped"}
				}
			}
			add(fmt.Sprintf(" %s  %-17s %s", r.icon, name, r.note), r.role)
		}
	}
	spin := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")[now.Sub(d.started)*6/time.Second%10]
	add(fmt.Sprintf(" %c  %s", spin, active), "task")
	if d.keys != nil {
		add("    [v] Live log   Ctrl+C Cancel", "skipped")
	}
	fmt.Fprint(d.out, frame.String())
}
