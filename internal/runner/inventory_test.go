package runner

import (
	"strings"
	"testing"
)

func TestMiseVersionsByChannel(t *testing.T) {
	r := start(t)
	commandFixture(t, r.home, "mise", `
[ "$MISE_TELEMETRY" = 0 ]
if [ "$1" = upgrade ];then : > changed;exit 0;fi
[ "$*" = "ls --global --json" ]
[ "$MISE_OFFLINE" = 1 ]
[ "$MISE_AUTO_INSTALL" = 0 ]
if [ -e changed ];then sdk=8.0.428; node=26.15.1; codex=0.179.0; go=1.27.5
else sdk=8.0.427; node=26.15.0; codex=0.178.0; go=1.27.4;fi
/bin/cat <<EOF
{"node":[{"version":"$node","installed":true,"install_path":"/PRIVATE/path"}],
"npm:@openai/codex":[{"version":"$codex","installed":true}],
"go":[{"version":"$go","installed":true}],
"dotnet":[{"requested_version":"9","version":"9.0.321","installed":true},
{"requested_version":"8","version":"$sdk","installed":true}]}
EOF`)
	if !r.Step("mise tools", []string{"mise", "upgrade"}, 5) {
		t.Fatal(r.details)
	}
	r.Summary("versions", map[string][2]string{
		"Node": {"26.15.0", "26.15.1"}, "Codex CLI": {"0.178.0", "0.179.0"},
		".NET": {"8.0.427,9.0.321", "8.0.428,9.0.321"}, "Other": {"1.27.4", "1.27.5"},
	})
	task, summary, _ := strings.Cut(r.finish(t, 0), "Maintain · Summary")
	for _, change := range []string{"node · 26.15.0 → 26.15.1", "dotnet · 8.0.427 → 8.0.428", "npm:@openai/codex · 0.178.0 → 0.179.0", "go · 1.27.4 → 1.27.5"} {
		containsAll(t, task, "│  "+change)
		containsAll(t, summary, "#01  mise · "+change)
	}
	containsAll(t, summary, "Other · 1.27.4 → 1.27.5")
	if strings.Contains(summary, "9.0.321") || strings.Count(summary, "0.178.0 → 0.179.0") != 1 || strings.Count(summary, "26.15.0 → 26.15.1") != 1 || strings.Contains(r.history(t), "PRIVATE") || len(r.summary["mise"].(miseReport).Changes) != 4 {
		t.Fatal(summary)
	}
}

func TestMisePartialUpgradeDuringRetry(t *testing.T) {
	r := start(t)
	commandFixture(t, r.home, "mise", `
if [ "$1" = ls ];then
 if [ -f changed ];then
 echo '{"go":[{"version":"1.27","installed":true}],"uv":[{"version":"0.14","installed":true}]}'
 else
 echo '{"go":[{"version":"1.26","installed":true}],"uv":[{"version":"0.13","installed":true}]}'
 fi
 exit 0
fi
if [ -f changed ];then echo 'Permission denied';exit 1;fi
: > changed
echo '  go   1.26 → 1.27'
echo 'Temporary failure in name resolution'
echo 'Retry-After: 1'
exit 1`)
	if r.Step("mise tools", []string{"mise", "upgrade"}, 5) {
		t.Fatal(r.steps)
	}
	task, summary, _ := strings.Cut(r.finish(t, 1), "Maintain · Summary")
	if strings.Count(task, "1.26 → 1.27") != 1 || r.steps["mise tools"]["attempts"] != 2 {
		t.Fatal(task, r.steps)
	}
	containsAll(t, task, "│  uv · 0.13 → 0.14")
	containsAll(t, summary, "mise · go · 1.26 → 1.27", "mise · uv · 0.13 → 0.14", "Failed 1")
}

func TestUnverifiedMise(t *testing.T) {
	for _, raw := range []string{"not json", "null", `{"node":[]}`, `{"node":[{"installed":true}]}`, `{"node":[{"installed":false},{"installed":false}]}`} {
		if parseMise(raw) != nil {
			t.Error(raw)
		}
	}
	r := start(t)
	commandFixture(t, r.home, "mise", "echo 'not json'")
	r.Step("mise tools", []string{"/bin/true"}, 5)
	out := r.finish(t, 0)
	if strings.Contains(out, "unchanged") {
		t.Fatal(out)
	}
	containsAll(t, out, "│  Could not verify all mise versions", "mise · could not verify all versions")
}

func TestUncheckedMise(t *testing.T) {
	r := start(t)
	commandFixture(t, r.home, "mise", `echo '{"go":[{"version":"1.27","installed":true}]}'`)
	r.Step("mise tools", []string{"/usr/bin/printf", "mise WARN Could not check 1 tool for updates"}, 5)
	out := r.finish(t, 0)
	if strings.Contains(out, "Changes\n") {
		t.Fatal(out)
	}
	containsAll(t, out, "│  1 installed version unchanged", "mise · could not check 1 tool for updates")
}

func TestNPMChanges(t *testing.T) {
	r := start(t)
	commandFixture(t, r.home, "npm", `
[ "$*" = "ls --global --depth=0 --json --offline" ]
[ "$npm_config_update_notifier" = false ]
[ "$npm_config_logs_max" = 0 ]
if test -e changed;then
 echo '{"dependencies":{"@org/tool":{"version":"1.2.0"},"new":{"version":"3.0.0"}}}'
else
 echo '{"dependencies":{"@org/tool":{"version":"1.2.0-beta.1","resolved":"file:///PRIVATE/test"},"old":{"version":"2.0.0"}}}'
fi`)
	r.Step("Global packages · npm", []string{"/bin/sh", "-c", " : > changed;echo 'added 1 package, removed 1 package, changed 1 package'"}, 5)
	out := r.finish(t, 0)
	containsAll(t, out, "@org/tool · 1.2.0-beta.1 → 1.2.0", "new · not installed → 3.0.0", "old · 2.0.0 → removed", "npm global packages · 1 added, 1 removed, 1 changed")
	if strings.Contains(r.history(t), "PRIVATE") || r.steps["Global packages · npm"]["changed"] != true {
		t.Fatal(r.steps)
	}
}

func TestInvalidNPM(t *testing.T) {
	for _, raw := range []string{"{}", "null", `{"dependencies":{"bad":{}}}`, `{"dependencies":{"foo":{"version":"/home/test"}}}`, `{"dependencies":{"../bad":{"version":"1.0.0"}}}`, `{"dependencies":{"npm_1234567890123456":{"version":"1.0.0"}}}`, `{"dependencies":{},"problems":["missing"]}`} {
		if parseNPM(raw) != nil {
			t.Error(raw)
		}
	}
	if got := parseNPM(`{"name":"lib"}`); got == nil || len(got) != 0 {
		t.Fatal(got)
	}
}
