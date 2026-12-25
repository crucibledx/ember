//go:build !windows

package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/crucibledx/ember/internal/doctor"
)

// Windows has no execute bit, and doctor does not check the stack there (TestDoctor covers that), so these cases run
// where the stack does.
func TestDoctorStackPrograms(t *testing.T) {
	de := newDoctorEnv(t)
	de.config(t, "stack: true\n")
	*de.fakeStack() = true
	dir := filepath.Join(de.emberHome, "stack")
	exe := func(name string) string { return filepath.Join(dir, name+"-9", "bin", name) }
	for _, c := range []struct {
		name string
		// change breaks the stack of programs that ember up would unpack.
		change func(t *testing.T)
		status doctor.Status
		want   []string
	}{
		{"programs pass", func(*testing.T) {}, doctor.OK, []string{"prometheus 9, tempo 9, loki 9, grafana 9 are in " + dir}},
		{"a program not downloaded fails", func(t *testing.T) { removeAll(t, filepath.Join(dir, "tempo-9")) }, doctor.Fail,
			[]string{dir + " lacks tempo 9. Fix: install the local stack: run ember up, which downloads it"}},
		{"an empty program directory fails", func(t *testing.T) { removeAll(t, exe("loki")) }, doctor.Fail,
			[]string{"loki 9: " + exe("loki") + " does not exist", "Fix: remove " + filepath.Join(dir, "loki-9") + ", then run ember up"}},
		{"a directory in place of a program fails", func(t *testing.T) {
			removeAll(t, exe("grafana"))
			if err := os.Mkdir(exe("grafana"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, doctor.Fail, []string{"grafana 9: " + exe("grafana") + " is not a file", "Fix: remove " + filepath.Join(dir, "grafana-9")}},
		{"a program without the execute bit fails", func(t *testing.T) {
			if err := os.Chmod(exe("prometheus"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, doctor.Fail, []string{"prometheus 9: " + exe("prometheus") + " is not executable"}},
		{"a program not downloaded next to a broken one fails with both", func(t *testing.T) {
			removeAll(t, filepath.Join(dir, "tempo-9"))
			if err := os.Chmod(exe("prometheus"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, doctor.Fail, []string{dir + " lacks tempo 9; prometheus 9: " + exe("prometheus") + " is not executable",
			"Fix: remove " + filepath.Join(dir, "prometheus-9") + ", then run ember up, which downloads what is missing"}},
		{"a program that cannot be checked fails", func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root reads every directory")
			}
			locked := filepath.Join(dir, "loki-9", "bin")
			if err := os.Chmod(locked, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locked, 0o755) }) // so the next case and TempDir can remove it
		}, doctor.Fail, []string{"loki 9: " + exe("loki") + " cannot be checked (", "permission denied"}},
		{"a symlink to a program passes", func(t *testing.T) {
			target := filepath.Join(de.home, "loki")
			writeFile(t, target, "#!/bin/sh\n")
			if err := os.Chmod(target, 0o755); err != nil {
				t.Fatal(err)
			}
			removeAll(t, exe("loki"))
			if err := os.Symlink(target, exe("loki")); err != nil {
				t.Fatal(err)
			}
		}, doctor.OK, []string{"are in " + dir}},
	} {
		t.Run(c.name, func(t *testing.T) {
			removeAll(t, dir)
			for _, name := range stackPrograms {
				writeFile(t, exe(name), "#!/bin/sh\n")
				if err := os.Chmod(exe(name), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			c.change(t)
			res := de.doctor()
			wantLine(t, res.stdout, c.status, "stack.binaries", c.want...)
			wantCode(t, res, map[doctor.Status]int{doctor.OK: 0, doctor.Fail: 1}[c.status])
		})
	}
}

func removeAll(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}
