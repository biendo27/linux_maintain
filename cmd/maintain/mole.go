package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/biendo27/linux_maintain/internal/api"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

var moleRelease = regexp.MustCompile(`(?m)^Mole version (\d+\.\d+\.\d+[\w.+-]*)$`)

func moleVersion(r api.Run) string {
	text, _ := r.Probe([]string{"mo", "--version"}, 15)
	if m := moleRelease.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return "?"
}
func hasMole(r api.Run, name string) bool {
	if installed("mo") {
		return true
	}
	r.Record(name, "skipped", "mo not installed")
	return false
}
func updateMole(r api.Run) {
	const name = "Mole update"
	if !hasMole(r, name) {
		return
	}
	before := moleVersion(r)
	ok := r.Step(name, []string{"mo", "update"}, 600, api.Options{NoRetry: true, VerifyLater: true})
	after := moleVersion(r)
	known := before != "?" && after != "?"
	if known {
		r.Summary("mole", map[string]string{"before": before, "after": after})
	}
	if !ok {
		return
	}
	if !known {
		r.Record(name, "notice", before+" → "+after)
		return
	}
	detail := before + " → " + after
	if before == after {
		detail = after + " unchanged"
	}
	r.Record(name, "ok", detail, api.Fields{"changed": before != after})
}

var unsafeConfig = regexp.MustCompile(`[|\x00-\x1f\x7f]`)

func whitelist(home string) ([]byte, error) {
	config := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(config) || unsafeConfig.MatchString(config) {
		config = filepath.Join(home, ".config")
	}
	path := filepath.Join(config, "mole/whitelist")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("invalid whitelist")
	}
	return os.ReadFile(path)
}

// Read one canonical line after restoring the terminal. Poll so an interrupt
// can cancel the prompt without leaving a goroutine reading subsequent keys.
func confirm(ctx context.Context) bool {
	return strings.EqualFold(inputLine(ctx), "yes")
}

func inputLine(ctx context.Context) string {
	poll := []unix.PollFd{{Fd: 0, Events: unix.POLLIN}}
	for ctx.Err() == nil {
		n, err := unix.Poll(poll, 100)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return ""
		}
		if n == 0 {
			continue
		}
		var line [4096]byte
		n, err = unix.Read(0, line[:])
		if err != nil || n == 0 {
			return ""
		}
		if line[n-1] != '\n' {
			return ""
		}
		return strings.TrimSpace(string(line[:n]))
	}
	return ""
}

func cleanMole(r api.Run) {
	const name, preview = "Mole clean", "Mole preview"
	if !hasMole(r, name) {
		return
	}
	before, err := whitelist(r.Home())
	if err != nil {
		r.Record(name, "failed", "Cannot prepare Mole cleanup ("+err.Error()+")")
		return
	}
	if !r.Step(preview, []string{"mo", "clean", "--dry-run"}, 600, api.Options{NoRetry: true, Hidden: true}) {
		r.Record(name, "skipped", "preview failed")
		return
	}
	text := strings.TrimSpace(r.Tail(preview))
	if text == "" {
		r.Record(name, "skipped", "preview unavailable")
		return
	}
	if !term.IsTerminal(0) || !term.IsTerminal(1) {
		if r.Verbose() {
			fmt.Println(text)
		}
		r.Record(name, "skipped", "interactive confirmation required")
		return
	}
	yes := false
	r.Pause(func() {
		fmt.Println(text)
		fmt.Println("Mole can permanently empty Trash, clear caches and remove unused Flatpak runtimes.")
		fmt.Println("Standard cache maintenance will run even if you skip Mole cleanup.")
		fmt.Print("Run mo clean? Type yes to confirm [no]: ")
		yes = confirm(r.Context())
	})
	if !yes || r.Context().Err() != nil {
		r.Record(name, "skipped", "not confirmed")
		return
	}
	after, err := whitelist(r.Home())
	if err != nil {
		r.Record(name, "failed", "Cannot prepare Mole cleanup ("+err.Error()+")")
		return
	}
	if (after == nil) != (before == nil) || !bytes.Equal(after, before) {
		r.Record(name, "skipped", "whitelist changed since preview")
		return
	}
	r.Step(name, []string{"mo", "clean"}, 1200, api.Options{NoRetry: true})
}

var warningLine = regexp.MustCompile(`(?m)^[ \t]*◎[ \t]+(.+)$`)
var attention = regexp.MustCompile(`\b\d+ needs? attention\b`)

func optimizeMole(r api.Run) {
	const name = "Mole optimize"
	if !hasMole(r, name) || !r.Step(name, []string{"mo", "optimize"}, 1200, api.Options{NoRetry: true, VerifyLater: true}) {
		return
	}
	output := r.Tail(name)
	var warnings []string
	for _, m := range warningLine.FindAllStringSubmatch(output, -1) {
		warnings = append(warnings, m[1])
	}
	if len(warnings) == 0 {
		warnings = attention.FindAllString(output, -1)
	}
	status := "ok"
	if len(warnings) > 0 {
		status = "notice"
	}
	r.Record(name, status, strings.Join(warnings, " · "))
}
