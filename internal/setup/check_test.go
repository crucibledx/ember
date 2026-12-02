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
