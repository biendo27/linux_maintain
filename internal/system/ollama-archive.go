package system

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	ollamaTarBytes   = 16 << 30
	ollamaTarEntries = 20000
)

// target is private and never shared with another writer. The caller discards
// the entire staging tree if any archive or its decompressor fails.
func (a app) extractOllama(archive, target string) error {
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Minute)
	defer cancel()
	a.ctx = ctx
	cmd := a.command("zstd", "-q", "-dc", "--", archive)
	stream, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	err = unpackOllama(ctx, stream, target)
	if err != nil {
		cancel()
		stream.Close()
	}
	waitErr := cmd.Wait()
	if err != nil {
		return err
	}
	return toolError("zstd", waitErr)
}

func unpackOllama(ctx context.Context, stream io.Reader, target string) error {
	if info, err := os.Lstat(target); err != nil || !info.IsDir() {
		return errors.New("invalid Ollama staging directory")
	}
	limited := &io.LimitedReader{R: stream, N: ollamaTarBytes + 1}
	reader := tar.NewReader(limited)
	hasLib := false
	for count := 0; ; count++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if count >= ollamaTarEntries || h.Size >= limited.N || h.Mode&06000 != 0 {
			return errors.New("unsafe or oversized Ollama archive")
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
			if h.Name == "./" {
				continue
			}
		}
		if !validOllamaPath(name, h.Typeflag == tar.TypeDir) {
			return fmt.Errorf("unexpected Ollama archive path %q", h.Name)
		}
		if h.Typeflag == tar.TypeDir {
			if err := ollamaDirs(target, name); err != nil {
				return err
			}
			continue
		}
		if err := ollamaDirs(target, filepath.Dir(name)); err != nil {
			return err
		}
		if err := writeOllamaEntry(reader, target, name, h); err != nil {
			return err
		}
		hasLib = hasLib || strings.HasPrefix(name, "lib/ollama/")
	}
	// tar stops at the end marker. Consume padding so zstd can finish and
	// report any checksum failure without blocking on a full pipe.
	if _, err := io.Copy(io.Discard, limited); err != nil {
		return err
	}
	if limited.N == 0 || !hasLib {
		return errors.New("oversized or incomplete Ollama archive")
	}
	if err := ollamaDirs(target, "bin"); err != nil {
		return err
	}
	info, err := os.Lstat(filepath.Join(target, "bin/ollama"))
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0100 == 0 {
		return errors.New("missing executable Ollama binary")
	}
	return ctx.Err()
}

func validOllamaPath(name string, dir bool) bool {
	if name == "" || filepath.Clean(name) != name || len(name) > 4096 || strings.Count(name, "/") > 32 {
		return false
	}
	if dir {
		return name == "." || name == "lib" || name == "lib/ollama" || name == "bin" || strings.HasPrefix(name, "lib/ollama/")
	}
	return name == "bin/ollama" || strings.HasPrefix(name, "lib/ollama/")
}

// Check each component, including directories left by previous archives.
// MkdirAll alone would follow symlinks.
func ollamaDirs(target, dir string) error {
	path := target
	for _, part := range strings.Split(dir, "/") {
		path = filepath.Join(path, part)
		if err := os.Mkdir(path, 0755); err != nil && !os.IsExist(err) {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("invalid Ollama directory %q", path)
		}
	}
	return nil
}

func writeOllamaEntry(reader io.Reader, target, name string, h *tar.Header) error {
	path := filepath.Join(target, name)
	switch h.Typeflag {
	case tar.TypeReg:
		mode := os.FileMode(0644)
		if h.Mode&0111 != 0 {
			mode = 0755
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		_, err = io.CopyN(f, reader, h.Size)
		return errors.Join(err, f.Close())
	case tar.TypeSymlink:
		// Only leading ".." components are safe. A preceding symlink could
		// otherwise change how far a later ".." climbs.
		link := h.Linkname
		base := filepath.Dir(name)
		rest := strings.TrimPrefix(link, "./")
		for strings.HasPrefix(rest, "../") && strings.HasPrefix(base, "lib/ollama/") {
			rest = strings.TrimPrefix(rest, "../")
			base = filepath.Dir(base)
		}
		if name != "bin/ollama" && filepath.IsLocal(rest) && filepath.Clean(rest) == rest {
			return os.Symlink(link, path)
		}
	case tar.TypeLink:
		link := strings.TrimPrefix(h.Linkname, "./")
		if name != "bin/ollama" && validOllamaPath(link, false) && link != "bin/ollama" {
			if err := ollamaDirs(target, filepath.Dir(link)); err != nil {
				return err
			}
			src := filepath.Join(target, link)
			if info, err := os.Lstat(src); err == nil && info.Mode().IsRegular() {
				return os.Link(src, path)
			}
		}
	}
	return fmt.Errorf("unsafe Ollama archive entry %q", name)
}
