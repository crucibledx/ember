// Command releasearchive packages the darwin/arm64 release with its offline install files and SHA-256 checksum.
//
// Usage: go run ./internal/tools/releasearchive -version VERSION -binary FILE -config FILE -guide FILE -output-dir DIR
package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

type options struct {
	version   string
	binary    string
	config    string
	guide     string
	outputDir string
}

type archiveFile struct {
	source string
	name   string
	mode   int64
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	opts, err := parseFlags(args, stderr)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	archive, checksum, err := build(opts)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "%s\n%s\n", archive, checksum); err != nil {
		return 1
	}
	return 0
}

func parseFlags(args []string, stderr io.Writer) (options, error) {
	var opts options
	flags := flag.NewFlagSet("releasearchive", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opts.version, "version", "", "release version used in the archive name")
	flags.StringVar(&opts.binary, "binary", "", "darwin/arm64 ember binary")
	flags.StringVar(&opts.config, "config", "", "offline collector config")
	flags.StringVar(&opts.guide, "guide", "", "offline install guide")
	flags.StringVar(&opts.outputDir, "output-dir", "", "existing output directory")
	if err := flags.Parse(args); err != nil {
		return opts, err
	}
	if flags.NArg() != 0 {
		return opts, errors.New("releasearchive takes flags only")
	}
	if opts.version == "" || opts.binary == "" || opts.config == "" || opts.guide == "" || opts.outputDir == "" {
		return opts, errors.New("version, binary, config, guide and output-dir are required")
	}
	// make release-inputs validates SemVer. This check also keeps direct invocations inside output-dir.
	for _, r := range opts.version {
		if !isVersionCharacter(r) {
			return opts, fmt.Errorf("version %q is not safe for an archive name", opts.version)
		}
	}
	return opts, nil
}

func isVersionCharacter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
		r == '.' || r == '-' || r == '+'
}

func build(opts options) (string, string, error) {
	name := fmt.Sprintf("ember_%s_darwin_arm64.tar.gz", opts.version)
	archive := filepath.Join(opts.outputDir, name)
	files := []archiveFile{
		{source: opts.binary, name: "bin/ember", mode: 0o755},
		{source: opts.config, name: "share/ember/collector.yaml", mode: 0o644},
		{source: opts.guide, name: "share/doc/ember/INSTALL.md", mode: 0o644},
	}
	if err := writeArchive(archive, files); err != nil {
		return "", "", err
	}
	digest, err := fileDigest(archive)
	if err != nil {
		return "", "", err
	}
	checksum := archive + ".sha256"
	contents := fmt.Sprintf("%x  %s\n", digest, name)
	if err := os.WriteFile(checksum, []byte(contents), 0o644); err != nil {
		return "", "", fmt.Errorf("write checksum: %w", err)
	}
	return name, filepath.Base(checksum), nil
}

func writeArchive(path string, files []archiveFile) error {
	output, err := os.CreateTemp(filepath.Dir(path), ".releasearchive-")
	if err != nil {
		return fmt.Errorf("create archive: %w", err)
	}
	temporary := output.Name()
	defer func() { _ = os.Remove(temporary) }()
	compressed := gzip.NewWriter(output)
	archive := tar.NewWriter(compressed)
	for _, file := range files {
		if err := addFile(archive, file); err != nil {
			_ = closeArchive(archive, compressed, output)
			return err
		}
	}
	if err := closeArchive(archive, compressed, output); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		return fmt.Errorf("publish archive: %w", err)
	}
	return nil
}

func closeArchive(archive *tar.Writer, compressed *gzip.Writer, output *os.File) error {
	if err := archive.Close(); err != nil {
		_ = compressed.Close()
		_ = output.Close()
		return fmt.Errorf("finish tar archive: %w", err)
	}
	if err := compressed.Close(); err != nil {
		_ = output.Close()
		return fmt.Errorf("finish gzip archive: %w", err)
	}
	if err := output.Close(); err != nil {
		return fmt.Errorf("close archive: %w", err)
	}
	return nil
}

func addFile(archive *tar.Writer, file archiveFile) error {
	input, err := os.Open(file.source)
	if err != nil {
		return fmt.Errorf("open %s: %w", file.name, err)
	}
	info, err := input.Stat()
	if err != nil {
		_ = input.Close()
		return fmt.Errorf("stat %s: %w", file.name, err)
	}
	if !info.Mode().IsRegular() {
		_ = input.Close()
		return fmt.Errorf("%s: source is not a regular file", file.name)
	}
	header := &tar.Header{
		Name:     file.name,
		Mode:     file.mode,
		Size:     info.Size(),
		ModTime:  time.Unix(0, 0).UTC(),
		Typeflag: tar.TypeReg,
		Format:   tar.FormatUSTAR,
	}
	if err := archive.WriteHeader(header); err != nil {
		_ = input.Close()
		return fmt.Errorf("write %s header: %w", file.name, err)
	}
	if _, err := io.CopyN(archive, input, info.Size()); err != nil {
		_ = input.Close()
		return fmt.Errorf("write %s: %w", file.name, err)
	}
	if err := input.Close(); err != nil {
		return fmt.Errorf("close %s: %w", file.name, err)
	}
	return nil
}

func fileDigest(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open archive for checksum: %w", err)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("checksum archive: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close archive after checksum: %w", err)
	}
	return hash.Sum(nil), nil
}
