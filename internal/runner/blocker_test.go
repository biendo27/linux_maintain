package runner

import (
	"github.com/biendo27/linux_maintain/internal/api"
	"os"
	"path/filepath"
	"testing"
)

func TestBlockerRetryAndRestore(t *testing.T) {
	for _, tc := range []string{"success", "failure", "unverified", "cancel", "ordinary success"} {
		t.Run(tc, func(t *testing.T) {
			r := start(t)
			t.Setenv("RESULT", tc)
			cmd := commandFixture(t, r.home, "manager", `
echo try >> attempts
if [ "$RESULT" = "ordinary success" ];then exit 0;fi
if [ ! -e closed ]; then echo 'busy';exit 1;fi
if [ "$RESULT" = success ];then echo done;exit 0;fi
echo busy;exit 1`)
			calls, restores := 0, 0
			opts := api.Options{Defer: true, ResolveBlocker: func(session api.Run, output string) func() {
				calls++
				if output != "busy\n" && output != "busy" {
					t.Fatal(output)
				}
				if tc == "unverified" {
					return nil
				}
				if err := os.WriteFile(filepath.Join(r.home, "closed"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				if tc == "cancel" {
					r.cancel()
				}
				return func() {
					restores++
					if _, ok := session.Probe([]string{"/usr/bin/true"}, 2); !ok {
						t.Fatal("restore blocked by cancellation")
					}
				}
			}}
			ok := r.Step("Manager", []string{cmd}, 5, opts)
			if ok != (tc == "success" || tc == "ordinary success") {
				t.Fatal(tc, ok, r.steps)
			}
			if calls != 1 && tc != "ordinary success" || calls != 0 && tc == "ordinary success" {
				t.Fatal(calls)
			}
			attempts := "try\n"
			if tc == "success" || tc == "failure" {
				attempts += "try\n"
			}
			if read(t, filepath.Join(r.home, "attempts")) != attempts || len(r.deferred) != 0 {
				t.Fatal(tc, r.steps)
			}
			if tc == "unverified" || tc == "ordinary success" {
				if restores != 0 {
					t.Fatal(restores)
				}
			} else if restores != 1 {
				t.Fatal(restores)
			}
		})
	}
}
