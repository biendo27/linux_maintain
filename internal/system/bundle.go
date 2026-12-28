package system

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/biendo27/linux_maintain/internal/appsession"
)

func (a app) manualBundle(reason string) {
	fmt.Fprintf(a.out, "Manual update via https://github.com/%s/releases/latest (%s)\n", repos[a.name], reason)
}

// Check before fetching a large asset, and again immediately before switching.
func (a app) bundleReady() (active, ready bool) {
	if a.name == "vicinae" {
		active, ready := a.vicinaeReady()
		if !ready {
			fmt.Fprintln(a.out, "Skipped (Vicinae app running or process visibility limited)")
		}
		return active, ready
	}
	if !a.processVisible() {
		fmt.Fprintln(a.out, "Skipped (app running or process visibility limited)")
		return false, false
	}
	active, err := a.ollamaState()
	if errors.Is(err, errOllamaBusy) {
		fmt.Fprintln(a.out, "Skipped (Ollama in use)")
		return false, false
	}
	if err != nil {
		fmt.Fprintln(a.out, err)
		a.manualBundle("cannot verify the system service is idle")
		return false, false
	}
	if active && !appsession.AutoClose() {
		fmt.Fprintln(a.out, "Skipped (automatic app closing disabled)")
		return false, false
	}
	return active, true
}

func (a app) upgradeBundle(local installed, latest string, assets []asset, check bool) error {
	names, err := a.bundleNames()
	if err != nil {
		a.manualBundle(err.Error())
		return nil
	}
	for _, name := range names {
		if _, ok := a.releaseAsset(latest, assets, name); !ok {
			a.manualBundle("missing release file or SHA-256")
			return nil
		}
	}
	if check {
		fmt.Fprintln(a.out, "Check only (matching bundle and SHA-256 published)")
		return nil
	}
	active, ok := a.bundleReady()
	if !ok {
		return nil
	}
	help, err := a.output("mv", "--help")
	if err != nil || !strings.Contains(help, "--exchange") || !strings.Contains(help, "--no-copy") {
		a.manualBundle("requires GNU mv with --exchange and --no-copy")
		return nil
	}
	// Keep enough space for the old and new trees to coexist during the exchange.
	reserve := uint64(1 << 30)
	if a.name == "ollama" {
		reserve = uint64(4+3*(len(names)-1)) << 30
	}
	if err := spaceFor(a.work, reserve); err != nil {
		return err
	}
	if err := spaceFor(a.root, reserve); err != nil {
		return err
	}
	if _, err := a.output("sudo", "-n", "-v"); err != nil {
		return err
	}
	// A multi-GiB download may outlast the sudo ticket. Only renew a cached
	// ticket while staging, never prompt from a helper.
	ctx, stop := context.WithCancel(a.ctx)
	done := make(chan struct{})
	go func(a app) {
		defer close(done)
		a.ctx = ctx
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := a.output("sudo", "-n", "-v"); err != nil {
					return
				}
			}
		}
	}(a)
	defer func() { stop(); <-done }()
	var dir, exe string
	if a.name == "ollama" {
		var target string
		target, err = a.stageOllama(latest, assets, names)
		dir, exe = filepath.Join(target, "lib/ollama"), filepath.Join(target, "bin/ollama")
	} else {
		dir, err = a.stageVicinae(latest, assets)
		exe = filepath.Join(dir, "usr/bin/vicinae")
	}
	if err != nil {
		return err
	}
	if err := a.verifyBinary(exe, latest); err != nil {
		return err
	}
	return a.installBundle(dir, exe, local, latest, names, active)
}

func (a app) verifyBinary(path, version string) error {
	actual, err := a.binaryVersion(path)
	if err != nil {
		return err
	}
	if actual != version {
		return fmt.Errorf("expected %s version %s, got %s", a.name, version, actual)
	}
	return nil
}

func (a app) unchanged(local installed, names []string, active bool) bool {
	current, err := a.local()
	now, layoutErr := a.bundleNames()
	if err != nil || current != local || layoutErr != nil || !slices.Equal(names, now) {
		fmt.Fprintln(a.out, "Skipped (installation or service state changed)")
		return false
	}
	running, ready := a.bundleReady()
	if !ready {
		return false
	}
	if running != active {
		fmt.Fprintln(a.out, "Skipped (installation or service state changed)")
		return false
	}
	return true
}

// The installer must finish a rollback even when the invoking run was cancelled.
func (a app) recovery() (app, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 40*time.Second)
	a.ctx = ctx
	return a, cancel
}

func (a app) validBundle(root string) error {
	tree, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer tree.Close()
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type() == os.ModeSymlink {
			name, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if _, err := tree.Stat(name); err != nil {
				return fmt.Errorf("invalid release symlink: %w", err)
			}
			return nil
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return errors.New("unexpected special file in release")
		}
		return a.ctx.Err()
	})
}
