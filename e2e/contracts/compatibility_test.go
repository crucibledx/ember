//go:build e2e

package contracts_test

import (
	"encoding/json"
	"maps"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Spec 0001 §2 and AC-1: the text form of `ember version`.
var versionLine = regexp.MustCompile(`^ember (\S+) \((\S+), (\S+)\) otelcol (\d+\.\d+\.\d+) (\S+)/(\S+)\n$`)

// AC-1 promises a SemVer version without a leading v. The release workflow runs the version tests against the
// GoReleaser binaries too, which is what rejects a tag such as v01.2.3.
// Numeric identifiers, prerelease ones included, have no leading zeros; build identifiers may.
var semver = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)` +
	`(-(0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*)(\.(0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*))*)?` +
	`(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

func TestSemverGrammar(t *testing.T) {
	valid := []string{"0.1.0", "1.2.3-0", "1.2.3-rc.1", "1.2.3-0a", "1.2.3--1", "1.2.3+001", "1.2.3-rc.1+build.05"}
	invalid := []string{"v1.2.3", "01.2.3", "1.2", "1.2.3-01", "1.2.3-rc.01", "1.2.3-", "1.2.3-rc..1", "1.2.3+"}
	for _, v := range valid {
		if !semver.MatchString(v) {
			t.Errorf("%q rejected, want valid", v)
		}
	}
	for _, v := range invalid {
		if semver.MatchString(v) {
			t.Errorf("%q accepted, want invalid", v)
		}
	}
}

func TestVersionTextFormat(t *testing.T) {
	res := ember.Run(t, t.TempDir(), "version")
	m := versionLine.FindStringSubmatch(res.Stdout)
	if res.ExitCode != 0 || m == nil {
		t.Fatalf("ember version: exit %d, output %q does not match %s", res.ExitCode, res.Stdout, versionLine)
	}
	if !semver.MatchString(m[1]) {
		t.Errorf("version %q is not SemVer without a leading v", m[1])
	}
	if m[5] != runtime.GOOS || m[6] != runtime.GOARCH {
		t.Errorf("platform = %s/%s, want %s/%s", m[5], m[6], runtime.GOOS, runtime.GOARCH)
	}
}

// AC-1: `ember version --json` has exactly these string fields; scripts parse them.
func TestVersionJSONFields(t *testing.T) {
	res := ember.Run(t, t.TempDir(), "version", "--json")
	var out map[string]string
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("decode %q: %v", res.Stdout, err)
	}
	want := []string{"arch", "commit", "date", "os", "otelcol", "version"}
	if got := slices.Sorted(maps.Keys(out)); !slices.Equal(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
	if !semver.MatchString(out["version"]) {
		t.Errorf("version %q is not SemVer without a leading v", out["version"])
	}
	if out["os"] != runtime.GOOS || out["arch"] != runtime.GOARCH {
		t.Errorf("platform = %s/%s, want %s/%s", out["os"], out["arch"], runtime.GOOS, runtime.GOARCH)
	}
}

// An unknown command exits 1 and names the command on stderr.
func TestUnknownCommandExitsOne(t *testing.T) {
	res := ember.Run(t, t.TempDir(), "no-such-command")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, `unknown command "no-such-command"`) {
		t.Errorf("exit %d, want 1 with the command named\nstderr: %q", res.ExitCode, res.Stderr)
	}
}
