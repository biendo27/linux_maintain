package system

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func ollamaTar(t *testing.T, entries ...tar.Header) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, h := range entries {
		if h.Typeflag == tar.TypeReg {
			h.Size = 3
		}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size != 0 {
			if _, err := w.Write([]byte("abc")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func mainOllamaTar(t *testing.T, extra ...tar.Header) *bytes.Buffer {
	t.Helper()
	return ollamaTar(t, append([]tar.Header{
		{Name: "./bin/ollama", Mode: 0755, Typeflag: tar.TypeReg},
		{Name: "lib/ollama/", Typeflag: tar.TypeDir},
		{Name: "lib/ollama/lib.so.1", Mode: 0666, Typeflag: tar.TypeReg},
		{Name: "lib/ollama/lib.so", Typeflag: tar.TypeSymlink, Linkname: "lib.so.1"},
	}, extra...)...)
}

func TestOllamaArchiveLayers(t *testing.T) {
	target := t.TempDir()
	if err := unpackOllama(t.Context(), mainOllamaTar(t), target); err != nil {
		t.Fatal(err)
	}
	extra := ollamaTar(t,
		tar.Header{Name: "./lib/ollama/", Typeflag: tar.TypeDir},
		tar.Header{Name: "lib/ollama/rocm/lib.so", Typeflag: tar.TypeSymlink, Linkname: "../lib.so"},
		tar.Header{Name: "lib/ollama/mlx/lib.so", Typeflag: tar.TypeLink, Linkname: "./lib/ollama/lib.so.1"},
	)
	if err := unpackOllama(t.Context(), extra, target); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bin/ollama", "lib/ollama/rocm/lib.so", "lib/ollama/mlx/lib.so"} {
		if data, err := os.ReadFile(filepath.Join(target, name)); err != nil || string(data) != "abc" {
			t.Fatal(name, err)
		}
	}
	for _, name := range []string{"lib/ollama/lib.so.1", "lib/ollama/lib.so/sub", "bin/ollama"} {
		if err := unpackOllama(t.Context(), ollamaTar(t, tar.Header{Name: name, Typeflag: tar.TypeReg}), target); err == nil {
			t.Fatal(name)
		}
	}
}

func TestOllamaArchiveRejectsUnsafeEntries(t *testing.T) {
	for _, h := range []tar.Header{
		{Name: "/lib/ollama/a", Typeflag: tar.TypeReg},
		{Name: "lib/ollama/../bad", Typeflag: tar.TypeReg},
		{Name: "lib/ollama/sub/../a", Typeflag: tar.TypeReg},
		{Name: "etc/ollama", Typeflag: tar.TypeReg},
		{Name: "lib/ollama/x", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		{Name: "lib/ollama/x", Typeflag: tar.TypeSymlink, Linkname: "../../../outside"},
		{Name: "lib/ollama/x", Typeflag: tar.TypeSymlink, Linkname: "link/../z"},
		{Name: "lib/ollama/x", Typeflag: tar.TypeLink, Linkname: "lib/ollama/lib.so"},
		{Name: "lib/ollama/x", Typeflag: tar.TypeLink, Linkname: "../outside"},
		{Name: "lib/ollama/lib.so/x", Typeflag: tar.TypeReg},
		{Name: "lib/ollama/x", Typeflag: tar.TypeFifo},
		{Name: "lib/ollama/x", Typeflag: tar.TypeReg, Mode: 04755},
	} {
		if err := unpackOllama(t.Context(), mainOllamaTar(t, h), t.TempDir()); err == nil {
			t.Fatal(h)
		}
	}
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	if err := w.WriteHeader(&tar.Header{Name: "bin/ollama", Typeflag: tar.TypeReg, Mode: 0755, Size: ollamaTarBytes + 1}); err != nil {
		t.Fatal(err)
	}
	if err := unpackOllama(t.Context(), &buf, t.TempDir()); err == nil || err.Error() != "unsafe or oversized Ollama archive" {
		t.Fatal(err)
	}
}

func TestOllamaArchiveDecompressor(t *testing.T) {
	dir := t.TempDir()
	a := app{ctx: t.Context(), bin: dir}
	filename := filepath.Join(dir, "archive.tar")
	if err := os.WriteFile(filename, mainOllamaTar(t).Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	const stream = `[ "$1 $2 $3" = '-q -dc --' ]
cat "$4"`
	executable(t, dir, "zstd", stream)
	if err := a.extractOllama(filename, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	executable(t, dir, "zstd", stream+"\nexit 1")
	if err := a.extractOllama(filename, t.TempDir()); err == nil {
		t.Fatal("ignored decompressor error")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a.ctx = ctx
	if err := a.extractOllama(filename, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
