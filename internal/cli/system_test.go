package cli

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckPort(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	status := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"user": current.Username})
	}))
	defer status.Close()
	ownStatus := strings.TrimPrefix(status.URL, "http://")
	addr := held.Addr().String()

	if err := checkPort(addr, ""); err == nil || !strings.Contains(err.Error(), "in use by another process") {
		t.Errorf("held port without a status address: %v", err)
	}
	if err := checkPort(addr, ownStatus); err != nil {
		t.Errorf("held port with this user's Ember answering: %v", err)
	}
	if err := checkPort("256.0.0.1:1", ownStatus); err == nil || !strings.Contains(err.Error(), "cannot listen") {
		t.Errorf("an invalid address passed because this user's Ember answers: %v", err)
	}
}

func TestWriteFileKeepsEveryLinkOfADanglingChain(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "secrets", "export.env")
	middle := filepath.Join(dir, "dotfiles", "export.env")
	link := filepath.Join(dir, "home", "export.env")
	for _, d := range []string{filepath.Dir(middle), filepath.Dir(link)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, middle); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(middle, link); err != nil {
		t.Fatal(err)
	}
	if err := (osFiles{}).WriteFile(link, []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, middle} {
		if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s is no longer a symlink (err %v)", path, err)
		}
	}
	if got := readFile(t, target); got != "A=1\n" {
		t.Errorf("target = %q", got)
	}

	loop := filepath.Join(dir, "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	if err := (osFiles{}).WriteFile(loop, nil, 0o600); err == nil || !strings.Contains(err.Error(), "symlinks") {
		t.Errorf("a symlink loop: %v", err)
	}
}
