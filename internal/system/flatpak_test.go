//go:build linux && cgo

package system

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise both symbol choices and the GPtrArray layout in a fresh process.
// No Flatpak installation or system library is accessed.
func TestFlatpakLibrary(t *testing.T) {
	if scope := os.Getenv("MAINTAIN_FLATPAK_TEST_SCOPE"); scope != "" {
		if err := Maintenance(t.Context(), []string{scope}); err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("a C compiler is needed to build the fixture")
	}
	source := `
typedef struct { void **pdata; unsigned int len; } Array;
static Array user = {0, 3}, system_refs = {0, 5};
void *flatpak_installation_new_user(void *a, void *b) { return &user; }
void *flatpak_installation_new_system(void *a, void *b) { return &system_refs; }
Array *flatpak_installation_list_unused_refs(void *p, const char *arch, void *cancel, void *error) {
    return (arch || cancel || error) ? 0 : p;
}

void g_ptr_array_unref(void *p) {}
void g_object_unref(void *p) {}
`
	build := exec.CommandContext(t.Context(), cc, "-shared", "-fPIC", "-x", "c", "-", "-o", filepath.Join(dir, "libflatpak.so.0"))
	build.Stdin = strings.NewReader(source)
	build.Dir = dir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile fixture: %v %s", err, output)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for scope, want := range map[string]string{"flatpak-user": "3", "flatpak-system": "5"} {
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestFlatpakLibrary$")
		cmd.Env = append(os.Environ(), "HOME="+dir, "LD_LIBRARY_PATH="+dir, "MAINTAIN_FLATPAK_TEST_SCOPE="+scope, "GORACE=atexit_sleep_ms=0")
		output, err := cmd.CombinedOutput()
		if err != nil || !strings.HasPrefix(string(output), want+"\n") {
			t.Fatalf("%s: %v %s", scope, err, output)
		}
	}
}
