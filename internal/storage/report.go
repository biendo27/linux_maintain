package storage

import (
	"cmp"
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
	"github.com/biendo27/linux_maintain/internal/state"
)

type Report struct {
	Auto, Choices, Observed      []Item
	Sizes                        map[string]int64
	Growth, Duplicates, Profiles int
	InvalidBaseline              bool
}

func Scan(r api.Run, dir string, sudo bool) Report {
	var result Report
	previous, err := state.Storage(dir)
	result.InvalidBaseline = err != nil
	if err != nil {
		previous = nil
	}
	targets := slices.Clone(locations)
	if _, err := exec.LookPath("apt"); err == nil {
		targets = append(targets, location{"apt", "APT archives", "/var/cache/apt/archives"})
	}
	if _, err := exec.LookPath("journalctl"); err == nil {
		targets = append(targets, location{"journal", "System journal", "/var/log/journal"})
	}
	// Bound concurrent filesystem work to two scans. Neither invokes cleanup.
	done := make(chan struct{})
	var usage []Item
	var sizes map[string]int64
	var growth int
	go func() {
		defer close(done)
		usage, sizes, growth = observe(r.Context(), r.Home(), previous, targets)
	}()
	automatic := r.Mode() == "auto" || r.Mode() == "full"
	result.add(cacheItems(r.Context(), r.Home()))
	result.addVerified(orcaItems(r), automatic)
	// Update modes process revisions after a successful Snap refresh.
	if r.Mode() == "clean" {
		result.add(snapItems(r, sudo))
	}
	result.addVerified(kernelItems(r, sudo, automatic), automatic)
	result.add(appItems(r))
	result.addVerified(flatpakItems(r), automatic)
	<-done
	result.add(usage)
	result.Sizes, result.Growth = sizes, growth
	if result.InvalidBaseline {
		result.add([]Item{{Key: "baseline", Label: "Growth comparison", Detail: "Cannot read prior measurements · existing file preserved"}})
	}
	for _, items := range [][]Item{result.Auto, result.Choices, result.Observed} {
		slices.SortFunc(items, func(a, b Item) int {
			if n := cmp.Compare(b.Bytes, a.Bytes); n != 0 {
				return n
			}
			return cmp.Compare(a.Key, b.Key)
		})
	}
	return result
}

// Only these explicitly selected providers can promote a verified action.
// A missing Apply always stays report-only, including unavailable sudo.
func (p *Report) addVerified(items []Item, automatic bool) {
	for i := range items {
		items[i].Automatic = automatic && items[i].Apply != nil
	}
	p.add(items)
}

func (p *Report) add(items []Item) {
	for _, item := range items {
		switch {
		case item.Apply == nil:
			p.Observed = append(p.Observed, item)
			if strings.HasPrefix(item.Key, "dup-") {
				p.Duplicates++
			}
			if strings.HasPrefix(item.Key, "profile-") {
				p.Profiles++
			}
		case item.Automatic:
			p.Auto = append(p.Auto, item)
		default:
			p.Choices = append(p.Choices, item)
		}
	}
}

func Estimate(items []Item) int64 {
	var total int64
	for _, item := range items {
		if item.Apply != nil {
			total += item.Bytes
		}
	}
	return total
}

func (p Report) Estimate() int64 { return Estimate(p.Auto) + Estimate(p.Choices) }

func (item Item) line(prefix string) string {
	amount := Size(item.Bytes)
	if item.Bytes == 0 {
		amount = "—"
	}
	line := fmt.Sprintf("%4s  %10s  %s", prefix, amount, item.Label)
	if item.Detail != "" {
		line += " · " + item.Detail
	}
	return line
}

func (p Report) Lines() []string {
	var lines []string
	if len(p.Auto) > 0 {
		lines = append(lines, "Automatic · rechecked before removal · "+Size(Estimate(p.Auto)))
		for _, item := range p.Auto {
			lines = append(lines, item.line("auto"))
		}
	}
	if len(p.Observed) > 0 {
		lines = append(lines, "Usage and findings · report only · excluded from the estimate")
		for _, item := range p.Observed {
			lines = append(lines, item.line(""))
		}
	}
	if len(p.Choices) > 0 {
		lines = append(lines, "Optional · choose individual items · "+Size(Estimate(p.Choices)))
		for i, item := range p.Choices {
			lines = append(lines, item.line(fmt.Sprintf("%d.", i+1)))
		}
	}
	if len(lines) > 0 {
		lines = append(lines, "Estimated if all listed actions run · "+Size(p.Estimate())+" · excludes Mole and tool-managed caches")
	}
	return lines
}

func (p Report) Summary() string {
	var notes []string
	if p.Growth > 0 {
		notes = append(notes, fmt.Sprintf("%d fast-growing locations", p.Growth))
	}
	if p.Duplicates > 0 {
		notes = append(notes, fmt.Sprintf("%d possible duplicate apps", p.Duplicates))
	}
	if p.Profiles > 0 {
		notes = append(notes, fmt.Sprintf("%d profiles to review", p.Profiles))
	}
	if p.InvalidBaseline {
		notes = append(notes, "previous measurements unavailable")
	}
	if len(notes) > 0 {
		return strings.Join(notes, " · ")
	}
	return fmt.Sprintf("%d automatic items · %d optional items · %s estimated", len(p.Auto), len(p.Choices), Size(p.Estimate()))
}

// Execute receives only the automatically eligible items and the explicitly
// confirmed choices. Each operation is responsible for revalidating its preview.
func Execute(ctx context.Context, items []Item, log func(string)) (completed, skipped int) {
	for _, item := range items {
		if ctx.Err() != nil {
			break
		}
		if item.Apply == nil {
			continue
		}
		if err := item.Apply(); err != nil {
			skipped++
			log(item.Label + " · incomplete or skipped · " + err.Error())
		} else {
			completed++
			log(item.Label + " · complete")
		}
	}
	return
}
