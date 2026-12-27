package system

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const ollamaProperties = `echo 'ExecStart={ path=/usr/local/bin/ollama ; argv[]=/usr/local/bin/ollama serve ; ignore_errors=no }
User=ollama
LoadState=loaded'`

func stoppedOllama(t *testing.T, a app) {
	t.Helper()
	if err := os.MkdirAll(a.proc, 0700); err != nil {
		t.Fatal(err)
	}
	executable(t, a.bin, "systemctl", ollamaProperties+`
echo 'MainPID=0
ActiveState=inactive
SubState=dead'`)
	executable(t, a.bin, "ss", `[ "$*" = "-Hnt state listening sport = :11434" ]`)
}

func activeOllama(t *testing.T, a app) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(a.proc, "42"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.proc, "42", "comm"), []byte("ollama\n"), 0600); err != nil {
		t.Fatal(err)
	}
	executable(t, a.bin, "systemctl", ollamaProperties+`
echo 'MainPID=42
ActiveState=active
SubState=running'`)
	executable(t, a.bin, "ss", `[ "$*" = "-Hnt state established sport = :11434" ]`)
	executable(t, a.bin, "curl", `
for arg do url=$arg; done
case "$url" in
http://127.0.0.1:11434/api/version) echo '{"version":"1.2.3"}';;
http://127.0.0.1:11434/api/ps) echo '{"models":[]}';;
*) exit 2;;
esac`)
}

func TestOllamaServiceState(t *testing.T) {
	dir := t.TempDir()
	a := app{ctx: t.Context(), bin: filepath.Join(dir, "bin"), proc: filepath.Join(dir, "proc")}
	stoppedOllama(t, a)
	if active, err := a.ollamaState(); active || err != nil {
		t.Fatal(active, err)
	}
	activeOllama(t, a)
	if active, err := a.ollamaState(); !active || err != nil {
		t.Fatal(active, err)
	}
	for _, tc := range []struct {
		name, tool, script string
		busy               bool
	}{
		{"connected", "ss", "echo connected", true},
		{"missing ss", "ss", "exit 1", false},
		{"loaded", "curl", `echo '{"version":"1.2.3","models":[{}]}'`, true},
		{"no models field", "curl", `echo '{"version":"1.2.3"}'`, false},
		{"unreachable", "curl", "exit 7", false},
		{"unknown unit", "systemctl", "echo LoadState=not-found", false},
		{"failed", "systemctl", ollamaProperties + "\necho ActiveState=failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			activeOllama(t, a)
			executable(t, a.bin, tc.tool, tc.script)
			if active, err := a.ollamaState(); active || err == nil || errors.Is(err, errOllamaBusy) != tc.busy {
				t.Fatal(active, err)
			}
		})
	}
	activeOllama(t, a)
	a.proc = filepath.Join(dir, "missing-proc")
	if _, err := a.ollamaState(); err == nil {
		t.Fatal("unreadable process table accepted")
	}
	a.proc = filepath.Join(dir, "proc")
	stoppedOllama(t, a)
	if _, err := a.ollamaState(); !errors.Is(err, errOllamaBusy) {
		t.Fatal(err)
	}
}

func TestOllamaRestart(t *testing.T) {
	dir := t.TempDir()
	a := app{ctx: t.Context(), bin: filepath.Join(dir, "bin"), proc: filepath.Join(dir, "proc")}
	activeOllama(t, a)
	executable(t, a.bin, "sudo", `[ "$*" = "-n systemctl restart ollama.service" ]`)
	if err := a.restartOllama("1.2.3"); err != nil {
		t.Fatal(err)
	}
	if err := a.restartOllama("1.2.4"); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatal(err)
	}
	stoppedOllama(t, a)
	if err := a.restartOllama("1.2.3"); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatal(err)
	}
	executable(t, a.bin, "curl", "exit 7")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	a.ctx = ctx
	if err := a.restartOllama("1.2.3"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
