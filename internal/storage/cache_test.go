package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSafeCacheSweep(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	home := t.TempDir()
	const dir = ".cache/google-chrome/Default/Cache/Cache_Data"
	place := func(name string) string {
		path := appFile(t, home, dir+"/"+name)
		old := time.Now().Add(-10 * 24 * time.Hour)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		return path
	}
	stale := place("0123456789abcdef_0")
	unrelated := place("settings.json")
	recent := appFile(t, home, dir+"/1111111111111111_0")
	hard := place("aaaaaaaaaaaaaaaa_2")
	if err := os.Link(hard, filepath.Join(home, "other")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(unrelated, filepath.Join(home, dir, "bbbbbbbbbbbbbbbb_0")); err != nil {
		t.Fatal(err)
	}
	busy := true
	scan := func() Item {
		rows := scanCaches(t.Context(), home, func(context.Context, ...string) bool { return !busy })
		if len(rows) != 1 {
			t.Fatal(rows)
		}
		return rows[0]
	}
	if item := scan(); item.Apply != nil {
		t.Fatal(item)
	}
	busy = false
	item := scan()
	if !item.Automatic || item.Apply == nil || item.Bytes <= 0 {
		t.Fatal(item)
	}
	busy = true
	if item.Apply() == nil {
		t.Fatal("cache swept after browser reopened")
	}
	busy = false
	if err := os.WriteFile(stale, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if item.Apply() == nil {
		t.Fatal("changed file reported as removed")
	}
	if _, err := os.Stat(stale); err != nil {
		t.Fatal(err)
	}
	place("0123456789abcdef_0")
	item = scan()
	if err := item.Apply(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale entry retained", err)
	}
	for _, path := range []string{recent, unrelated, hard, filepath.Join(home, dir, "bbbbbbbbbbbbbbbb_0")} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatal(err)
		}
	}
	place("0123456789abcdef_0")
	item = scan()
	appFile(t, home, ".config/mole/whitelist")
	if item.Apply() == nil || scan().Apply != nil {
		t.Fatal("whitelist ignored")
	}
}

func TestCacheDirectorySwap(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "a")
	original := appFile(t, home, "a/0123456789abcdef_0")
	cutoff := time.Now().Unix() + 60
	c, err := scanEntries(t.Context(), home, "a", cutoff)
	if err != nil || len(c.entries) != 1 {
		t.Fatal(err, c)
	}
	if err := os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+"-old", dir); err != nil {
		t.Fatal(err)
	}
	if c.sweep(t.Context(), home, cutoff) == nil {
		t.Fatal("followed replacement directory")
	}
	if _, err := os.Stat(original); err != nil {
		t.Fatal(err)
	}
	if _, err := openCacheDir(home, "../"); err == nil {
		t.Fatal("escaped home")
	}
}

func TestIdleVisibility(t *testing.T) {
	proc := t.TempDir()
	write := func(rel, text string) {
		if err := os.WriteFile(appFile(t, proc, rel), []byte(text+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	idle := func() bool { return idleIn(t.Context(), proc, "chrome") }
	write("1/comm", "sandbox")
	if idle() {
		t.Fatal("restricted namespace")
	}
	write("1/comm", "systemd")
	write("2/comm", "editor")
	if !idle() {
		t.Fatal("idle app rejected")
	}
	write("2/comm", "Chrome")
	if idle() {
		t.Fatal("running app missed")
	}
	write("2/comm", "electron39")
	if idle() {
		t.Fatal("electron host missed")
	}
	write("2/comm", "renderer")
	if err := os.Symlink("/opt/google/chrome", filepath.Join(proc, "2/exe")); err != nil {
		t.Fatal(err)
	}
	if idle() {
		t.Fatal("exe missed")
	}
}
