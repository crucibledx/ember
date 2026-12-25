package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newServer(t *testing.T, files map[string]string) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	for name, contents := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	server := httptest.NewServer(newHandler(root))
	t.Cleanup(server.Close)
	return server
}

// get follows redirects, as curl -L does, and returns the final path, status and body.
func get(t *testing.T, url string) (string, int, string) {
	t.Helper()
	res, err := http.Get(url) //nolint:gosec,noctx // a test of the local server under test
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.Request.URL.Path, res.StatusCode, string(body)
}

func TestHandler(t *testing.T) {
	server := newServer(t, map[string]string{
		"latest":                               "1.2.3\n",
		"1.2.3/checksums.txt":                  "sums\n",
		"1.2.3/ember_1.2.3_linux_amd64.tar.gz": "archive",
	})
	tests := []struct {
		path, wantPath, wantBody string
		wantStatus               int
	}{
		{"/latest", "/tag/v1.2.3", "ok\n", http.StatusOK},
		{"/download/v1.2.3/checksums.txt", "/download/v1.2.3/checksums.txt", "sums\n", http.StatusOK},
		{"/download/v1.2.3/ember_1.2.3_linux_amd64.tar.gz", "/download/v1.2.3/ember_1.2.3_linux_amd64.tar.gz", "archive", http.StatusOK},
		{"/download/v1.2.3/missing", "/download/v1.2.3/missing", "", http.StatusNotFound},
		{"/download/1.2.3/checksums.txt", "/download/1.2.3/checksums.txt", "", http.StatusNotFound},
		{"/download/v1.2.4/checksums.txt", "/download/v1.2.4/checksums.txt", "", http.StatusNotFound},
		{"/download/v1.2.3/..%2f..%2fgo.mod", "/download/v1.2.3/../../go.mod", "", http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			path, status, body := get(t, server.URL+tt.path)
			if path != tt.wantPath || status != tt.wantStatus {
				t.Errorf("got %s %d, want %s %d", path, status, tt.wantPath, tt.wantStatus)
			}
			if tt.wantStatus == http.StatusOK && body != tt.wantBody {
				t.Errorf("body %q, want %q", body, tt.wantBody)
			}
		})
	}
}

func TestScriptIsText(t *testing.T) {
	server := newServer(t, map[string]string{"script/install.ps1": "& { }\n"})
	res, err := http.Get(server.URL + "/download/vscript/install.ps1") //nolint:gosec,noctx // a test of the local server under test
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if got := res.Header.Get("Content-Type"); res.StatusCode != http.StatusOK || got != "text/plain; charset=utf-8" {
		t.Errorf("got %d %q, want 200 text/plain; charset=utf-8", res.StatusCode, got)
	}
}

func TestFailOnce(t *testing.T) {
	server := newServer(t, map[string]string{
		"latest":                        "1.2.3\n",
		"latest.fail-once":              "",
		"1.2.3/checksums.txt":           "sums\n",
		"1.2.3/checksums.txt.fail-once": "",
	})
	for _, tt := range []struct{ path, wantPath, wantBody string }{
		{"/latest", "/tag/v1.2.3", "ok\n"},
		{"/download/v1.2.3/checksums.txt", "/download/v1.2.3/checksums.txt", "sums\n"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			if path, status, _ := get(t, server.URL+tt.path); path != tt.path || status != http.StatusServiceUnavailable {
				t.Errorf("first request: got %s %d, want %s 503", path, status, tt.path)
			}
			for range 2 {
				if path, status, body := get(t, server.URL+tt.path); path != tt.wantPath || status != http.StatusOK || body != tt.wantBody {
					t.Errorf("next request: got %s %d %q, want %s 200 %q", path, status, body, tt.wantPath, tt.wantBody)
				}
			}
		})
	}
}

// Before the first published release GitHub redirects /latest to the releases page.
func TestLatestWithoutRelease(t *testing.T) {
	server := newServer(t, nil)
	path, status, _ := get(t, server.URL+"/latest")
	if path != "/" || status != http.StatusOK {
		t.Errorf("got %s %d, want / 200", path, status)
	}
}

func TestRunUsage(t *testing.T) {
	var stderr strings.Builder
	if code := run([]string{"-dir", t.TempDir()}, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage") {
		t.Errorf("exit %d, stderr %q; want 2 with usage", code, stderr.String())
	}
}
