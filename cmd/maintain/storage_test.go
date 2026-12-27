package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/biendo27/linux_maintain/internal/state"
	"github.com/biendo27/linux_maintain/internal/storage"
)

func TestStorageSelection(t *testing.T) {
	var called []int
	var options []storage.Item
	for id := 1; id <= 3; id++ {
		options = append(options, storage.Item{Label: "candidate", Bytes: 1024, Apply: func() error { called = append(called, id); return nil }})
	}
	for _, input := range []string{"", "0", "-1", "2-3", "1,4", "1,,2", "1,1", "*", "all", "yes", "1,", "1;2", "01"} {
		if items, _ := chooseStorage(input, options); len(items) > 0 {
			t.Fatal(input, items)
		}
	}
	for _, answer := range []string{"", "y", "no", "yes please", "yes"} {
		lines := []string{"3, 1", answer}
		choice := promptStorage(options, func() string { v := lines[0]; lines = lines[1:]; return v })
		storage.Execute(t.Context(), choice, func(string) {})
		if answer != "yes" && len(called) != 0 {
			t.Fatal(answer, called)
		}
	}
	if !slices.Equal(called, []int{3, 1}) {
		t.Fatal(called)
	}
}

func TestStoragePreviewAndHistory(t *testing.T) {
	f := setup(t)
	tool := filepath.Join(f.home, ".cache", "codex-runtimes")
	if err := os.MkdirAll(tool, 0700); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(tool, "PRIVATE")
	if err := os.WriteFile(data, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	preview := f.invoke(t, 0, "--clean", "--dry-run")
	if !strings.Contains(preview, "Codex runtimes") || strings.Contains(preview, "PRIVATE") {
		t.Fatal(preview)
	}
	if _, err := os.Stat(f.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	f.invoke(t, 0, "--clean", "-y")
	prev, err := state.Storage(f.dir)
	if err != nil || prev["codex-runtimes"] <= 0 || read(t, data) != "untouched" {
		t.Fatal(prev, err)
	}
	history := f.invoke(t, 0, "--history", "1")
	for _, want := range []string{"Storage review", "Codex runtimes", "MiB planned", "free space change overall"} {
		if !strings.Contains(history, want) {
			t.Error(want, history)
		}
	}
	if strings.Contains(history, "PRIVATE") {
		t.Fatal("filename leaked")
	}
	path := filepath.Join(f.dir, "storage.json")
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	out := f.invoke(t, 0, "--clean")
	if !strings.Contains(out, "previous measurements unavailable") || read(t, path) != "invalid" {
		t.Fatal(out)
	}
}
