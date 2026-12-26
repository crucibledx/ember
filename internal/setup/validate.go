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
// that ember run and doctor reject. Other problems the config had before adoption are left to doctor.
func (b *builder) checkAdoptions(cfg config.Config) error {
	if len(b.adopted) == 0 {
		return nil
	}
	lookup, err := b.lookup()
	if err != nil {
		return err
	}
	before := problems(config.Validate(b.start, lookup))
	reported := map[[2]string]bool{}
	for _, problem := range problems(config.Validate(cfg, lookup)) {
		key, _, _ := strings.Cut(problem, ": ")
		// A config an earlier setup wrote may already hold the same bad value; adopting it again still writes it.
		a, field, adopted := b.wrote(key)
		if !adopted && slices.Contains(before, problem) {
			continue
		}
		if !adopted {
			return fmt.Errorf("setup planned a config Ember cannot run (%s); please report this", problem)
		}
		c := Conflict{File: a.where, Key: a.key, Current: a.endpoint, Wanted: problem, Fix: invalidAdoptionFix}
		if field == "protocol" && a.protocolKey != "" {
			c.File, c.Key, c.Current = a.protocolWhere, a.protocolKey, a.protocol
		}
		if !reported[[2]string{c.File, c.Key}] {
			reported[[2]string{c.File, c.Key}] = true
			b.conflicts = append(b.conflicts, c)
		}
	}
	return nil
}

// lookup reads a variable from the environment when it is set there to a non-empty value, else from the planned
// EMBER_HOME/export.env.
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

// wrote returns the adoption that wrote an export key, a signal's own or the shared export's, and the key's field:
// endpoint, protocol, or headers for a header the adoption brought.
func (b *builder) wrote(key string) (adoption, string, bool) {
	rest, ok := strings.CutPrefix(key, "export.")
	if !ok {
		return adoption{}, "", false
	}
	a, found := adoption{}, b.shared != nil
	if found {
		a = *b.shared
	}
	if signal, field, cut := strings.Cut(rest, "."); cut && slices.Contains(signals(harness.Change{}), signal) {
		a, found = b.adopted[signal]
		rest = field
	}
	field, name, _ := strings.Cut(rest, ".")
	switch {
	case !found:
	case field == "endpoint" || field == "protocol":
		return a, field, true
	case field == "headers" && slices.ContainsFunc(a.headers, func(h header) bool { return h.name == name }):
		return a, field, true
	}
	return adoption{}, "", false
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
