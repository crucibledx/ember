package sessions

import (
	"strings"
	"testing"
)

func TestConfigProblemsFile(t *testing.T) {
	for path, valid := range map[string]bool{
		"": true, "~/crucible-agents/.workstream/problems.jsonl": true, "/var/problems.jsonl": true,
		"problems.jsonl": false, "~problems.jsonl": false,
	} {
		cfg := createDefaultConfig().(*Config)
		cfg.ProblemsFile = path
		err := cfg.Validate()
		if valid != (err == nil) {
			t.Errorf("problems_file %q: err %v, want valid %v", path, err, valid)
		}
		if err != nil && !strings.Contains(err.Error(), "problems_file must be an absolute path or start with ~/") {
			t.Errorf("problems_file %q: err %v", path, err)
		}
	}
	if got, want := problemsPath("~/a/b.jsonl", "/home/u"), "/home/u/a/b.jsonl"; got != want && !strings.HasSuffix(got, `a\b.jsonl`) {
		t.Errorf("problemsPath = %q, want %q", got, want)
	}
}
