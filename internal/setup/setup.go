// Package setup plans and applies `ember setup`: each harness's documented changes, Ember's own files under
// EMBER_HOME, conflicts with existing exports, backups and undo. It does no I/O itself: files go through Files and
// the listen port check through Request.CheckPort.
package setup

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/tree"
)

const (
	configFile    = "config.yaml"
	exportEnvFile = "export.env"
	hashKeyVar    = "EMBER_HASH_KEY"
)

// Files is the file access setup needs. Paths are absolute. ReadFile, Perm and ReadDir return an error matching
// fs.ErrNotExist for a missing path; Perm reports only the bits the platform can change; ReadDir returns entry names.
// WriteFile creates missing parent directories and gives the file exactly mode perm. WriteFile and Remove act on the
// file a chain of symlinks ends at, so the links stay.
type Files interface {
	ReadFile(name string) ([]byte, error)
	Perm(name string) (fs.FileMode, error)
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
	// PowerShellProfiles are the PowerShell profile files each edition's $PROFILE names. Setup reads them, with the
	// default paths, for existing exports, and --profile edits them.
	PowerShellProfiles []string
	// Lookback replaces sessions.lookback when above zero.
	Lookback time.Duration
	Now      time.Time
	Rand     io.Reader
	// CheckPort says why Ember cannot listen on addr, or returns nil when addr is free or, for a non-zero owner, held
	// by the Ember owner describes.
	CheckPort func(addr string, owner PortOwner) error
}

// ErrPortInUse matches a CheckPort error for an address another process listens on, as opposed to one this machine
// cannot listen on at all.
var ErrPortInUse = errors.New("address in use")

// PortOwner describes the Ember that may hold the listen address setup last applied: this user's Ember answering at
// StatusAddr and started at or after Since, when setup applied that address. An Ember started earlier still runs an
// older config, so it does not listen there.
type PortOwner struct {
	StatusAddr string
	Since      time.Time
}

// Plan is what setup would change. Nothing is written until Apply.
type Plan struct {
	Harnesses []Harness
	Edits     []Edit
	Conflicts []Conflict
	// Managed are the values an organization's managed settings set, which decide their signals instead of setup:
	// it writes nothing for those signals, with or without --force and --adopt-existing.
	Managed   []Conflict
	Config    config.Config
	HashKeyID string
	// Backfill counts the sessions newer than sessions.lookback that the first run exports.
	Backfill int
	// EnvScript is the script shells must source when setup writes shell environment: EMBER_HOME/env.sh, or env.ps1
	// on Windows.
	EnvScript string
	// Restart lists the harness files setup changes; whatever reads them must be restarted.
	Restart []Restart
	// Unset are environment variables whose value setup replaced or adopted for a harness that reads the environment
	// ahead of its settings file: until they are unset where the harness starts, it still sends there.
	Unset []string
	// Applied are the exclusive harness values the plan writes, recorded in the backup manifest.
	Applied []AppliedChange
}

// Restart is a changed harness file and, when its adapter gave one, the note saying what to restart.
type Restart struct {
	Path, Note string
}

// Harness is one adapter's detection result.
type Harness struct {
	Name     string
	Version  string
	Detected bool
}

// Edit replaces a file's content. Before is nil when the file does not exist; BeforePerm is its mode when it does.
type Edit struct {
	Path       string
	Before     []byte
	After      []byte
	Existed    bool
	BeforePerm fs.FileMode
	Perm       fs.FileMode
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
	managed   []Conflict
	shell     []harness.Change
	restart   []Restart
	applied   []AppliedChange
	// adopted is the destination --adopt-existing took for each signal; shared the one that became the shared export.
	adopted map[string]adoption
	shared  *adoption
	// start is the export before any adoption: the existing config's, or --endpoint's.
	start config.Config
	// seen are the values exclusive harness keys already have.
	seen []adoption
	// harness is the adapter whose changes are being applied, and decided the signals its managed settings decide.
	harness string
	decided map[string]bool
	unset   []string
}

