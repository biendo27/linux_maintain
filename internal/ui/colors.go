// Package ui renders maintenance progress, streamed commands and saved runs.
package ui

import (
	"os"
	"regexp"
	"strings"
	"unicode"

	"github.com/mattn/go-runewidth"
	"golang.org/x/term"
)

var colors = map[string]string{
	"section": "1;35", "task": "1;34", "ok": "32", "failed": "31",
	"notice": "33", "retry": "33", "skipped": "90", "changed": "36", "group": "35",
}

func colorEnabled() bool {
	_, disabled := os.LookupEnv("NO_COLOR")
	return !disabled && os.Getenv("TERM") != "dumb" && term.IsTerminal(int(os.Stdout.Fd()))
}

func paint(text, role string, enabled bool) string {
	if code, ok := colors[role]; enabled && ok {
		return "\x1b[" + code + "m" + text + "\x1b[0m"
	}
	return text
}

func Paint(text, role string) string { return paint(text, role, colorEnabled()) }

var marker = regexp.MustCompile(`(?i)^(\s*(?:(?:mise|npm|pnpm|yarn)\s+)?)((W:|WARN(?:ING)?:?|\[WARN(?:ING)?\])|(E:|ERR(?:OR)?[!:]?|FAILED:?|\[ERROR\]|✗)|✓)(?:\s|$)`)

func highlight(text string) string {
	m := marker.FindStringSubmatchIndex(text)
	if m == nil {
		return text
	}
	role := "ok"
	if m[6] >= 0 {
		role = "notice"
	} else if m[8] >= 0 {
		role = "failed"
	}
	return text[:m[4]] + paint(text[m[4]:m[5]], role, true) + text[m[5]:]
}

func Detail(text, role string) string {
	enabled := colorEnabled()
	if enabled && role == "" {
		text = highlight(text)
	}
	return paint("│", "task", enabled) + "  " + paint(text, role, enabled)
}

const ansiPattern = `\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\a\x1b]*(?:\a|\x1b\\)`

var ansi = regexp.MustCompile(ansiPattern)

func Plain(text string) string {
	if !strings.Contains(text, "\x1b") {
		return text
	}
	return ansi.ReplaceAllString(text, "")
}

func printable(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, text)
}

func fit(text string, width int) string {
	text = printable(text)
	for i, r := range text {
		width -= runewidth.RuneWidth(r)
		if width < 1 {
			return text[:i] + "…"
		}
	}
	return text
}
