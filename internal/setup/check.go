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

// Check lists the changes that are not in place, at most one mismatch per change. Shell variables are read from each
// script setup writes on every OS (env.sh, env.fish and env.ps1, since PowerShell runs on macOS and Linux too), naming
// the first that lacks the value; whether a running harness has them in its environment is not something files can
// tell.
func Check(emberHome string, env harness.Env, files Files, changes []harness.Change) ([]Mismatch, error) {
	b := &builder{req: Request{EmberHome: emberHome, Env: env}, files: files, edits: map[string]*Edit{}}
	var out []Mismatch
	for _, change := range changes {
		if len(change.OS) > 0 && !slices.Contains(change.OS, env.OS) {
			continue
		}
		m, differs, err := b.mismatch(change)
		if err != nil {
			return nil, err
		}
		if differs {
			out = append(out, m)
		}
	}
	return out, nil
}

// shellScript is an env script setup writes: how a variable is read from it and how it quotes a value.
type shellScript struct {
	name  string
	value func([]byte, string) (string, bool)
	quote func(string) string
}

func (b *builder) mismatch(change harness.Change) (Mismatch, bool, error) {
	if change.Target != harness.EnvShell {
		values, err := b.existing(change, change.Key)
		if err != nil {
			return Mismatch{}, false, err
		}
		m := Mismatch{Change: change, Where: change.Path}
		if len(values) > 0 {
			m.Current, m.Where = values[0].value, values[0].where
		}
		return m, !holds(m.Current, change, nil), nil
	}
	for _, s := range []shellScript{{"env.sh", envValue, shQuote}, {"env.fish", fishValue, fishQuote}, {"env.ps1", psValue, psQuote}} {
		path := filepath.Join(b.req.EmberHome, s.name)
		data, err := b.content(path)
		if err != nil {
			return Mismatch{}, false, err
		}
		if value, _ := s.value(data, change.Key); !holds(value, change, s.quote) {
			return Mismatch{Change: change, Where: path, Current: value}, true, nil
		}
	}
	return Mismatch{}, false, nil
}

// Overrides lists the settings that give a change's key another value and win over the place setup writes: a shell
// variable set in the environment or a shell profile (a shell that sets one after sourcing env.sh gives the harness
// that value), a JSON key's variable in the environment, and the key in one of the change's Managed or Overrides
// files.
func Overrides(env harness.Env, files Files, changes []harness.Change) ([]Mismatch, error) {
	b := &builder{req: Request{Env: env}, files: files, edits: map[string]*Edit{}}
	var out []Mismatch
	for _, change := range changes {
		if len(change.OS) > 0 && !slices.Contains(change.OS, env.OS) {
			continue
		}
		values, err := b.overriding(change)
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

func (b *builder) overriding(change harness.Change) ([]found, error) {
	var values []found
	switch {
	case change.Target == harness.EnvShell:
		return b.existing(change, change.Key)
	case change.Target == harness.JSONKey && change.Environment:
		values = b.withEnvironment(change.Key, "", "")
	}
	for _, path := range slices.Concat(change.Managed, change.Overrides) {
		data, err := b.content(path)
		if err != nil {
			return nil, err
		}
		value, err := jsonValue(data, change.Key)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if value != "" {
			values = append(values, found{value, path})
		}
	}
	return values, nil
}

// holds reports whether current carries change's value. A merged list only needs to contain it; an env script writes
// one as an expression holding the value quoted for its shell, quote, or as a plain list.
func holds(current string, change harness.Change, quote func(string) string) bool {
	switch {
	case !change.MergeList:
		return current == change.Value
	case quote != nil && strings.Contains(current, quote(change.Value)):
		return true
	}
	return slices.Contains(strings.Split(current, ","), change.Value)
}

// Setups summarizes the setups not undone: when the latest was applied (zero when none was) and every file they
// changed.
type Setups struct {
	Latest time.Time
	Files  []string
	// Listen is the listen.http the latest setup applied, and ListenSince when it was first applied; an Ember started
	// before then cannot be listening there.
	Listen      string
	ListenSince time.Time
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
	a, err := readApplied(files, emberHome)
	if err != nil {
		return Setups{}, fmt.Errorf("read the setup backups: %w", err)
	}
	s.Listen, s.ListenSince = a.listen, a.since
	return s, nil
}
