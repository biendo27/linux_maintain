// Package storage prepares read-only reports and revalidates automatic and selected actions.
package storage

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Item stores an estimate for one operation, or observed usage if Apply is nil.
// Never persist executable closures, filesystem paths or raw probe output.
type Item struct {
	Key, Label, Detail string
	Bytes              int64
	Apply              func() error
	Automatic          bool
}

func Size(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	v := float64(n)
	for _, unit := range []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"} {
		v /= 1024
		if v < 1024 {
			return fmt.Sprintf("%.1f %s", v, unit)
		}
	}
	return "unknown"
}

// treeSize reports allocated bytes, counting each multiply linked inode once.
// Do not descend into symlinks or other filesystems.
func treeSize(ctx context.Context, path string) (int64, error) {
	root, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	dev := root.Sys().(*syscall.Stat_t).Dev
	seen := make(map[uint64]bool)
	var total int64
	err = filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || entry.Type()&os.ModeSymlink != 0 {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		st := info.Sys().(*syscall.Stat_t)
		if st.Dev != dev {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if st.Nlink > 1 {
			if seen[st.Ino] {
				return nil
			}
			seen[st.Ino] = true
		}
		total += st.Blocks * 512
		return nil
	})
	return total, err
}
