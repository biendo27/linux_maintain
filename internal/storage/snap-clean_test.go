package storage

import (
	"slices"
	"strings"
	"testing"

	"github.com/biendo27/linux_maintain/internal/api"
)

const (
	snapHeader  = "Name Version Rev Tracking Publisher Notes\n"
	snapOld     = "example 2 9 latest/stable publisher disabled,classic\n"
	snapCurrent = "example 3 10 latest/stable publisher classic\n"
)

type snapCleanupRun struct {
	api.Run
	t                    *testing.T
	inventory            []string
	mountOutput          string
	mountOK, failRemoval bool
	events               []string
}

func (r *snapCleanupRun) Probe(cmd []string, _ int, env ...string) (string, bool) {
	if !slices.Equal(env, []string{"LC_ALL=C"}) {
		r.t.Fatal(env)
	}
	if slices.Equal(cmd, []string{"/usr/bin/snap", "list", "--all"}) && len(r.inventory) > 0 {
		r.events = append(r.events, "inventory")
		item := r.inventory[0]
		r.inventory = r.inventory[1:]
		return item, item != ""
	}
	if len(cmd) == 5 && cmd[0] == "/bin/sh" && strings.Contains(cmd[2], `/usr/bin/sudo -n /usr/bin/fuser -amM "$1"`) {
		r.events = append(r.events, "idle "+cmd[4])
		return strings.ReplaceAll(r.mountOutput, "MOUNT", cmd[4]), r.mountOK
	}
	r.t.Fatal(cmd)
	return "", false
}

func (r *snapCleanupRun) Record(name, status, detail string, _ ...api.Fields) bool {
	if status != "skipped" || detail == "" {
		r.t.Fatal(name, status, detail)
	}
	r.events = append(r.events, "skipped "+name)
	return false
}

func (r *snapCleanupRun) Step(_ string, cmd []string, seconds int, opt ...api.Options) bool {
	if len(opt) != 1 || !opt[0].NoRetry || opt[0].Defer || seconds != 300 {
		r.t.Fatal(cmd, opt)
	}
	r.events = append(r.events, strings.Join(cmd, " "))
	return !r.failRemoval
}

func TestSnapCleanupRejectsUnsafeInventory(t *testing.T) {
	for _, rows := range []string{
		snapOld, snapCurrent, snapOld + snapCurrent + snapCurrent,
		snapOld + snapCurrent + "corrupt", snapOld + snapCurrent + strings.Replace(snapCurrent, " 10 ", " 12 ", 1),
		snapOld + snapCurrent + strings.Replace(snapOld, " 9 ", " 12 ", 1),
		strings.Replace(snapOld, " 9 ", " x1 ", 1) + snapCurrent,
		strings.Replace(snapOld, " 9 ", " 999999999999999999999 ", 1) + snapCurrent,
		snapOld + strings.Replace(snapCurrent, " 10 ", " x1 ", 1),
		snapOld + strings.Replace(snapCurrent, " 10 ", " 8 ", 1),
		snapOld + strings.Replace(snapCurrent, "classic", "held", 1),
		snapOld + strings.Replace(snapCurrent, "classic", "disabled", 1),
		strings.Replace(snapOld, "classic", "broken", 1) + snapCurrent,
		strings.Replace(snapOld, "classic", "unknown", 1) + snapCurrent,
		strings.Replace(snapOld, "classic", "disabled", 1) + snapCurrent,
		strings.Replace(snapOld, "example", "--all", 1) + snapCurrent,
	} {
		r := &snapCleanupRun{t: t, inventory: []string{snapHeader + rows}}
		CleanOldSnaps(r)
		if len(r.events) > 2 || len(r.events) == 2 && r.events[1] != "skipped Snap cleanup" {
			t.Fatal(rows, r.events)
		}
	}
}

func TestSnapCleanupChecksIdleAndRevalidates(t *testing.T) {
	const initial = snapHeader + snapOld + snapCurrent
	for _, tc := range []struct {
		output    string
		ok        bool
		inventory string
	}{
		{"MOUNT: 99", false, initial}, {"MOUNT: 99", true, initial}, {"MOUNT:", false, initial}, {"", true, initial},
		{"MOUNT:", true, ""}, {"MOUNT:", true, snapHeader + snapCurrent},
		{"MOUNT:", true, strings.Replace(initial, " 10 ", " 11 ", 1)},
		{"MOUNT:", true, strings.Replace(initial, " 10 ", " 8 ", 1)},
	} {
		r := &snapCleanupRun{t: t, inventory: []string{initial, tc.inventory}, mountOutput: tc.output, mountOK: tc.ok}
		CleanOldSnaps(r)
		if r.events[len(r.events)-1] != "skipped Snap example revision 9" {
			t.Fatal(tc, r.events)
		}
	}
}

func TestSnapCleanupRemovesOnlyIdleDisabledRevisions(t *testing.T) {
	const second = "snapd 2 15 latest/stable canonical** snapd,disabled\nsnapd 3 16 latest/stable canonical** snapd\n"
	const initial = snapHeader + snapOld + snapCurrent + second
	for _, fail := range []bool{false, true} {
		r := &snapCleanupRun{t: t, inventory: []string{initial, initial, snapHeader + snapCurrent + second}, mountOutput: "MOUNT:", mountOK: true, failRemoval: fail}
		CleanOldSnaps(r)
		want := []string{"inventory", "idle /snap/example/9", "inventory", "/usr/bin/sudo -n /usr/bin/snap remove example --revision=9",
			"idle /snap/snapd/15", "inventory", "/usr/bin/sudo -n /usr/bin/snap remove snapd --revision=15"}
		if !slices.Equal(r.events, want) {
			t.Fatal(r.events)
		}
	}
}
