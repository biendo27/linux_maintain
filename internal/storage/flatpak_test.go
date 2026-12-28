//go:build linux && cgo

package storage

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/biendo27/linux_maintain/internal/api"
)

type flatpakRun struct {
	api.Run
	home string
	ctx  context.Context
}

func (r flatpakRun) Home() string             { return r.home }
func (r flatpakRun) Context() context.Context { return r.ctx }

func TestFlatpakObjects(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("FLATPAK_USER_DIR", "")
	if !haveOstree() {
		t.Skip("requires libostree with repository locks")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := flatpakRun{home: t.TempDir(), ctx: ctx}
	base := filepath.Join(r.home, ".local/share/flatpak")
	repo := filepath.Join(base, "repo")
	for _, dir := range []string{"objects/ab", "refs/heads", "refs/remotes", "refs/mirrors", "tmp/cache", "state", "extensions"} {
		if err := os.MkdirAll(filepath.Join(repo, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	object := filepath.Join(repo, "objects/ab", strings.Repeat("c", 62)+".file")
	for path, content := range map[string]string{
		filepath.Join(repo, "config"): "[core]\nrepo_version=1\nmode=bare-user-only\n",
		filepath.Join(repo, ".lock"):  "",
		object:                        "test-data",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// A real, reachable empty OSTree commit. Its GVariant contains a tree
	// checksum, directory metadata checksum and six variable field offsets.
	store := func(kind string, data []byte) [32]byte {
		hash := sha256.Sum256(data)
		name := fmt.Sprintf("%x", hash)
		path := filepath.Join(repo, "objects", name[:2], name[2:]+"."+kind)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return hash
	}
	tree := store("dirtree", []byte{0})
	meta := store("dirmeta", append(make([]byte, 10), 0x41, 0xed))
	data := append(make([]byte, 16), tree[:]...)
	data = append(data, meta[:]...)
	commit := store("commit", append(data, 48, 2, 1, 0, 0, 0))
	if err := os.WriteFile(filepath.Join(repo, "refs/heads/appstream"), []byte(fmt.Sprintf("%x\n", commit)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLATPAK_USER_DIR", filepath.Join(r.home, "other"))
	if report := flatpakItems(r); len(report) != 1 || report[0].Apply != nil {
		t.Fatal(report)
	}
	t.Setenv("FLATPAK_USER_DIR", "")
	items := flatpakItems(r)
	if len(items) != 1 || items[0].Apply == nil || items[0].Bytes != 9 {
		t.Fatalf("unexpected preview %+v", items)
	}
	if _, err := os.Lstat(filepath.Join(base, "repo-lock")); !os.IsNotExist(err) {
		t.Fatal("preview created Flatpak lock")
	}
	apply := items[0].Apply
	var report Report
	report.addVerified(items, true)
	if len(report.Auto) != 1 || report.Auto[0].Key != "flatpak-objects" || len(report.Choices) != 0 {
		t.Fatal(report)
	}
	for _, dir := range []string{"app", "runtime", ".removed", "repo/deltas"} {
		target := filepath.Join(base, dir)
		if err := os.Symlink(t.TempDir(), target); err != nil {
			t.Fatal(err)
		}
		if apply() == nil || flatpakItems(r)[0].Apply != nil {
			t.Fatal("accepted redirected installation", dir)
		}
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
	}
	redirect := filepath.Join(repo, "objects/ff")
	if err := os.Symlink(t.TempDir(), redirect); err != nil {
		t.Fatal(err)
	}
	if apply() == nil {
		t.Fatal("accepted symlinked object directory")
	}
	if err := os.Remove(redirect); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(object), strings.Repeat("d", 62)+".file")
	if err := os.Rename(object, other); err != nil {
		t.Fatal(err)
	}
	if apply() == nil {
		t.Fatal("accepted changed objects with same count and size")
	}
	if err := os.Rename(other, object); err != nil {
		t.Fatal(err)
	}
	lock, ok := lockFlatpak(base)
	if !ok {
		t.Fatal("cannot lock fixture")
	}
	if apply() == nil {
		t.Fatal("accepted busy repository")
	}
	lock.Close()
	active := filepath.Join(base, "app/test")
	if err := os.MkdirAll(active, 0700); err != nil {
		t.Fatal(err)
	}
	if apply() == nil || flatpakItems(r)[0].Apply != nil {
		t.Fatal("accepted deployments")
	}
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	cancel()
	if apply() == nil {
		t.Fatal("ignored cancellation")
	}
	r.ctx = t.Context()
	if err := flatpakItems(r)[0].Apply(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(object); !os.IsNotExist(err) {
		t.Fatal("orphan remains")
	}
	remaining := flatpakItems(r)
	if len(remaining) != 1 || remaining[0].Bytes != 0 || remaining[0].Apply != nil {
		t.Fatalf("reachable commit not preserved: %+v", remaining)
	}
}
