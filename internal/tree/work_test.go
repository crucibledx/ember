package tree_test

import (
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/emit"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/tree"
)

// TestWorkIDAcrossHarnesses runs every registered harness, Droid and Claude Code among them, on its own branch with
// one issue key under config.yaml's default branch pattern, named by the run or by the checkout it runs in.
func TestWorkIDAcrossHarnesses(t *testing.T) {
	var patterns []tree.BranchPattern
	for _, p := range config.Default().WorkID.BranchPatterns {
		patterns = append(patterns, tree.BranchPattern{Match: regexp.MustCompile(p.Match), ID: p.ID})
	}
	adapters := harness.Adapters()
	if len(adapters) < 2 || !slices.ContainsFunc(adapters, func(a harness.Adapter) bool { return a.Mapping().ToolSpanName == "claude_code.tool" }) {
		t.Fatalf("%d registered harnesses, want at least two with Claude Code's among them", len(adapters))
	}
	want := map[string]string{}
	var runs []harness.Run
	git := fakeGit{files: map[string]string{}, dirs: map[string]bool{}}
	for _, adapter := range adapters {
		run := workRun(adapter.Name(), adapter.Name()+"-agent", harness.KindAgent)
		run.Branch = adapter.Name() + "/EMB-42-" + adapter.Name()
		subagent := workRun(adapter.Name(), run.SessionID+"/helper", harness.KindSubagent)
		subagent.Parent = &harness.ParentRef{SessionID: run.SessionID, ToolCallID: run.ToolCalls[0].ID}
		// A harness that records only the working directory, as Droid does, gets the branch from the checkout there.
		checkout := workRun(adapter.Name(), adapter.Name()+"-checkout", harness.KindAgent)
		checkout.Cwd = filepath.Join(string(filepath.Separator)+"repo", adapter.Name(), "sub")
		gitDir := filepath.Join(string(filepath.Separator)+"repo", adapter.Name(), ".git")
		git.dirs[gitDir], git.files[filepath.Join(gitDir, "HEAD")] = true, "ref: refs/heads/"+adapter.Name()+"/EMB-42-cwd\n"
		runs = append(runs, run, subagent, checkout)
		want[run.SessionID], want[subagent.SessionID], want[checkout.SessionID] = "EMB-42", "EMB-42", "EMB-42"
	}
	other := workRun(adapters[0].Name(), "other-agent", harness.KindAgent)
	other.Branch = "fix/EMB-7"
	runs, want[other.SessionID] = append(runs, other), "EMB-7"

	o := options()
	o.Work = tree.WorkIDOptions{Patterns: patterns, Git: git}
	forest := tree.BuildForest(runs, o)

	traces := emit.Traces(forest, emit.Config{})
	spans := 0
	for i := 0; i < traces.ResourceSpans().Len(); i++ {
		rs := traces.ResourceSpans().At(i)
		for j := 0; j < rs.ScopeSpans().Len(); j++ {
			for k := 0; k < rs.ScopeSpans().At(j).Spans().Len(); k++ {
				span := rs.ScopeSpans().At(j).Spans().At(k)
				session := workAttr(span.Attributes(), rs.Resource().Attributes(), "session.id")
				if _, ok := want[session]; !ok {
					t.Errorf("span %q has session.id %q, not one of the runs", span.Name(), session)
				}
				if got := workAttr(span.Attributes(), rs.Resource().Attributes(), "ember.work.id"); got != want[session] {
					t.Errorf("span %q of %q: ember.work.id = %q, want %q", span.Name(), session, got, want[session])
				}
				spans++
			}
		}
	}

	metrics := emit.Metrics(forest, emit.Config{}, start.Add(time.Hour))
	lineage := map[string]string{}
	points := 0
	for i := 0; i < metrics.ResourceMetrics().Len(); i++ {
		rm := metrics.ResourceMetrics().At(i)
		for j := 0; j < rm.ScopeMetrics().Len(); j++ {
			for k := 0; k < rm.ScopeMetrics().At(j).Metrics().Len(); k++ {
				metric := rm.ScopeMetrics().At(j).Metrics().At(k)
				for _, attrs := range pointAttrs(metric) {
					session := workAttr(attrs, rm.Resource().Attributes(), "session.id")
					if _, ok := want[session]; !ok {
						t.Errorf("%s point has session.id %q, not one of the runs", metric.Name(), session)
					}
					got := workAttr(attrs, rm.Resource().Attributes(), "ember.work.id")
					if got != want[session] {
						t.Errorf("%s point of %q: ember.work.id = %q, want %q", metric.Name(), session, got, want[session])
					}
					if metric.Name() == "ember.lineage" {
						lineage[session] = got
					}
					points++
				}
			}
		}
	}
	if !reflect.DeepEqual(lineage, want) {
		t.Errorf("ember.lineage work ids = %v, want %v", lineage, want)
	}
	if spans < len(runs) || points < 3*len(runs) {
		t.Errorf("checked %d spans and %d metric points for %d runs", spans, points, len(runs))
	}
}

func workRun(name, id string, kind harness.AgentKind) harness.Run {
	return harness.Run{Harness: name, SessionID: id, Kind: kind, Status: harness.StatusCompleted,
		StartedAt: start, EndedAt: start.Add(time.Minute), TurnTimes: []time.Time{start},
		Usage:     map[string]harness.Usage{"model-a": {Input: 10, Output: 5}},
		ToolCalls: []harness.ToolCall{{ID: id + "-call", Name: "Read", StartedAt: start, EndedAt: start.Add(time.Second)}}}
}

func workAttr(attrs, resource pcommon.Map, key string) string {
	if value, ok := attrs.Get(key); ok {
		return value.Str()
	}
	value, _ := resource.Get(key)
	return value.Str()
}

func pointAttrs(metric pmetric.Metric) []pcommon.Map {
	var out []pcommon.Map
	switch metric.Type() {
	case pmetric.MetricTypeGauge:
		for i := 0; i < metric.Gauge().DataPoints().Len(); i++ {
			out = append(out, metric.Gauge().DataPoints().At(i).Attributes())
		}
	case pmetric.MetricTypeSum:
		for i := 0; i < metric.Sum().DataPoints().Len(); i++ {
			out = append(out, metric.Sum().DataPoints().At(i).Attributes())
		}
	}
	return out
}
