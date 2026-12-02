package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/setup"
)

// System is what the commands take from the operating system. Tests replace its parts to run against temp
// directories without touching the real home directory.
type System struct {
	OS          string
	UserHomeDir func() (string, error)
	Getenv      func(string) string
	LookPath    func(string) (string, error)
	// Command runs a program and returns its standard output; NewSystem's stops it after 5 s.
	Command  func(ctx context.Context, name string, args ...string) (string, error)
	Now      func() time.Time
	Rand     io.Reader
	Adapters func() []harness.Adapter
	// CheckPort says why Ember cannot listen on addr, or returns nil when addr is free or, with statusAddr set, in
	// use while this user's Ember answers at statusAddr.
	CheckPort func(addr, statusAddr string) error
	Files     setup.Files
}

// NewSystem returns the real operating system.
func NewSystem() System {
	return System{
		OS: runtime.GOOS, UserHomeDir: os.UserHomeDir, Getenv: os.Getenv, LookPath: exec.LookPath,
		Command: runCommand, Now: time.Now, Rand: rand.Reader, Adapters: harness.Adapters,
		CheckPort: checkPort, Files: osFiles{},
	}
}

// homes returns the user's home directory and EMBER_HOME (default ~/.ember), both absolute.
func (s System) homes() (string, string, error) {
	home, err := s.UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("find the home directory: %w", err)
	}
	emberHome := s.Getenv("EMBER_HOME")
	if emberHome == "" {
		emberHome = filepath.Join(home, ".ember")
	}
	if emberHome, err = filepath.Abs(emberHome); err != nil {
		return "", "", fmt.Errorf("EMBER_HOME: %w", err)
	}
	return home, emberHome, nil
}

func (s System) harnessEnv(home string) harness.Env {
	return harness.Env{Home: home, FS: os.DirFS(home), OS: s.OS, Getenv: s.Getenv, LookPath: s.LookPath, Command: s.Command}
}

func runCommand(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return "", fmt.Errorf("run %s: %w", name, err)
	}
	return string(out), nil
}

// wsaEADDRINUSE is the Winsock error bind returns on Windows; syscall.EADDRINUSE there is a value Go invented.
const wsaEADDRINUSE = 10048

func checkPort(addr, statusAddr string) error {
	listener, err := net.Listen("tcp", addr)
	if err == nil {
		_ = listener.Close() // only probing; nothing was served
		return nil
	}
	inUse := errors.Is(err, syscall.EADDRINUSE) || runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(wsaEADDRINUSE))
	if !inUse {
		return fmt.Errorf("cannot listen on %s: %w", addr, err)
	}
	if statusAddr != "" && ownEmber(statusAddr) {
		return nil
	}
	return fmt.Errorf("%s is in use by another process", addr)
}

// ownEmber reports whether the Ember answering at statusAddr runs as the current user.
func ownEmber(statusAddr string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+statusAddr+"/status", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	var status struct {
		User string `json:"user"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&status) != nil {
		return false
	}
	current, err := user.Current()
	return err == nil && status.User != "" && status.User == current.Username
}

// osFiles is setup.Files on the real filesystem. Writes go through a temp file and a rename, so a harness never reads
// a half-written settings file, and follow symlinks, so a profile linked from a dotfiles repository stays a link.
type osFiles struct{}

func (osFiles) ReadFile(name string) ([]byte, error) {
	return os.ReadFile(name)
}

func (osFiles) Perm(name string) (fs.FileMode, error) {
	info, err := os.Stat(name)
	if err != nil {
		return 0, err
	}
	if runtime.GOOS == "windows" {
		// Windows keeps only a read-only flag, shown as the same bits for owner, group and other.
		return info.Mode().Perm() & 0o700, nil
	}
	return info.Mode().Perm(), nil
}

func (osFiles) Remove(name string) error {
	return os.Remove(name)
}

func (osFiles) ReadDir(name string) ([]string, error) {
	entries, err := os.ReadDir(name)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names, nil
}

func (osFiles) WriteFile(name string, data []byte, perm fs.FileMode) error {
	name, err := linkTarget(name)
	if err != nil {
		return err
	}
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(name)+".ember-*")
	if err != nil {
		return err
	}
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, closeErr, os.Chmod(tmp.Name(), perm)); err != nil {
		_ = os.Remove(tmp.Name()) // best effort; the write already failed
		return err
	}
	if err := os.Rename(tmp.Name(), name); err != nil {
		_ = os.Remove(tmp.Name()) // best effort; the rename already failed
		return err
	}
	return nil
}

// maxLinks bounds how many symlinks linkTarget follows, as the kernel does, so a loop fails instead of spinning.
const maxLinks = 40

// linkTarget follows a chain of symlinks to the file it ends at, which may not exist yet: the write then creates it,
// and every link in the chain stays a link.
func linkTarget(name string) (string, error) {
	for range maxLinks {
		info, err := os.Lstat(name)
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			return name, nil
		}
		target, err := os.Readlink(name)
		if err != nil {
			return "", fmt.Errorf("read link %s: %w", name, err)
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(name), target)
		}
		name = target
	}
	return "", fmt.Errorf("%s: more than %d symlinks", name, maxLinks)
}
