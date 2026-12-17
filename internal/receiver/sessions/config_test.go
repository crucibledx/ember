package sessions

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigProblemsFile(t *testing.T) {
	home := t.TempDir()
	for path, valid := range map[string]bool{
		"": true, "~/crucible-agents/.workstream/problems.jsonl": true, filepath.Join(home, "problems.jsonl"): true,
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
	paths := []string{"~/a/b.jsonl"}
	if filepath.Separator == '\\' {
		paths = append(paths, `~\a\b.jsonl`)
	}
	for _, path := range paths {
		if got, want := problemsPath(path, home), filepath.Join(home, "a", "b.jsonl"); got != want {
			t.Errorf("problemsPath(%q) = %q, want %q", path, got, want)
		}
	}
}
