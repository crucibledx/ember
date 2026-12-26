package setup

import (
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
)

// memFiles is Files in memory; a write to fail, or a second write to failRewrite, returns an error.
type memFiles struct {
	data              map[string][]byte
	fail, failRewrite string
}

func (m memFiles) ReadFile(name string) ([]byte, error) {
	data, ok := m.data[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return data, nil
}

func (m memFiles) Perm(name string) (fs.FileMode, error) {
	if _, ok := m.data[name]; !ok {
		return 0, fs.ErrNotExist
	}
	return 0o644, nil
}

func (m memFiles) WriteFile(name string, data []byte, _ fs.FileMode) error {
	if _, exists := m.data[name]; name == m.fail || name == m.failRewrite && exists {
		return errors.New("disk full")
	}
	m.data[name] = data
	return nil
}

func (m memFiles) Remove(name string) error { delete(m.data, name); return nil }

func (m memFiles) ReadDir(name string) ([]string, error) {
	var names []string
	for path := range m.data {
		if rel, err := filepath.Rel(name, path); err == nil && !strings.HasPrefix(rel, "..") {
			if first := strings.Split(filepath.ToSlash(rel), "/")[0]; !slices.Contains(names, first) {
				names = append(names, first)
			}
		}
	}
	if names == nil {
		return nil, fs.ErrNotExist
	}
	return names, nil
}

func TestApplyRecordsOnlyWrittenValues(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", ".ember")
	settings, daemonEnv, envScript := filepath.Join(home, "settings.json"), filepath.Join(home, "daemon.env"), filepath.Join(home, "env.sh")
	plan := Plan{
		Edits:     []Edit{{Path: settings, After: []byte("{}")}, {Path: envScript, After: []byte("x")}, {Path: daemonEnv, After: []byte("A=1\n")}},
		EnvScript: envScript,
		Config:    config.Config{Listen: config.Listen{HTTP: "127.0.0.1:4318"}},
		Applied: []AppliedChange{
			{Target: harness.JSONKey, Path: settings, Key: "a", Value: "1"},
			{Target: harness.EnvShell, Key: "B", Value: "2"},
			{Target: harness.EnvFile, Path: daemonEnv, Key: "A", Value: "1"},
		},
	}
	for _, c := range []struct {
		fail string
		want []AppliedChange
	}{
		{"", plan.Applied},
		{daemonEnv, plan.Applied[:2]},
		{envScript, plan.Applied[:1]},
	} {
		files := memFiles{data: map[string][]byte{}, fail: c.fail}
		if _, err := Apply(plan, files, home, time.Unix(0, 0)); (err != nil) != (c.fail != "") {
			t.Fatalf("fail %q: Apply error %v", c.fail, err)
		}
		got, err := readApplied(files, home)
		if err != nil || !slices.Equal(got.changes, c.want) {
			t.Errorf("fail %q: recorded %v (%v), want %v", c.fail, got.changes, err, c.want)
		}
	}
	manifest := filepath.Join(home, "backups", "19700101T000000.000Z", "manifest.json")
	files := memFiles{data: map[string][]byte{}, fail: daemonEnv, failRewrite: manifest}
	if _, err := Apply(plan, files, home, time.Unix(0, 0)); err == nil || !strings.Contains(err.Error(), "may report values this setup wrote as conflicts") {
		t.Errorf("Apply error %v, want the failed manifest rewrite reported", err)
	}
}

func TestUndoEditedFiles(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", ".ember")
	profile, envScript, settings := filepath.Join(home, ".zshrc"), filepath.Join(home, "env.sh"), filepath.Join(home, "settings.json")
	files := memFiles{data: map[string][]byte{profile: []byte("mine\n"), settings: []byte("{}")}}
	listen := config.Config{Listen: config.Listen{HTTP: "127.0.0.1:4318"}}
	older := Plan{Config: listen, Edits: []Edit{
		{Path: profile, Existed: true, Before: []byte("mine\n"), After: []byte("mine\nsource env.sh\n"), BeforePerm: 0o644, Perm: 0o644},
		{Path: envScript, After: []byte("export A=1\n"), Perm: 0o644},
	}}
	newer := Plan{Config: listen, Edits: []Edit{
		{Path: settings, Existed: true, Before: []byte("{}"), After: []byte(`{"a":1}`), BeforePerm: 0o644, Perm: 0o644},
	}}
	if _, err := Apply(older, files, home, time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	newerDir, err := Apply(newer, files, home, time.Unix(60, 0))
	if err != nil {
		t.Fatal(err)
	}
	files.data[settings] = []byte(`{"a":1,"mine":2}`) // edited after the newer setup
	left := []Refusal{{Path: settings, Backup: filepath.Join(newerDir, "1.bak")}}

	for range 2 { // a refusal stays until the file is dealt with
		got, err := Undo(files, home, RefuseEdited)
		if err != nil || got.Backup != newerDir || !slices.Equal(got.Refused, left) || len(got.Restored)+len(got.Kept) != 0 {
			t.Fatalf("Undo refusing = %+v, %v; want %s refused", got, err, settings)
		}
	}
	got, err := Undo(files, home, KeepEdited)
	if err != nil || got.Backup != newerDir || !slices.Equal(got.Kept, left) || len(got.Restored)+len(got.Refused) != 0 {
		t.Fatalf("Undo keeping = %+v, %v; want %s kept", got, err, settings)
	}
	if string(files.data[settings]) != `{"a":1,"mine":2}` {
		t.Errorf("kept %s = %s, want it as edited", settings, files.data[settings])
	}
	// The next undo goes on to the older setup.
	got, err = Undo(files, home, RefuseEdited)
	if err != nil || len(got.Restored) != 2 || len(got.Refused)+len(got.Kept) != 0 {
		t.Fatalf("Undo of the older setup = %+v, %v; want both files restored", got, err)
	}
	if _, created := files.data[envScript]; created || string(files.data[profile]) != "mine\n" {
		t.Errorf("after undoing the older setup: %s %q, env.sh present %v", profile, files.data[profile], created)
	}
	if _, err := Undo(files, home, RefuseEdited); !errors.Is(err, ErrNothingToUndo) {
		t.Errorf("Undo with every setup undone: %v, want ErrNothingToUndo", err)
	}
}
