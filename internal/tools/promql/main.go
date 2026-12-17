// Command promql writes a `promtool test rules` file whose queries are the committed dashboards' own. It expands a
// scenario template in which {{ query DASHBOARD TYPE TITLE TARGET RANGE }} stands for one panel query with the
// dashboard variables replaced, so the scenarios always run against the queries Grafana gets. `make promql` runs it.
//
// Usage: go run ./internal/tools/promql DASHBOARDS_DIR SCENARIOS OUT
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// run returns 0 when the test file is written, 1 when it is not, and 2 for bad arguments.
func run(args []string, stderr io.Writer) int {
	if len(args) != 3 {
		// Nothing is left to report a failed write of the usage error to; the exit code still says it.
		_, _ = fmt.Fprintln(stderr, "usage: promql DASHBOARDS_DIR SCENARIOS OUT")
		return 2
	}
	if err := write(args[0], args[1], args[2]); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func write(dir, scenarios, out string) error {
	text, err := os.ReadFile(scenarios)
	if err != nil {
		return fmt.Errorf("read scenarios: %w", err)
	}
	body, err := expand(os.DirFS(dir), filepath.Base(scenarios), string(text))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(out), err)
	}
	if err := os.WriteFile(out, body, 0o644); err != nil {
		return fmt.Errorf("write test file: %w", err)
	}
	return nil
}

// expand executes the scenario template text, reading each dashboard it names from dashboards as ember-NAME.json.
func expand(dashboards fs.FS, name, text string) ([]byte, error) {
	panels := map[string][]panel{}
	query := func(dashboard, kind, title, target, window string) (string, error) {
		if _, ok := panels[dashboard]; !ok {
			p, err := load(dashboards, "ember-"+dashboard+".json")
			if err != nil {
				return "", err
			}
			panels[dashboard] = p
		}
		expr, err := find(panels[dashboard], kind, title, target)
		if err != nil {
			return "", fmt.Errorf("dashboard %s: %w", dashboard, err)
		}
		return substitute(expr, window)
	}
	tmpl, err := template.New(name).Option("missingkey=error").Funcs(template.FuncMap{"query": query}).Parse(text)
	if err != nil {
		return nil, fmt.Errorf("parse scenarios: %w", err)
	}
	var b strings.Builder
	if err := tmpl.Execute(&b, nil); err != nil {
		return nil, fmt.Errorf("expand scenarios: %w", err)
	}
	return []byte(b.String()), nil
}

type panel struct {
	Type    string   `json:"type"`
	Title   string   `json:"title"`
	Targets []target `json:"targets"`
	Panels  []panel  `json:"panels"`
}

type target struct {
	RefID string `json:"refId"`
	Expr  string `json:"expr"`
}

// load reads a dashboard's panels, with those inside collapsed rows.
func load(dashboards fs.FS, name string) ([]panel, error) {
	raw, err := fs.ReadFile(dashboards, name)
	if err != nil {
		return nil, fmt.Errorf("read dashboard: %w", err)
	}
	var d struct {
		Panels []panel `json:"panels"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	var all []panel
	var walk func([]panel)
	walk = func(ps []panel) {
		for _, p := range ps {
			all = append(all, p)
			walk(p.Panels)
		}
	}
	walk(d.Panels)
	return all, nil
}

// find returns the query of the one panel of type kind titled title, picking its target by refId or, for a target
// without one, by its index.
func find(panels []panel, kind, title, ref string) (string, error) {
	var found []string
	for _, p := range panels {
		if p.Type != kind || p.Title != title {
			continue
		}
		for i, t := range p.Targets {
			if t.RefID == ref || (t.RefID == "" && ref == strconv.Itoa(i)) {
				found = append(found, t.Expr)
			}
		}
	}
	switch {
	case len(found) == 0:
		return "", fmt.Errorf("no %s panel %q with target %s", kind, title, ref)
	case len(found) > 1:
		return "", fmt.Errorf("%d %s panels %q with target %s; tell them apart", len(found), kind, title, ref)
	}
	return found[0], nil
}

// variables are the dashboard variables every scenario sets: each filter matches everything, and a time series
// panel's step is five minutes. $__range is the scenario's own.
var variables = strings.NewReplacer("$harness", ".*", "$work_id", ".*", "$human", ".*", "$kind", ".*",
	"$__interval", "5m")

// leftover finds a variable the replacements missed; label_replace's $1 is not one.
var leftover = regexp.MustCompile(`\$\{?[A-Za-z_]\w*`)

// substitute replaces the dashboard variables and $__range, and returns the query on one line for the template's
// YAML block.
func substitute(expr, window string) (string, error) {
	expr = strings.ReplaceAll(variables.Replace(expr), "$__range", window)
	if v := leftover.FindString(expr); v != "" {
		return "", errors.New("query has a variable no scenario sets: " + v)
	}
	return strings.Join(strings.Fields(expr), " "), nil
}
