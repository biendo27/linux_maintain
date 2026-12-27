package runner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
	"github.com/creack/pty"
)

func commandFixture(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProcessOutputAndTimeout(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	cmd := []string{"/bin/sh", "-c", `printf 'Việt Nam\n'; printf 'error\n' >&2;exit 23`}
	code, tail := execute(t.Context(), cmd, api.Options{Dir: dir}, 5, &out)
	if code != 23 || tail != "Việt Nam\nerror\n" || tail != out.String() {
		t.Fatal(code, tail, out.String())
	}
	if code, _ := execute(t.Context(), []string{filepath.Join(dir, "missing")}, api.Options{Dir: dir}, 5, io.Discard); code != 127 {
		t.Fatal(code)
	}
	if code, _ := execute(t.Context(), []string{"/bin/sleep", "10"}, api.Options{Dir: dir}, 1, io.Discard); code != 124 {
		t.Fatal(code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if code, _ := execute(ctx, cmd, api.Options{Dir: dir}, 5, io.Discard); code != 130 {
		t.Fatal(code)
	}
}

// Run the output selector with both standard streams attached to a PTY.
// A regular cache prune must still receive a pipe.
func TestMisePTY(t *testing.T) {
	if dir := os.Getenv("RUNNER_TEST_PTY"); dir != "" {
		for _, action := range []string{"upgrade", "cache"} {
			var output bytes.Buffer
			code, tail := execute(t.Context(), []string{filepath.Join(dir, "mise"), action}, api.Options{Dir: dir, TerminalOutput: action == "upgrade"}, 5, &output)
			if code != 1 || tail != output.String() || !strings.Contains(tail, "node 20 → 22\n") || !strings.Contains(tail, "Temporary failure in name resolution") {
				t.Fatal(code, tail, output.String())
			}
			if delay, ok := api.RetryDelay(tail, 0); !ok || delay != 2*time.Second {
				t.Fatal(delay, ok)
			}
		}
		return
	}
	dir := t.TempDir()
	commandFixture(t, dir, "mise", `
[ "$MISE_TELEMETRY" = 0 ]
if [ "$1" = upgrade ];then
  test -t 1
  test -t 2
  exec 3>&1
  [ "$(/usr/bin/stty size <&3)" = "24 97" ]
else
  if test -t 1 || test -t 2; then exit 3; fi
fi
echo "node 20 → 22"
echo "mise ERROR Temporary failure in name resolution" >&2
exit 1`)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestMisePTY$")
	cmd.Env = append(os.Environ(), "RUNNER_TEST_PTY="+dir, "TERM=xterm-256color", "MISE_TELEMETRY=0", "GORACE=atexit_sleep_ms=0")
	master, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	raw, _ := io.ReadAll(master) // Linux master returns EIO after the slave closes.
	if err := cmd.Wait(); err != nil {
		t.Fatalf("pty child: %v, %s", err, raw)
	}
}

func TestProbeAndTail(t *testing.T) {
	dir := t.TempDir()
	r := &Run{ctx: t.Context(), home: dir}
	for command, want := range map[string]string{"true": "", "pwd": dir, `printf "  %s  " "$FLAG";echo ignored >&2`: "value"} {
		if out, ok := r.Probe([]string{"/bin/sh", "-c", command}, 3, "FLAG=value"); !ok || out != want {
			t.Fatal(command, out, ok)
		}
	}
	if out, ok := r.Probe([]string{"/bin/sh", "-c", "echo ignored;exit 1"}, 3); ok || out != "" {
		t.Fatal(out, ok)
	}
	var out bytes.Buffer
	script := fmt.Sprintf("printf 'start%%0%ddend' 0", maxTail+200)
	code, tail := execute(t.Context(), []string{"/bin/sh", "-c", script}, api.Options{Dir: dir}, 5, &out)
	if code != 0 || len(tail) != maxTail || !strings.HasSuffix(out.String(), tail) || !strings.HasPrefix(out.String(), "start") {
		t.Fatal(code, len(tail), out.Len())
	}
}

type cancelOnReady struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (w *cancelOnReady) Write(data []byte) (int, error) {
	n, err := w.Buffer.Write(data)
	if bytes.Contains(w.Bytes(), []byte("ready\n")) {
		w.cancel()
	}
	return n, err
}

func TestInterruptReachesChildBeforeWrapperExits(t *testing.T) {
	dir := t.TempDir()
	child := commandFixture(t, dir, "child", `
trap 'echo child-interrupted;exit 0' INT
echo ready
for i in 1 2 3 4 5; do /bin/sleep 0.05; done`)
	wrapper := commandFixture(t, dir, "wrapper", `
trap 'echo wrapper-interrupted;exit 0' INT
"$1"
echo finished`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sink := &cancelOnReady{cancel: cancel}
	code, tail := execute(ctx, []string{wrapper, child}, api.Options{Dir: dir}, 10, sink)
	if code != 130 {
		t.Fatal(code, tail)
	}
	containsAll(t, tail, "child-interrupted", "wrapper-interrupted")
}
