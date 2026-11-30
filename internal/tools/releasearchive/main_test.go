package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type archiveEntry struct {
	name    string
	mode    int64
	uid     int
	gid     int
	modTime time.Time
	body    string
}

func writeInput(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunProducesDeterministicArchiveAndChecksum(t *testing.T) {
	dir := t.TempDir()
	inputs := filepath.Join(dir, "inputs")
	output := filepath.Join(dir, "output")
	for _, path := range []string{inputs, output} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	binary := writeInput(t, inputs, "ember", "darwin binary")
	config := writeInput(t, inputs, "collector.yaml", "receivers: {}\n")
	guide := writeInput(t, inputs, "INSTALL.md", "# Install\n")
	args := []string{
		"-version", "0.1.0-alpha.1",
		"-binary", binary,
		"-config", config,
		"-guide", guide,
		"-output-dir", output,
	}

	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("first run exit %d, stderr %s", code, stderr.String())
	}
	name := "ember_0.1.0-alpha.1_darwin_arm64.tar.gz"
	if want := name + "\n" + name + ".sha256\n"; stdout.String() != want || stderr.Len() != 0 {
		t.Fatalf("stdout %q, stderr %q; want stdout %q and empty stderr", stdout.String(), stderr.String(), want)
	}
	archivePath := filepath.Join(output, name)
	first, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(first)
	checksum, err := os.ReadFile(archivePath + ".sha256")
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%x  %s\n", digest, name); string(checksum) != want {
		t.Errorf("checksum %q, want %q", checksum, want)
	}
	wantEntries := []archiveEntry{
		{name: "bin/ember", mode: 0o755, modTime: time.Unix(0, 0), body: "darwin binary"},
		{name: "share/ember/collector.yaml", mode: 0o644, modTime: time.Unix(0, 0), body: "receivers: {}\n"},
		{name: "share/doc/ember/INSTALL.md", mode: 0o644, modTime: time.Unix(0, 0), body: "# Install\n"},
	}
	if entries := readArchive(t, archivePath); !reflect.DeepEqual(entries, wantEntries) {
		t.Errorf("archive entries %#v, want %#v", entries, wantEntries)
	}

	if err := os.Chmod(binary, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(binary, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("second run exit %d, stderr %s", code, stderr.String())
	}
	second, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Error("archives differ after source mode and mtime changed")
	}
}

func readArchive(t *testing.T, path string) []archiveEntry {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = compressed.Close() }()
	if !compressed.ModTime.IsZero() {
		t.Errorf("gzip mtime = %v, want zero", compressed.ModTime)
	}
	archive := tar.NewReader(compressed)
	var entries []archiveEntry
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return entries
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, archiveEntry{
			name: header.Name, mode: header.Mode, uid: header.Uid, gid: header.Gid,
			modTime: header.ModTime, body: string(body),
		})
	}
}

func TestRunRejectsUnsafeVersion(t *testing.T) {
	for _, version := range []string{"../escape", "release/1", "release 1", "release;1"} {
		t.Run(version, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := []string{
				"-version", version, "-binary", "binary", "-config", "config",
				"-guide", "guide", "-output-dir", t.TempDir(),
			}
			if code := run(args, &stdout, &stderr); code != 2 {
				t.Errorf("exit %d, want 2", code)
			}
			if !strings.Contains(stderr.String(), "not safe") {
				t.Errorf("stderr %q does not name the unsafe version", stderr.String())
			}
		})
	}
}

func TestRunReportsMissingInput(t *testing.T) {
	dir := t.TempDir()
	config := writeInput(t, dir, "collector.yaml", "config")
	guide := writeInput(t, dir, "INSTALL.md", "guide")
	args := []string{
		"-version", "0.1.0", "-binary", filepath.Join(dir, "missing"),
		"-config", config, "-guide", guide, "-output-dir", dir,
	}
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "open bin/ember") {
		t.Errorf("stderr %q does not name the missing binary", stderr.String())
	}
}
