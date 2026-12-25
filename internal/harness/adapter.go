// Package harness defines the boundary between Ember's core and coding-agent integrations.
package harness

import (
	"context"
	"errors"
	"io/fs"
)

// ErrNoRecords is wrapped by Parse when a session has no records a Run can start from yet, such as a session
// file holding only its opening metadata. The core skips such a session until its files change.
var ErrNoRecords = errors.New("no timestamped records")

// Adapter discovers a harness, describes its setup, and normalizes its local data.
// Implementations register themselves from init and do no direct file or process I/O.
type Adapter interface {
	Name() string
	Detect(env Env) Detection
	Setup(env Env, opts SetupOptions) []Change
	Sessions(env Env) ([]SessionRef, error)
	// Parse wraps ErrNoRecords when the session has no records yet, so the core does not report it as a failure; the
	// Run it returns then holds only Records and Skipped.
	Parse(fsys fs.FS, ref SessionRef) (Run, error)
	Mapping() Mapping
}

// Env supplies everything an adapter needs from the process environment.
// Command implementations must enforce a five-second timeout.
type Env struct {
	Home string
	// FS is rooted at Home and supplies filesystem discovery without direct adapter I/O.
	FS fs.FS
	OS string
	// Dir is the working directory, where a harness started here reads project settings; empty when unknown.
	Dir      string
	Getenv   func(string) string
	LookPath func(string) (string, error)
	Command  func(ctx context.Context, name string, args ...string) (string, error)
}

// Detection describes a harness installation without changing it.
type Detection struct {
	Installed    bool
	Version      string
	ConfigPaths  []string
	SessionPaths []string
}

// SetupOptions contains the harness-neutral setup choices an adapter needs.
// Conflict handling, file writes, and shell rendering belong to the core.
type SetupOptions struct {
	ListenHTTP string
	FactoryApp bool
	Content    bool
}

// SessionRef identifies one run and every file that contributes to it.
// Files are slash-separated paths relative to Env.Home; Parse receives os.DirFS(Home).
type SessionRef struct {
	RunID string
	Files []string
}
