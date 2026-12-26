package stack

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestStackInstallRemovesSuperseded(t *testing.T) {
	r := newReleases(t, map[string][]byte{})
	alpha, beta := goodArchives(t)
	parts := testParts(r, alpha, beta)
	base := t.TempDir()
	dir := filepath.Join(base, "stack")
	if err := Install(context.Background(), r.Client(), dir, parts, r.out); err != nil {
		t.Fatal(err)
	}
	// Named like a version of alpha but no directory, a directory not named like a version, and another program.
	for _, d := range []string{"alpha-notes", "gamma-1.0"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Named like retired directories: another program's, one not named like a version, and no directory. Only
	// .alpha-0.5.retired, a retired version of alpha, goes.
	for _, d := range []string{".gamma-1.0" + retiredSuffix, ".alpha-x" + retiredSuffix, ".alpha-0.5" + retiredSuffix} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"alpha-0.9", ".alpha-0.7" + retiredSuffix} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	kept := []string{".install.lock", "alpha-0.9", "alpha-1.1", "alpha-notes", "beta-2.0", "downloads", "gamma-1.0",
		"running.lock", ".gamma-1.0" + retiredSuffix, ".alpha-x" + retiredSuffix, ".alpha-0.7" + retiredSuffix}
	outside := filepath.Join(base, "outside")
	if runtime.GOOS != "windows" { // a symlink needs a privilege there
		if err := os.Mkdir(outside, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, link := range []string{"alpha-0.8", ".alpha-0.6" + retiredSuffix} {
			if err := os.Symlink(outside, filepath.Join(dir, link)); err != nil {
				t.Fatal(err)
			}
			kept = append(kept, link)
		}
	}
	slices.Sort(kept)

	newer := slices.Clone(parts)
	newer[0].Version = "1.1"
	out := &lockedBuffer{}
	if err := Install(context.Background(), r.Client(), dir, newer, out); err != nil {
		t.Fatal(err)
	}
	if want := "Removed alpha-1.0 from " + dir + "; this Ember's local stack no longer uses them.\n"; !strings.HasSuffix(out.String(), want) {
		t.Errorf("output %q, want it to end with %q", out.String(), want)
	}
	assertOnly(t, dir, kept...)
	if runtime.GOOS != "windows" {
		assertOnly(t, base, "outside", "stack")
		assertOnly(t, outside, "keep")
	}

	again := &lockedBuffer{}
	if err := Install(context.Background(), r.Client(), dir, newer, again); err != nil || again.String() != "" {
		t.Errorf("a second install printed %q, %v; want nothing", again.String(), err)
	}
}

func TestStackInstallRemoveFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory whose entries its owner cannot remove")
	}
	r := newReleases(t, map[string][]byte{})
	alpha, beta := goodArchives(t)
	parts := testParts(r, alpha, beta)
	dir := filepath.Join(t.TempDir(), "stack")
	if err := Install(context.Background(), r.Client(), dir, parts, r.out); err != nil {
		t.Fatal(err)
	}
	// The renamed alpha-1.0 still holds it.
	bin := filepath.Join(parts[0].Dir(dir), "bin")
	stuck := filepath.Join(dir, ".alpha-1.0"+retiredSuffix, "bin")
	if err := os.Chmod(bin, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(bin, 0o700)
		_ = os.Chmod(stuck, 0o700)
	})
	newer := slices.Clone(parts)
	// beta-2.0 sorts after the stuck alpha-1.0 and goes all the same.
	newer[0].Version, newer[1].Version = "1.1", "2.1"
	for range 2 { // the failure does not stop the next install
		out := &lockedBuffer{}
		if err := Install(context.Background(), r.Client(), dir, newer, out); err != nil {
			t.Fatal(err)
		}
		want := "Could not remove the stack versions this Ember no longer uses (remove " + filepath.Dir(stuck) + ": "
		if !strings.Contains(out.String(), want) || !strings.HasSuffix(out.String(), "the next ember up tries again.\n") {
			t.Errorf("output %q, want the failed removal and that the next ember up retries", out.String())
		}
		assertOnly(t, dir, ".alpha-1.0"+retiredSuffix, ".install.lock", "alpha-1.1", "beta-2.1", "downloads",
			"running.lock")
	}

	if err := os.Chmod(stuck, 0o700); err != nil {
		t.Fatal(err)
	}
	out := &lockedBuffer{}
	if err := Install(context.Background(), r.Client(), dir, newer, out); err != nil || out.String() != "" {
		t.Errorf("install printed %q, %v; want the retired version removed quietly", out.String(), err)
	}
	assertOnly(t, dir, ".install.lock", "alpha-1.1", "beta-2.1", "downloads", "running.lock")
}

func TestStackInstallCancelledWhileRemoving(t *testing.T) {
	r := newReleases(t, map[string][]byte{})
	alpha, beta := goodArchives(t)
	parts := testParts(r, alpha, beta)
	dir := filepath.Join(t.TempDir(), "stack")
	if err := Install(context.Background(), r.Client(), dir, parts, r.out); err != nil {
		t.Fatal(err)
	}
	retired := filepath.Join(dir, ".alpha-0.9"+retiredSuffix)
	if err := os.Mkdir(retired, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // ember up interrupted
	out := &lockedBuffer{}
	if err := Install(ctx, r.Client(), dir, parts, out); !errors.Is(err, context.Canceled) || out.String() != "" {
		t.Errorf("Install = %v, printed %q; want context.Canceled and no warning", err, out.String())
	}
	if _, err := os.Stat(retired); err != nil {
		t.Errorf("removed after the cancel: %v", err)
	}
}

func TestStackInstallKeepsLinkedVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a symlink needs a privilege on Windows")
	}
	r := newReleases(t, map[string][]byte{})
	alpha, beta := goodArchives(t)
	parts := testParts(r, alpha, beta)
	dir := filepath.Join(t.TempDir(), "stack")
	if err := Install(context.Background(), r.Client(), dir, parts, r.out); err != nil {
		t.Fatal(err)
	}
	newer := slices.Clone(parts)
	newer[0].Version = "1.1"
	// Set up by hand: the new version is the old one's directory.
	if err := os.Symlink("alpha-1.0", newer[0].Dir(dir)); err != nil {
		t.Fatal(err)
	}
	out := &lockedBuffer{}
	if err := Install(context.Background(), r.Client(), dir, newer, out); err != nil || out.String() != "" {
		t.Errorf("Install = %v, printed %q; want nothing removed", err, out.String())
	}
	if _, err := os.Stat(newer[0].Executable(dir)); err != nil {
		t.Errorf("alpha 1.1 is gone: %v", err)
	}
}

func TestStackRemoveRetiredCancelledDuringTheLast(t *testing.T) {
	dir := t.TempDir()
	retired := filepath.Join(dir, ".alpha-0.9"+retiredSuffix)
	if err := os.Mkdir(retired, 0o700); err != nil {
		t.Fatal(err)
	}
	parts := []Part{{Component: Component{Name: "alpha", Version: "1.0"}}}
	// Not done before the removal, done after it: Ctrl-C while the directory was removed.
	ctx := &cancelAfter{Context: context.Background(), n: 2}
	if err := removeRetired(ctx, dir, parts); !errors.Is(err, context.Canceled) {
		t.Errorf("removeRetired = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(retired); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s: %v, want it removed", retired, err)
	}
}
