package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/otelcol"

	"github.com/crucibledx/ember/internal/buildinfo"
	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/harness/harnesstest"
	"github.com/crucibledx/ember/internal/setup"
)

var setupNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// testSystem is a System confined to home: nothing on PATH, no real environment, a fixed clock and key source.
type testSystem struct {
	System
	env   map[string]string
	taken bool
	// probes records the owner of each CheckPort call.
	probes []setup.PortOwner
}

func newTestSystem(t *testing.T, home string) *testSystem {
	t.Helper()
	ts := &testSystem{env: map[string]string{}}
	ts.System = System{
		OS:          "linux",
		UserHomeDir: func() (string, error) { return home, nil },
		Getenv:      func(key string) string { return ts.env[key] },
		LookPath:    func(name string) (string, error) { return "", errors.New(name + " not found") },
		Command: func(context.Context, string, ...string) (string, error) {
			return "", errors.New("no commands in tests")
		},
		Now:      func() time.Time { return setupNow },
		Rand:     bytes.NewReader(bytes.Repeat([]byte{7}, 64)),
		Adapters: func() []harness.Adapter { return append(harness.Adapters(), harnesstest.NewFake()) },
		CheckPort: func(addr string, owner setup.PortOwner) error {
			ts.probes = append(ts.probes, owner)
			if ts.taken {
				return portInUse(addr + " is in use by another process")
			}
			return nil
		},
		Files: osFiles{},
	}
	return ts
}

type result struct {
	stdout, stderr string
	code           int
}

func (ts *testSystem) run(args ...string) result {
	root := NewRootCommand(buildinfo.Info{}, otelcol.CollectorSettings{}, ts.System)
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"setup"}, args...))
	err := root.Execute()
	return result{stdout: stdout.String(), stderr: stderr.String(), code: ExitCode(err)}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// snapshot lists every directory and file under dir, with each file's mode and content.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			files[path] = "dir " + info.Mode().String()
			return nil
		}
		files[path] = info.Mode().String() + " " + readFile(t, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// droidHome is a home directory where Droid is installed with one session active an hour ago, in a file whose
// modification time is older than the lookback, as a copy that preserved times leaves it: backfill goes by records.
func droidHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	session := filepath.Join(home, ".factory", "sessions", "project", "00000000-0000-4000-8000-000000000001.jsonl")
	writeFile(t, session, `{"type":"message","id":"m1","timestamp":"2026-12-01T11:00:00Z","message":{"role":"user","content":[]}}`+"\n")
	old := setupNow.Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(session, old, old); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestSetupOutput(t *testing.T) {
	home := droidHome(t)
	ts := newTestSystem(t, home)
	before := snapshot(t, home)
	dry := ts.run("--dry-run")
	if dry.code != 0 {
		t.Fatalf("dry run: exit %d\n%s", dry.code, dry.stderr)
	}
	if after := snapshot(t, home); !maps.Equal(after, before) {
		t.Errorf("dry run changed the home directory:\nbefore %v\nafter  %v", before, after)
	}
	wantPlan := `Ember setup plan (dry run: nothing is written)
Harnesses:
  claude-code: not detected
  droid: detected
  fake: not detected
Export: local stack (traces http://127.0.0.1:14317, metrics http://127.0.0.1:19090/api/v1/otlp/v1/metrics, logs http://127.0.0.1:13100/otlp/v1/logs)
Files to change:
  create HOME/.ember/config.yaml
  create HOME/.ember/export.env
  create HOME/.ember/env.sh
  create HOME/.ember/env.fish
  create HOME/.ember/env.ps1
Downloads: none
Backfill: the first run exports 1 sessions active in the last 168h.
Hash key id: ` + hashKeyIDOfSevens + "\n"
	if got := normalize(dry.stdout, home); got != wantPlan {
		t.Errorf("plan:\n%s\nwant:\n%s", got, wantPlan)
	}

	applied := ts.run()
	if applied.code != 0 {
		t.Fatalf("setup: exit %d\n%s", applied.code, applied.stderr)
	}
	wantSteps := `Changed 5 files (backup in HOME/.ember/backups/20261201T120000.000Z; undo with ember setup --undo):
  HOME/.ember/config.yaml
  HOME/.ember/export.env
  HOME/.ember/env.sh
  HOME/.ember/env.fish
  HOME/.ember/env.ps1
Next steps:
1. Restart: open a new shell or run . 'HOME/.ember/env.sh' (fish: source 'HOME/.ember/env.fish') in each open one (add --profile to source it from your shell profile).
2. Start Ember: ember up
3. Open Grafana: http://127.0.0.1:13000
4. The first run exports 1 sessions active in the last 168h; on a paid backend that is ingest volume.
5. Copy HOME/.ember/export.env to every machine that sends to the same backend (hash key id ` + hashKeyIDOfSevens + `).
`
	if got := normalize(applied.stdout, home); got != wantSteps {
		t.Errorf("next steps:\n%s\nwant:\n%s", got, wantSteps)
	}
}

// windowsSeparator is a backslash that separates path elements, rather than one that escapes a quote in a source
// command.
var windowsSeparator = regexp.MustCompile(`\\([\w.~-])`)

// normalize makes output comparable across machines: HOME for the temp home and forward slashes. On Windows, fish's
// quoting doubles each backslash of a path, and a quote escaped for sh or fish keeps its backslash.
func normalize(out, home string) string {
	if filepath.Separator == '\\' {
		out = strings.ReplaceAll(out, `\\`, `\`)
		return windowsSeparator.ReplaceAllString(strings.ReplaceAll(out, home, "HOME"), "/$1")
	}
	return strings.ReplaceAll(out, home, "HOME")
}

func digestOfText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// hashKeyIDOfSevens is the key id of the key generated from testSystem's Rand (32 bytes of 7).
const hashKeyIDOfSevens = "1967c0fd"

func decodeConfig(t *testing.T, path string) config.Config {
	t.Helper()
	cfg, err := config.Decode(strings.NewReader(readFile(t, path)))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func mustContain(t *testing.T, what, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("%s does not contain %q:\n%s", what, part, text)
		}
	}
}

func orderOf(t *testing.T, text string, parts ...string) {
	t.Helper()
	positions := make([]int, len(parts))
	for i, part := range parts {
		positions[i] = strings.Index(text, part)
	}
	if slices.Contains(positions, -1) || !slices.IsSorted(positions) {
		t.Errorf("want %q in this order:\n%s", parts, text)
	}
}
