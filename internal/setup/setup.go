// Package setup plans and applies `ember setup`: each harness's documented changes, Ember's own files under
// EMBER_HOME, conflicts with existing exports, backups and undo. It does no I/O itself: files go through Files and
// the listen port check through Request.PortTaken.
package setup

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
)

const (
	configFile    = "config.yaml"
	exportEnvFile = "export.env"
	hashKeyVar    = "EMBER_HASH_KEY"
)

// Files is the file access setup needs. Paths are absolute. ReadFile and ReadDir return an error matching
// fs.ErrNotExist for a missing path; WriteFile creates missing parent directories.
type Files interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	Remove(name string) error
	ReadDir(name string) ([]string, error)
}

// Request is one `ember setup` invocation.
type Request struct {
	EmberHome string
	Env       harness.Env
	Adapters  []harness.Adapter
	// Harnesses limits setup to these adapter names; empty means every registered adapter.
	Harnesses     []string
	Endpoint      string
	Stack         bool
	Profile       bool
	FactoryApp    bool
	AdoptExisting bool
	Force         bool
	// HashKey is the key from EMBER_HASH_KEY or --hash-key-file; empty when neither was given.
	HashKey string
	// Lookback replaces sessions.lookback when above zero.
	Lookback time.Duration
	Now      time.Time
	Rand     io.Reader
	// PortTaken reports whether addr is held by anything other than this user's Ember, whose status endpoint is
	// statusAddr.
	PortTaken func(addr, statusAddr string) bool
}

// Plan is what setup would change. Nothing is written until Apply.
type Plan struct {
	Harnesses []Harness
	Edits     []Edit
	Conflicts []Conflict
	Config    config.Config
	HashKeyID string
	// Backfill counts the sessions newer than sessions.lookback that the first run exports.
	Backfill int
	// EnvScript is EMBER_HOME/env.sh when setup writes shell environment; shells must source it.
	EnvScript string
	// Restart lists the harness files setup changes; whatever reads them must be restarted.
	Restart []string
}

// Harness is one adapter's detection result.
type Harness struct {
	Name     string
	Version  string
	Detected bool
}

// Edit replaces a file's content. Before is nil when the file does not exist.
type Edit struct {
	Path    string
	Before  []byte
	After   []byte
	Existed bool
	Perm    fs.FileMode
}

// Conflict is an existing value setup does not overwrite without --adopt-existing or --force.
type Conflict struct {
	File, Key, Current, Wanted, Fix string
}

const exclusiveFix = "rerun with --adopt-existing to make the current value Ember's export destination " +
	"(Ember forwards everything there), or with --force to replace it"

type builder struct {
	req       Request
	files     Files
	edits     map[string]*Edit
	order     []string
	conflicts []Conflict
	shell     []harness.Change
	restart   []string
}

// Build plans setup for req without writing anything.
func Build(req Request, files Files) (Plan, error) {
	b := &builder{req: req, files: files, edits: map[string]*Edit{}}
	cfgPath := filepath.Join(req.EmberHome, configFile)
	raw, err := b.content(cfgPath)
	if err != nil {
		return Plan{}, err
	}
	previous, err := config.Decode(bytes.NewReader(raw))
	if err != nil {
		return Plan{}, fmt.Errorf("%s: %w; fix or remove the file, then rerun ember setup", cfgPath, err)
	}
	cfg := previous
	if err := chooseExport(&cfg, req, len(raw) > 0); err != nil {
		return Plan{}, err
	}
	if req.Lookback > 0 {
		cfg.Sessions.Lookback = req.Lookback
	}
	plan := Plan{}
	if err := b.applyHarnesses(&plan, &cfg, previous, len(raw) > 0); err != nil {
		return Plan{}, err
	}
	if !req.Force && req.PortTaken(cfg.Listen.HTTP, cfg.Listen.Status) {
		b.conflicts = append(b.conflicts, Conflict{
			File: cfgPath, Key: "listen.http", Current: cfg.Listen.HTTP + " is in use by another process", Wanted: cfg.Listen.HTTP,
			Fix: "set listen.http in that file to a free address and rerun ember setup, or rerun with --force and free the port before ember up",
		})
	}
	if plan.HashKeyID, err = b.hashKey(); err != nil {
		return Plan{}, err
	}
	if plan.EnvScript, err = b.renderShells(); err != nil {
		return Plan{}, err
	}
	if req.Profile {
		if err := b.profile(); err != nil {
			return Plan{}, err
		}
	}
	encoded, err := config.Encode(cfg)
	if err != nil {
		return Plan{}, err
	}
	b.put(cfgPath, encoded, 0o644)
	plan.Config, plan.Conflicts, plan.Edits = cfg, b.conflicts, b.changed()
	for _, path := range b.restart {
		if slices.ContainsFunc(plan.Edits, func(e Edit) bool { return e.Path == path }) && !slices.Contains(plan.Restart, path) {
			plan.Restart = append(plan.Restart, path)
		}
	}
	return plan, nil
}

