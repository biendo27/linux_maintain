package system

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

var shaDigest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
var aptInstall = regexp.MustCompile(`(?m)^Inst (\S+)`)

func (a app) running() bool {
	entries, _ := filepath.Glob(filepath.Join(a.proc, "[0-9]*", "exe"))
	for _, entry := range entries {
		if exe, err := os.Readlink(entry); err == nil && strings.HasPrefix(exe, a.root+"/") {
			return true
		}
	}
	return false
}

func verifyDigest(path, digest string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if fmt.Sprintf("sha256:%x", h.Sum(nil)) != digest {
		return errors.New("Release SHA-256 mismatch")
	}
	return nil
}

func (a app) upgrade(local installed, latest string, assets []asset, check bool) error {
	filename := "Openscreen-Linux-" + latest + ".deb"
	if a.name == "orca-ide" {
		filename = "orca-ide_" + latest + "_" + local.arch + ".deb"
	}
	url := "https://github.com/" + repos[a.name] + "/releases/download/v" + latest + "/" + filename
	digest := ""
	for _, item := range assets {
		if item.URL == url {
			digest = item.Digest
			break
		}
	}
	if !shaDigest.MatchString(digest) {
		fmt.Fprintln(a.out, "Skipped (no matching .deb with upstream SHA-256)")
		return nil
	}
	if a.running() {
		fmt.Fprintln(a.out, "Skipped (app running)")
		return nil
	}
	if check {
		fmt.Fprintln(a.out, "Check only (matching .deb and SHA-256 published)")
		return nil
	}
	path := filepath.Join(a.work, filename)
	if err := a.fetch(url, path, "1000000000", "240"); err != nil {
		return err
	}
	if err := verifyDigest(path, digest); err != nil {
		return err
	}
	fields, err := a.output("dpkg-deb", "--show", "--showformat=${Package}|${Version}|${Architecture}", path)
	if err != nil {
		return err
	}
	if fields != a.name+"|"+latest+"|"+local.arch {
		return errors.New("Unexpected package, version or architecture")
	}
	return a.install(path, local, latest)
}

func (a app) install(path string, local installed, latest string) error {
	// APT 3 requires acquisition even for a local file. Isolate the sources
	// and insist on exactly one target before invoking privileged APT.
	sources, parts := filepath.Join(a.work, "empty.list"), filepath.Join(a.work, "empty.d")
	f, err := os.OpenFile(sources, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Mkdir(parts, 0700); err != nil {
		return err
	}
	apt := []string{"apt-get", "-o", "Dir::Etc::sourcelist=" + sources, "-o", "Dir::Etc::sourceparts=" + parts, "--only-upgrade", "--no-remove", "-y", "install", path}
	simulation, err := a.output(append(apt, "--simulate")...)
	if err != nil {
		return err
	}
	if changes := aptInstall.FindAllStringSubmatch(simulation, -1); len(changes) != 1 || changes[0][1] != a.name {
		fmt.Fprintln(a.out, "Skipped (APT would change other packages or skip upgrade)")
		return nil
	}
	current, err := a.installed()
	if err != nil {
		return err
	}
	if current != local || a.running() {
		fmt.Fprintln(a.out, "Skipped (app running or package state changed)")
		return nil
	}
	cmd := a.command(append([]string{"sudo", "-n", "env", "DEBIAN_FRONTEND=noninteractive"}, apt...)...)
	cmd.Stdout, cmd.Stderr = a.out, os.Stderr
	// Give sudo time to relay termination to the package manager before
	// the outer process group reaches its escalation deadline.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 40 * time.Second
	if err := cmd.Run(); err != nil {
		return toolError("sudo", err)
	}
	updated, err := a.installed()
	if err != nil {
		return err
	}
	if updated != (installed{latest, local.arch}) {
		return errors.New("Cannot verify installed version")
	}
	fmt.Fprintln(a.out, "Verified installation: "+latest)
	return nil
}
