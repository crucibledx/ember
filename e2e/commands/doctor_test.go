//go:build e2e

package commands_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorWithoutConfig(t *testing.T) {
	home := t.TempDir()
	res := ember.Run(t, home, "doctor")
	if res.ExitCode != 1 || !strings.Contains(res.Stdout, "fail config: ") ||
		!strings.Contains(res.Stdout, "config.yaml does not exist. Fix: run ember setup") {
		t.Errorf("doctor: exit %d, want 1 naming the missing config\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
}

func TestDoctorJSONWithEmberAnswering(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	// This user's Ember, as the status endpoint reports it.
	status := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"version": "test", "mode": "agent", "pid": 1, "user": me.Username,
			"uptime_s": 5, "harnesses": []any{}, "dropped": []any{}})
	}))
	t.Cleanup(status.Close)
	export := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(export.Close)
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".ember"), 0o700); err != nil {
		t.Fatal(err)
	}
	ports := freePorts(t, 2)
	writeTestFile(t, filepath.Join(home, ".ember", "config.yaml"), fmt.Sprintf(
		"listen: {grpc: 127.0.0.1:%d, http: 127.0.0.1:%d, status: %s}\nexport: {endpoint: %s}\nprivacy: {human_identity: off}\n",
		ports[0], ports[1], strings.TrimPrefix(status.URL, "http://"), export.URL))

	// An empty PATH: no harness binary on this machine is detected or run.
	res := ember.RunEnv(t, home, []string{"PATH=" + t.TempDir()}, "doctor", "--json")
	var out struct {
		Checks []struct{ ID, Status, Message, Fix string }
	}
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil || res.ExitCode != 0 {
		t.Fatalf("doctor --json: exit %d, decode error %v\n%s%s", res.ExitCode, err, res.Stdout, res.Stderr)
	}
	ids := map[string]string{}
	for _, c := range out.Checks {
		ids[c.ID] = c.Status + " " + c.Message
	}
	for _, id := range []string{"config", "agent", "listen.grpc", "listen.http", "listen.status", "export", "hash_key"} {
		if !strings.HasPrefix(ids[id], "ok ") {
			t.Errorf("check %s = %q, want ok", id, ids[id])
		}
	}
	if want := "ok " + strings.TrimPrefix(status.URL, "http://") + " is held by your Ember (pid 1)"; ids["listen.status"] != want {
		t.Errorf("listen.status = %q, want %q", ids["listen.status"], want)
	}
}
