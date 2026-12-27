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

// Require a single active peer. A disabled snap can have only disabled rows,
// in which case none of its revisions should be offered for removal.
func snapInventory(r api.Run) map[snapRevision]bool {
	out, ok := r.Probe([]string{"/usr/bin/snap", "list", "--all"}, 6, "LC_ALL=C")
	header, rows, _ := strings.Cut(out, "\n")
	if !ok || strings.Join(strings.Fields(header), " ") != "Name Version Rev Tracking Publisher Notes" {
		return nil
	}
	disabled := make(map[snapRevision]bool)
	active := make(map[string]int)
	seen := make(map[snapRevision]bool)
	for line := range strings.SplitSeq(rows, "\n") {
		f := strings.Fields(line)
		if len(f) != 6 || !snapName.MatchString(f[0]) || !snapRev.MatchString(f[2]) {
			continue
		}
		id := snapRevision{f[0], f[2]}
		if seen[id] {
			return nil
		}
		seen[id] = true
		notes := strings.Split(f[5], ",")
		if slices.Contains(notes, "disabled") {
			disabled[id] = false
		} else if !slices.Contains(notes, "broken") {
			active[id.name]++
		}
	}
	for id := range disabled {
		disabled[id] = active[id.name] == 1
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
		if !safe {
			item.Detail = "Disabled revision · no verified active peer"
		} else if sudo {
			item.Apply = func() error {
				if !r.Renew() || !snapInventory(r)[id] {
					return errors.New("cannot verify sudo and a still-disabled revision with an active peer")
				}
				cmd := []string{"/usr/bin/sudo", "-n", "/usr/bin/snap", "remove", id.name, "--revision=" + id.rev}
				if !r.Step(item.Label, cmd, 300, api.Options{NoRetry: true}) {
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
