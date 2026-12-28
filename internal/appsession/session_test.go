package appsession

import (
	"os"
	"testing"
)

func TestSessionMainExecutable(t *testing.T) {
	t.Setenv("HOME", "/home/test")
	for _, tc := range []struct {
		name, root, path string
		main             bool
	}{
		{"discord", "/usr/share/discord", "/usr/share/discord/Discord", true},
		{"discord", "/usr/share/discord", "/home/test/.config/discord/app-1.0.177/Discord", true},
		{"discord", "/usr/share/discord", "/home/test/.config/discord/app-1.0.177/DiscordCanary", false},
		{"discord", "/usr/share/discord", "/home/test/.config/discord/app-dev/Discord", false},
		{"discord", "/usr/share/discord", "/home/other/.config/discord/app-1.0.177/Discord", false},
		{"openscreen", "/opt/Openscreen", "/opt/Openscreen/openscreen", true},
		{"orca-ide", "/opt/Orca", "/opt/Orca/bin/orca-ide", false},
		{"orca-ide", "/opt/Orca", "/opt/Other/orca-ide", false},
		{"antigravity", "/opt/antigravity", "/opt/antigravity/agy", false},
	} {
		target := Target{Name: tc.name, Root: tc.root}
		if got := target.mainExecutable(tc.path); got != tc.main {
			t.Errorf("%s main=%v", tc.path, got)
		}
	}
}

func TestSessionRecognizesParent(t *testing.T) {
	if pid := os.Getppid(); pid > 1 && !isAncestor(pid) {
		t.Fatal("hosting process not protected")
	}
}
