// Package api defines the boundary between maintenance tasks and the run coordinator.
package api

import "context"

type Fields = map[string]any

// Options applies to a single command. A zero value runs a visible step
// with transient retries, in the user's home directory.
type Options struct {
	// TerminalOutput gives commands a sized output PTY when attached to a
	// terminal. Stdin stays disconnected, as for ordinary pipe output.
	TerminalOutput                                bool
	Dir                                           string
	NoRetry, Defer, Hidden, Classify, VerifyLater bool
	Schedule                                      string
	// ResolveBlocker may close a verified desktop session after an explicit
	// package error. A non-nil restore function permits exactly one retry.
	ResolveBlocker func(session Run, output string) (restore func())
}

type Run interface {
	Context() context.Context
	Home() string
	Root() string   // installed root containing scripts/ and functions/update/
	Binary() string // absolute path to this executable
	Mode() string
	Verbose() bool
	Due(key string, days int) bool
	Done(key string)
	Heading(title string)
	Begin(name string)
	Label(name, label string)
	Detail(text string, role ...string)
	Record(name, status, detail string, metrics ...Fields) bool
	Step(name string, cmd []string, seconds int, options ...Options) bool
	Status(name string) string
	Tail(name string) string
	Summary(key string, value any)
	// Probe returns trimmed output and success, using optional KEY=value overrides.
	Probe(cmd []string, seconds int, env ...string) (string, bool)
	// Pause restores normal terminal mode while fn runs.
	Pause(fn func())
	Renew() bool
}
