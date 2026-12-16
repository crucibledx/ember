package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crucibledx/ember/internal/dashboards"
	"github.com/crucibledx/ember/internal/harness"
)

func TestRun(t *testing.T) {
	t.Run("writes every dashboard", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "dashboards")
		var stderr bytes.Buffer
		if code := run([]string{dir}, &stderr); code != 0 {
			t.Fatalf("run = %d, stderr %q", code, stderr.String())
		}
		want, err := dashboards.Generate(harness.Adapters())
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range want {
			got, err := os.ReadFile(filepath.Join(dir, file.Name))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, file.JSON) {
				t.Errorf("%s differs from the generator output", file.Name)
			}
		}
	})

	t.Run("needs one directory", func(t *testing.T) {
		var stderr bytes.Buffer
		if code := run(nil, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage") {
			t.Errorf("run = %d, stderr %q; want 2 and the usage", code, stderr.String())
		}
	})

	t.Run("reports a directory it cannot create", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		if code := run([]string{filepath.Join(file, "dashboards")}, &stderr); code != 1 || stderr.Len() == 0 {
			t.Errorf("run = %d, stderr %q; want 1 and the error", code, stderr.String())
		}
	})
}
