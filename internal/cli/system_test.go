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
	"time"

	"github.com/crucibledx/ember/internal/doctor"
	"github.com/crucibledx/ember/internal/doctor/doctortest"
	"github.com/crucibledx/ember/internal/setup"
)

func TestOSFilesContract(t *testing.T) {
	doctortest.RunFiles(t, func(t *testing.T) (doctor.Files, string, func(string, string) error) {
		return osFiles{}, t.TempDir(), os.Symlink
	})
}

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
	statusServer := func(reply map[string]any) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(reply)
		}))
		t.Cleanup(server.Close)
		return strings.TrimPrefix(server.URL, "http://")
	}
	ownStatus := statusServer(map[string]any{"user": current.Username, "uptime_s": 60})
	addr := held.Addr().String()
	appliedBefore := setup.PortOwner{StatusAddr: ownStatus, Since: time.Now().Add(-time.Hour)}

	if err := checkPort(addr, setup.PortOwner{}); err == nil || !strings.Contains(err.Error(), "in use by another process") {
		t.Errorf("held port without an owner: %v", err)
	}
	if err := checkPort(addr, appliedBefore); err != nil {
		t.Errorf("held port, this user's Ember started after setup applied it: %v", err)
	}
	appliedLater := setup.PortOwner{StatusAddr: ownStatus, Since: time.Now().Add(-time.Second)}
	if err := checkPort(addr, appliedLater); err == nil || !strings.Contains(err.Error(), "started before setup applied this address") {
		t.Errorf("held port, this user's Ember started before setup applied it: %v", err)
	}
	if err := checkPort("256.0.0.1:1", appliedBefore); err == nil || !strings.Contains(err.Error(), "cannot listen") {
		t.Errorf("an invalid address passed because this user's Ember answers: %v", err)
	}
	noUptime := setup.PortOwner{StatusAddr: statusServer(map[string]any{"user": current.Username}), Since: appliedBefore.Since}
	if err := checkPort(addr, noUptime); err == nil || !strings.Contains(err.Error(), "in use by another process") {
		t.Errorf("held port, a status reply without uptime_s: %v", err)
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
