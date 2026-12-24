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
// the others. A managed file that sets an Exclusive change's Key or ProtocolKey decides every signal of that change,
// so setup writes no Exclusive change carrying one of those signals, nor its protocol or headers.
func Unmanaged(files Files, changes []harness.Change) ([]harness.Change, []Conflict, error) {
	b := &builder{files: files, edits: map[string]*Edit{}}
	return b.unmanaged(changes)
}

func (b *builder) unmanaged(changes []harness.Change) ([]harness.Change, []Conflict, error) {
	var managed []Conflict
	decided := map[string]bool{}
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
				if value == "" {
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
	isDecided := func(c harness.Change) bool {
		return c.Exclusive && slices.ContainsFunc(signals(c), func(signal string) bool { return decided[signal] })
	}
	for _, c := range changes {
		if isDecided(c) {
			companions = append(companions, c.ProtocolKey, c.HeadersKey)
		}
	}
	kept := slices.DeleteFunc(slices.Clone(changes), func(c harness.Change) bool {
		return isDecided(c) || c.Key != "" && slices.Contains(companions, c.Key)
	})
	return kept, managed, nil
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
