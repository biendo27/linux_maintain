package antigravity

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fixtureRelease struct {
	info      manifest
	archive   []byte
	downloads int
}

func packageCLI(t *testing.T, script string) *fixtureRelease {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	bundle := tar.NewWriter(gz)
	hdr := tar.Header{Name: "antigravity", Typeflag: tar.TypeReg, Size: int64(len(script))}
	if script == "link" {
		hdr.Typeflag = tar.TypeSymlink
		hdr.Linkname = "../other"
		hdr.Size = 0
	}
	must(t, bundle.WriteHeader(&hdr))
	if hdr.Size > 0 {
		_, err := io.WriteString(bundle, script)
		must(t, err)
	}
	must(t, bundle.Close())
	must(t, gz.Close())
	return &fixtureRelease{info: manifest{Version: "1.1.0", URL: storageURL + "1.1.0/linux-x64/cli_linux_x64.tar.gz", SHA512: fmt.Sprintf("%X", sha512.Sum512(b.Bytes()))}, archive: b.Bytes()}
}

func (f *fixtureRelease) get(ctx context.Context, address string, seconds int, w io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch {
	case address == manifestURL && seconds == 30:
		return json.NewEncoder(w).Encode(map[string]string{"url": f.info.URL, "version": f.info.Version, "sha512": f.info.SHA512})
	case address == f.info.URL && seconds == 420:
		f.downloads++
		_, err := w.Write(f.archive)
		return err
	default:
		return errors.New("unexpected release request")
	}
}

func TestActivate(t *testing.T) {
	home, launcher, target := profile(t)
	ctx := t.Context()
	f := packageCLI(t, strings.ReplaceAll(releaseScript, "VERSION", "1.1.0"))
	changed, err := activate(ctx, home, f.get)
	must(t, err)
	if !changed {
		t.Fatal("missed upgrade")
	}
	if v, err := probe(ctx, launcher, home, "hub"); err != nil || v != "hub 1.1.0" {
		t.Fatal(v, err)
	}
	if st, err := os.Lstat(target); err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0755 {
		t.Fatal(st, err)
	}
	for _, v := range []string{"1.1.0", "1.9.0"} {
		installRelease(t, target, v, releaseScript)
		changed, err = activate(ctx, home, f.get)
		must(t, err)
		if changed || f.downloads != 1 {
			t.Fatal("redownload or downgrade")
		}
	}
	must(t, os.Remove(target))
	must(t, os.Symlink("unrelated", target))
	if _, err = activate(ctx, home, f.get); err == nil || !strings.Contains(err.Error(), "unrecognized") {
		t.Fatal(err)
	}
	if link, err := os.Readlink(target); err != nil || link != "unrelated" {
		t.Fatal(link, err)
	}
	must(t, os.Remove(target))
	cmd := exec.CommandContext(ctx, launcher, "--version")
	cmd.Env = []string{"HOME=" + home}
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "maintain --update") {
		t.Fatal(err, string(out))
	}
	changed, err = activate(ctx, home, f.get)
	must(t, err)
	if !changed || f.downloads != 2 {
		t.Fatal("missing target not restored")
	}
}

func TestRejectedRelease(t *testing.T) {
	home, launcher, target := profile(t)
	script := strings.ReplaceAll(releaseScript, "VERSION", "1.1.0")
	for name, content := range map[string]string{
		"split":         strings.ReplaceAll(script, "/antigravity/", "/antigravity-cli/"),
		"mcp":           strings.ReplaceAll(script, "mcp)", "disabled-mcp)"),
		"flag":          strings.ReplaceAll(script, "--hub ", "--other "),
		"wrong-version": strings.ReplaceAll(script, "1.1.0", "2.0.0"),
		"empty":         "", "link": "link", "checksum": script, "url": script, "malformed-version": script, "bad-digest": script,
	} {
		t.Run(name, func(t *testing.T) {
			f := packageCLI(t, content)
			switch name {
			case "checksum":
				f.archive[0] ^= 1
			case "url":
				f.info.URL = "https://example.invalid/linux-x64/cli_linux_x64.tar.gz"
			case "malformed-version":
				f.info.Version = "v1.1.0"
			case "bad-digest":
				f.info.SHA512 = strings.Repeat("X", 128)
			}
			_, err := activate(t.Context(), home, f.get)
			if err == nil {
				t.Fatal("accepted invalid release")
			}
			if name == "checksum" && !strings.Contains(err.Error(), "checksum mismatch") {
				t.Fatal(err)
			}
			if (name == "url" || name == "malformed-version" || name == "bad-digest") && f.downloads > 0 {
				t.Fatal("downloaded untrusted release")
			}
			if v, err := cliVersion(t.Context(), launcher, home); err != nil || v != (release{1, 0, 0}) {
				t.Fatal(v, err)
			}
			if isDir(filepath.Join(home, ".gemini/antigravity")) {
				t.Fatal("launcher probed live home")
			}
			if files, err := filepath.Glob(filepath.Join(filepath.Dir(target), ".agy-*")); err != nil || len(files) != 0 {
				t.Fatal(err, files)
			}
		})
	}
}

func TestConcurrentIDEUpdate(t *testing.T) {
	home, _, target := profile(t)
	script := strings.Replace(releaseScript, "--version)", fmt.Sprintf("--version) rm -f %q; echo newer > %q;", target, target), 1)
	f := packageCLI(t, strings.ReplaceAll(script, "VERSION", "1.1.0"))
	if _, err := activate(t.Context(), home, f.get); err == nil || !strings.Contains(err.Error(), "changed its CLI") {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(target)
	must(t, err)
	if string(raw) != "newer\n" {
		t.Fatal(string(raw))
	}
}

func TestHelperRefusesMissingLauncher(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Helper(t.Context(), []string{"update-cli"}); err == nil || !strings.Contains(err.Error(), "launcher missing") {
		t.Fatal(err)
	}
}