// Build plans setup for req without writing anything.
func Build(req Request, files Files) (Plan, error) {
	b := &builder{req: req, files: files, edits: map[string]*Edit{}, adopted: map[string]adoption{}}
	cfgPath := filepath.Join(req.EmberHome, configFile)
	raw, err := b.content(cfgPath)
	if err != nil {
		return Plan{}, err
	}
	// Read now so the plan lists Ember's own files first, in a fixed order.
	if _, err := b.content(filepath.Join(req.EmberHome, exportEnvFile)); err != nil {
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
	earlier, err := readApplied(files, req.EmberHome)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{}
	b.start = cfg
	if err := b.applyHarnesses(&plan, &cfg, earlier.changes); err != nil {
		return Plan{}, err
	}
	b.checkMovedExports()
	b.checkPort(cfg, cfgPath, len(raw) > 0, earlier)
	if plan.HashKeyID, err = b.hashKey(); err != nil {
		return Plan{}, err
	}
	if err := b.checkAdoptions(cfg); err != nil {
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
	// An unchanged config keeps its bytes, so a hand-edited file keeps its comments and layout.
	if len(raw) == 0 || !reflect.DeepEqual(previous, cfg) {
		encoded, err := config.Encode(cfg)
		if err != nil {
			return Plan{}, err
		}
		b.put(cfgPath, encoded, 0o644)
	}
	plan.Config, plan.Conflicts, plan.Managed, plan.Edits, plan.Applied = cfg, b.conflicts, b.managed, b.changed(), b.applied
	plan.Unset = b.unset
	for _, r := range b.restart {
		changed := slices.ContainsFunc(plan.Edits, func(e Edit) bool { return e.Path == r.Path })
		if changed && !slices.ContainsFunc(plan.Restart, func(p Restart) bool { return p.Path == r.Path }) {
			plan.Restart = append(plan.Restart, r)
		}
	}
	return plan, nil
}

func (b *builder) checkPort(cfg config.Config, cfgPath string, hadConfig bool, earlier applied) {
	if b.req.Force {
		return
	}
	var owner PortOwner
	if earlier.listen != "" && earlier.listen == cfg.Listen.HTTP {
		owner = PortOwner{StatusAddr: cfg.Listen.Status, Since: earlier.since}
	}
	err := b.req.CheckPort(cfg.Listen.HTTP, owner)
	if err == nil {
		return
	}
	fix := "set listen.http in that file to a free address and rerun ember setup"
	if !hadConfig {
		fix = "create that file with listen: {http: 127.0.0.1:<free port>} and rerun ember setup"
	}
	b.conflicts = append(b.conflicts, Conflict{
		File: cfgPath, Key: "listen.http", Current: err.Error(), Wanted: cfg.Listen.HTTP,
		Fix: fix + ", or rerun with --force and free the port before ember up",
	})
}

// applyHarnesses plans each detected adapter's changes. earlier are the values earlier setups wrote, which are Ember's
// own rather than conflicts.
func (b *builder) applyHarnesses(plan *Plan, cfg *config.Config, earlier []AppliedChange) error {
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
		b.harness = adapter.Name()
		opts := harness.SetupOptions{ListenHTTP: cfg.Listen.HTTP, FactoryApp: b.req.FactoryApp, Content: cfg.Privacy.Content}
		changes := slices.DeleteFunc(adapter.Setup(b.req.Env, opts), func(c harness.Change) bool {
			return len(c.OS) > 0 && !slices.Contains(c.OS, b.req.Env.OS)
		})
		changes, managed, err := b.unmanaged(changes)
		if err != nil {
			return fmt.Errorf("%s: %w", adapter.Name(), err)
		}
		b.managed = append(b.managed, managed...)
		for _, change := range changes {
			if err := b.apply(change, cfg, earlier); err != nil {
				return fmt.Errorf("%s: %w", adapter.Name(), err)
			}
		}
		count, err := backfill(adapter, b.req.Env, b.req.Now, cfg.Sessions.Lookback)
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

// backfill counts the runs the receiver's first poll exports: each run once, when its last record is within lookback
// of now. A session that does not parse is not exported, so it is not counted.
func backfill(adapter harness.Adapter, env harness.Env, now time.Time, lookback time.Duration) (int, error) {
	if env.FS == nil {
		return 0, nil
	}
	refs, err := adapter.Sessions(env)
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	count := 0
	for _, ref := range refs {
		if seen[ref.RunID] {
			continue
		}
		seen[ref.RunID] = true
		run, err := adapter.Parse(env.FS, ref)
		if err != nil || run.StartedAt.IsZero() {
			continue
		}
		if !now.After(tree.LastRecord(run).Add(lookback)) {
			count++
		}
	}
	return count, nil
}
