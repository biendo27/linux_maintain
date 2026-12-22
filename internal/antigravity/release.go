package antigravity

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const manifestURL = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json"
const storageURL = "https://storage.googleapis.com/antigravity-public/antigravity-cli/"

type download func(context.Context, string, int, io.Writer) error

func curl(ctx context.Context, address string, seconds int, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/curl", "-q", "--proto", "=https", "--proto-redir", "=https", "-fsSL", "--connect-timeout", "12", "--max-time", strconv.Itoa(seconds), address)
	cmd.Stdout = out
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

type manifest struct{ Version, URL, SHA512 string }

func releaseInfo(ctx context.Context, get download) (release, manifest, error) {
	var raw bytes.Buffer
	var info manifest
	if err := get(ctx, manifestURL, 30, &raw); err != nil {
		return release{}, info, err
	}
	if err := json.Unmarshal(raw.Bytes(), &info); err != nil {
		return release{}, info, errors.New("missing Antigravity release manifest")
	}
	version, err := parseRelease(info.Version)
	digest, decodeErr := hex.DecodeString(info.SHA512)
	u, parseErr := url.Parse(info.URL)
	if err != nil || decodeErr != nil || len(digest) != sha512.Size || parseErr != nil ||
		!strings.HasPrefix(info.URL, storageURL) || !strings.HasSuffix(info.URL, "/linux-x64/cli_linux_x64.tar.gz") ||
		u.RawQuery != "" || u.Fragment != "" || !filepath.IsLocal(strings.TrimPrefix(u.Path, "/antigravity-public/antigravity-cli/")) {
		return release{}, info, errors.New("unrecognized Google CLI release manifest")
	}
	return version, info, nil
}

func fetchBinary(ctx context.Context, get download, info manifest, staged string) error {
	archive, err := os.CreateTemp(filepath.Dir(staged), "cli-*.tar.gz")
	if err != nil {
		return err
	}
	defer archive.Close()
	digest := sha512.New()
	if err = get(ctx, info.URL, 420, io.MultiWriter(archive, digest)); err != nil {
		return err
	}
	if !strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), info.SHA512) {
		return errors.New("Antigravity CLI download checksum mismatch")
	}
	if _, err = archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer gz.Close()
	bundle := tar.NewReader(gz)
	// Extract only the regular CLI member. Never materialize archive paths or links.
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		item, err := bundle.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if item.Name != "antigravity" {
			continue
		}
		if item.Typeflag != tar.TypeReg || item.Size <= 0 {
			break
		}
		dst, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = io.CopyN(dst, bundle, item.Size)
		if err == nil {
			err = dst.Chmod(0755)
		}
		if err == nil {
			err = dst.Sync()
		}
		return errors.Join(err, dst.Close())
	}
	return errors.New("Google package does not contain the CLI")
}

func activate(ctx context.Context, home string, get download) (bool, error) {
	target := filepath.Join(home, active)
	initial, err := os.Lstat(target)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	if initial != nil && !initial.Mode().IsRegular() {
		return false, errors.New("unrecognized IDE CLI link or file left untouched")
	}
	version, info, err := releaseInfo(ctx, get)
	if err != nil {
		return false, err
	}
	if initial != nil {
		tmp, err := os.MkdirTemp("", "check-agy-")
		if err != nil {
			return false, err
		}
		defer os.RemoveAll(tmp)
		current, err := cliVersion(ctx, target, tmp)
		if err != nil {
			return false, err
		}
		if slices.Compare(current[:], version[:]) >= 0 {
			return false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return false, err
	}
	dir, err := os.MkdirTemp(filepath.Dir(target), ".agy-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	staged := filepath.Join(dir, "agy")
	if err := fetchBinary(ctx, get, info, staged); err != nil {
		return false, err
	}
	verified, err := verifyCLI(ctx, home, staged)
	if err != nil {
		return false, err
	}
	if verified != version {
		return false, errors.New("CLI binary does not match the advertised version")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	now, err := os.Lstat(target)
	if (initial == nil && !os.IsNotExist(err)) || (initial != nil && (err != nil || !os.SameFile(initial, now) || !initial.ModTime().Equal(now.ModTime()))) {
		return false, errors.New("IDE changed its CLI during verification, retry later")
	}
	if err := os.Rename(staged, target); err != nil {
		return false, err
	}
	return true, nil
}

func updateCLI(ctx context.Context) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if err = restoreLinks(home); err != nil {
		return err
	}
	changed, err := activate(ctx, home, curl)
	if err != nil {
		return err
	}
	if changed {
		fmt.Println("Verified Antigravity CLI update installed")
	} else {
		fmt.Println("Antigravity CLI current")
	}
	return nil
}
