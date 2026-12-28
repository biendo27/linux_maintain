package system

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Match a single file in the stable release of the configured repository.
func (a app) releaseAsset(latest string, assets []asset, name string) (asset, bool) {
	if !stable.MatchString(latest) || filepath.Base(name) != name || repos[a.name] == "" {
		return asset{}, false
	}
	url := "https://github.com/" + repos[a.name] + "/releases/download/v" + latest + "/" + name
	var result asset
	for _, item := range assets {
		if item.URL != url {
			continue
		}
		if result.URL != "" || !shaDigest.MatchString(item.Digest) {
			return asset{}, false
		}
		result = item
	}
	return result, result.URL != ""
}

func (a app) githubAsset(latest string, assets []asset, filename string, limit int64) (string, error) {
	item, ok := a.releaseAsset(latest, assets, filename)
	if !ok {
		return "", fmt.Errorf("missing verified release asset %s", filename)
	}
	path := filepath.Join(a.work, filename)
	timeout := "240"
	if a.name == "ollama" {
		timeout = "1200"
		if takeOllamaArchive(path, limit) {
			if verifyDigest(path, item.Digest) == nil {
				fmt.Fprintln(a.out, "Verified local archive "+filename)
				return path, nil
			}
			// An older or interrupted download must never reach extraction.
			if err := os.Remove(path); err != nil {
				return "", err
			}
		}
	}
	fmt.Fprintln(a.out, "Downloading "+filename)
	if err := a.fetch(item.URL, path, strconv.FormatInt(limit, 10), timeout); err != nil {
		return "", err
	}
	if err := verifyDigest(path, item.Digest); err != nil {
		return "", err
	}
	return path, nil
}

// Consume a predownloaded archive once. Rename into private staging so the
// normal extraction and cancellation paths also clean up these large files.
func takeOllamaArchive(dest string, limit int64) bool {
	cache, err := os.UserCacheDir()
	if err != nil {
		return false
	}
	src := filepath.Join(cache, "update-all", "ollama", filepath.Base(dest))
	if resolved, err := filepath.EvalSymlinks(src); err != nil || resolved != src {
		return false
	}
	var st unix.Stat_t
	if unix.Lstat(src, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG ||
		st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 || st.Size > limit {
		return false
	}
	return unix.Renameat2(unix.AT_FDCWD, src, unix.AT_FDCWD, dest, unix.RENAME_NOREPLACE) == nil
}

func (a app) bundleNames() ([]string, error) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		return nil, errors.New("unsupported architecture")
	}
	if a.name == "vicinae" {
		if !a.vicinaeLayout(a.prefix()) {
			return nil, errors.New("unrecognized Vicinae installation")
		}
		if !file(filepath.Join(a.bin, "unsquashfs")) {
			return nil, errors.New("requires squashfs-tools")
		}
		return []string{vicinaeFilename()}, nil
	}
	if !file(filepath.Join(a.bin, "zstd")) {
		return nil, errors.New("requires zstd")
	}
	if !regularExecutable(a.launcher()) {
		return nil, errors.New("unrecognized Ollama executable")
	}
	return ollamaBundles(a.root)
}

// These top-level files ship with the Linux runtime. Match exact names so
// arbitrary executables or user-created notices never qualify for removal.
func ollamaRuntimeFile(name string) bool {
	switch name {
	case "llama-server", "ollama_llama_server", "llama-quantize",
		"CPP_HTTPLIB_LICENSE", "DLPACK_LICENSE", "FMT_LICENSE", "GO_LICENSE",
		"LLAMA_CPP_LICENSE", "LLAMA_CPP_VENDORS_LICENSE", "MLX_C_LICENSE",
		"MLX_LICENSE", "PICOJSON_LICENSE", "XGRAMMAR_LICENSE", "XGRAMMAR_NOTICE":
		return true
	}
	return false
}

// Preserve add-ons that upstream distributes separately. Refuse to swap
// a directory that may contain models, configuration or other user data.
func ollamaBundles(root string) ([]string, error) {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return nil, errors.New("unrecognized Ollama library path")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	base := "ollama-linux-" + runtime.GOARCH
	names := []string{base + ".tar.zst"}
	library := false
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() {
			if entry.Type().IsRegular() && ollamaRuntimeFile(name) {
				continue
			}
			if strings.HasPrefix(name, "lib") && strings.Contains(name, ".so") {
				library = library || strings.HasPrefix(name, "libggml")
				continue
			}
			return nil, fmt.Errorf("unexpected file %q in Ollama library directory", name)
		}
		var add string
		switch {
		case strings.HasPrefix(name, "mlx"):
			add = "mlx"
		case strings.HasPrefix(name, "rocm"):
			add = "rocm"
		case name == "cuda_jetpack6":
			add = "jetpack6"
		case strings.HasPrefix(name, "cuda_v"), name == "vulkan", name == "include":
			continue
		default:
			return nil, fmt.Errorf("unexpected directory %q in Ollama installation", name)
		}
		filename := base + "-" + add + ".tar.zst"
		if !slices.Contains(names, filename) {
			names = append(names, filename)
		}
	}
	if !library {
		return nil, errors.New("missing Ollama libraries")
	}
	return names, nil
}

func spaceFor(path string, need uint64) error {
	var fs unix.Statfs_t
	if err := unix.Statfs(path, &fs); err != nil {
		return err
	}
	if fs.Bavail*uint64(fs.Bsize) < need {
		return errors.New("not enough free space for staging and rollback")
	}
	return nil
}

func (a app) stageOllama(latest string, assets []asset, names []string) (string, error) {
	target := filepath.Join(a.work, "ollama")
	if err := os.Mkdir(target, 0700); err != nil {
		return "", err
	}
	for _, name := range names {
		path, err := a.githubAsset(latest, assets, name, 4<<30)
		if err != nil {
			return "", err
		}
		if err := a.extractOllama(path, target); err != nil {
			return "", err
		}
		if err := os.Remove(path); err != nil {
			return "", err
		}
	}
	installed, err := ollamaBundles(filepath.Join(target, "lib/ollama"))
	if err != nil {
		return "", err
	}
	for _, name := range names {
		if !slices.Contains(installed, name) {
			return "", fmt.Errorf("missing GPU bundle %s", name)
		}
	}
	if err := preserveBackends(a.root, filepath.Join(target, "lib/ollama")); err != nil {
		return "", err
	}
	return target, nil
}

// CUDA and Vulkan ship in the core archive. A valid checksum alone cannot
// tell whether a new release dropped one of the installed backends.
func preserveBackends(old, next string) error {
	entries, err := os.ReadDir(old)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || (name != "vulkan" && !strings.HasPrefix(name, "cuda_v")) {
			continue
		}
		info, err := os.Lstat(filepath.Join(next, name))
		if err != nil || !info.IsDir() {
			return fmt.Errorf("release is missing the installed %s backend", name)
		}
	}
	return nil
}
