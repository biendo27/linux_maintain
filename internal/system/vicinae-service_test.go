package system

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVicinaeServiceRestart(t *testing.T) {
	for _, scenario := range []string{"default", "custom", "opt-in", "opt-out", "global-opt-out", "invalid", "hidden", "inactive", "rollback", "stop-failed"} {
		t.Run(scenario, func(t *testing.T) {
			var out bytes.Buffer
			a := bundleFixture(t, "vicinae", &out)
			setting := map[string]string{"opt-in": "1", "opt-out": "0", "invalid": "unknown"}[scenario]
			t.Setenv("MAINTAIN_RESTART_VICINAE", setting)
			t.Setenv("MAINTAIN_CLOSE_APPS", map[string]string{"global-opt-out": "0"}[scenario])
			t.Setenv("CASE", scenario)
			process := filepath.Join(a.proc, "42")
			if err := os.Mkdir(process, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(process, "comm"), []byte("vicinae-server"), 0600); err != nil {
				t.Fatal(err)
			}
			if scenario == "hidden" {
				if err := os.WriteFile(filepath.Join(a.proc, "mounts"), []byte("proc /proc proc rw,hidepid=2 0 0"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "inactive" {
				if err := os.Rename(process, filepath.Join(a.work, "off")); err != nil {
					t.Fatal(err)
				}
			}
			executable(t, a.bin, "systemctl", `
[ "$1" = --user ] && [ "$3" = vicinae.service ]
case "$2" in
 show)
  if [ "$CASE" = inactive ];then echo ActiveState=inactive;exit 0;fi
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
			switch scenario {
			case "opt-out", "global-opt-out", "custom", "hidden", "invalid":
				if active || ready || file(filepath.Join(a.work, "events")) {
					t.Fatal("unrequested service change")
				}
				return
			}
			if active != (scenario != "inactive") || !ready || file(filepath.Join(a.work, "events")) {
				t.Fatal(out.String())
			}
			dir := filepath.Join(a.work, "new")
			vicinaeTree(t, dir, "2.0.0")
			want := "2.0.0"
			if scenario == "rollback" {
				want = "2.1.0"
			}
			err := a.installBundle(dir, "", installed{version: "1.2.3"}, want, []string{vicinaeFilename()}, active)
			if (err != nil) != (scenario == "rollback" || scenario == "stop-failed") {
				t.Fatal(err, out.String())
			}
			if err != nil {
				want = "1.2.3"
			}
			if err := a.verifyBinary(a.launcher(), want); err != nil {
				t.Fatal(err)
			}
			calls, err := os.ReadFile(filepath.Join(a.work, "events"))
			if scenario == "inactive" {
				if !os.IsNotExist(err) || !a.desktopIdle() {
					t.Fatal("inactive service was touched", string(calls), err)
				}
			} else if err != nil || strings.TrimSpace(string(calls)) != "stop\nstart" || a.desktopIdle() {
				t.Fatal(string(calls), err)
			}
			assertCleanBundle(t, a)
		})
	}
}
