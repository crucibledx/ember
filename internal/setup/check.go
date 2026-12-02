package setup

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crucibledx/ember/internal/harness"
)

// Mismatch is a harness setting that does not hold the value setup writes for it.
type Mismatch struct {
	Change harness.Change
	// Where names the file the setting was read from; Current is its value there, empty when unset.
	Where, Current string
}

// Check lists the changes that are not in place. Shell variables are read from EMBER_HOME/env.sh, which setup writes
// for every shell; whether a running harness has them in its environment is not something files can tell.
func Check(emberHome string, env harness.Env, files Files, changes []harness.Change) ([]Mismatch, error) {
	b := &builder{req: Request{EmberHome: emberHome, Env: env}, files: files, edits: map[string]*Edit{}}
	var out []Mismatch
	for _, change := range changes {
		if len(change.OS) > 0 && !slices.Contains(change.OS, env.OS) {
			continue
		}
		current, where, err := b.setting(change)
		if err != nil {
			return nil, err
		}
		if !holds(current, change) {
			out = append(out, Mismatch{Change: change, Where: where, Current: current})
		}
	}
	return out, nil
}

func (b *builder) setting(change harness.Change) (string, string, error) {
	if change.Target == harness.EnvShell {
		path := filepath.Join(b.req.EmberHome, "env.sh")
		data, err := b.content(path)
		if err != nil {
			return "", "", err
		}
		value, _ := envValue(data, change.Key)
		return value, path, nil
	}
	values, err := b.existing(change, change.Key)
	if err != nil || len(values) == 0 {
		return "", change.Path, err
	}
	return values[0].value, values[0].where, nil
}

// Overrides lists the shell variables among changes that the environment or a shell profile sets to another value. A
// shell that sets one after sourcing env.sh gives the harness that value instead of Ember's.
func Overrides(env harness.Env, files Files, changes []harness.Change) ([]Mismatch, error) {
	b := &builder{req: Request{Env: env}, files: files, edits: map[string]*Edit{}}
	var out []Mismatch
	for _, change := range changes {
		if change.Target != harness.EnvShell || len(change.OS) > 0 && !slices.Contains(change.OS, env.OS) {
			continue
		}
		values, err := b.existing(change, change.Key)
		if err != nil {
			return nil, err
		}
		for _, v := range values {
			if v.value != change.Value && (!change.MergeList || !slices.Contains(strings.Split(v.value, ","), change.Value)) {
				out = append(out, Mismatch{Change: change, Where: v.where, Current: v.value})
			}
		}
	}
	return out, nil
}

// holds reports whether current carries change's value. A merged list only needs to contain it; env.sh writes one
// as a shell expression ending in the quoted value.
func holds(current string, change harness.Change) bool {
	switch {
	case !change.MergeList:
		return current == change.Value
	case change.Target == harness.EnvShell:
		return strings.HasSuffix(current, shQuote(change.Value))
	}
	return slices.Contains(strings.Split(current, ","), change.Value)
}

// Setups summarizes the setups not undone: when the latest was applied (zero when none was) and every file they
// changed.
type Setups struct {
	Latest time.Time
	Files  []string
}

// ReadSetups reads the backup manifests under EMBER_HOME/backups.
func ReadSetups(files Files, emberHome string) (Setups, error) {
	var s Setups
	err := eachManifest(files, emberHome, func(_ string, manifest Manifest) bool {
		if manifest.Undone {
			return false
		}
		if s.Latest.IsZero() {
			s.Latest = manifest.CreatedAt
		}
		for _, f := range manifest.Files {
			if !slices.Contains(s.Files, f.Path) {
				s.Files = append(s.Files, f.Path)
			}
		}
		return false
	})
	if err != nil {
		return Setups{}, fmt.Errorf("read the setup backups: %w", err)
	}
	return s, nil
}
