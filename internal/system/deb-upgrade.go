package system

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/biendo27/linux_maintain/internal/appsession"
)

var shaDigest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
var aptChanges = regexp.MustCompile(`(?m)^(Inst|Conf|Remv|Purg) (\S+)`)

func aptOnlyUpgrade(plan, name string) bool {
	install := 0
	for _, row := range aptChanges.FindAllStringSubmatch(plan, -1) {
		if row[2] != name || (row[1] != "Inst" && row[1] != "Conf") {
			return false
		}
		if row[1] == "Inst" {
			install++
		}
	}
	return install == 1
}

func (a app) desktopTarget() appsession.Target {
	return appsession.Target{Name: a.name, Root: a.root, Proc: a.proc}
}

func (a app) processVisible() bool { return a.desktopTarget().Visible() }
func (a app) desktopIdle() bool    { return a.desktopTarget().Idle() }

func (a app) prepareDesktop() *appsession.Session {
	s, err := a.desktopTarget().Prepare()
	if errors.Is(err, appsession.ErrOptOut) {
		fmt.Fprintln(a.out, "Skipped (automatic app closing disabled)")
	} else if err != nil {
		fmt.Fprintln(a.out, "Skipped (app running or process visibility limited)")
	}
	return s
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
	item, ok := a.releaseAsset(latest, assets, filename)
	if !ok {
		fmt.Fprintln(a.out, "Skipped (no matching .deb with upstream SHA-256)")
		return nil
	}
	if check {
		fmt.Fprintln(a.out, "Check only (matching .deb and SHA-256 published)")
		return nil
	}
	session := a.prepareDesktop()
	if session == nil {
		return nil
	}
	defer session.Release()
	path := filepath.Join(a.work, filename)
	if err := a.fetch(item.URL, path, "1000000000", "240"); err != nil {
		return err
	}
	if err := verifyDigest(path, item.Digest); err != nil {
		return err
	}
	if err := a.checkDeb(path, local, latest); err != nil {
		return err
	}
	return a.install(path, local, latest, session)
}

func (a app) checkDeb(path string, local installed, latest string) error {
	fields, err := a.output("dpkg-deb", "--show", "--showformat=${Package}|${Version}|${Architecture}", path)
	if err != nil {
		return err
	}
	if fields != a.name+"|"+latest+"|"+local.arch {
		return errors.New("Unexpected package, version or architecture")
	}
	return nil
}

func (a app) install(path string, local installed, latest string, session *appsession.Session) error {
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
	if !aptOnlyUpgrade(simulation, a.name) {
		fmt.Fprintln(a.out, "Skipped (APT would change other packages or skip upgrade)")
		return nil
	}
	current, err := a.installed()
	if err != nil {
		return err
	}
	if current == local && session.Running() {
		// Do not close a session unless APT accepted the verified package
		// and the user still has a valid sudo ticket.
		if _, err := a.output("sudo", "-n", "-v"); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "Closing "+a.name+" for update")
		if err := session.Shutdown(a.ctx); err != nil {
			if a.ctx.Err() != nil {
				return a.ctx.Err()
			}
			if errors.Is(err, appsession.ErrChanged) {
				fmt.Fprintln(a.out, "Skipped (app running or package state changed)")
			} else {
				fmt.Fprintln(a.out, "Skipped (app did not close)")
			}
			return nil
		}
		current, err = a.installed()
		if err != nil {
			return err
		}
	}
	if current != local || !a.desktopIdle() {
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
