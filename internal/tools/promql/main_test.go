package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"go.yaml.in/yaml/v3"
)

// TestScenariosMatchTheCommittedDashboards keeps make promql from failing on a renamed or retyped panel: every query
// the scenarios name is found in dashboards/, once, and expands to a test file promtool can read.
func TestScenariosMatchTheCommittedDashboards(t *testing.T) {
	out := filepath.Join(t.TempDir(), "tests.yaml")
	if err := write(filepath.Join("..", "..", "..", "dashboards"), filepath.Join("testdata", "scenarios.yaml"), out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		EvaluationInterval string `yaml:"evaluation_interval"`
		Tests              []struct {
			Name  string `yaml:"name"`
			Tests []struct {
				Expr string `yaml:"expr"`
			} `yaml:"promql_expr_test"`
		} `yaml:"tests"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		t.Fatalf("the expanded file is not YAML: %v", err)
	}
	if file.EvaluationInterval != "1s" {
		t.Errorf("evaluation_interval = %q, want 1s so promtool loads every input sample", file.EvaluationInterval)
	}
	if len(file.Tests) == 0 {
		t.Fatal("no scenarios")
	}
	for _, group := range file.Tests {
		for _, test := range group.Tests {
			if strings.Contains(test.Expr, "{{") || !strings.Contains(test.Expr, "ember_") {
				t.Errorf("%s: expr not expanded to a dashboard query: %q", group.Name, test.Expr)
			}
		}
	}
}

const fixture = `{"panels": [
  {"type": "stat", "title": "Runs", "targets": [{"expr": "count(a{h=~\"$harness\"}[$__range])"}]},
  {"type": "table", "title": "Runs", "targets": [{"refId": "runs", "expr": "b"}, {"refId": "tokens", "expr": "c"}]},
  {"type": "row", "title": "Collapsed", "panels": [
    {"type": "timeseries", "title": "Calls", "targets": [{"expr": "sum(d[$__interval])"}, {"expr": "e"}]}
  ]},
  {"type": "stat", "title": "Twice", "targets": [{"expr": "f"}]},
  {"type": "stat", "title": "Twice", "targets": [{"expr": "g"}]}
]}`

func TestExpand(t *testing.T) {
	dashboards := fstest.MapFS{"ember-test.json": {Data: []byte(fixture)}}
	tests := []struct {
		name, template, want, err string
	}{
		{name: "a stat panel's only target, variables replaced",
			template: `{{ query "test" "stat" "Runs" "0" "1h" }}`, want: `count(a{h=~".*"}[1h])`},
		{name: "a target by refId, the panel by type",
			template: `{{ query "test" "table" "Runs" "tokens" "1h" }}`, want: "c"},
		{name: "a panel inside a collapsed row, a target by index",
			template: `{{ query "test" "timeseries" "Calls" "0" "1h" }} {{ query "test" "timeseries" "Calls" "1" "1h" }}`,
			want:     "sum(d[5m]) e"},
		{name: "a missing panel", template: `{{ query "test" "stat" "Nope" "0" "1h" }}`,
			err: `no stat panel "Nope" with target 0`},
		{name: "a target the panel lacks", template: `{{ query "test" "table" "Runs" "calls" "1h" }}`,
			err: `no table panel "Runs" with target calls`},
		{name: "two panels that match", template: `{{ query "test" "stat" "Twice" "0" "1h" }}`,
			err: `2 stat panels "Twice" with target 0`},
		{name: "a missing dashboard", template: `{{ query "nope" "stat" "Runs" "0" "1h" }}`,
			err: "ember-nope.json"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := expand(dashboards, "scenarios.yaml", tc.template)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want it to contain %q", err, tc.err)
				}
				return
			}
			if err != nil || string(got) != tc.want {
				t.Errorf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestSubstitute(t *testing.T) {
	got, err := substitute("label_replace(sum by (x) (m{a=~\"$harness\",b=~\"$work_id\",c=~\"$human\",d=~\"$kind\"}\n  [$__range]),\n"+
		` "y", "$1", "x", "(.*)")`, "20m")
	want := `label_replace(sum by (x) (m{a=~".*",b=~".*",c=~".*",d=~".*"} [20m]), "y", "$1", "x", "(.*)")`
	if err != nil || got != want {
		t.Errorf("got %q, %v; want %q", got, err, want)
	}
	for _, expr := range []string{"m[$__rate_interval]", "m{a=~\"$cluster\"}", "m[${__range_s}s]"} {
		if _, err := substitute(expr, "1h"); err == nil || !strings.Contains(err.Error(), "no scenario sets") {
			t.Errorf("substitute(%q) err = %v, want the variable named", expr, err)
		}
	}
}

func TestRun(t *testing.T) {
	var stderr bytes.Buffer
	if code := run(nil, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage:") {
		t.Errorf("no arguments: exit %d, stderr %q", code, stderr.String())
	}
	dir := t.TempDir()
	stderr.Reset()
	if code := run([]string{dir, filepath.Join(dir, "missing.yaml"), filepath.Join(dir, "out.yaml")}, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "read scenarios") {
		t.Errorf("missing scenarios: exit %d, stderr %q", code, stderr.String())
	}
	if err := os.WriteFile(filepath.Join(dir, "ember-test.json"), []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	scenarios := filepath.Join(dir, "scenarios.yaml")
	if err := os.WriteFile(scenarios, []byte(`expr: {{ query "test" "table" "Runs" "runs" "1h" }}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "build", "tests.yaml")
	if code := run([]string{dir, scenarios, out}, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if got, err := os.ReadFile(out); err != nil || string(got) != "expr: b" {
		t.Errorf("wrote %q, %v; want %q", got, err, "expr: b")
	}
}
