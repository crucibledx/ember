package setup

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/crucibledx/ember/internal/harness"
)

// Edited is what Undo does with a file edited since the setup it undoes.
type Edited int

const (
	// RefuseEdited leaves the file alone and the setup undoable, so the next undo stops at it again.
	RefuseEdited Edited = iota
	// RestoreEdited restores it anyway (--force).
	RestoreEdited
	// KeepEdited leaves it as it is, with what setup wrote in it, and lets the setup count as undone, so the next undo
	// goes on to older setups (--keep-edited).
	KeepEdited
)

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

// UndoResult is what --undo restored, refused and kept, from the backup directory Backup.
type UndoResult struct {
	Backup   string
	Restored []Restored
	Refused  []Refusal
	// Kept are the edited files KeepEdited left as they are.
	Kept []Refusal
}

// Undo restores the files of the latest setup not yet undone. A file edited since that setup is handled as edited says;
// the backup stays undoable until nothing is refused.
func Undo(files Files, emberHome string, edited Edited) (UndoResult, error) {
	result, err := UndoResult{}, ErrNothingToUndo
	if walkErr := eachManifest(files, emberHome, func(dir string, manifest Manifest) bool {
		if manifest.Undone {
			return false
		}
		result, err = restore(files, emberHome, dir, manifest, edited)
		return true
	}); walkErr != nil {
		return UndoResult{}, walkErr
	}
	return result, err
}

func restore(files Files, emberHome, dir string, manifest Manifest, edited Edited) (UndoResult, error) {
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
		restored, err := alreadyRestored(files, entry, exists, state)
		if err != nil {
			return result, err
		}
		if restored {
			continue
		}
		if state != entry.After && edited != RestoreEdited {
			left := Refusal{Path: entry.Path}
			if entry.Existed {
				left.Backup = filepath.Join(dir, entry.Backup)
			}
			if edited == KeepEdited {
				result.Kept = append(result.Kept, left)
			} else {
				result.Refused = append(result.Refused, left)
			}
			continue
		}
		done := Restored{Path: entry.Path}
		if !entry.Existed && exists {
			done.Copy = filepath.Join(dir, fmt.Sprintf("%d.removed", i+1))
			if err := files.WriteFile(done.Copy, current, 0o600); err != nil {
				return result, fmt.Errorf("keep a copy of %s: %w", entry.Path, err)
			}
		}
		if err := restoreFile(files, dir, entry); err != nil {
			return result, err
		}
		result.Restored = append(result.Restored, done)
	}
	if len(result.Refused) == 0 {
		manifest.Undone = true
		manifest.KeptChanges = keptChanges(manifest.Changes, result.Kept, emberHome)
		if err := writeManifest(files, dir, manifest); err != nil {
			return result, err
		}
	}
	return result, nil
}

// keptChanges returns the values among changes that live in a kept file. Shell values live in the env scripts.
func keptChanges(changes []AppliedChange, kept []Refusal, emberHome string) []AppliedChange {
	var in []AppliedChange
	for _, change := range changes {
		paths := []string{change.Path}
		if change.Target == harness.EnvShell {
			paths = []string{filepath.Join(emberHome, "env.sh"), filepath.Join(emberHome, "env.fish"), filepath.Join(emberHome, "env.ps1")}
		}
		if slices.ContainsFunc(kept, func(k Refusal) bool { return slices.Contains(paths, k.Path) }) {
			in = append(in, change)
		}
	}
	return in
}

// alreadyRestored reports whether a file is as it was before setup: absent if setup created it, else with its old
// content and mode. Setup can change only the mode, as when it makes export.env private.
func alreadyRestored(files Files, entry ManifestFile, exists bool, state string) (bool, error) {
	if exists != entry.Existed || state != entry.Before {
		return false, nil
	}
	if !exists {
		return true, nil
	}
	perm, err := files.Perm(entry.Path)
	if err != nil {
		return false, fmt.Errorf("stat %s: %w", entry.Path, err)
	}
	return perm == fs.FileMode(entry.Perm), nil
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
