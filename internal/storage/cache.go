package storage

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Only rebuildable single-entry Chromium HTTP cache files are eligible. Never
// remove the cache directory, index, cookies, local storage or downloaded apps.
var httpEntry = regexp.MustCompile("^[0-9a-f]{16}_[012s]$")
var chromeProfile = regexp.MustCompile("^(Default|Profile [0-9]+)$")

type cacheFile struct {
	name  string
	ino   uint64
	ctime unix.Timespec
	bytes int64
}

// Resolve beneath the real home directory, including every parent of the cache.
// Older kernels or blocked openat2 safely disable this cleanup.
func openCacheDir(home, rel string) (*os.File, error) {
	if !filepath.IsLocal(rel) || !filepath.IsAbs(home) || filepath.Clean(home) == "/" {
		return nil, os.ErrInvalid
	}
	fd, err := unix.Open(home, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_PATH, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	dir, err := unix.Openat2(fd, rel, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(dir), rel)
	var st unix.Stat_t
	if unix.Fstat(dir, &st) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0022 != 0 {
		f.Close()
		return nil, os.ErrPermission
	}
	return f, nil
}

// A custom Mole whitelist may contain patterns. Do not bypass it with an
// independent deletion rule or infer permission from an unreadable file.
func cacheAllowed(home string) bool {
	config := os.Getenv("XDG_CONFIG_HOME")
	if config == "" {
		config = filepath.Join(home, ".config")
	}
	if config != filepath.Join(home, ".config") {
		return false
	}
	if cache := os.Getenv("XDG_CACHE_HOME"); cache != "" && cache != filepath.Join(home, ".cache") {
		return false
	}
	_, err := os.Lstat(filepath.Join(config, "mole/whitelist"))
	return errors.Is(err, os.ErrNotExist)
}

// Only inspect process names, never command arguments. Missing visibility for
// any live process of this user is a reason to defer cleanup.
func appIdle(ctx context.Context, names ...string) bool {
	return idleIn(ctx, "/proc", names...)
}

func idleIn(ctx context.Context, proc string, names ...string) bool {
	// A restricted PID namespace can hide an active host application.
	init, err := os.ReadFile(filepath.Join(proc, "1/comm"))
	if err != nil || (strings.TrimSpace(string(init)) != "systemd" && strings.TrimSpace(string(init)) != "init") {
		return false
	}
	entries, err := os.ReadDir(proc)
	if err != nil {
		return false
	}
	checked := false
	for _, entry := range entries {
		if ctx.Err() != nil {
			return false
		}
		if _, err := strconv.Atoi(entry.Name()); err != nil || !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return false
		}
		if info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			continue
		}
		path := filepath.Join(proc, entry.Name())
		comm, err := os.ReadFile(filepath.Join(path, "comm"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return false
		}
		checked = true
		exe, err := os.Readlink(filepath.Join(path, "exe"))
		if err != nil && !os.IsNotExist(err) {
			return false
		}
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(exe), " (deleted)"))
		command := strings.ToLower(strings.TrimSpace(string(comm)))
		if strings.HasPrefix(command, "electron") || strings.HasPrefix(base, "electron") {
			return false
		}
		for _, name := range names {
			if base == name || command == name || strings.HasPrefix(base, name+"-") || (len(name) > 15 && command == name[:15]) {
				return false
			}
		}
	}
	return checked
}

func eligibleFile(dir *os.File, name string, cutoff int64) (cacheFile, bool) {
	var st unix.Stat_t
	if !httpEntry.MatchString(name) || unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) ||
		st.Mtim.Sec >= cutoff || st.Blocks <= 0 {
		return cacheFile{}, false
	}
	return cacheFile{name, st.Ino, st.Ctim, st.Blocks * 512}, true
}

type cacheDir struct {
	path    string
	info    os.FileInfo
	entries []cacheFile
}

