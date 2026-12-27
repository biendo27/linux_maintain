package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReportSelectionAndCancellation(t *testing.T) {
	var p Report
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	skipped := func() error { return errors.New("busy") }
	p.add([]Item{
		{Label: "optional", Bytes: 42, Apply: skipped},
		{Label: "profile", Key: "profile-demo", Bytes: 90000},
		{Label: "app", Key: "dup-demo"},
		{Label: "cache", Bytes: 12, Automatic: true, Apply: func() error { cancel(); return nil }},
	})
	if p.Estimate() != 54 || p.Duplicates != 1 || p.Profiles != 1 || len(p.Choices) != 1 || len(p.Auto) != 1 {
		t.Fatal(p)
	}
	preview := strings.Join(p.Lines(), "\n")
	if !strings.Contains(preview, "54 B") || !strings.Contains(preview, "1.") || !strings.Contains(preview, "optional") {
		t.Fatal(preview)
	}
	got, failed := Execute(ctx, append(p.Auto, p.Choices...), func(string) {})
	if got != 1 || failed != 0 {
		t.Fatal(got, failed)
	}
	got, failed = Execute(t.Context(), append(p.Observed, p.Choices...), func(string) {})
	if got != 0 || failed != 1 {
		t.Fatal(got, failed)
	}
}

func TestUsageAndGrowth(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct {
		old, now int64
		want     bool
	}{
		{0, 511, false}, {512, 1024, true}, {5000, 7000, false}, {5000, 7100, true}, {300, 100, false},
	} {
		if growing(tc.old*mib, tc.now*mib) != tc.want {
			t.Fatal(tc)
		}
	}
	home := t.TempDir()
	f := appFile(t, home, "data/first")
	if err := os.Link(f, filepath.Join(home, "data", "second")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(home), filepath.Join(home, "data", "loop")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(home), filepath.Join(home, "linked")); err != nil {
		t.Fatal(err)
	}
	n, err := treeSize(t.Context(), f)
	if err != nil || n <= 0 {
		t.Fatal(err, n)
	}
	rows, current, alerts := observe(t.Context(), home, nil, []location{{"test", "Cache", "data"}, {"link", "Linked", "linked"}})
	if len(rows) != 1 || current["test"] != n || alerts != 0 || rows[0].Apply != nil {
		t.Fatal(rows, current)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := treeSize(ctx, home); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	appFile(t, home, "archives/test.deb")
	appFile(t, home, "archives/partial/test.deb")
	appFile(t, home, "archives/lock")
	if got, err := archiveSize(t.Context(), filepath.Join(home, "archives")); got != n || err != nil {
		t.Fatal(got, err)
	}
}

func TestAubeCountsVersionsNotCopies(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"@openai+codex@0.1.1-aaa", "@openai+codex@0.1.1-bbb", "@openai+codex@0.1.2-ccc", "unknown@0.1.1-ccc"} {
		appFile(t, home, "virtual-store/"+name+"/file")
	}
	if got := toolVersions(home); got != "codex × 2" {
		t.Fatal(got)
	}
}
