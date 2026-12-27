package system

import (
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

func regularExecutable(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0
}

func vicinaeBundle(root string) bool {
	for _, name := range []string{"AppRun", "usr/bin/vicinae", "usr/bin/vicinae-server"} {
		if !regularExecutable(filepath.Join(root, name)) {
			return false
		}
	}
	target, err := os.Readlink(filepath.Join(root, "AppRun.wrapped"))
	return err == nil && target == "usr/bin/vicinae"
}

func (a app) vicinaeLayout(prefix string) bool {
	root := filepath.Join(prefix, "lib/vicinae")
	if !vicinaeBundle(root) {
		return false
	}
	for link, name := range map[string]string{"vicinae": "vicinae", "vicinae-node": "node"} {
		path := filepath.Join(prefix, "bin", link)
		target, err := os.Readlink(path)
		if link == "vicinae-node" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		want := filepath.Join(root, "usr/bin", name)
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || resolved != want || target != want || !regularExecutable(want) {
			return false
		}
	}
	return true
}

// Type 2 AppImages put SquashFS immediately after the ELF section table.
// Read its offset without running the downloaded runtime or requiring FUSE.
func vicinaeOffset(path string, machine elf.Machine) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var h elf.Header64
	if err := binary.Read(f, binary.LittleEndian, &h); err != nil {
		return 0, err
	}
	if string(h.Ident[:6]) != "\x7fELF\x02\x01" || string(h.Ident[8:11]) != "AI\x02" ||
		elf.Machine(h.Machine) != machine || h.Shentsize != uint16(binary.Size(elf.Section64{})) || h.Shnum == 0 || h.Shoff > 256<<20 {
		return 0, errors.New("invalid Vicinae AppImage or architecture")
	}
	offset := int64(h.Shoff) + int64(h.Shentsize)*int64(h.Shnum)
	var magic [4]byte
	if _, err := f.ReadAt(magic[:], offset); err != nil || string(magic[:]) != "hsqs" {
		return 0, errors.New("missing Vicinae SquashFS payload")
	}
	return offset, nil
}

// Current releases manage the extension runtime separately. Preserve the
// legacy Node executable only for installations that expose vicinae-node.
func preserveVicinaeNode(old, staged string) error {
	src, dst := filepath.Join(old, "usr/bin/node"), filepath.Join(staged, "usr/bin/node")
	if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
		if !regularExecutable(dst) {
			return errors.New("invalid bundled Vicinae Node executable")
		}
		return nil
	}
	if !regularExecutable(src) {
		return errors.New("invalid existing Vicinae Node executable")
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func vicinaeFilename() string {
	if runtime.GOARCH == "arm64" {
		return "Vicinae-aarch64.AppImage"
	}
	return "Vicinae-x86_64.AppImage"
}

func (a app) stageVicinae(latest string, assets []asset) (string, error) {
	machine := elf.EM_X86_64
	if runtime.GOARCH == "arm64" {
		machine = elf.EM_AARCH64
	}
	path, err := a.githubAsset(latest, assets, vicinaeFilename(), 256<<20)
	if err != nil {
		return "", err
	}
	offset, err := vicinaeOffset(path, machine)
	if err != nil {
		return "", err
	}
	root := filepath.Join(a.work, "vicinae")
	if _, err := a.output("unsquashfs", "-no-progress", "-no-xattrs", "-strict-errors", "-processors", "2",
		"-o", strconv.FormatInt(offset, 10), "-d", root, path); err != nil {
		return "", err
	}
	if !vicinaeBundle(root) {
		return "", errors.New("unexpected Vicinae AppImage layout")
	}
	if _, err := os.Lstat(filepath.Join(a.prefix(), "bin/vicinae-node")); err == nil {
		if err := preserveVicinaeNode(a.root, root); err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	for _, name := range []string{"vicinae", "vicinae-server"} {
		out, err := a.output("ldd", filepath.Join(root, "usr/bin", name))
		if err != nil {
			return "", err
		}
		if strings.Contains(out, "not found") {
			return "", fmt.Errorf("missing shared library for %s", name)
		}
	}
	return root, nil
}
