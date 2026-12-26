package setup

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
)

const invalidAdoptionFix = "correct it there and rerun, or pass --endpoint URL instead of --adopt-existing"

// checkAdoptions runs the config validation ember run does on the planned config, so an adopted value Ember cannot run
// with, such as a grpc endpoint without a port, is a conflict on the harness key it came from instead of a config.yaml
// that ember run and doctor reject. Problems the config had before adoption are left to doctor.
func (b *builder) checkAdoptions(cfg config.Config) error {
	if len(b.adopted) == 0 {
		return nil
	}
	lookup, err := b.lookup()
	if err != nil {
		return err
	}
	before := problems(config.Validate(b.start, lookup))
	for _, problem := range problems(config.Validate(cfg, lookup)) {
		if slices.Contains(before, problem) {
			continue
		}
		key, _, _ := strings.Cut(problem, ": ")
		a, ok := b.adoptedFor(key)
		if !ok {
			return fmt.Errorf("setup planned a config Ember cannot run (%s); please report this", problem)
		}
		b.conflicts = append(b.conflicts, Conflict{File: a.where, Key: a.key, Current: a.endpoint, Wanted: problem, Fix: invalidAdoptionFix})
	}
	return nil
}

// lookup reads variables as ember run does: from the environment, then the planned EMBER_HOME/export.env.
func (b *builder) lookup() (config.Lookup, error) {
	data, err := b.content(filepath.Join(b.req.EmberHome, exportEnvFile))
	if err != nil {
		return nil, err
	}
	vars := ParseEnv(data)
	return func(name string) (string, bool) {
		if value := b.req.Env.Getenv(name); value != "" {
			return value, true
		}
		value, ok := vars[name]
		return value, ok
	}, nil
}

// adoptedFor is the adoption that set an export key: a signal's own export, or the shared one.
func (b *builder) adoptedFor(key string) (adoption, bool) {
	all := signals(harness.Change{})
	for _, signal := range all {
		if strings.HasPrefix(key, "export."+signal+".") {
			a, ok := b.adopted[signal]
			return a, ok
		}
	}
	if !strings.HasPrefix(key, "export.") {
		return adoption{}, false
	}
	for _, signal := range all {
		if a, ok := b.adopted[signal]; ok && a.signal == "" {
			return a, true
		}
	}
	return adoption{}, false
}

// problems splits a validation error into its problems, each "key: what is wrong and the fix".
func problems(err error) []string {
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) {
		if err == nil {
			return nil
		}
		return []string{err.Error()}
	}
	list := make([]string, 0, len(joined.Unwrap()))
	for _, e := range joined.Unwrap() {
		list = append(list, e.Error())
	}
	return list
}
