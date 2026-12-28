package system

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/biendo27/linux_maintain/internal/appsession"
)

// Vicinae normally starts at login. Only its standard user service can
// be stopped and restored automatically.
func (a app) managedVicinae() bool {
	if !a.processVisible() {
		return false
	}
	ctx, cancel := context.WithTimeout(a.ctx, 3*time.Second)
	defer cancel()
	a.ctx = ctx
	out, err := a.output("systemctl", "--user", "show", "vicinae.service", "--property=LoadState,ActiveState,SubState,FragmentPath,ExecStart")
	if err != nil {
		return false
	}
	state := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || state[key] != "" {
			return false
		}
		state[key] = value
	}
	const start = "{ path=/usr/local/bin/vicinae ; argv[]=/usr/local/bin/vicinae server --replace ; "
	return state["LoadState"] == "loaded" && state["ActiveState"] == "active" && state["SubState"] == "running" &&
		state["FragmentPath"] == "/usr/local/lib/systemd/user/vicinae.service" && strings.HasPrefix(state["ExecStart"], start)
}

func (a app) vicinaeReady() (bool, bool) {
	if a.desktopIdle() {
		return false, true
	}
	switch os.Getenv("MAINTAIN_RESTART_VICINAE") {
	case "", "1":
		if appsession.AutoClose() && a.managedVicinae() {
			return true, true
		}
	}
	return false, false
}

func (a app) stopBundleService() error {
	if a.name == "ollama" {
		return a.stopOllama()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 10*time.Second)
	defer cancel()
	a.ctx = ctx
	if _, err := a.output("systemctl", "--user", "stop", "vicinae.service"); err != nil {
		return err
	}
	// KillMode=process can leave extensions alive. Never kill stragglers.
	for !a.desktopIdle() {
		select {
		case <-ctx.Done():
			return errors.New("Vicinae processes are still active")
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil
}

func (a app) startBundleService(version string) error {
	if a.name == "ollama" {
		return a.restartOllama(version)
	}
	ctx, cancel := context.WithTimeout(a.ctx, 12*time.Second)
	defer cancel()
	a.ctx = ctx
	if _, err := a.output("systemctl", "--user", "start", "vicinae.service"); err != nil {
		return err
	}
	for {
		if a.managedVicinae() && a.command(a.launcher(), "ping").Run() == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("Vicinae failed to respond after start")
		case <-time.After(250 * time.Millisecond):
		}
	}
}
