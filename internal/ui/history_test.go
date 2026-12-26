package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func sampleHistory(t *testing.T) (string, string) {
	t.Helper()
	state := t.TempDir()
	token := strings.Repeat("a", 32)
	folder := filepath.Join(state, "logs", token)
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(state, "history.json"), fmt.Sprintf(`[
 {"started":"Earlier","steps":{"AgentKit CLI":{"status":"ok"},"APT update":{"status":"ok"}},"versions":{"AgentKit":["1","2"]}},
 {"started":"Latest","log_id":"%s","steps":{
 "Check":{"status":"ok","number":2,"group":"Health"},
 "Flatpak":{"status":"ok","number":1,"changed":true,"group":"Apps"}
 }}]`, token))
	write(t, filepath.Join(folder, "1.result"), "Upgraded")
	write(t, filepath.Join(folder, "1.log"), "Verified\x1b[2J\nUpdating… ▍ 2%\n"+strings.Repeat("long line\n", 30)+"Finished")
	write(t, filepath.Join(folder, "2.log"), "Updating… 50%\n")
	return state, folder
}

func report(t *testing.T, state string, index, want int) string {
	t.Helper()
	dir, err := os.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	var out strings.Builder
	if got := history(dir, index, &out, &out, false); got != want {
		t.Fatalf("code %d, want %d: %s", got, want, out.String())
	}
	return out.String()
}

func TestHistory(t *testing.T) {
	state, _ := sampleHistory(t)
	text := report(t, state, 0, 0)
	for _, word := range []string{"Latest", "Earlier", "#1 changed  Flatpak · Upgraded", "Finished", "Updating… 50%", "Step output"} {
		if !strings.Contains(text, word) {
			t.Errorf("missing %s: %s", word, text)
		}
	}
	if strings.Index(text, "Latest") > strings.Index(text, "Earlier") || strings.ContainsAny(text, "\x1b") || strings.Contains(text, "2%") {
		t.Fatal(text)
	}
	if strings.Contains(report(t, state, 1, 0), "Earlier") {
		t.Fatal("extra run")
	}
	old := report(t, state, 2, 0)
	for _, word := range []string{"Developer tools", "#1 ok  AgentKit CLI", "1 → 2", "History only", "#2 ok  APT update"} {
		if !strings.Contains(old, word) {
			t.Error(old)
		}
	}
	report(t, state, 3, 2)
	for _, invalid := range []string{"{", "null", "{}"} {
		write(t, filepath.Join(state, "history.json"), invalid)
		report(t, state, 0, 1)
	}
	empty := t.TempDir()
	report(t, empty, 0, 0)
	if _, err := os.Stat(filepath.Join(empty, "history.json")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestReviewHistoryWithoutLogs(t *testing.T) {
	state, folder := sampleHistory(t)
	write(t, filepath.Join(state, "history.json"), fmt.Sprintf(`[{"log_id":"%s","steps":{
	"Firmware":{"status":"notice","number":3,"devices_with_updates":2},
	"APT review":{"status":"ok","number":4,"autoremove_candidates":0,"obsolete":5},
	"Monthly inventory":{"status":"ok","number":5}
	}}]`, filepath.Base(folder)))
	out := report(t, state, 1, 0)
	for _, want := range []string{"2 devices with firmware updates", "0 autoremove candidates", "5 without a current source", "Storage", "Monthly inventory"} {
		if !strings.Contains(out, want) {
			t.Error(want, out)
		}
	}
	write(t, filepath.Join(folder, "4.result"), "0 autoremove candidates · 5 without a current source")
	if got := report(t, state, 1, 0); strings.Count(got, "5 without a current source") != 1 {
		t.Fatal(got)
	}
}

func TestHistoryUntrustedPaths(t *testing.T) {
	for _, part := range []string{"1.log", "1.result", "folder", "logs", "history.json"} {
		t.Run(part, func(t *testing.T) {
			state, folder := sampleHistory(t)
			target := filepath.Join(folder, part)
			switch part {
			case "folder":
				target = folder
			case "logs", "history.json":
				target = filepath.Join(state, part)
			}
			write(t, filepath.Join(folder, "1.log"), "Private")
			write(t, filepath.Join(folder, "1.result"), "Private")
			if part == "1.log" {
				write(t, filepath.Join(folder, "1.result"), "")
			}
			if part == "1.result" {
				write(t, filepath.Join(folder, "1.log"), "")
			}
			if err := os.Rename(target, target+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target+".old", target); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(report(t, state, 0, 0), "Private") {
				t.Fatal("followed symlink")
			}
		})
	}
	state, _ := sampleHistory(t)
	write(t, filepath.Join(state, "1.log"), "Private")
	write(t, filepath.Join(state, "history.json"), `[{"steps":{"A":{}},"log_id":".."}]`)
	if strings.Contains(report(t, state, 1, 0), "Private") {
		t.Fatal("followed traversal")
	}
}
