package setup

import (
	"fmt"
	"slices"

	"github.com/crucibledx/ember/internal/harness"
)

const managedFix = "an organization's managed settings set this and setup never writes them, so the harness sends " +
	"these signals straight to the destination they name and Ember builds the tree from the session files only; ask " +
	"whoever manages the file to point them at Ember"

// Unmanaged returns the changes an organization's managed settings leave to setup, and the managed values that decide
// the others. A managed file that sets an Exclusive change's Key or ProtocolKey to a value other than setup's decides
// every signal of that change, so setup writes no Exclusive change carrying one of those signals, nor its protocol or
// headers.
func Unmanaged(files Files, changes []harness.Change) ([]harness.Change, []Conflict, error) {
	b := &builder{files: files, edits: map[string]*Edit{}}
	kept, managed, err := b.unmanaged(changes)
	return slices.DeleteFunc(kept, b.partlyDecided), managed, err
}

// unmanaged is Unmanaged, but keeps an Exclusive change only some of whose signals are decided, and records the
// decided signals: setup does not write that change, but checks its existing value for the signals it still carries,
// which the harness sends there unless setup's own endpoint for them is in conflict.
func (b *builder) unmanaged(changes []harness.Change) ([]harness.Change, []Conflict, error) {
	var managed []Conflict
	decided := map[string]bool{}
	b.decided = decided
	for _, change := range changes {
		if !change.Exclusive {
			continue
		}
		for _, path := range change.Managed {
			data, err := b.content(path)
			if err != nil {
				return nil, nil, err
			}
			for _, key := range []string{change.Key, change.ProtocolKey} {
				if key == "" {
					continue
				}
				value, err := jsonValue(data, key)
				if err != nil {
					return nil, nil, fmt.Errorf("%s: %w", path, err)
				}
				if value == "" || value == wanted(changes, key) {
					continue
				}
				managed = append(managed, Conflict{File: path, Key: key, Current: value, Wanted: wanted(changes, key), Fix: managedFix})
				for _, signal := range signals(change) {
					decided[signal] = true
				}
			}
		}
	}
	var companions []string
	for _, c := range changes {
		if c.Exclusive && len(b.carried(c)) < len(signals(c)) {
			companions = append(companions, c.ProtocolKey, c.HeadersKey)
		}
	}
	kept := slices.DeleteFunc(slices.Clone(changes), func(c harness.Change) bool {
		return c.Exclusive && len(b.carried(c)) == 0 || c.Key != "" && slices.Contains(companions, c.Key)
	})
	return kept, managed, nil
}

// partlyDecided reports whether managed settings decide some, but not all, signals of an Exclusive change.
func (b *builder) partlyDecided(c harness.Change) bool {
	carried := len(b.carried(c))
	return c.Exclusive && carried > 0 && carried < len(signals(c))
}

// wanted is the value setup would write for key.
func wanted(changes []harness.Change, key string) string {
	for _, c := range changes {
		if c.Key == key {
			return c.Value
		}
	}
	return ""
}
