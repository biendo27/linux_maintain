package storage

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/biendo27/linux_maintain/internal/api"
)

type orcaRun struct {
	api.Run
	ctx                      context.Context
	home, installed, archive string
}

func (r *orcaRun) Context() context.Context { return r.ctx }
func (r *orcaRun) Home() string             { return r.home }
func (r *orcaRun) Probe(cmd []string, _ int, _ ...string) (string, bool) {
	switch cmd[0] {
	case "/usr/bin/dpkg-deb":
		data, err := os.ReadFile(cmd[len(cmd)-1])
		return r.archive, err == nil && string(data) == "fixture"
	case "/usr/bin/dpkg-query":
		return r.installed, true
	case "/usr/bin/dpkg":
		return "", strings.Join(cmd[1:], " ") == "--compare-versions 2.0.0 gt 1.4.321"
	}
	return "", false
}

func TestOrcaInstaller(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	r := &orcaRun{ctx: t.Context(), home: t.TempDir(), installed: "ii |2.0.0|amd64", archive: "orca-ide|1.4.321|amd64"}
	dir := filepath.Join(r.home, orcaPending)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const name = "orca-ide_1.4.321_amd64.deb"
	file := filepath.Join(dir, name)
	meta := filepath.Join(dir, "update-info.json")
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(file, "fixture")
	write(filepath.Join(dir, "personal.deb"), "personal")
	idle := true
	scan := func() []Item { return scanOrca(r, func() bool { return idle }) }
	items := scan()
	if len(items) != 1 || items[0].Apply == nil {
		t.Fatal(items)
	}
	apply := items[0].Apply
	var report Report
	report.addVerified(items, true)
	if len(report.Auto) != 1 || len(report.Choices) != 0 || report.Auto[0].Key != "orca-"+name {
		t.Fatal(report)
	}
	for _, ver := range []string{"ii |1.4.321|amd64", "ii |1.4.320|amd64", "ii |2.0.0|arm64", "rc |2.0.0|amd64"} {
		r.installed = ver
		if len(scan()) != 0 || apply() == nil {
			t.Fatal(ver)
		}
	}
	r.installed = "ii |2.0.0|amd64"
	idle = false
	if apply() == nil {
		t.Fatal("app reopened")
	}
	idle = true
	for _, info := range []string{"bad json", `{"fileName":"orca-ide_1.4.321_amd64.deb"}`} {
		write(meta, info)
		var blocked Report
		blocked.addVerified(scan(), true)
		if len(blocked.Auto) != 0 || len(blocked.Observed) != 1 {
			t.Fatal(blocked)
		}
		if list := scan(); len(list) != 1 || list[0].Apply != nil || apply() == nil {
			t.Fatal(list)
		}
	}
	write(meta, `{"fileName":"orca-ide_2.1.0_amd64.deb"}`)
	if err := os.Rename(file, file+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file+".old", file); err != nil {
		t.Fatal(err)
	}
	if len(scan()) != 0 || apply() == nil {
		t.Fatal("followed symlink")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file+".old", file); err != nil {
		t.Fatal(err)
	}
	if len(scan()) != 0 || apply() == nil {
		t.Fatal("accepted hardlink")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	write(file, "fixture")
	if apply() == nil {
		t.Fatal("replaced file")
	}
	if list := scan(); len(list) != 1 || list[0].Apply == nil || list[0].Apply() != nil {
		t.Fatal(list)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, p := range []string{meta, file + ".old", filepath.Join(dir, "personal.deb")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
}
