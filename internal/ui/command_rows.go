package ui

import (
	"regexp"
	"strings"
)

// One filter per command attempt or expanded history step. Never suppress
// repeated diagnostics, retries or matching text from a different step.
type commandRows struct {
	name, lastFetch, progress string
}

var (
	databaseFrame = regexp.MustCompile(`^\(Reading database (?:\.{3}|…)\s*(?:\d{1,3}\s*%)?$`)
	aptFrame      = regexp.MustCompile(`^(?:(?:Reading (?:package lists|state information)|Building dependency tree|Calculating upgrade)(?:\.{3}|…)\s*\d{1,3}%|\d{1,3}%\s+\[.*\]|Progress: \[\s*\d{1,3}%\].*)$`)
	percentFrame  = regexp.MustCompile(`^\d{1,3}\s*%$`)
	fetchRow      = regexp.MustCompile(`^(?:Get|Hit):\d+\s`)
)

func (r *commandRows) apt() bool { return strings.HasPrefix(r.name, "APT ") }

// Old logs already have newlines in place of carriage returns. Only known
// progress formats can be discarded without the original overwrite signal.
func (r *commandRows) keep(plain string, overwrite bool) bool {
	text := strings.TrimSpace(plain)
	if r.apt() && text == "" {
		return false
	}
	if (strings.HasPrefix(text, "(") && databaseFrame.MatchString(text)) ||
		(overwrite && percentFrame.MatchString(text)) ||
		(r.name == "Flatpak" && flatProgress.MatchString(text)) ||
		(r.apt() && aptFrame.MatchString(text)) {
		r.progress = text
		return false
	}
	r.progress = ""
	if r.apt() && fetchRow.MatchString(text) {
		if r.lastFetch == plain {
			return false
		}
		r.lastFetch = plain
	} else {
		r.lastFetch = ""
	}
	return true
}

// APT and dpkg run noninteractively. Assign roles to plain output so
// old sanitized logs and a live terminal use the same palette.
func (r *commandRows) role(plain string) string {
	if !r.apt() && !strings.HasPrefix(plain, "(Reading database ") {
		return ""
	}
	text := strings.TrimSpace(plain)
	has := func(prefixes ...string) bool {
		for _, prefix := range prefixes {
			if strings.HasPrefix(text, prefix) {
				return true
			}
		}
		return false
	}
	switch {
	case has("Err:", "E:", "Error:", "dpkg: error"):
		return "failed"
	case has("Ign:", "W:", "Warning:", "WARNING:", "dpkg: warning", "Removing "):
		return "notice"
	case has("Hit:", "Fetched ", "Setting up "):
		return "ok"
	case has("Get:", "Unpacking ", "Preparing to unpack ", "Download size:", "Space needed:", "Freed space:"):
		return "changed"
	case has("Reading ", "(Reading database ", "Building dependency tree", "Calculating upgrade", "Processing triggers for ", "apt-listchanges:"):
		return "task"
	case has("Upgrading:", "Installing:", "Summary:", "Not upgrading:"):
		return "section"
	}
	return ""
}