func (b *builder) applyHarnesses(plan *Plan, cfg *config.Config, previous config.Config, hadConfig bool) error {
	adapters, err := selectAdapters(b.req.Adapters, b.req.Harnesses)
	if err != nil {
		return err
	}
	for _, adapter := range adapters {
		detection := adapter.Detect(b.req.Env)
		plan.Harnesses = append(plan.Harnesses, Harness{Name: adapter.Name(), Version: detection.Version, Detected: detection.Installed})
		if !detection.Installed {
			continue
		}
		opts := harness.SetupOptions{ListenHTTP: cfg.Listen.HTTP, FactoryApp: b.req.FactoryApp, Content: cfg.Privacy.Content}
		var earlier []harness.Change
		if hadConfig {
			earlierOpts := opts
			earlierOpts.ListenHTTP = previous.Listen.HTTP
			earlier = adapter.Setup(b.req.Env, earlierOpts)
		}
		for _, change := range adapter.Setup(b.req.Env, opts) {
			if len(change.OS) > 0 && !slices.Contains(change.OS, b.req.Env.OS) {
				continue
			}
			if err := b.apply(change, cfg, earlier); err != nil {
				return fmt.Errorf("%s: %w", adapter.Name(), err)
			}
		}
		count, err := backfill(adapter, b.req.Env, b.req.Now.Add(-cfg.Sessions.Lookback))
		if err != nil {
			return fmt.Errorf("count %s sessions: %w", adapter.Name(), err)
		}
		plan.Backfill += count
	}
	return nil
}

func selectAdapters(all []harness.Adapter, names []string) ([]harness.Adapter, error) {
	if len(names) == 0 {
		return all, nil
	}
	known := make([]string, 0, len(all))
	for _, adapter := range all {
		known = append(known, adapter.Name())
	}
	selected := make([]harness.Adapter, 0, len(names))
	for _, name := range names {
		i := slices.Index(known, name)
		if i < 0 {
			return nil, fmt.Errorf("--harness %s: unknown harness; known: %s", name, strings.Join(known, ", "))
		}
		selected = append(selected, all[i])
	}
	return selected, nil
}

// backfill counts sessions whose main file changed after since.
func backfill(adapter harness.Adapter, env harness.Env, since time.Time) (int, error) {
	if env.FS == nil {
		return 0, nil
	}
	refs, err := adapter.Sessions(env)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, ref := range refs {
		if len(ref.Files) == 0 {
			continue
		}
		info, err := fs.Stat(env.FS, ref.Files[0])
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if info.ModTime().After(since) {
			count++
		}
	}
	return count, nil
}

// content returns a file's planned content, reading it on first use.
func (b *builder) content(path string) ([]byte, error) {
	if edit, ok := b.edits[path]; ok {
		return edit.After, nil
	}
	data, err := b.files.ReadFile(path)
	existed := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	b.edits[path] = &Edit{Path: path, Before: data, After: data, Existed: existed, Perm: 0o644}
	b.order = append(b.order, path)
	return data, nil
}

// put sets a file's planned content; content must have been called for path.
func (b *builder) put(path string, data []byte, perm fs.FileMode) {
	edit := b.edits[path]
	edit.After, edit.Perm = data, perm
}

func (b *builder) exists(path string) bool {
	_, err := b.files.ReadDir(path)
	return err == nil
}

func (b *builder) changed() []Edit {
	var edits []Edit
	for _, path := range b.order {
		edit := b.edits[path]
		if edit.Existed && bytes.Equal(edit.Before, edit.After) || !edit.Existed && edit.After == nil {
			continue
		}
		edits = append(edits, *edit)
	}
	return edits
}
