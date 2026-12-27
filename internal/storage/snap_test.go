package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/biendo27/linux_maintain/internal/api"
)

type packageRun struct {
	api.Run
	t             *testing.T
	data          map[string]string
	renewed, deny bool
	step          string
}

func packageFixture(t *testing.T, name string) *packageRun {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0700); err != nil {
		t.Fatal(err)
	}
	return &packageRun{t: t, data: map[string]string{}}
}

func (r *packageRun) Probe(cmd []string, _ int, _ ...string) (string, bool) {
	if cmd[0] == "/usr/bin/apt-get" && !strings.Contains(strings.Join(cmd, " "), "--simulate") {
		r.t.Fatal(cmd)
	}
	result, ok := r.data[cmd[0]]
	return result, ok
}
func (r *packageRun) Renew() bool { r.renewed = true; return !r.deny }
func (r *packageRun) Step(_ string, cmd []string, _ int, opt ...api.Options) bool {
	if !r.renewed || len(opt) != 1 || !opt[0].NoRetry || r.step != "" {
		r.t.Fatal(cmd, opt)
	}
	r.step = strings.Join(cmd, " ")
	return true
}

func TestSnapRevisionSelection(t *testing.T) {
	const header = "Name Version Rev Tracking Publisher Notes\n"
	const old = "example 2 42 latest/stable publisher disabled,classic"
	const active = "example 3 45 latest/stable publisher classic"
	r := packageFixture(t, "snap")
	r.data["/usr/bin/snap"] = header + old + "\n" + active
	r.data["/usr/bin/stat"] = "123"
	if items := snapItems(r, false); len(items) != 1 || items[0].Apply != nil {
		t.Fatal(items)
	}
	items := snapItems(r, true)
	if len(items) != 1 || items[0].Apply == nil || items[0].Bytes != 123 || r.renewed {
		t.Fatal(items)
	}
	for _, rows := range []string{
		old, active, old + "\n" + active + ",disabled", old + "\n" + active + ",broken",
		old + "\n" + strings.Replace(active, "45", "42", 1),
		old + "\n" + strings.Replace(active, "45", "--all", 1),
		old + "\n" + strings.Replace(active, "example", "other", 1),
	} {
		r.data["/usr/bin/snap"] = header + rows
		if items[0].Apply() == nil || r.step != "" {
			t.Fatal(rows)
		}
	}
	r.data["/usr/bin/snap"] = header + old + "\n" + active
	if err := items[0].Apply(); err != nil || r.step != "/usr/bin/sudo -n /usr/bin/snap remove example --revision=42" {
		t.Fatal(err, r.step)
	}
}
