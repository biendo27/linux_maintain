package system

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type inventory struct {
	ctx              context.Context
	home             string
	environment      []string
	out, diagnostics io.Writer
	failed           bool
}

func maintenanceEnv() []string {
	env := slices.DeleteFunc(os.Environ(), func(pair string) bool {
		key, _, _ := strings.Cut(pair, "=")
		switch key {
		case "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH":
			return true
		}
		return false
	})
	return append(env,
		"LC_ALL=C.UTF-8", "NO_COLOR=1", "DO_NOT_TRACK=1", "MISE_OFFLINE=1",
		"MISE_AUTO_INSTALL=0", "MISE_TELEMETRY=0", "npm_config_offline=true",
		"npm_config_update_notifier=false", "COREPACK_ENABLE_NETWORK=0", "UV_OFFLINE=1", "UV_NO_CONFIG=1",
	)
}

// GNU timeout controls its own process group and forwards termination to
// children. Keep arbitrary stdout out of the report.
func (m *inventory) run(seconds int, args ...string) (string, error) {
	cmd := exec.CommandContext(m.ctx, "/usr/bin/timeout", append([]string{"-k", "5", strconv.Itoa(seconds)}, args...)...)
	cmd.Dir, cmd.Env = m.home, m.environment
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 6 * time.Second
	raw, err := cmd.Output()
	return strings.ToValidUTF8(string(raw), "�"), err
}

func (m *inventory) step(tool, label string, action func() error) {
	if !available(tool) {
		fmt.Fprintln(m.out, label+": unavailable, skipped")
		return
	}
	if err := action(); err != nil {
		m.failed = true
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			first, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n")
			hint := ""
			if runes := []rune(first); len(runes) > 0 {
				hint = " · " + string(runes[:min(len(runes), 140)])
			}
			fmt.Fprintf(m.diagnostics, "%s: failed (exit %d)%s\n", label, exit.ExitCode(), hint)
		} else {
			fmt.Fprintln(m.diagnostics, label+": unavailable or invalid response")
		}
	}
}

func (m *inventory) clean(tool, label string, args ...string) {
	m.step(tool, label, func() error {
		if _, err := m.run(300, args...); err != nil {
			return err
		}
		fmt.Fprintln(m.out, label+": complete")
		return nil
	})
}

func (m *inventory) weekly(check, noSudo, mole bool) {
	m.step("flatpak", "Flatpak", m.flatpak)
	m.step("snap", "Snap", m.snaps)
	m.step("docker", "Docker", m.docker)
	if available("ak") {
		fmt.Fprintln(m.out, "AgentKit: cache preserved, no verified rollback-safe prune")
	}
	if !check && !noSudo {
		if available("/usr/bin/snap") {
			m.step("/usr/bin/sudo", "Snap retention", m.retention)
		}
		if mole {
			fmt.Fprintln(m.out, "APT autoclean delegated to Mole")
		} else {
			m.clean("/usr/bin/apt-get", "APT autoclean", "/usr/bin/sudo", "-n", "/usr/bin/apt-get", "autoclean")
		}
	} else {
		fmt.Fprintln(m.out, "APT autoclean and privileged Snap query skipped")
	}
	for _, args := range [][]string{{"npm", "cache", "verify"}, {"pnpm", "store", "prune"}, {"uv", "cache", "prune"}} {
		label := strings.Join(args, " ")
		switch {
		case check:
			fmt.Fprintln(m.out, label+": skipped (check only)")
		case args[0] == "uv" && mole:
			fmt.Fprintln(m.out, label+": delegated to Mole")
		default:
			m.clean(args[0], label, args...)
		}
	}
}

func Maintenance(ctx context.Context, args []string) error {
	if len(args) == 1 && (args[0] == "flatpak-user" || args[0] == "flatpak-system") {
		count, err := unusedFlatpak(args[0] == "flatpak-user")
		if err == nil {
			fmt.Println(count)
		}
		return err
	}
	var period string
	var check, noSudo, mole bool
	for _, arg := range args {
		switch arg {
		case "--check-only":
			check = true
		case "--no-sudo":
			noSudo = true
		case "--mole-cleaned":
			mole = true
		case "weekly", "monthly":
			if period != "" {
				return errors.New("multiple maintenance periods")
			}
			period = arg
		default:
			return fmt.Errorf("unexpected maintenance argument %q", arg)
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	m := inventory{ctx: ctx, home: home, environment: maintenanceEnv(), out: os.Stdout, diagnostics: os.Stderr}
	switch period {
	case "monthly":
		m.step("fwupdmgr", "Firmware", m.firmware)
		m.step("apt-get", "APT orphan review", m.orphans)
		m.step("apt-mark", "APT manual review", m.manual)
	case "weekly":
		m.weekly(check, noSudo, mole)
	default:
		return errors.New("missing maintenance period")
	}
	m.step("mise", "mise inventory", m.mise)
	if m.failed {
		return errors.New("maintenance failed")
	}
	return nil
}
