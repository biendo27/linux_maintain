package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/biendo27/linux_maintain/internal/api"
)

type appProbe struct {
	api.Run
	output map[string]string
}

func (p appProbe) Probe(cmd []string, _ int, _ ...string) (string, bool) {
	val, ok := p.output[strings.Join(cmd, " ")]
	return val, ok
}

func appFile(t *testing.T, root, rel string) string {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAppDuplicates(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	inv := appPackages(appProbe{output: map[string]string{
		`dpkg-query -W -f ${Package}\t${db:Status-Status}\t${Version}\n`: "code\tinstalled\t1\nfirefox\tinstalled\t1:1snap1-0ubuntu2\nvlc\tconfig-files\t3\nollama\tinstalled\t1\ncore22\tinstalled\t1",
		"snap list": "Name Version Rev Tracking Publisher Notes\ncode 1 2 stable vendor classic\nfirefox 1 2 stable vendor -\ncore22 1 2 stable vendor base",
		"flatpak list --app --columns=application": "com.visualstudio.code\ncom.visualstudio.code\norg.videolan.VLC",
	}})
	appFile(t, root, "usr/bin/ollama")
	appFile(t, home, ".local/bin/ollama")
	appFile(t, root, "usr/local/bin/code")
	appFile(t, home, ".local/bin/core22")
	linked := appFile(t, root, "usr/bin/firefox")
	if err := os.Symlink(linked, filepath.Join(home, ".local/bin/firefox")); err != nil {
		t.Fatal(err)
	}
	items := inv.items(t.Context(), home, root)
	if len(items) != 2 || items[0].Key != "dup-code" || !strings.Contains(items[0].Detail, "APT, Snap, Flatpak, binary") || items[1].Key != "dup-ollama" {
		t.Fatal(items)
	}
	for _, item := range items {
		if item.Apply != nil || item.Bytes != 0 {
			t.Fatal(item)
		}
	}
}

func TestAppProfiles(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	for _, path := range []string{"snap/code", "snap/old", "snap/bad\nname", ".var/app/org.example.Old", ".var/app/org.example.New", ".config/Postman", ".config/Code", ".config/discord"} {
		appFile(t, home, path+"/data")
	}
	appFile(t, root, "opt/Postman/Postman")
	if err := os.Symlink(filepath.Join(home, "snap/old"), filepath.Join(home, "snap/link")); err != nil {
		t.Fatal(err)
	}
	inv := appInventory{map[string]bool{}, map[string]bool{"code": true}, map[string]bool{"org.example.New": true}}
	items := inv.items(t.Context(), home, root)
	want := []string{"profile-Flatpak-org.example.Old", "profile-Snap-old", "profile-native-discord"}
	if len(items) != len(want) {
		t.Fatal(items)
	}
	for i, item := range items {
		if item.Apply != nil || item.Bytes <= 0 || item.Key != want[i] {
			t.Fatal(item)
		}
	}
	if items := appPackages(appProbe{}).items(t.Context(), home, root); len(items) != 0 {
		t.Fatal(items)
	}
}

func TestAppPartialInventory(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	appFile(t, home, "snap/old/data")
	appFile(t, home, ".var/app/org.example.Old/data")
	appFile(t, home, ".config/Postman/data")
	inv := appPackages(appProbe{output: map[string]string{
		`dpkg-query -W -f ${Package}\t${db:Status-Status}\t${Version}\n`: "unrelated\tinstalled\t1",
		"snap list": "malformed",
		"flatpak list --app --columns=application": "truncated",
	}})
	items := inv.items(t.Context(), home, root)
	if len(items) != 1 || items[0].Key != "profile-native-postman" || !strings.Contains(items[0].Detail, "incomplete") {
		t.Fatal(items)
	}
}
