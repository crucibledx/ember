package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"time"
)

const (
	manifestVersion = 1
	backupLayout    = "20060102T150405.000Z"
)

// ErrNothingToUndo means no setup backup is left to restore.
var ErrNothingToUndo = errors.New("nothing to undo")

// Manifest records one setup run in EMBER_HOME/backups/<UTC timestamp>/manifest.json.
type Manifest struct {
	Version   int            `json:"version"`
	CreatedAt time.Time      `json:"created_at"`
	Undone    bool           `json:"undone,omitempty"`
	Files     []ManifestFile `json:"files"`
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

// Refusal is a file --undo left alone because it changed after setup.
type Refusal struct {
	Path string
	// Backup is the saved pre-setup copy, or "" when setup created the file.
	Backup string
}

// Restored is a file --undo put back. Copy is set when setup had created the file and undo removed it: the removed
// content stays there (mode 0600), so a generated hash key is never lost.
type Restored struct {
	Path, Copy string
}

// UndoResult is what --undo restored and refused, from the backup directory Backup.
type UndoResult struct {
	Backup   string
	Restored []Restored
	Refused  []Refusal
}

// Apply saves every file the plan changes under EMBER_HOME/backups/<UTC timestamp>/ with a manifest, then writes the
// plan. It returns the backup directory, or "" when there is nothing to change.
func Apply(plan Plan, files Files, emberHome string, now time.Time) (string, error) {
	if len(plan.Edits) == 0 {
		return "", nil
	}
	dir := filepath.Join(emberHome, "backups", now.UTC().Format(backupLayout))
	manifest := Manifest{Version: manifestVersion, CreatedAt: now.UTC()}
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
	for _, edit := range plan.Edits {
		if err := files.WriteFile(edit.Path, edit.After, edit.Perm); err != nil {
			return dir, fmt.Errorf("write %s: %w; run ember setup --undo to restore the files already written", edit.Path, err)
		}
	}
	return dir, nil
}

// Undo restores the files of the latest setup not yet undone. A file edited since that setup is refused unless force
// is set; the backup stays undoable until nothing is refused.
func Undo(files Files, emberHome string, force bool) (UndoResult, error) {
	root := filepath.Join(emberHome, "backups")
	names, err := files.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return UndoResult{}, ErrNothingToUndo
	}
	if err != nil {
		return UndoResult{}, fmt.Errorf("read %s: %w", root, err)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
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
			return UndoResult{}, fmt.Errorf("read backup manifest: %w", err)
		}
		var manifest Manifest
		if err := json.Unmarshal(data, &manifest); err != nil || manifest.Version != manifestVersion {
			return UndoResult{}, fmt.Errorf("%s: not a version %d backup manifest", filepath.Join(dir, "manifest.json"), manifestVersion)
		}
		if !manifest.Undone {
			return restore(files, dir, manifest, force)
		}
	}
	return UndoResult{}, ErrNothingToUndo
}

func restore(files Files, dir string, manifest Manifest, force bool) (UndoResult, error) {
	result := UndoResult{Backup: dir}
	for i, entry := range manifest.Files {
		current, err := files.ReadFile(entry.Path)
		exists := err == nil
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return result, fmt.Errorf("read %s: %w", entry.Path, err)
		}
		state := ""
		if exists {
			state = digest(current)
		}
		if exists == entry.Existed && state == entry.Before {
			continue
		}
		if state != entry.After && !force {
			refusal := Refusal{Path: entry.Path}
			if entry.Existed {
				refusal.Backup = filepath.Join(dir, entry.Backup)
			}
			result.Refused = append(result.Refused, refusal)
			continue
		}
		restored := Restored{Path: entry.Path}
		if !entry.Existed && exists {
			restored.Copy = filepath.Join(dir, fmt.Sprintf("%d.removed", i+1))
			if err := files.WriteFile(restored.Copy, current, 0o600); err != nil {
				return result, fmt.Errorf("keep a copy of %s: %w", entry.Path, err)
			}
		}
		if err := restoreFile(files, dir, entry); err != nil {
			return result, err
		}
		result.Restored = append(result.Restored, restored)
	}
	if len(result.Refused) == 0 {
		manifest.Undone = true
		if err := writeManifest(files, dir, manifest); err != nil {
			return result, err
		}
	}
	return result, nil
}

func restoreFile(files Files, dir string, entry ManifestFile) error {
	if !entry.Existed {
		if err := files.Remove(entry.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", entry.Path, err)
		}
		return nil
	}
	saved, err := files.ReadFile(filepath.Join(dir, entry.Backup))
	if err != nil {
		return fmt.Errorf("read the backup of %s: %w", entry.Path, err)
	}
	if err := files.WriteFile(entry.Path, saved, fs.FileMode(entry.Perm)); err != nil {
		return fmt.Errorf("restore %s: %w", entry.Path, err)
	}
	return nil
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
