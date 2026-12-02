package setup

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/crucibledx/ember/internal/harness"
)

func TestOverrides(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home")
	zshrc := filepath.Join(home, ".zshrc")
	files := memFiles{data: map[string][]byte{zshrc: []byte("export LOG_CONTENT=true\n")}}
	env := harness.Env{Home: home, OS: "linux", Getenv: func(key string) string {
		if key == "LOG_PROMPTS" {
			return "1"
		}
		return ""
	}}
	content, prompts := harness.Change{Target: harness.EnvShell, Key: "LOG_CONTENT", Value: "false"},
		harness.Change{Target: harness.EnvShell, Key: "LOG_PROMPTS", Value: "0"}
	got, err := Overrides(env, files, []harness.Change{
		content, prompts,
		{Target: harness.EnvShell, Key: "UNSET", Value: "0"},
		{Target: harness.EnvShell, Key: "WINDOWS_ONLY", Value: "0", OS: []string{"windows"}},
		{Target: harness.JSONKey, Path: filepath.Join(home, "settings.json"), Key: "LOG_CONTENT", Value: "false"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Mismatch{
		{Change: content, Where: zshrc, Current: "true"},
		{Change: prompts, Where: "environment variable LOG_PROMPTS", Current: "1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Overrides() = %+v, want %+v", got, want)
	}
}

// rendered is what renderShells writes for changes, as files a later Check reads.
func rendered(t *testing.T, emberHome string, env harness.Env, changes []harness.Change) memFiles {
	t.Helper()
	b := &builder{req: Request{EmberHome: emberHome, Env: env}, files: memFiles{data: map[string][]byte{}}, edits: map[string]*Edit{}}
	b.shell = changes
	if _, err := b.renderShells(); err != nil {
		t.Fatal(err)
	}
	files := memFiles{data: map[string][]byte{}}
	for path, edit := range b.edits {
		files.data[path] = edit.After
	}
	return files
}

func TestCheckReadsEveryEnvScript(t *testing.T) {
	emberHome := filepath.Join(string(filepath.Separator), "home", ".ember")
	endpoint := harness.Change{Target: harness.EnvShell, Key: "FAKE_ENDPOINT", Value: "http://127.0.0.1:4318"}
	list := harness.Change{Target: harness.EnvShell, Key: "FAKE_ATTRIBUTES", Value: "ember=1", MergeList: true}
	changes := []harness.Change{endpoint, list}
	unix := harness.Env{OS: "linux", Getenv: func(string) string { return "" }}
	windows := harness.Env{OS: "windows", Getenv: func(string) string { return "" }}
	fish, ps1 := filepath.Join(emberHome, "env.fish"), filepath.Join(emberHome, "env.ps1")
	for _, c := range []struct {
		name  string
		env   harness.Env
		edit  func(memFiles)
		wants []Mismatch
	}{
		{name: "every script as setup wrote it", env: unix, edit: func(memFiles) {}},
		{name: "env.fish with another value", env: unix,
			edit: func(f memFiles) {
				f.data[fish] = []byte("set -gx FAKE_ENDPOINT 'http://elsewhere'\nset -gx FAKE_ATTRIBUTES 'other=1'\n")
			},
			wants: []Mismatch{{Change: endpoint, Where: fish, Current: "http://elsewhere"}, {Change: list, Where: fish, Current: "other=1"}}},
		{name: "every script as setup wrote it on Windows", env: windows, edit: func(memFiles) {}},
		{name: "env.ps1 with another value on Linux", env: unix,
			edit: func(f memFiles) {
				f.data[ps1] = []byte("$env:FAKE_ENDPOINT = 'http://elsewhere'\n$env:FAKE_ATTRIBUTES = 'ember=1'\n")
			},
			wants: []Mismatch{{Change: endpoint, Where: ps1, Current: "http://elsewhere"}}},
		{name: "no env.ps1 on Windows", env: windows, edit: func(f memFiles) { delete(f.data, ps1) },
			wants: []Mismatch{{Change: endpoint, Where: ps1}, {Change: list, Where: ps1}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := rendered(t, emberHome, c.env, changes)
			c.edit(files)
			got, err := Check(emberHome, c.env, files, changes)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.wants) {
				t.Errorf("Check() = %+v, want %+v", got, c.wants)
			}
		})
	}
}