func scanEntries(ctx context.Context, home, rel string, cutoff int64) (cacheDir, error) {
	dir, err := openCacheDir(home, rel)
	if err != nil {
		return cacheDir{}, err
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return cacheDir{}, err
	}
	c := cacheDir{path: rel, info: info}
	for {
		if err := ctx.Err(); err != nil {
			return cacheDir{}, err
		}
		names, err := dir.Readdirnames(256)
		for _, name := range names {
			if f, ok := eligibleFile(dir, name, cutoff); ok {
				c.entries = append(c.entries, f)
			}
		}
		if err == io.EOF {
			return c, nil
		}
		if err != nil {
			return cacheDir{}, err
		}
	}
}

func (c cacheDir) sweep(ctx context.Context, home string, cutoff int64) error {
	dir, err := openCacheDir(home, c.path)
	if err != nil {
		return err
	}
	defer dir.Close()
	if info, err := dir.Stat(); err != nil || !os.SameFile(info, c.info) {
		return errors.New("cache directory changed")
	}
	changed := false
	for _, file := range c.entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if now, ok := eligibleFile(dir, file.name, cutoff); !ok || now != file {
			changed = true
			continue
		}
		if err := unix.Unlinkat(int(dir.Fd()), file.name, 0); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if changed {
		return errors.New("changed entries preserved")
	}
	return nil
}

func browserDirs(home string) []string {
	const chrome = ".cache/google-chrome"
	f, err := openCacheDir(home, chrome)
	if err != nil {
		return nil
	}
	defer f.Close()
	profiles, err := f.Readdirnames(-1)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, p := range profiles {
		if chromeProfile.MatchString(p) {
			dirs = append(dirs, filepath.Join(chrome, p, "Cache/Cache_Data"))
		}
	}
	return dirs
}

func cacheItems(ctx context.Context, home string) []Item {
	return scanCaches(ctx, home, appIdle)
}

func scanCaches(ctx context.Context, home string, idle func(context.Context, ...string) bool) []Item {
	if !cacheAllowed(home) {
		return []Item{{Key: "cache-protected", Label: "App caches", Detail: "Custom cache settings or Mole whitelist · preserved"}}
	}
	cutoff := time.Now().Add(-7 * 24 * time.Hour).Unix()
	var items []Item
	for _, rule := range []struct {
		key, label   string
		names, paths []string
	}{
		{"chrome-http", "Chrome", []string{"chrome", "google-chrome", "chromium"}, browserDirs(home)},
		{"agy-ide-http", "Antigravity IDE", []string{"antigravity", "antigravity-ide"}, []string{".config/Antigravity IDE/Cache/Cache_Data"}},
		{"agy-http", "Antigravity", []string{"antigravity", "antigravity-ide"}, []string{".config/Antigravity/Cache/Cache_Data"}},
		{"claude-http", "Claude", []string{"claude", "claude-desktop"}, []string{".config/Claude/Cache/Cache_Data"}},
	} {
		var dirs []cacheDir
		var total int64
		for _, rel := range rule.paths {
			c, err := scanEntries(ctx, home, rel, cutoff)
			if err != nil || len(c.entries) == 0 {
				continue
			}
			dirs = append(dirs, c)
			for _, f := range c.entries {
				total += f.bytes
			}
		}
		if total == 0 {
			continue
		}
		item := Item{Key: rule.key, Label: rule.label + " HTTP cache", Bytes: total, Detail: "7+ days old"}
		if idle(ctx, rule.names...) {
			item.Automatic = true
			item.Apply = func() error {
				for _, dir := range dirs {
					if !cacheAllowed(home) || !idle(ctx, rule.names...) {
						return errors.New("app active or cache protection changed")
					}
					if err := dir.sweep(ctx, home, cutoff); err != nil {
						return err
					}
				}
				return nil
			}
		} else {
			item.Detail = "App active or state unknown · preserved"
		}
		items = append(items, item)
	}
	return items
}
