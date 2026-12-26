package setup

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crucibledx/ember/internal/config"
	"github.com/crucibledx/ember/internal/harness"
)

func TestUndoEditedFiles(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", ".ember")
	profile, envScript := filepath.Join(home, ".zshrc"), filepath.Join(home, "env.sh")
	settings, created := filepath.Join(home, "settings.json"), filepath.Join(home, "created.json")
	files := memFiles{data: map[string][]byte{profile: []byte("mine\n"), settings: []byte("{}")}}
	listen := config.Config{Listen: config.Listen{HTTP: "127.0.0.1:4318"}}
	olderValue := AppliedChange{Target: harness.JSONKey, Path: settings, Key: "a", Value: "0"}
	newerValue := AppliedChange{Target: harness.JSONKey, Path: settings, Key: "a", Value: "1"}
	newerShell := AppliedChange{Target: harness.EnvShell, Key: "A", Value: "2"}
	older := Plan{Config: listen, EnvScript: envScript, Edits: []Edit{
		{Path: profile, Existed: true, Before: []byte("mine\n"), After: []byte("mine\nsource env.sh\n"), BeforePerm: 0o644, Perm: 0o644},
		{Path: envScript, After: []byte("export A=1\n"), Perm: 0o644},
		{Path: settings, Existed: true, Before: []byte("{}"), After: []byte(`{"a":0}`), BeforePerm: 0o644, Perm: 0o644},
	}, Applied: []AppliedChange{olderValue, {Target: harness.EnvShell, Key: "A", Value: "1"}}}
	newer := Plan{Config: listen, EnvScript: envScript, Edits: []Edit{
		{Path: settings, Existed: true, Before: []byte(`{"a":0}`), After: []byte(`{"a":1}`), BeforePerm: 0o644, Perm: 0o644},
		{Path: envScript, Existed: true, Before: []byte("export A=1\n"), After: []byte("export A=2\n"), BeforePerm: 0o644, Perm: 0o644},
		{Path: created, After: []byte("{}"), Perm: 0o644},
	}, Applied: []AppliedChange{newerValue, newerShell}}
	olderDir, err := Apply(older, files, home, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	newerDir, err := Apply(newer, files, home, time.Unix(60, 0))
	if err != nil {
		t.Fatal(err)
	}
	// Edited after the newer setup; both setups wrote settings.json, only the newer one created created.json.
	files.data[settings], files.data[created] = []byte(`{"a":1,"mine":2}`), []byte(`{"mine":1}`)
	left := []Refusal{{Path: settings, Backup: filepath.Join(newerDir, "1.bak")}, {Path: created}}

	for i := range 2 { // a refusal stays until the file is dealt with; the first undo restores env.sh
		got, err := Undo(files, home, RefuseEdited)
		if err != nil || got.Backup != newerDir || !slices.Equal(got.Refused, left) || len(got.Restored) != 1-i || len(got.Kept) != 0 {
			t.Fatalf("Undo refusing, run %d = %+v, %v; want %v refused", i+1, got, err, left)
		}
	}
	got, err := Undo(files, home, KeepEdited)
	if err != nil || got.Backup != newerDir || !slices.Equal(got.Kept, left) || len(got.Restored)+len(got.Refused) != 0 {
		t.Fatalf("Undo keeping = %+v, %v; want %v kept", got, err, left)
	}
	if string(files.data[settings]) != `{"a":1,"mine":2}` || string(files.data[created]) != `{"mine":1}` {
		t.Errorf("kept files = %s, %s; want them as edited", files.data[settings], files.data[created])
	}
	// The value setup left in the kept file stays Ember's; the shell value went with the restored env.sh.
	if a, err := readApplied(files, home); err != nil || !slices.Equal(a.changes, []AppliedChange{newerValue, olderValue, older.Applied[1]}) {
		t.Errorf("after keeping, recorded %v (%v), want %v and the older setup's", a.changes, err, newerValue)
	}

	// The next undo goes on to the older setup, which refuses settings.json again: it wrote it too.
	got, err = Undo(files, home, RefuseEdited)
	wantRefused := []Refusal{{Path: settings, Backup: filepath.Join(olderDir, "3.bak")}}
	if err != nil || got.Backup != olderDir || len(got.Restored) != 2 || !slices.Equal(got.Refused, wantRefused) {
		t.Fatalf("Undo of the older setup = %+v, %v; want .zshrc and env.sh restored, %v refused", got, err, wantRefused)
	}
	if _, ok := files.data[envScript]; ok || string(files.data[profile]) != "mine\n" {
		t.Errorf("after undoing the older setup: %s %q, env.sh present %v", profile, files.data[profile], ok)
	}
	if got, err = Undo(files, home, KeepEdited); err != nil || !slices.Equal(got.Kept, wantRefused) || len(got.Restored) != 0 {
		t.Fatalf("Undo keeping in the older setup = %+v, %v; want %v kept", got, err, wantRefused)
	}
	if _, err := Undo(files, home, RefuseEdited); !errors.Is(err, ErrNothingToUndo) {
		t.Errorf("Undo with every setup undone: %v, want ErrNothingToUndo", err)
	}
}
