package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"time"

	"github.com/crucibledx/ember/internal/harness"
)

const (
	manifestVersion = 1
	backupLayout    = "20060102T150405.000Z"
)

// ErrNothingToUndo means no setup backup is left to restore.
var ErrNothingToUndo = errors.New("nothing to undo")

// Manifest records one setup run in EMBER_HOME/backups/<UTC timestamp>/manifest.json.
type Manifest struct {
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	Undone    bool      `json:"undone,omitempty"`
	// ListenHTTP is the listen.http address the harness changes of this run point at.
	ListenHTTP string         `json:"listen_http,omitempty"`
	Files      []ManifestFile `json:"files"`
	// Changes are the exclusive harness values this run wrote, so a later run can tell them from someone else's.
	Changes []AppliedChange `json:"changes,omitempty"`
	// KeptChanges are the Changes in files an undo kept as edited: they stay Ember's after this run is undone.
	KeptChanges []AppliedChange `json:"kept_changes,omitempty"`
}

// AppliedChange is one exclusive harness value setup wrote.
type AppliedChange struct {
	Target harness.Target `json:"target"`
	Path   string         `json:"path,omitempty"`
	Key    string         `json:"key"`
	Value  string         `json:"value"`
}

// ManifestFile is one file setup changed: the SHA-256 of its content before and after, its saved copy, and its mode
// before setup (for a file setup created, the mode setup gave it).
type ManifestFile struct {
	Path    string `json:"path"`
	Existed bool   `json:"existed"`
	Backup  string `json:"backup,omitempty"`
	Before  string `json:"before_sha256,omitempty"`
	After   string `json:"after_sha256"`
	Perm    uint32 `json:"perm"`
}

// Apply saves every file the plan changes under EMBER_HOME/backups/<UTC timestamp>/ with a manifest, then writes the
// plan. It returns the backup directory, or "" when there is nothing to change.
func Apply(plan Plan, files Files, emberHome string, now time.Time) (string, error) {
	if len(plan.Edits) == 0 {
		return "", nil
	}
	dir := filepath.Join(emberHome, "backups", now.UTC().Format(backupLayout))
	manifest := Manifest{Version: manifestVersion, CreatedAt: now.UTC(), ListenHTTP: plan.Config.Listen.HTTP}
	for i, edit := range plan.Edits {
		entry := ManifestFile{Path: edit.Path, Existed: edit.Existed, After: digest(edit.After), Perm: uint32(edit.Perm)}
		if edit.Existed {
			entry.Perm = uint32(edit.BeforePerm)
			entry.Backup, entry.Before = fmt.Sprintf("%d.bak", i+1), digest(edit.Before)
			if err := files.WriteFile(filepath.Join(dir, entry.Backup), edit.Before, 0o600); err != nil {
				return "", fmt.Errorf("back up %s: %w", edit.Path, err)
			}
		}
		manifest.Files = append(manifest.Files, entry)
	}
	if err := writeManifest(files, dir, manifest); err != nil {
		return "", err
	}
	// Values are recorded as Ember's only once their file is written: a later setup overwrites recorded values.
	for i, edit := range plan.Edits {
		if err := files.WriteFile(edit.Path, edit.After, edit.Perm); err != nil {
			err = fmt.Errorf("write %s: %w; run ember setup --undo to restore the files already written", edit.Path, err)
			manifest.Changes = written(plan, plan.Edits[i:])
			if recordErr := writeManifest(files, dir, manifest); recordErr != nil {
				err = errors.Join(err, fmt.Errorf("%w; a rerun may report values this setup wrote as conflicts (rerun with --force)", recordErr))
			}
			return dir, err
		}
	}
	manifest.Changes = plan.Applied
	return dir, writeManifest(files, dir, manifest)
}

// written returns the plan's applied values whose file is not among unwritten. Shell values live in the env script.
func written(plan Plan, unwritten []Edit) []AppliedChange {
	var changes []AppliedChange
	for _, change := range plan.Applied {
		path := change.Path
		if change.Target == harness.EnvShell {
			path = plan.EnvScript
		}
		if !slices.ContainsFunc(unwritten, func(e Edit) bool { return e.Path == path }) {
			changes = append(changes, change)
		}
	}
	return changes
}

// eachManifest calls visit with each backup directory under EMBER_HOME/backups and its manifest, newest first, until
// visit returns true.
func eachManifest(files Files, emberHome string, visit func(dir string, manifest Manifest) bool) error {
	root := filepath.Join(emberHome, "backups")
	names, err := files.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", root, err)
	}
	slices.Sort(names)
	slices.Reverse(names)
	for _, name := range names {
		if _, err := time.Parse(backupLayout, name); err != nil {
			continue // not a backup, such as .DS_Store
		}
		dir := filepath.Join(root, name)
		data, err := files.ReadFile(filepath.Join(dir, "manifest.json"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read backup manifest: %w", err)
		}
		var manifest Manifest
		if err := json.Unmarshal(data, &manifest); err != nil || manifest.Version != manifestVersion {
			return fmt.Errorf("%s: not a version %d backup manifest", filepath.Join(dir, "manifest.json"), manifestVersion)
		}
		if visit(dir, manifest) {
			return nil
		}
	}
	return nil
}

// applied is what earlier setups not undone recorded, and the values undone ones left in kept files.
type applied struct {
	// listen is the address the latest setup pointed harnesses at.
	listen string
	// since is when listen was first applied: the oldest manifest of the latest run of manifests that recorded it.
	// An Ember started before then cannot be listening there.
	since time.Time
	// changes are every exclusive value earlier setups wrote. Each is Ember's own, even after config.yaml's
	// listen.http was edited or a later setup skipped that harness or file.
	changes []AppliedChange
}

func readApplied(files Files, emberHome string) (applied, error) {
	var a applied
	latestRun := true
	err := eachManifest(files, emberHome, func(_ string, manifest Manifest) bool {
		a.changes = append(a.changes, manifest.KeptChanges...)
		if manifest.Undone || manifest.ListenHTTP == "" {
			return false
		}
		a.changes = append(a.changes, manifest.Changes...)
		if a.listen == "" {
			a.listen = manifest.ListenHTTP
		}
		latestRun = latestRun && manifest.ListenHTTP == a.listen
		if latestRun {
			a.since = manifest.CreatedAt
		}
		return false
	})
	return a, err
}

func writeManifest(files Files, dir string, manifest Manifest) error {
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("encode backup manifest: %w", err)
	}
	if err := files.WriteFile(filepath.Join(dir, "manifest.json"), append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write backup manifest: %w", err)
	}
	return nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
