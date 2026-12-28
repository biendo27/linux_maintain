package storage

import (
	"cmp"
	"slices"

	"github.com/biendo27/linux_maintain/internal/api"
)

func removeSnapRevision(r api.Run, label string, id snapRevision) bool {
	cmd := []string{"/usr/bin/sudo", "-n", "/usr/bin/snap", "remove", id.name, "--revision=" + id.rev}
	return r.Step(label, cmd, 300, api.Options{NoRetry: true})
}

// fuser exits 1 both for an unused mount and on errors. Require the exact
// empty -a report, including stderr. -M rejects paths that aren't mounts.
// The shell is unprivileged and the mount is always a positional argument.
func snapMountIdle(r api.Run, id snapRevision) bool {
	mount := "/snap/" + id.name + "/" + id.rev
	const check = `/usr/bin/sudo -n /usr/bin/fuser -amM "$1" 2>&1; test "$?" -eq 1`
	out, ok := r.Probe([]string{"/bin/sh", "-c", check, "snap-mount", mount}, 10, "LC_ALL=C")
	return ok && out == mount+":"
}

// CleanOldSnaps runs only after a successful refresh. Recheck the old
// revision and its replacement before each individual snapd transaction.
func CleanOldSnaps(r api.Run) {
	inventory := snapInventory(r)
	if inventory == nil {
		r.Record("Snap cleanup", "skipped", "could not verify installed revisions")
		return
	}
	var old []snapRevision
	for id, eligible := range inventory {
		if eligible.replacement != 0 {
			old = append(old, id)
		}
	}
	slices.SortFunc(old, func(a, b snapRevision) int {
		return cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(a.rev, b.rev))
	})
	for _, id := range old {
		label := "Snap " + id.name + " revision " + id.rev
		if !snapMountIdle(r, id) {
			r.Record(label, "skipped", "mount in use or could not verify idle")
			continue
		}
		if snapInventory(r)[id] != inventory[id] {
			r.Record(label, "skipped", "could not verify unchanged revisions")
			continue
		}
		// Step records failures. Other snaps still have their own checks.
		removeSnapRevision(r, label, id)
	}
}
