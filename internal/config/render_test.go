package config

import (
	"reflect"
	"testing"
)

func TestRenderPassesBranchPatternsToTheSessionsReceiver(t *testing.T) {
	cfg := Default()
	cfg.WorkID.BranchPatterns = append(cfg.WorkID.BranchPatterns, BranchPattern{Match: `^loop/(\d+)-.*$`, ID: "{repo}#$1"})
	receiver := renderedSessionsReceiver(t, cfg)
	want := []any{
		map[string]any{"match": `(?:^|/)([A-Z][A-Z0-9]+-\d+)`, "id": "$$1"},
		map[string]any{"match": `^loop/(\d+)-.*$$`, "id": "{repo}#$$1"},
	}
	if got := receiver["branch_patterns"]; !reflect.DeepEqual(got, want) {
		t.Errorf("branch_patterns = %#v, want %#v with each $ escaped for the collector's resolver", got, want)
	}

	cfg.WorkID.BranchPatterns = nil
	if got, ok := renderedSessionsReceiver(t, cfg)["branch_patterns"]; ok {
		t.Errorf("branch_patterns = %#v without any in config.yaml, want none", got)
	}
}

func renderedSessionsReceiver(t *testing.T, cfg Config) map[string]any {
	t.Helper()
	rendered := Render(cfg, RenderOptions{EmberHome: "/ember", Lookup: func(string) (string, bool) { return "", false }})
	receiver, ok := rendered["receivers"].(map[string]any)[sessionsID].(map[string]any)
	if !ok {
		t.Fatalf("no %s receiver in %#v", sessionsID, rendered["receivers"])
	}
	return receiver
}
