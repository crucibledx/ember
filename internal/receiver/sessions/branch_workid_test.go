package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/harness"
)

func TestConfigBranchPatterns(t *testing.T) {
	for _, tc := range []struct {
		pattern BranchPattern
		err     string
	}{
		{BranchPattern{Match: `loop/(\d+)-`, ID: "{repo}#$1"}, ""},
		{BranchPattern{Match: "(", ID: "$1"}, "branch_patterns[0].match: "},
		{BranchPattern{Match: "x"}, "branch_patterns[0].id must not be empty"},
	} {
		cfg := createDefaultConfig().(*Config)
		cfg.BranchPatterns = []BranchPattern{tc.pattern}
		err := cfg.Validate()
		if (tc.err == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%+v: err %v, want %q", tc.pattern, err, tc.err)
		}
	}
}

// writeRepo makes dir a git checkout on branch whose origin is git@github.com:crucibledx/ember.git, as git leaves it.
func writeRepo(t *testing.T, dir, branch string) {
	t.Helper()
	gitDir := filepath.Join(dir, ".git")
	if err := os.MkdirAll(gitDir, 0o750); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"HEAD":   "ref: refs/heads/" + branch + "\n",
		"config": "[core]\n\tbare = false\n[remote \"origin\"]\n\turl = git@github.com:crucibledx/ember.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(gitDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBranchPatternWorkID(t *testing.T) {
	root := t.TempDir()
	repo, plain := filepath.Join(root, "repo"), filepath.Join(root, "plain")
	writeRepo(t, repo, "loop/48-branch-patterns")
	for _, dir := range []string{filepath.Join(repo, "internal", "tree"), plain} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, cwd, branch, want string }{
		{"cwd below a checkout on a matching branch", filepath.Join(repo, "internal", "tree"), "", "crucibledx/ember#48"},
		{"cwd outside any repository", plain, "", "workstream"},
		{"missing cwd", filepath.Join(root, "gone"), "", "workstream"},
		{"branch from the harness without {repo}", plain, "PROJ-7-fix", "PROJ-7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, harness.StatusCompleted)
			f.adapter.run.Cwd, f.adapter.run.Branch, f.adapter.run.WorkstreamID = tc.cwd, tc.branch, "workstream"
			f.core = branchPatternCore(f)
			f.poll(t)
			if got := workID(t, f); got != tc.want {
				t.Errorf("work id %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("branch switch", func(t *testing.T) {
		f := newFixture(t, harness.StatusCompleted)
		f.adapter.run.Cwd, f.adapter.run.WorkstreamID = repo, "workstream"
		f.core = branchPatternCore(f)
		f.poll(t)
		if got := workID(t, f); got != "crucibledx/ember#48" {
			t.Fatalf("work id on the loop branch %q", got)
		}
		writeRepo(t, repo, "main")
		f.adapter.run.EndedAt = f.adapter.run.EndedAt.Add(1)
		f.poll(t)
		if got := workID(t, f); got != "workstream" {
			t.Errorf("work id after switching to main %q, want the workstream id", got)
		}
	})
}

func branchPatternCore(f *fixture) *core {
	config := f.coreConfig()
	config.BranchPatterns = []BranchPattern{{Match: `loop/(\d+)-`, ID: "{repo}#$1"}, {Match: `^([A-Z]+-\d+)`, ID: "$1"}}
	c := newCore(config, []harness.Adapter{f.adapter})
	c.registry, c.traces, c.logs, c.metrics, c.now = f.core.registry, f.traces, f.logs, f.metrics, f.core.now
	if err := c.start(f.home); err != nil {
		panic(err)
	}
	return c
}

func workID(t *testing.T, f *fixture) string {
	t.Helper()
	snapshot, ok := f.core.registry.Get(registry.Key{Harness: "fake", RunID: "run"})
	if !ok {
		t.Fatal("run not in the registry")
	}
	return snapshot.WorkID
}
