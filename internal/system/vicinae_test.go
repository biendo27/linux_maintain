package system

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestVicinaeLayout(t *testing.T) {
	a := app{}
	prefix := t.TempDir()
	bundle := filepath.Join(prefix, "lib/vicinae")
	for _, name := range []string{"AppRun", "usr/bin/vicinae", "usr/bin/vicinae-server"} {
		executable(t, bundle, name, "exit 0")
	}
	if err := os.Symlink("usr/bin/vicinae", filepath.Join(bundle, "AppRun.wrapped")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(prefix, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../lib/vicinae/usr/bin/vicinae", filepath.Join(prefix, "bin/vicinae")); err != nil {
		t.Fatal(err)
	}
	if !a.vicinaeLayout(prefix) {
		t.Fatal("did not recognize extracted AppImage")
	}
	if err := os.Symlink(filepath.Join(bundle, "usr/bin/node"), filepath.Join(prefix, "bin/vicinae-node")); err != nil {
		t.Fatal(err)
	}
	if a.vicinaeLayout(prefix) {
		t.Fatal("accepted dangling vicinae-node")
	}
	executable(t, bundle, "usr/bin/node", "exit 0")
	if !a.vicinaeLayout(prefix) {
		t.Fatal("did not recognize bundled node")
	}
	if err := os.Rename(bundle, bundle+"-other"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bundle+"-other", bundle); err != nil {
		t.Fatal(err)
	}
	if a.vicinaeLayout(prefix) {
		t.Fatal("accepted redirected installation")
	}
}

func TestVicinaePreservesNode(t *testing.T) {
	old, staged := t.TempDir(), t.TempDir()
	executable(t, old, "usr/bin/node", "echo installed")
	executable(t, staged, "usr/bin/vicinae", "exit 0")
	for _, want := range []string{"installed", "bundled"} {
		if want == "bundled" {
			executable(t, staged, "usr/bin/node", "echo bundled")
		}
		if err := preserveVicinaeNode(old, staged); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(staged, "usr/bin/node")
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(data, []byte(want)) || !regularExecutable(path) {
			t.Fatalf("expected %s Node, got %q, %v", want, data, err)
		}
	}
}

func TestVicinaeOffset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Vicinae-x86_64.AppImage")
	h := elf.Header64{Machine: uint16(elf.EM_X86_64), Shoff: 128, Shentsize: 64, Shnum: 2}
	copy(h.Ident[:], "\x7fELF\x02\x01\x01\x00AI\x02")
	var buf bytes.Buffer
	if err := binary.Write(&buf, binary.LittleEndian, h); err != nil {
		t.Fatal(err)
	}
	buf.Write(make([]byte, 256-buf.Len()))
	buf.WriteString("hsqs")
	data := buf.Bytes()
	for _, tc := range []struct {
		name    string
		index   int
		machine elf.Machine
		valid   bool
	}{
		{"valid", -1, elf.EM_X86_64, true},
		{"architecture", -1, elf.EM_AARCH64, false},
		{"runtime", 10, elf.EM_X86_64, false},
		{"payload", 256, elf.EM_X86_64, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			image := bytes.Clone(data)
			if tc.index >= 0 {
				image[tc.index] = 0
			}
			if err := os.WriteFile(path, image, 0600); err != nil {
				t.Fatal(err)
			}
			offset, err := vicinaeOffset(path, tc.machine)
			if (err == nil) != tc.valid || tc.valid && offset != 256 {
				t.Fatalf("offset %d, error %v", offset, err)
			}
		})
	}
}
