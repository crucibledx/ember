package config

import (
	"fmt"
	"regexp"
	"strings"
)

// Lookup returns an environment variable's value and whether it is set.
type Lookup func(name string) (string, bool)

// envRef matches the collector's `${env:NAME}` and `${env:NAME:-default}` references.
var envRef = regexp.MustCompile(`\$\{env:([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// onlyRef matches a value that is exactly one reference with no default, as secrets must be.
var onlyRef = regexp.MustCompile(`^\$\{env:([A-Za-z_][A-Za-z0-9_]*)\}$`)

// bareRef matches the collector's short `${NAME}` form, which Ember asks to write as `${env:NAME}`.
var bareRef = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)

// Expand is expand for callers outside this package, such as doctor reading the addresses it probes.
func Expand(value string, lookup Lookup) (string, error) {
	return expand(value, lookup)
}

// expand replaces each `${env:…}` reference in value the way the collector does, so validation sees what the
// collector will run with. It names the first referenced variable that is unset and has no default.
func expand(value string, lookup Lookup) (string, error) {
	var missing string
	out := envRef.ReplaceAllStringFunc(value, func(ref string) string {
		m := envRef.FindStringSubmatch(ref)
		if v, ok := lookup(m[1]); ok {
			return v
		}
		if strings.Contains(ref, ":-") {
			return m[2]
		}
		if missing == "" {
			missing = m[1]
		}
		return ""
	})
	if missing != "" {
		return "", fmt.Errorf("${env:%s} is not set; set it, or add %s=<value> to EMBER_HOME/export.env", missing, missing)
	}
	return out, nil
}
