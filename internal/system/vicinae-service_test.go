package system

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVicinaeServiceRequiresOptIn(t *testing.T) {
	for _, scenario := range []string{"default", "custom", "opt-in", "rollback", "stop-failed"} {
		t.Run(scenario, func(t *testing.T) {
			var out bytes.Buffer
			a := bundleFixture(t, "vicinae", &out)
			t.Setenv("MAINTAIN_RESTART_VICINAE", "1")
			if scenario == "default" {
				t.Setenv("MAINTAIN_RESTART_VICINAE", "")
			}
			t.Setenv("CASE", scenario)
			process := filepath.Join(a.proc, "42")
			if err := os.Mkdir(process, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(process, "comm"), []byte("vicinae-server"), 0600); err != nil {
				t.Fatal(err)
			}
			executable(t, a.bin, "systemctl", `
[ "$1" = --user ] && [ "$3" = vicinae.service ]
case "$2" in
 show)
  echo 'ExecStart={ path=/usr/local/bin/vicinae ; argv[]=/usr/local/bin/vicinae server --replace ; ignore_errors=no }
LoadState=loaded
ActiveState=active
SubState=running'
  if [ "$CASE" = custom ];then echo FragmentPath=/tmp/other;else echo FragmentPath=/usr/local/lib/systemd/user/vicinae.service;fi;;
 stop)
  echo stop >> "$FIXTURE/events"
  mv "$FIXTURE/proc/42" "$FIXTURE/off"
  [ "$CASE" != stop-failed ];;
 start)
  echo start >> "$FIXTURE/events"
  mv "$FIXTURE/off" "$FIXTURE/proc/42";;
 *) exit 2;;
esac`)
			active, ready := a.bundleReady()
			if scenario == "default" || scenario == "custom" {
				if active || ready || file(filepath.Join(a.work, "events")) {
					t.Fatal("unrequested service change")
				}
				return
			}
			if !active || !ready {
				t.Fatal(out.String())
			}
			dir := filepath.Join(a.work, "new")
			vicinaeTree(t, dir, "2.0.0")
			want := "2.0.0"
			if scenario == "rollback" {
				want = "2.1.0"
			}
			err := a.installBundle(dir, "", installed{version: "1.2.3"}, want, []string{vicinaeFilename()}, active)
			if (err != nil) != (scenario != "opt-in") {
				t.Fatal(err, out.String())
			}
			if err != nil {
				want = "1.2.3"
			}
			if err := a.verifyBinary(a.launcher(), want); err != nil {
				t.Fatal(err)
			}
			calls, err := os.ReadFile(filepath.Join(a.work, "events"))
			if err != nil || strings.TrimSpace(string(calls)) != "stop\nstart" || a.desktopIdle() {
				t.Fatal(string(calls), err)
			}
			assertCleanBundle(t, a)
		})
	}
}
