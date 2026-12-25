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

func TestRenderPassesAttributionToTheSessionsReceiver(t *testing.T) {
	cfg := Default()
	if receiver := renderedSessionsReceiver(t, cfg); receiver["attribution_files"] != nil || receiver["default_human"] != nil {
		t.Errorf("attribution in %#v without any in config.yaml, want none", receiver)
	}
	cfg.Attribution = Attribution{Files: []AttributionFile{{Path: "~/ledger.jsonl", Format: "ledger"}}, DefaultHuman: "os:someone"}
	receiver := renderedSessionsReceiver(t, cfg)
	if got, want := receiver["attribution_files"], []any{map[string]any{"path": "~/ledger.jsonl", "format": "ledger"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("attribution_files = %#v, want %#v", got, want)
	}
	if got := receiver["default_human"]; got != "os:someone" {
		t.Errorf("default_human = %#v, want os:someone", got)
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
