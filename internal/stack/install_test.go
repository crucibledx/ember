package stack

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// entry is one archive member: a directory when its name ends in /, a link when link is set.
type entry struct {
	name, body, link string
	mode             int64
}

func tarGz(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: e.mode, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		switch {
		case e.link != "":
			hdr.Typeflag, hdr.Linkname, hdr.Size = tar.TypeSymlink, e.link, 0
		case strings.HasSuffix(e.name, "/"):
			hdr.Typeflag, hdr.Mode = tar.TypeDir, 0o755
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipped(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		hdr.SetMode(os.FileMode(e.mode))
		if e.link != "" {
			hdr.SetMode(os.ModeSymlink | 0o777)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body + e.link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// lockedBuffer is Install's output, read by the fake server while Install writes it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// releases is a fake release server: it serves files by path, counts requests and records Install's output as it
// was when the first request arrived.
type releases struct {
	*httptest.Server
	mu           sync.Mutex
	files        map[string][]byte
	handlers     map[string]http.HandlerFunc // answer these paths instead of files
	requests     map[string]int
	out          *lockedBuffer
	outAtRequest string
}

func newReleases(t *testing.T, files map[string][]byte) *releases {
	t.Helper()
	r := &releases{files: files, handlers: map[string]http.HandlerFunc{}, requests: map[string]int{}, out: &lockedBuffer{}}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		if len(r.requests) == 0 {
			r.outAtRequest = r.out.String()
		}
		r.requests[req.URL.Path]++
		body, ok := r.files[req.URL.Path]
		handler := r.handlers[req.URL.Path]
		r.mu.Unlock()
		if handler != nil {
			handler(w, req)
			return
		}
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *releases) count(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests[path]
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// testParts are two parts served by r: alpha, a .tar.gz whose entries sit in a directory, and beta, a flat .zip.
func testParts(r *releases, alpha, beta []byte) []Part {
	r.files["/alpha-1.0.tar.gz"], r.files["/beta.zip"] = alpha, beta
	return []Part{
		{Component: Component{Name: "alpha", Title: "Alpha", Version: "1.0", DiskMB: 1500},
			Archive: Archive{URL: r.URL + "/alpha-1.0.tar.gz", SHA256: sum(alpha), Size: int64(len(alpha)), Strip: "alpha-1.0", Exe: "bin/alpha"}},
		{Component: Component{Name: "beta", Title: "Beta", Version: "2.0", DiskMB: 600},
			Archive: Archive{URL: r.URL + "/beta.zip", SHA256: sum(beta), Size: int64(len(beta)), Exe: "beta-os-arch"}},
	}
}

func goodArchives(t *testing.T) ([]byte, []byte) {
	t.Helper()
	alpha := tarGz(t, entry{name: "alpha-1.0/"}, entry{name: "alpha-1.0/bin/alpha", body: "alpha program", mode: 0o755},
		entry{name: "alpha-1.0/conf/defaults.ini", body: "[server]", mode: 0o644})
	beta := zipped(t, entry{name: "beta-os-arch", body: "beta program", mode: 0o755})
	return alpha, beta
}

func TestStackInstall(t *testing.T) {
	r := newReleases(t, map[string][]byte{})
	alpha, beta := goodArchives(t)
	parts := testParts(r, alpha, beta)
	dir := filepath.Join(t.TempDir(), "stack")
	if err := Install(context.Background(), r.Client(), dir, parts, r.out); err != nil {
		t.Fatal(err)
	}
	wantSize := humanSize(int64(len(alpha) + len(beta)))
	if !strings.HasPrefix(r.outAtRequest, "Installing the local stack (Alpha 1.0, Beta 2.0) into "+dir+": "+wantSize+
		" to download, about 2.1 GB once unpacked.\n") {
		t.Errorf("output before the first download = %q, want the size line", r.outAtRequest)
	}
	for _, p := range parts {
		info, err := os.Stat(p.Executable(dir))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
			t.Errorf("%s mode %v, want 0755", p.Executable(dir), info.Mode().Perm())
		}
	}
	if got, _ := os.ReadFile(filepath.Join(parts[0].Dir(dir), "conf", "defaults.ini")); string(got) != "[server]" {
		t.Errorf("alpha conf/defaults.ini = %q", got)
	}
	assertOnly(t, dir, ".install.lock", "alpha-1.0", "beta-2.0", "downloads")
	assertOnly(t, filepath.Join(dir, "downloads"))

	again := &lockedBuffer{}
	if err := Install(context.Background(), r.Client(), dir, parts, again); err != nil {
		t.Fatal(err)
	}
	if again.String() != "" || r.count("/alpha-1.0.tar.gz") != 1 || r.count("/beta.zip") != 1 {
		t.Errorf("a second install printed %q and made %d, %d requests; want nothing", again.String(),
			r.count("/alpha-1.0.tar.gz"), r.count("/beta.zip"))
	}
}

func TestStackInstallChecksumMismatch(t *testing.T) {
	r := newReleases(t, map[string][]byte{})
	alpha, beta := goodArchives(t)
	parts := testParts(r, alpha, beta)
	parts[1].Archive.SHA256 = sum([]byte("another archive"))
	dir := filepath.Join(t.TempDir(), "stack")
	err := Install(context.Background(), r.Client(), dir, parts, r.out)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch for beta.zip") ||
		!strings.Contains(err.Error(), "nothing was unpacked or started") {
		t.Fatalf("err = %v, want a checksum mismatch for beta.zip", err)
	}
	// Alpha verified, but nothing is unpacked while any archive fails.
	assertOnly(t, dir, ".install.lock", "downloads")
	assertOnly(t, filepath.Join(dir, "downloads"), "alpha-1.0.tar.gz")

	parts[1].Archive.SHA256 = sum(beta)
	again := &lockedBuffer{}
	if err := Install(context.Background(), r.Client(), dir, parts, again); err != nil {
		t.Fatal(err)
	}
	if want := ": " + humanSize(int64(len(beta))) + " to download"; !strings.Contains(again.String(), want) {
		t.Errorf("output %q, want %q: only beta is left to download", again.String(), want)
	}
	if r.count("/alpha-1.0.tar.gz") != 1 || r.count("/beta.zip") != 2 {
		t.Errorf("requests alpha %d, beta %d; want the verified alpha reused", r.count("/alpha-1.0.tar.gz"), r.count("/beta.zip"))
	}
	assertOnly(t, dir, ".install.lock", "alpha-1.0", "beta-2.0", "downloads")
}

func TestStackInstallRefuses(t *testing.T) {
	tests := []struct {
		name    string
		alpha   func(t *testing.T) []byte
		beta    func(t *testing.T) []byte
		edit    func(parts []Part)
		wantErr string
		// wantDirs is what the stack directory holds afterwards: alpha unpacked only when every archive verified.
		wantDirs []string
	}{
		{name: "missing archive", edit: func(parts []Part) { parts[1].Archive.URL += ".missing" },
			wantErr: "beta.zip.missing: 404 Not Found", wantDirs: []string{"downloads"}},
		{name: "larger than pinned", edit: func(parts []Part) { parts[0].Archive.Size-- },
			wantErr: "larger than the pinned", wantDirs: []string{"downloads"}},
		{name: "path out of the directory", alpha: func(t *testing.T) []byte {
			return tarGz(t, entry{name: "alpha-1.0/../../escaped", body: "x", mode: 0o644})
		}, wantErr: "alpha-1.0/../../escaped is not a plain relative path", wantDirs: []string{"downloads"}},
		{name: "entry outside the strip directory", alpha: func(t *testing.T) []byte {
			return tarGz(t, entry{name: "other/alpha", body: "x", mode: 0o755})
		}, wantErr: "other/alpha is outside alpha-1.0/", wantDirs: []string{"downloads"}},
		{name: "symlink in a tar", alpha: func(t *testing.T) []byte {
			return tarGz(t, entry{name: "alpha-1.0/bin/alpha", link: "/etc/passwd"})
		}, wantErr: "alpha-1.0/bin/alpha is a link or special file", wantDirs: []string{"downloads"}},
		{name: "no program", alpha: func(t *testing.T) []byte {
			return tarGz(t, entry{name: "alpha-1.0/bin/other", body: "x", mode: 0o755})
		}, wantErr: "the archive holds no program bin/alpha", wantDirs: []string{"downloads"}},
		{name: "symlink in a zip", beta: func(t *testing.T) []byte {
			return zipped(t, entry{name: "beta-os-arch", link: "../../escaped"})
		}, wantErr: "beta-os-arch is a link or special file", wantDirs: []string{"alpha-1.0", "downloads"}},
		{name: "absolute path in a zip", beta: func(t *testing.T) []byte {
			return zipped(t, entry{name: "/tmp/escaped", body: "x", mode: 0o644})
		}, wantErr: "/tmp/escaped is not a plain relative path", wantDirs: []string{"alpha-1.0", "downloads"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newReleases(t, map[string][]byte{})
			alpha, beta := goodArchives(t)
			if tt.alpha != nil {
				alpha = tt.alpha(t)
			}
			if tt.beta != nil {
				beta = tt.beta(t)
			}
			parts := testParts(r, alpha, beta)
			if tt.edit != nil {
				tt.edit(parts)
			}
			base := t.TempDir()
			dir := filepath.Join(base, "stack")
			err := Install(context.Background(), r.Client(), dir, parts, r.out)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			assertOnly(t, base, "stack")
			assertOnly(t, dir, append([]string{".install.lock"}, tt.wantDirs...)...)
		})
	}
}

func TestStackInstallCleansLeftovers(t *testing.T) {
	r := newReleases(t, map[string][]byte{})
	alpha, beta := goodArchives(t)
	parts := testParts(r, alpha, beta)
	dir := filepath.Join(t.TempDir(), "stack")
	downloads := filepath.Join(dir, "downloads")
	// A killed install's partial download and unpacked directory, and a stale download whose SHA-256 is wrong.
	for _, d := range []string{downloads, filepath.Join(dir, ".alpha-123.partial", "bin")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"alpha-1.0.tar.gz.456.part": "half", "beta.zip": "truncated"} {
		if err := os.WriteFile(filepath.Join(downloads, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Install(context.Background(), r.Client(), dir, parts, r.out); err != nil {
		t.Fatal(err)
	}
	if r.count("/beta.zip") != 1 {
		t.Errorf("beta requests %d; want the wrong download fetched again", r.count("/beta.zip"))
	}
	assertOnly(t, dir, ".install.lock", "alpha-1.0", "beta-2.0", "downloads")
	assertOnly(t, downloads)
}

func TestStackInstallCancelled(t *testing.T) {
	alpha, beta := goodArchives(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := newReleases(t, map[string][]byte{})
	parts := testParts(r, alpha, beta)
	release := make(chan struct{})
	defer close(release)
	r.mu.Lock()
	r.handlers["/beta.zip"] = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(beta[:10])
		w.(http.Flusher).Flush()
		cancel() // ember up interrupted halfway through a download
		<-release
	}
	r.mu.Unlock()
	dir := filepath.Join(t.TempDir(), "stack")
	if err := Install(ctx, r.Client(), dir, parts, r.out); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	assertOnly(t, dir, ".install.lock", "downloads")
	assertOnly(t, filepath.Join(dir, "downloads"), "alpha-1.0.tar.gz")
}

func TestStackInstallWaitsForAnother(t *testing.T) {
	r := newReleases(t, map[string][]byte{})
	alpha, beta := goodArchives(t)
	parts := testParts(r, alpha, beta)
	dir := filepath.Join(t.TempDir(), "stack")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockInstall(context.Background(), filepath.Join(dir, ".install.lock"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	waiting := &lockedBuffer{}
	go func() { done <- Install(context.Background(), r.Client(), dir, parts, waiting) }()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(waiting.String(), "Waiting for another ember up") {
		if time.Now().After(deadline) {
			t.Fatalf("output %q, want the wait announced", waiting.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := r.count("/alpha-1.0.tar.gz"); n != 0 {
		t.Fatalf("downloaded %d times while another install held the lock", n)
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	assertOnly(t, dir, ".install.lock", "alpha-1.0", "beta-2.0", "downloads")

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	unlock, err = lockInstall(context.Background(), filepath.Join(dir, ".install.lock"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := Install(ctx, r.Client(), dir, parts, io.Discard); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the wait to end with ctx", err)
	}
}

// cancelAfter is a context that reports itself cancelled from its n-th Err call on, so a test can cancel in the
// middle of copying one archive member.
type cancelAfter struct {
	context.Context
	mu sync.Mutex
	n  int
}

func (c *cancelAfter) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n--; c.n <= 0 {
		return context.Canceled
	}
	return nil
}

func TestStackUnpackCancelled(t *testing.T) {
	big := strings.Repeat("loki program ", 1<<16) // copied in many reads
	file := filepath.Join(t.TempDir(), "loki.zip")
	if err := os.WriteFile(file, zipped(t, entry{name: "loki-os-arch", body: big, mode: 0o755}), 0o600); err != nil {
		t.Fatal(err)
	}
	p := Part{Component: Component{Name: "loki", Title: "Loki", Version: "1"},
		Archive: Archive{URL: "https://example.com/loki.zip", Exe: "loki-os-arch"}}
	probe := &cancelAfter{Context: context.Background(), n: 1 << 20}
	if err := unpack(probe, file, p, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	checks := 1<<20 - probe.n
	if checks < 10 {
		t.Fatalf("an unpack checked the context %d times; want one per read", checks)
	}
	// Cancelled while copying the member, and cancelled only at the last check, after every entry is written.
	for _, n := range []int{3, checks} {
		dir := t.TempDir()
		err := unpack(&cancelAfter{Context: context.Background(), n: n}, file, p, dir)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel at check %d of %d: err = %v, want context.Canceled", n, checks, err)
		}
		assertOnly(t, dir)
	}
}

func TestStackInstallPatternInPath(t *testing.T) {
	r := newReleases(t, map[string][]byte{})
	alpha, beta := goodArchives(t)
	parts := testParts(r, alpha, beta)
	base := t.TempDir()
	// "ember[dev]" as a glob matches "emberd": a leftover there belongs to another install and stays.
	sibling := filepath.Join(base, "emberd", "stack", ".alpha-1.partial")
	if err := os.MkdirAll(sibling, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "ember[dev]", "stack")
	if err := Install(context.Background(), r.Client(), dir, parts, r.out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sibling); err != nil {
		t.Errorf("removed another directory's leftover: %v", err)
	}
	assertOnly(t, dir, ".install.lock", "alpha-1.0", "beta-2.0", "downloads")
}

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
	if err := os.WriteFile(filepath.Join(dir, "alpha-0.9"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	kept := []string{".install.lock", "alpha-0.9", "alpha-1.1", "alpha-notes", "beta-2.0", "downloads", "gamma-1.0",
		"running.lock"}
	outside := filepath.Join(base, "outside")
	if runtime.GOOS != "windows" { // a symlink needs a privilege there
		if err := os.Mkdir(outside, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "alpha-0.8")); err != nil {
			t.Fatal(err)
		}
		kept = append(kept[:1], append([]string{"alpha-0.8"}, kept[1:]...)...)
	}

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

// assertOnly fails unless dir holds exactly these names.
func assertOnly(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s holds %v, want %v", dir, got, want)
	}
}
