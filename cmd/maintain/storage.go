package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
	"github.com/biendo27/linux_maintain/internal/state"
	"github.com/biendo27/linux_maintain/internal/storage"
	"golang.org/x/term"
)

// Reject the whole selection if any token is invalid. No wildcard or implicit
// all option, even when the legacy -y flag is supplied.
func chooseStorage(text string, options []storage.Item) ([]storage.Item, bool) {
	if text == "" {
		return nil, true
	}
	seen := make(map[int]bool)
	var selected []storage.Item
	for _, raw := range strings.Split(text, ",") {
		id := strings.TrimSpace(raw)
		n, err := strconv.Atoi(id)
		if err != nil || n <= 0 || n > len(options) || strconv.Itoa(n) != id || seen[n] || options[n-1].Apply == nil {
			return nil, false
		}
		seen[n] = true
		selected = append(selected, options[n-1])
	}
	return selected, true
}

func selectStorage(r api.Run, p storage.Report) []storage.Item {
	if r.Mode() != "clean" || len(p.Choices) == 0 || !term.IsTerminal(0) || !term.IsTerminal(1) || r.Context().Err() != nil {
		return nil
	}
	var selected []storage.Item
	r.Pause(func() {
		fmt.Println("\nStorage review")
		for _, line := range p.Lines() {
			fmt.Println(line)
		}
		selected = promptStorage(p.Choices, func() string { return inputLine(r.Context()) })
	})
	return selected
}

func promptStorage(options []storage.Item, read func() string) []storage.Item {
	fmt.Println("Removing old packages can discard rollback versions and their data.")
	fmt.Print("Optional items to remove, separated by commas [Enter to skip]: ")
	choices, ok := chooseStorage(read(), options)
	if !ok {
		fmt.Println("Invalid selection. Optional cleanup skipped.")
		return nil
	}
	if len(choices) == 0 {
		return nil
	}
	for _, item := range choices {
		fmt.Printf("  %s · %s\n", item.Label, storage.Size(item.Bytes))
	}
	fmt.Printf("Permanently remove this selection (~%s)? Type yes to confirm [no]: ", storage.Size(storage.Estimate(choices)))
	if !strings.EqualFold(read(), "yes") {
		return nil
	}
	return choices
}

func reviewStorage(r api.Run, sudo bool) {
	const step = "Storage review"
	r.Begin(step)
	dir := state.Directory(r.Home())
	p := storage.Scan(r, dir, sudo)
	if r.Context().Err() != nil {
		return
	}
	for _, line := range p.Lines() {
		r.Detail(line)
	}
	selected := selectStorage(r, p)
	if r.Context().Err() != nil {
		return
	}
	planned := append(p.Auto, selected...)
	estimate := storage.Estimate(planned)
	status, detail := "ok", p.Summary()
	if p.Growth+p.Duplicates+p.Profiles > 0 || p.InvalidBaseline {
		status = "notice"
	}
	if !p.InvalidBaseline && len(p.Sizes) > 0 {
		if err := state.SaveStorage(dir, p.Sizes); err != nil {
			status = "notice"
			detail += " · could not save measurements"
		}
	}
	r.Summary("storage", api.Fields{
		"sizes": p.Sizes, "growth_alerts": p.Growth, "duplicate_apps": p.Duplicates, "profiles": p.Profiles,
		"optional": len(p.Choices), "selected": len(selected), "available_bytes": p.Estimate(), "planned_bytes": estimate,
	})
	r.Record(step, status, detail)
	if len(planned) == 0 {
		return
	}
	r.Begin("Storage cleanup")
	completed, incomplete := storage.Execute(r.Context(), planned, func(s string) { r.Detail(s) })
	if r.Context().Err() != nil {
		return
	}
	status = "ok"
	if incomplete > 0 {
		status = "notice"
	}
	r.Record("Storage cleanup", status, fmt.Sprintf("%d complete · %d incomplete or skipped · %s planned", completed, incomplete, storage.Size(estimate)), api.Fields{"completed": completed, "incomplete": incomplete})
}
