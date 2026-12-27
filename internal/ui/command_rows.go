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
	aptFrame      = regexp.MustCompile(`^(?:(?:Reading (?:package lists|state information)|Building dependency tree|Calculating upgrade)(?:\.{3}|…)\s*\d{1,3}%|\d{1,3}%\s+\[.*\](?:\s+\S+\s*[kMGT]?B/s\s+.*)?|Progress: \[\s*\d{1,3}%\].*)$`)
	percentFrame  = regexp.MustCompile(`^\d{1,3}\s*%$`)
	fetchRow      = regexp.MustCompile(`^(?:Get|Hit):\d+\s`)
)

func (r *commandRows) apt() bool { return strings.HasPrefix(r.name, "APT ") }

// Old logs already have newlines in place of carriage returns. Only known
// progress formats can be discarded without the original overwrite signal.
func (r *commandRows) keep(line string, overwrite bool) bool {
	text := strings.TrimSpace(Plain(line))
	if r.apt() && text == "" {
		return false
	}
	if (strings.HasPrefix(text, "(") && databaseFrame.MatchString(text)) ||
		(overwrite && percentFrame.MatchString(text)) ||
		(r.name == "Flatpak" && flatProgress.MatchString(text)) ||
		(r.apt() && aptFrame.MatchString(text)) {
		r.progress = text
		if r.apt() {
			r.progress = line
		}
		return false
	}
	r.progress = ""
	if r.apt() && fetchRow.MatchString(text) {
		if r.lastFetch == text {
			return false
		}
		r.lastFetch = text
	} else {
		r.lastFetch = ""
	}
	return true
}
