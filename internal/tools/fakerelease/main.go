// Command fakerelease serves a directory the way GitHub serves a repository's releases page, for install/test.sh and install/test.ps1.
// /latest redirects to /tag/v<version>, with the version read from DIR/latest on each request, or to / when that
// file is missing, as GitHub does before the first published release. /download/v<version>/<file> serves
// DIR/<version>/<file>, a .ps1 file as text/plain, so irm | iex gets a string on every Windows (Go would take its
// type from the Windows registry).
//
// A marker file NAME.fail-once next to DIR/latest or a release file makes the first request for it fail with 503
// Service Unavailable, and removes the marker, so the next request succeeds, as after a brief outage.
//
// Usage: go run ./internal/tools/fakerelease -dir DIR -url-file FILE [-lifetime 10m]
//
// It listens on a free loopback port, writes its base URL to FILE once it accepts connections, and serves until it
// is killed or the lifetime ends, so a test that dies early leaves no server behind for long.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("fakerelease", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", "", "directory with a latest file and one directory per version")
	urlFile := flags.String("url-file", "", "file the base URL is written to")
	lifetime := flags.Duration("lifetime", 10*time.Minute, "how long to serve")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *dir == "" || *urlFile == "" || flags.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "usage: fakerelease -dir DIR -url-file FILE [-lifetime DURATION]")
		return 2
	}
	if err := serve(*dir, *urlFile, *lifetime); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func serve(dir, urlFile string, lifetime time.Duration) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	// Written to a temporary name and renamed, so the test never reads a partial URL.
	temporary := urlFile + ".tmp"
	if err := os.WriteFile(temporary, []byte("http://"+listener.Addr().String()+"\n"), 0o600); err != nil {
		_ = listener.Close()
		return err
	}
	if err := os.Rename(temporary, urlFile); err != nil {
		_ = listener.Close()
		return err
	}
	server := &http.Server{Handler: newHandler(root), ReadHeaderTimeout: 5 * time.Second}
	time.AfterFunc(lifetime, func() { _ = server.Close() })
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func newHandler(root *os.Root) http.Handler {
	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") }
	mux.HandleFunc("GET /{$}", ok)
	mux.HandleFunc("GET /tag/{tag}", ok)
	mux.HandleFunc("GET /latest", func(w http.ResponseWriter, r *http.Request) {
		if failOnce(w, root, "latest") {
			return
		}
		latest, err := root.ReadFile("latest")
		if err != nil {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		http.Redirect(w, r, "/tag/v"+strings.TrimSpace(string(latest)), http.StatusFound)
	})
	mux.HandleFunc("GET /download/{tag}/{file}", func(w http.ResponseWriter, r *http.Request) {
		version, tagged := strings.CutPrefix(r.PathValue("tag"), "v")
		if !tagged {
			http.NotFound(w, r)
			return
		}
		// os.Root keeps every name inside the directory.
		name := filepath.Join(version, r.PathValue("file"))
		if failOnce(w, root, name) {
			return
		}
		file, err := root.Open(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() { _ = file.Close() }()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		if filepath.Ext(info.Name()) == ".ps1" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		http.ServeContent(w, r, info.Name(), info.ModTime(), file)
	})
	return mux
}

// failOnce answers 503 when name has a fail-once marker and removes it. Only one request can remove it, so
// concurrent requests see one failure between them.
func failOnce(w http.ResponseWriter, root *os.Root, name string) bool {
	if root.Remove(name+".fail-once") != nil {
		return false
	}
	http.Error(w, "unavailable for this request", http.StatusServiceUnavailable)
	return true
}
