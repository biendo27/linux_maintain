//go:build linux && cgo

package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/biendo27/linux_maintain/internal/api"
	"golang.org/x/sys/unix"
)

func flatpakRepo(base string) (*os.File, bool) {
	path := filepath.Join(base, "repo")
	baseInfo, err := os.Lstat(base)
	if err != nil || !baseInfo.IsDir() || baseInfo.Mode()&0022 != 0 || baseInfo.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, false
	}
	for _, name := range []string{"objects", "refs", "state", "tmp", ".lock", "config"} {
		file := filepath.Join(path, name)
		resolved, err := filepath.EvalSymlinks(file)
		if err != nil || resolved != file {
			return nil, false
		}
	}
	// Reject redirected object buckets before giving libostree a directory
	// descriptor. Leaf objects themselves can legitimately be symlinks.
	buckets, err := os.ReadDir(filepath.Join(path, "objects"))
	if err != nil {
		return nil, false
	}
	for _, bucket := range buckets {
		if !bucket.IsDir() {
			return nil, false
		}
	}
	repo, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	info, err := repo.Stat()
	if err != nil || !info.IsDir() || info.Mode()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		repo.Close()
		return nil, false
	}
	return repo, true
}

func flatpakInactive(base string) bool {
	for _, name := range []string{"app", "runtime", ".removed", "repo/deltas"} {
		path := filepath.Join(base, name)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.IsDir() {
			return false
		}
		if entries, err := os.ReadDir(path); err != nil || len(entries) != 0 {
			return false
		}
	}
	return true
}

// Flatpak uses an OFD lock for pulls and deployments, with a flock fallback.
// Hold both through revalidation and native prune. Preview creates no lock file.
func lockFlatpak(base string) (*os.File, bool) {
	lock, err := os.OpenFile(filepath.Join(base, "repo-lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, false
	}
	fl := unix.Flock_t{Type: unix.F_WRLCK, Whence: unix.SEEK_SET}
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 ||
		info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) ||
		unix.FcntlFlock(lock.Fd(), unix.F_OFD_SETLK, &fl) != nil ||
		unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		lock.Close()
		return nil, false
	}
	current, err := os.Lstat(lock.Name())
	if err != nil || !os.SameFile(info, current) {
		lock.Close()
		return nil, false
	}
	return lock, true
}

func previewFlatpak(r api.Run, base string, item *Item) bool {
	repo, ok := flatpakRepo(base)
	if !ok {
		return false
	}
	defer repo.Close()
	original, err := repo.Stat()
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	p, ok := inspectFlatpak(ctx, repo, nil)
	if err != nil || !ok {
		return false
	}
	item.Bytes = int64(p.bytes)
	item.Detail = fmt.Sprintf("%d unreferenced objects · estimated size", p.count)
	if p.count == 0 || p.bytes == 0 {
		return true
	}
	if !flatpakInactive(base) {
		item.Detail += " · deployments or repository deltas present"
		return true
	}
	item.Detail += " · native prune also expires stale temporary data"
	item.Apply = func() error {
		failed := errors.New("Flatpak repository busy, changed or prune failed")
		if err := r.Context().Err(); err != nil {
			return err
		}
		current, ok := flatpakRepo(base)
		if !ok {
			return failed
		}
		defer current.Close()
		info, err := current.Stat()
		if err != nil || !os.SameFile(original, info) {
			return failed
		}
		lock, ok := lockFlatpak(base)
		if !ok {
			return failed
		}
		defer lock.Close()
		if !flatpakInactive(base) {
			return failed
		}
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		if _, ok := inspectFlatpak(ctx, current, &p); !ok {
			return failed
		}
		return nil
	}
	return true
}
