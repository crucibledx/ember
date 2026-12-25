package sessions

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/config"
)

func TestConfigRejectsAPollLongerThanTheDashboardsFollow(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Poll = config.MaxPoll
	if err := cfg.Validate(); err != nil {
		t.Fatalf("the longest poll: %v", err)
	}
	cfg.Poll = config.MaxPoll + time.Second
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "poll must be at most 30m0s") {
		t.Fatalf("a longer poll gave %v", err)
	}
}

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
		if got, want := config.HomePath(path, home), filepath.Join(home, "a", "b.jsonl"); got != want {
			t.Errorf("config.HomePath(%q) = %q, want %q", path, got, want)
		}
	}
}
