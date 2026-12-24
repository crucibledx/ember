package setup

import (
	"strings"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
)

const protocolFix = "remove it, or rerun with --force to replace it: Ember takes OTLP/HTTP only, and " +
	"--adopt-existing adopts a protocol only with another endpoint set next to it"

// protocolConflicts flags a protocol other than OTLP/HTTP, the only one Ember's harness endpoint takes, set for the
// change's signals where no other endpoint is: one found with another endpoint goes with that endpoint, which is a
// conflict, adopted, or already Ember's destination.
func (b *builder) protocolConflicts(change harness.Change) (bool, error) {
	if change.ProtocolKey == "" || b.req.Force {
		return false, nil
	}
	protocols, err := b.existing(change, change.ProtocolKey)
	if err != nil {
		return false, err
	}
	conflicted := false
	for _, p := range protocols {
		endpoint, err := b.companion(change, change.Key, p.where)
		if err != nil {
			return false, err
		}
		if p.value == config.ProtocolHTTP || endpoint != "" && endpoint != change.Value {
			continue
		}
		b.conflicts = append(b.conflicts, Conflict{File: p.where, Key: change.ProtocolKey, Current: p.value, Wanted: config.ProtocolHTTP, Fix: protocolFix})
		conflicted = true
	}
	return conflicted, nil
}

// withEnvironment lists a JSON key's value from the process environment, which the harness reads first, then the
// one from the file at path.
func (b *builder) withEnvironment(key, value, path string) []found {
	var values []found
	name := key[strings.LastIndex(key, ".")+1:]
	if env := b.req.Env.Getenv(name); env != "" {
		values = append(values, found{env, environment + name})
	}
	if value != "" {
		values = append(values, found{value, path})
	}
	return values
}
