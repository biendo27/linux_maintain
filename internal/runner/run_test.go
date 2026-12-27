package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
)

type session struct {
	*Run
	cancel context.CancelFunc
	output string
}

func start(t *testing.T) *session {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("TERM", "dumb")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("MISE_TELEMETRY", "0")
	f, err := os.CreateTemp(home, "output")
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = f
	t.Cleanup(func() { os.Stdout = saved; f.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	r, err := New(ctx, home, home, filepath.Join(home, "maintain"), home, "auto")
	if err != nil {
		t.Fatal(err)
	}
	r.Start([]string{"Checks"}, true)
	r.SetGroup("Checks")
	t.Cleanup(func() { r.Finish() })
	return &session{r, cancel, f.Name()}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (r *session) finish(t *testing.T, want int) string {
	t.Helper()
	if got := r.Finish(); got != want || r.Finish() != want {
		t.Fatalf("exit %d, want %d: %s", got, want, read(t, r.output))
	}
	output := read(t, r.output)
	if strings.Count(output, "Maintain · Summary") != 1 || strings.Contains(output, "\x1b") {
		t.Fatalf("unexpected summary: %q", output)
	}
	return output
}

func (r *session) history(t *testing.T) string {
	t.Helper()
	raw := read(t, filepath.Join(r.dir, "history.json"))
	var rows []api.Fields
	if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 1 {
		t.Fatal(raw, err)
	}
	return raw
}

func containsAll(t *testing.T, output string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(output, s) {
			t.Errorf("%q missing from %q", s, output)
		}
	}
}

func TestDetailedStreamAndOneSummary(t *testing.T) {
	r := start(t)
	if !r.Step("Example", []string{"/usr/bin/printf", "%s", "syncing…\nfinished"}, 5) {
		t.Fatal(r.details)
	}
	r.Record("Health", "ok", "ready")
	out := r.finish(t, 0)
	containsAll(t, out, "╭─ #01  Example\n│  syncing…\n│  finished\n╰─ [OK]", "#02  [OK]  Health · ready", "Done · 2 steps")
	if strings.Index(out, "Health · ready") > strings.Index(out, "Maintain · Summary") || strings.Contains(r.history(t), "syncing") {
		t.Fatal(out)
	}
}

func TestParallelNumbersAndSchedule(t *testing.T) {
	r := start(t)
	var wg sync.WaitGroup
	for i := range 15 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := fmt.Sprintf("Check %d", i)
			if i < 3 {
				r.Done(name)
			}
			r.Record(name, "ok", "")
		}()
	}
	wg.Wait()
	var numbers []int
	for _, n := range r.numbers {
		numbers = append(numbers, n)
	}
	slices.Sort(numbers)
	if len(numbers) != 15 {
		t.Fatal(numbers)
	}
	for i, n := range numbers {
		if n != i+1 {
			t.Fatal(numbers)
		}
	}
	containsAll(t, r.finish(t, 0), "Done · 15 steps")
	next, err := New(t.Context(), r.home, r.root, r.binary, r.dir, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if len(next.dates) != 3 || next.Due("Check 2", 7) || !next.Due("unknown", 7) {
		t.Fatal(next.dates)
	}
	next.dates["future"] = float64(time.Now().Unix() + 600)
	if !next.Due("future", 7) {
		t.Fatal("clock skew suppressed a due task")
	}
}

func TestDeferredRetry(t *testing.T) {
	r := start(t)
	cmd := commandFixture(t, r.home, "fetch", `
count=0
if test -f attempts;then read count < attempts;fi
count=$((count+1))
echo "$count" > attempts
case "$count" in
1) echo 'HTTP 503';;
2) echo 'EAI_AGAIN';;
3) echo 'ETIMEDOUT';;
4) echo ok; exit 0;;
*) exit 9;;
esac
echo 'Retry-After: 1'
exit 1`)
	if r.Step("Fetch", []string{cmd}, 5, api.Options{Defer: true, Schedule: "fetch"}) || r.Status("Fetch") != "retry" || !r.Due("fetch", 7) {
		t.Fatal(r.steps)
	}
	if read(t, filepath.Join(r.home, "attempts")) != "3\n" {
		t.Fatal("final attempt not deferred")
	}
	r.Record("Other", "ok", "")
	r.SetGroup("Health")
	r.RetryLater()
	r.RetryLater()
	out := r.finish(t, 0)
	if strings.Count(out, "╭─ #01  Fetch") != 2 || r.steps["Fetch"]["attempts"] != 4 || r.steps["Fetch"]["group"] != "Checks" || len(r.numbers) != 2 || r.Due("fetch", 7) {
		t.Fatal(out, r.steps)
	}
	containsAll(t, out, "OK 2 · Failed 0")
}

func TestInterruptedFinalization(t *testing.T) {
	r := start(t)
	r.Begin("Checking")
	r.Record("queued", "retry", "final retry queued")
	if err := os.Mkdir(filepath.Join(r.dir, "history.json"), 0700); err != nil {
		t.Fatal(err)
	}
	r.cancel()
	out := r.finish(t, 130)
	containsAll(t, out, "Interrupted ·", "Checking · run cancelled before completion", "Local history · could not write history", "interrupted before the final retry")
	if strings.Contains(out, "maintain --history") || r.Status("queued") != "skipped" || r.summary["counts"].(map[string]int)["failed"] != 2 {
		t.Fatal(out, r.steps)
	}
}

func TestVerifiedProjectOnly(t *testing.T) {
	r := start(t)
	if !r.Step("AgentKit project 1", []string{"/bin/true"}, 3, api.Options{VerifyLater: true}) || r.Status("AgentKit project 1") != "" {
		t.Fatal(r.steps)
	}
	r.Record("AgentKit project 1", "failed", "integrity failed")
	if out := r.finish(t, 1); strings.Contains(out, "[OK]") {
		t.Fatal(out)
	}
}

func TestHistoryRetentionAndPrivacy(t *testing.T) {
	r := start(t)
	for i := range 12 {
		run := r.Run
		if i != 0 {
			var err error
			run, err = New(t.Context(), r.home, r.root, r.binary, r.dir, "auto")
			if err != nil {
				t.Fatal(err)
			}
			run.Start([]string{"Checks"}, true)
		}
		run.Record("example", "ok", "PRIVATE EXAMPLE", api.Fields{"counter": i})
		if run.Finish() != 0 {
			t.Fatal(i)
		}
	}
	path := filepath.Join(r.dir, "history.json")
	raw := read(t, path)
	var history []struct {
		Steps map[string]struct{ Counter int }
	}
	if err := json.Unmarshal([]byte(raw), &history); err != nil || len(history) != 10 || history[0].Steps["example"].Counter != 2 || strings.Contains(raw, "PRIVATE") {
		t.Fatal(err, raw)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal(st, err)
	}
}

func TestPackageProgressLog(t *testing.T) {
	r := start(t)
	data := "Get:1 source\nGet:1 source\n(Reading database ... 5%\r(Reading database ... 100%\r(Reading database ... 123 files and directories currently installed.)\r\nUnpacking demo ...\nW: repeat\nW: repeat\npassword=secret-value\n"
	if !r.Step("APT upgrade", []string{"/usr/bin/printf", "%s", data}, 5, api.Options{NoRetry: true}) {
		t.Fatal(r.details)
	}
	path := filepath.Join(r.dir, "logs", r.logs.ID, "1.log")
	live := r.finish(t, 0)
	saved := read(t, path)
	for _, text := range []string{live, saved} {
		if strings.Count(text, "Reading database") != 1 || strings.Count(text, "Get:1 source") != 1 || strings.Count(text, "W: repeat") != 2 || !strings.Contains(text, "Unpacking demo") || strings.ContainsAny(text, "\x1b\r") {
			t.Errorf("unstable output: %q", text)
		}
	}
	if !strings.Contains(saved, "password=[redacted]") || strings.Contains(saved, "secret-value") {
		t.Fatal("log redaction regressed")
	}
}
