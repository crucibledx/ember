// Package doctortest provides the shared conformance suite for doctor.Files.
package doctortest

import (
	"errors"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/crucibledx/ember/internal/doctor"
)

// NewFiles returns an empty doctor.Files and an absolute directory in it to write under. Link makes name a symlink to
// target; it is nil for an implementation that holds no symlinks.
type NewFiles func(t *testing.T) (files doctor.Files, root string, link func(target, name string) error)

// RunFiles checks the behavior every doctor.Files implementation must share about Mode, which tells doctor a program
// from a directory, a plain file or nothing at all.
func RunFiles(t *testing.T, newImpl NewFiles) {
	t.Helper()
	t.Run("a missing path is fs.ErrNotExist", func(t *testing.T) {
		files, root, _ := newImpl(t)
		if _, err := files.Mode(filepath.Join(root, "missing")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Mode(missing) error = %v, want fs.ErrNotExist", err)
		}
	})
	t.Run("a file is regular with Perm's bits, and its directory is a directory", func(t *testing.T) {
		files, root, _ := newImpl(t)
		dir := filepath.Join(root, "dir")
		name := writeProgram(t, files, dir)
		mode, err := files.Mode(name)
		if err != nil || !mode.IsRegular() {
			t.Fatalf("Mode(file) = %v, %v, want a regular file", mode, err)
		}
		if perm, err := files.Perm(name); err != nil || mode.Perm() != perm {
			t.Errorf("Mode(file).Perm() = %v, Perm(file) = %v, %v; want the same bits", mode.Perm(), perm, err)
		}
		if mode, err := files.Mode(dir); err != nil || !mode.IsDir() {
			t.Errorf("Mode(dir) = %v, %v, want a directory", mode, err)
		}
	})
	t.Run("a symlink is followed", func(t *testing.T) {
		files, root, link := newImpl(t)
		if link == nil {
			t.Skip("this implementation holds no symlinks")
		}
		target := writeProgram(t, files, root)
		name := filepath.Join(root, "link")
		if err := link(target, name); err != nil {
			t.Skipf("cannot make a symlink here: %v", err)
		}
		if mode, err := files.Mode(name); err != nil || !mode.IsRegular() {
			t.Errorf("Mode(link to a file) = %v, %v, want a regular file", mode, err)
		}
		if err := files.Remove(target); err != nil {
			t.Fatal(err)
		}
		if _, err := files.Mode(name); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Mode(dangling link) error = %v, want fs.ErrNotExist", err)
		}
	})
}

func writeProgram(t *testing.T, files doctor.Files, dir string) string {
	t.Helper()
	name := filepath.Join(dir, "program")
	if err := files.WriteFile(name, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return name
}
