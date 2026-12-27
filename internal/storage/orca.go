package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
	"golang.org/x/sys/unix"
)

const orcaPending = ".cache/orca-updater/pending"

var orcaInstaller = regexp.MustCompile(`^orca-ide_([0-9]+\.[0-9]+\.[0-9]+)_(amd64|arm64)\.deb$`)

type orcaIdentity struct {
	device, directory, inode uint64
	changed                  unix.Timespec
	bytes                    int64
}

func orcaFile(dir int, name string, flags uint64) (*os.File, unix.Stat_t, error) {
	fd, err := unix.Openat2(dir, name, &unix.OpenHow{
		Flags:   flags | unix.O_CLOEXEC | unix.O_NOFOLLOW,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	var st unix.Stat_t
	if err != nil {
		return nil, st, err
	}
	f := os.NewFile(uintptr(fd), name)
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Uid != uint32(os.Getuid()) || st.Mode&0022 != 0 {
		f.Close()
		return nil, st, errors.New("unsafe updater file")
	}
	return f, st, nil
}

// Electron's pending metadata identifies the installer used for the next
// update. Treat unreadable or unfamiliar metadata as a pending update.
func orcaPendingUpdate(dir int, name string) bool {
	f, _, err := orcaFile(dir, "update-info.json", unix.O_RDONLY|unix.O_NONBLOCK)
	if err != nil {
		return !errors.Is(err, unix.ENOENT)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	var meta struct {
		FileName string `json:"fileName"`
	}
	return err != nil || len(data) > 65536 || json.Unmarshal(data, &meta) != nil ||
		!orcaInstaller.MatchString(meta.FileName) || meta.FileName == name || strings.Contains(string(data), name)
}

func orcaCandidate(r api.Run, dir *os.File, name string) (orcaIdentity, bool) {
	var parent unix.Stat_t
	fd := int(dir.Fd())
	m := orcaInstaller.FindStringSubmatch(name)
	if m == nil || unix.Fstat(fd, &parent) != nil || parent.Uid != uint32(os.Getuid()) || parent.Mode&0022 != 0 {
		return orcaIdentity{}, false
	}
	f, st, err := orcaFile(fd, name, unix.O_PATH)
	if err != nil {
		return orcaIdentity{}, false
	}
	defer f.Close()
	// Probe the pinned archive, not a path that may be swapped during inspection.
	path := fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), f.Fd())
	archive, ok := r.Probe([]string{"/usr/bin/dpkg-deb", "--show", "--showformat=${Package}|${Version}|${Architecture}", path}, 15, "LC_ALL=C")
	if !ok || archive != "orca-ide|"+m[1]+"|"+m[2] {
		return orcaIdentity{}, false
	}
	out, ok := r.Probe([]string{"/usr/bin/dpkg-query", "-W", "-f=${db:Status-Abbrev}|${Version}|${Architecture}", "orca-ide"}, 10, "LC_ALL=C")
	installed := strings.Split(out, "|")
	if !ok || len(installed) != 3 || installed[0] != "ii " || installed[1] == "" || installed[2] != m[2] {
		return orcaIdentity{}, false
	}
	if _, ok := r.Probe([]string{"/usr/bin/dpkg", "--compare-versions", installed[1], "gt", m[1]}, 5, "LC_ALL=C"); !ok {
		return orcaIdentity{}, false
	}
	return orcaIdentity{parent.Dev, parent.Ino, st.Ino, st.Ctim, st.Blocks * 512}, true
}

func orcaItems(r api.Run) []Item {
	return scanOrca(r, func() bool { return appIdle(r.Context(), "orca", "orca-ide", "orca-updater") })
}

func scanOrca(r api.Run, idle func() bool) []Item {
	if !cacheAllowed(r.Home()) {
		return nil
	}
	dir, err := openCacheDir(r.Home(), orcaPending)
	if err != nil {
		return nil
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil
	}
	var items []Item
	for _, name := range names {
		if r.Context().Err() != nil {
			break
		}
		id, ok := orcaCandidate(r, dir, name)
		if !ok {
			continue
		}
		item := Item{Key: "orca-" + name, Label: "Orca installer " + name, Detail: "Older cached installer", Bytes: id.bytes}
		if orcaPendingUpdate(int(dir.Fd()), name) || !idle() {
			item.Detail += " · app running or pending update unverified"
		} else {
			item.Apply = func() error { return removeOrca(r, name, id, idle) }
		}
		items = append(items, item)
	}
	return items
}

func removeOrca(r api.Run, name string, want orcaIdentity, idle func() bool) error {
	if !cacheAllowed(r.Home()) {
		return errors.New("cache unavailable")
	}
	dir, err := openCacheDir(r.Home(), orcaPending)
	if err != nil {
		return err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	id, ok := orcaCandidate(r, dir, name)
	if !ok || id != want || !idle() || orcaPendingUpdate(fd, name) {
		return errors.New("Orca installer or updater state changed")
	}
	var st unix.Stat_t
	if r.Context().Err() != nil || unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Dev != id.device || st.Ino != id.inode || st.Ctim != id.changed || st.Nlink != 1 {
		return errors.New("Orca installer changed")
	}
	return unix.Unlinkat(fd, name, 0)
}
