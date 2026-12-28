package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSudoRenewalStopsAndNeverPrompts(t *testing.T) {
	r := start(t)
	path := filepath.Join(r.Home(), "calls")
	commandFixture(t, r.Home(), "sudo", `echo "$*" >> "$HOME/calls"
test "$*" = "-n -v"
test ! -f "$HOME/revoked"`)
	if !r.Authenticate() {
		t.Fatal("cached ticket not accepted")
	}
	stop := r.keepSudo(10 * time.Millisecond)
	defer stop()
	end := time.Now().Add(2 * time.Second)
	for strings.Count(read(t, path), "\n") < 2 {
		if time.Now().After(end) {
			t.Fatal("missing keepalive")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	before := read(t, path)
	time.Sleep(35 * time.Millisecond)
	if before != read(t, path) {
		t.Fatal("keepalive survived shutdown")
	}
	if err := os.WriteFile(filepath.Join(r.Home(), "revoked"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if r.Renew() {
		t.Fatal("revoked ticket accepted")
	}
	for _, line := range strings.Split(strings.TrimSpace(read(t, path)), "\n") {
		if line != "-n -v" {
			t.Fatal("interactive renewal", line)
		}
	}
}
