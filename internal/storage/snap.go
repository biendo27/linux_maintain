package storage

import (
	"cmp"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
)

var (
	snapName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*(_[a-z0-9]+)?$`)
	snapRev  = regexp.MustCompile(`^x?[1-9][0-9]*$`)
)

type snapRevision struct {
	name, rev string
}

type snapEligibility struct {
	manual bool
	// A positive value identifies the newer active revision for automatic cleanup.
	replacement uint64
}

// Require a single active peer. A disabled snap can have only disabled rows,
// in which case none of its revisions should be offered for removal.
func snapInventory(r api.Run) map[snapRevision]snapEligibility {
	out, ok := r.Probe([]string{"/usr/bin/snap", "list", "--all"}, 6, "LC_ALL=C")
	header, rows, _ := strings.Cut(out, "\n")
	if !ok || strings.Join(strings.Fields(header), " ") != "Name Version Rev Tracking Publisher Notes" {
		return nil
	}
	disabled := make(map[snapRevision]snapEligibility)
	type peers struct {
		count           int
		active, highest uint64
		unsafe          bool
	}
	groups := make(map[string]peers)
	seen := make(map[snapRevision]bool)
	for line := range strings.SplitSeq(rows, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 6 || !snapName.MatchString(f[0]) || !snapRev.MatchString(f[2]) {
			return nil
		}
		id := snapRevision{f[0], f[2]}
		if seen[id] {
			return nil
		}
		seen[id] = true
		g := groups[id.name]
		rev, err := strconv.ParseUint(id.rev, 10, 32)
		if err != nil || f[3] == "-" {
			g.unsafe = true
		}
		g.highest = max(g.highest, rev)
		notes := strings.Split(f[5], ",")
		// Unknown or conflicting flags, holds and broken revisions need review.
		switch f[5] {
		case "-", "base", "classic", "snapd", "disabled", "base,disabled",
			"disabled,base", "disabled,classic", "classic,disabled", "snapd,disabled", "disabled,snapd":
		default:
			g.unsafe = true
		}
		if slices.Contains(notes, "disabled") {
			disabled[id] = snapEligibility{}
		} else if !slices.Contains(notes, "broken") {
			g.count++
			g.active = rev
		}
		groups[id.name] = g
	}
	for id := range disabled {
		g := groups[id.name]
		eligibility := snapEligibility{manual: g.count == 1}
		// Unique revision IDs make every disabled revision strictly older
		// when the active revision is the numeric maximum. Avoid reverts.
		if eligibility.manual && !g.unsafe && g.active == g.highest {
			eligibility.replacement = g.active
		}
		disabled[id] = eligibility
	}
	return disabled
}

func snapItems(r api.Run, sudo bool) []Item {
	if _, err := exec.LookPath("snap"); err != nil {
		return nil
	}
	var items []Item
	for id, safe := range snapInventory(r) {
		item := Item{
			Key:    "snap-" + id.name + "-" + id.rev,
			Label:  fmt.Sprintf("Snap %s revision %s", id.name, id.rev),
			Detail: "Disabled revision · removing it also removes its revision data",
		}
		path := "/var/lib/snapd/snaps/" + id.name + "_" + id.rev + ".snap"
		if raw, ok := r.Probe([]string{"/usr/bin/stat", "-c", "%s", "--", path}, 5); ok {
			if size, err := strconv.ParseUint(raw, 10, 63); err == nil {
				item.Bytes = int64(size)
			}
		}
		if !safe.manual {
			item.Detail = "Disabled revision · no verified active peer"
		} else if sudo {
			item.Apply = func() error {
				if !r.Renew() || !snapInventory(r)[id].manual {
					return errors.New("cannot verify sudo and a still-disabled revision with an active peer")
				}
				if !removeSnapRevision(r, item.Label, id) {
					return errors.New("snap removal failed")
				}
				return nil
			}
		}
		if item.Bytes == 0 {
			item.Detail += " · archive size unavailable"
		}
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b Item) int { return cmp.Compare(a.Key, b.Key) })
	return items
}
