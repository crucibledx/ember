package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"testing"

	"github.com/crucibledx/ember/internal/daemon"
)

func TestUpDownPIDFile(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("up and down refuse a live pid that /status does not confirm", func(t *testing.T) {
		pid, exited := foreign(t)
		for name, addr := range map[string]string{
			"no answer in time": hangingAddr(t),
			"another pid":       statusServer(t, pid+1, me.Username),
			"another user":      statusServer(t, pid, me.Username+"-other"),
		} {
			sys, emberHome, _ := upHome(t, "serve")
			paths := daemon.PathsIn(emberHome)
			content := fmt.Sprintf("%d\n%s\n", pid, addr)
			writeOldPIDFile(t, paths.PID, content)
			res := runEmber(sys, "down")
			if res.code != 1 || !strings.Contains(res.stderr, fmt.Sprintf("pid %d from %s does not answer as your Ember", pid, paths.PID)) ||
				!strings.Contains(res.stderr, "not stopping it") {
				t.Errorf("%s: down: exit %d, want 1 refusing\n%s", name, res.code, res.stderr)
			}
			res = runEmber(sys, "up")
			if res.code != 1 || !strings.Contains(res.stderr, fmt.Sprintf("%s names pid %d, which is running but does not answer as your Ember", paths.PID, pid)) {
				t.Errorf("%s: up: exit %d, want 1 naming the pid\n%s", name, res.code, res.stderr)
			}
			if exited() {
				t.Fatalf("%s: a process ember up did not start was stopped", name)
			}
			if got := readFile(t, paths.PID); got != content {
				t.Errorf("%s: pid file changed to %q", name, got)
			}
			noFile(t, paths.Log, name+": up started a run")
			if err := os.Remove(paths.PID); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("a pid file whose process exited is removed by down and replaced by up", func(t *testing.T) {
		sys, emberHome, _ := upHome(t, "serve")
		gone := exec.Command(os.Args[0])
		gone.Env = append(os.Environ(), fakeRunEnv+"=fail")
		_ = gone.Run() // exits 1 by design
		pidFile := daemon.PathsIn(emberHome).PID
		stale := fmt.Sprintf("%d\n%s\n", gone.Process.Pid, freeAddr(t))
		writeFile(t, pidFile, stale)
		want := fmt.Sprintf("Ember is not running; removed the pid file of pid %d, which had exited.\n", gone.Process.Pid)
		if res := runEmber(sys, "down"); res.code != 0 || res.stdout != want {
			t.Errorf("down: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		writeFile(t, pidFile, stale)
		if res := runEmber(sys, "up"); res.code != 0 || !strings.Contains(res.stdout, "Ember is running") {
			t.Errorf("up over a stale pid file: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		if res := runEmber(sys, "down"); res.code != 0 {
			t.Errorf("down: exit %d\n%s", res.code, res.stderr)
		}
		writeFile(t, pidFile, "garbage")
		if res := runEmber(sys, "down"); res.code != 1 || !strings.Contains(res.stderr, "is not a pid file from ember up") {
			t.Errorf("down with a malformed pid file: exit %d\n%s", res.code, res.stderr)
		}
	})

	t.Run("a pid file whose status address refuses is stale, and removed without signalling its pid", func(t *testing.T) {
		pid, exited := foreign(t)
		sys, emberHome, _ := upHome(t, "serve")
		pidFile := daemon.PathsIn(emberHome).PID
		refused := freeAddr(t)
		writeOldPIDFile(t, pidFile, fmt.Sprintf("%d\n%s\n", pid, refused))
		want := fmt.Sprintf("Ember is not running: nothing answers on http://%s/status, so removed the stale pid file of pid %d.\n", refused, pid)
		if res := runEmber(sys, "down"); res.code != 0 || res.stdout != want {
			t.Errorf("down: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		noFile(t, pidFile, "down kept a stale pid file")
		writeOldPIDFile(t, pidFile, fmt.Sprintf("%d\n%s\n", pid, refused))
		res := runEmber(sys, "up")
		started, _ := pidInFile(emberHome)
		if res.code != 0 || started == pid || !strings.Contains(res.stdout, fmt.Sprintf("Ember is running (pid %d)", started)) {
			t.Errorf("up over a stale pid file: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		if exited() {
			t.Fatal("the pid of a stale pid file was stopped")
		}
		if res := runEmber(sys, "down"); res.code != 0 || res.stdout != fmt.Sprintf("Stopped Ember (pid %d).\n", started) {
			t.Errorf("down: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
	})

	t.Run("a fresh pid file that nothing answers for is an up still starting", func(t *testing.T) {
		pid, exited := foreign(t)
		sys, emberHome, _ := upHome(t, "serve")
		pidFile := daemon.PathsIn(emberHome).PID
		for name, content := range map[string]string{"filled": fmt.Sprintf("%d\n%s\n", pid, freeAddr(t)), "empty": ""} {
			writeFile(t, pidFile, content)
			if res := runEmber(sys, "up"); res.code != 1 || !strings.Contains(res.stderr, "still starting Ember; run ember up again") {
				t.Errorf("%s: up: exit %d\n%s%s", name, res.code, res.stdout, res.stderr)
			}
			if res := runEmber(sys, "down"); res.code != 1 || !strings.Contains(res.stderr, "still starting Ember; run ember down again") {
				t.Errorf("%s: down: exit %d\n%s%s", name, res.code, res.stdout, res.stderr)
			}
			if got := readFile(t, pidFile); got != content {
				t.Errorf("%s: pid file changed to %q", name, got)
			}
		}
		if exited() {
			t.Fatal("a process ember up did not start was stopped")
		}
		noFile(t, daemon.PathsIn(emberHome).Log, "up started a run")
		writeOldPIDFile(t, pidFile, "")
		if res := runEmber(sys, "down"); res.code != 0 || res.stdout != "Ember is not running.\n" {
			t.Errorf("down over an old empty pid file: exit %d\n%s%s", res.code, res.stdout, res.stderr)
		}
		noFile(t, pidFile, "down kept an old empty pid file")
	})
}

func TestUpFindsWhatHoldsTheStatusAddress(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	notEmber := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(notEmber.Close)
	tests := []struct {
		name, status string
		code         int
		want         string
	}{
		{name: "this user's Ember is left running", status: statusServer(t, 4242, me.Username), want: "Ember is already running (pid 4242).\n"},
		{
			name: "another user's Ember fails", status: statusServer(t, 4242, me.Username+"-other"), code: 1,
			want: fmt.Sprintf(`the Ember of user %q (pid 4242) already answers on http://`, me.Username+"-other"),
		},
		{name: "something else fails", status: strings.TrimPrefix(notEmber.URL, "http://"), code: 1, want: "something that is not Ember holds"},
		{name: "an address that never answers fails", status: hangingAddr(t), code: 1, want: "something that is not Ember holds"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sys, emberHome, _ := upHome(t, "serve")
			writeUpConfig(t, emberHome, tc.status)
			res := runEmber(sys, "up")
			if res.code != tc.code || !strings.Contains(res.stdout+res.stderr, tc.want) {
				t.Errorf("up: exit %d, want %d with %q\n%s%s", res.code, tc.code, tc.want, res.stdout, res.stderr)
			}
			paths := daemon.PathsIn(emberHome)
			noFile(t, paths.PID, "up wrote a pid file for an Ember it did not start")
			noFile(t, paths.Log, "up started a run")
		})
	}
}
