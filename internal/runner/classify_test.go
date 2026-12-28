package runner

import (
	"slices"
	"strings"
	"testing"

	"github.com/biendo27/linux_maintain/internal/api"
)

func TestAppRequiresVerifiedInstallation(t *testing.T) {
	for _, tc := range []struct{ end, status, reason string }{
		{"", "notice", "unknown_result"},
		{"Verified installation: 1.0.0", "notice", "unknown_result"},
		{"Verified installation: 1.0.1", "ok", "upgraded"},
		{"Skipped (package held)\nNo eligible installation", "skipped", "held"},
		{"Skipped (app running or package state changed)", "notice", "state_changed"},
		{"Skipped (unrecognized installation)", "skipped", "unknown_install"},
		{"Skipped (no matching .deb with upstream SHA-256)", "skipped", "no_digest"},
		{"Skipped (APT would change other packages or skip upgrade)", "skipped", "apt_plan"},
		{"Skipped (unsupported Discord architecture)", "skipped", "unsupported_arch"},
		{"Skipped (app running or process visibility limited)", "notice", "in_use"},
		{"Skipped (automatic app closing disabled)", "notice", "in_use"},
		{"Skipped (app did not close)", "notice", "in_use"},
		{"Skipped (Ollama in use)", "notice", "in_use"},
		{"Skipped (Vicinae app running or process visibility limited)", "notice", "in_use"},
		{"Skipped (installation or service state changed)", "notice", "state_changed"},
		{"Check only (official Discord .deb available)", "notice", "check_only"},
		{"Check only (matching bundle and SHA-256 published)", "notice", "check_only"},
	} {
		status, _, m := appResult("Update available: 1.0.0 → 1.0.1\n" + tc.end)
		if status != tc.status || m["reason"] != tc.reason {
			t.Errorf("%q: %s %v", tc.end, status, m)
		}
	}
}

func TestManualAndCheckOnly(t *testing.T) {
	r := start(t)
	for _, tc := range []struct{ name, result, reason string }{
		{"discord", "Manual update via https://discord.com/download", "manual_update"},
		{"orca-ide", "Check only (matching .deb and SHA-256 published)", "check_only"},
		{"openscreen", "Skipped (app running)", "in_use"},
	} {
		name := "App · " + tc.name
		if tc.name == "orca-ide" {
			r.Label(name, "Orca IDE")
		}
		cmd := []string{"/usr/bin/printf", "Update available: 1.0.0 → 1.0.1\n%s\n", tc.result}
		if r.Step(name, cmd, 5, api.Options{Hidden: true, Classify: true}) || r.Status(name) != "notice" || r.steps[name]["reason"] != tc.reason || len(r.dates) != 0 {
			t.Fatal(r.steps, r.dates)
		}
	}
	out := r.finish(t, 0)
	containsAll(t, out, "Manual updates (1)", "Needs attention (2)", "installation needs sudo", "Orca IDE · 1.0.0 → 1.0.1 available")
	if strings.Count(out, "https://discord.com/download") != 1 || strings.Contains(r.history(t), "https://") {
		t.Fatal(out)
	}
}

func TestFailureReasons(t *testing.T) {
	for _, tc := range []struct {
		code         int
		tail, reason string
	}{
		{124, "", "timeout"}, {127, "", "launch"}, {126, "", "launch"}, {130, "", "interrupted"},
		{1, "sudo: a password is required", "sudo_required"}, {1, "permission denied", "permission"},
		{1, "no space left", "disk_full"}, {1, "could not get lock", "package_lock"},
		{1, "SHA-256 mismatch", "checksum"}, {1, "authentication failed", "auth"},
		{1, "EAI_AGAIN", "network"}, {1, "HTTP 429", "rate_limit"}, {1, "certificate verify failed", "certificate"},
		{2, "ordinary failure", "command_failed"},
	} {
		_, m := failure("Task", tc.code, tc.tail, 10)
		if m["reason"] != tc.reason {
			t.Errorf("%v: %v", tc, m)
		}
	}
}

func TestPrivateFailureHistory(t *testing.T) {
	r := start(t)
	r.Step("Weekly maintenance", []string{"/bin/sh", "-c", `echo 'Snap retention: failed (exit 1) · invalid flag'
echo 'uv cache prune: failed (exit 2)';exit 1`}, 5)
	r.Step("App · orca-ide", []string{"/bin/sh", "-c", `echo "E: Internal Error, Pathname to install is not absolute 'PRIVATE.deb'"
echo 'orca-ide: apt-get failed (exit 100)';exit 1`}, 5)
	r.Label("AgentKit project 1", "AgentKit project 1 · /PRIVATE/repo")
	r.Record("AgentKit project 1", "skipped", "missing directory")
	r.Record("Reboot", "notice", "requested by system")
	r.Summary("versions", map[string][2]string{"AgentKit": {"3.5.0-beta.9", "3.5.0-beta.17"}})
	r.Step("Codex agent models", []string{"/usr/bin/printf", "Codex agents verified: 51, upgraded: 8\n"}, 5)
	_, summary, _ := strings.Cut(r.finish(t, 1), "Maintain · Summary")
	containsAll(t, summary, "Snap retention", "uv cache prune", "apt-get exited 100", "missing directory", "requested by system", "3.5.0-beta.9 → 3.5.0-beta.17", "51 verified", "8 upgraded")
	raw := r.history(t)
	if strings.Contains(raw, "PRIVATE") || strings.Contains(raw, "invalid flag") {
		t.Fatal(raw)
	}
	app := r.steps["App · orca-ide"]
	if app["tool_exit"] != 100 || app["reason"] != "apt_local_path" || app["seconds"] == nil || !slices.Equal(r.steps["Weekly maintenance"]["components"].([]string), []string{"Snap retention", "uv cache prune"}) {
		t.Fatal(r.steps)
	}
}

func TestSummaryDoesNotDuplicateChanges(t *testing.T) {
	r := start(t)
	r.Label("App · orca-ide", "Orca IDE")
	r.Record("App · orca-ide", "ok", "", api.Fields{"reason": "upgraded", "before": "1.4.315", "available": "1.4.316"})
	r.Summary("deb_updates", map[string][2]string{"orca-ide": {"1.4.315", "1.4.316"}})
	r.Step("Global packages · npm", []string{"/usr/bin/printf", "changed 10 packages in 906ms"}, 5)
	r.Record("AgentKit registry", "ok", "", api.Fields{"registered": 2})
	r.Record("AgentKit project 1", "ok", "")
	r.Record("AgentKit project 2", "failed", "integrity failed")
	r.Record("AgentKit telemetry", "ok", "disabled")
	_, summary, _ := strings.Cut(r.finish(t, 1), "Maintain · Summary")
	if strings.Count(summary, "1.4.315 → 1.4.316") != 1 {
		t.Fatal(summary)
	}
	containsAll(t, summary, "#01  Orca IDE", "#02  npm global packages · 10 changed", "#05  AgentKit project 2 · integrity failed", "1/2 projects verified · telemetry disabled")
}
