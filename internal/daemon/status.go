package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/user"
	"time"
)

// Status is the part of the `ember` extension's GET /status answer that up, down, setup and doctor read.
type Status struct {
	Version string `json:"version"`
	Mode    string `json:"mode"`
	PID     int    `json:"pid"`
	User    string `json:"user"`
	// Uptime is nil when the answer has no uptime_s.
	Uptime          *int64 `json:"uptime_s"`
	HashKeyID       string `json:"hash_key_id"`
	HashKeyMismatch uint64 `json:"hash_key_mismatch"`
	Harnesses       []struct {
		Name           string     `json:"name"`
		NativeLastSeen *time.Time `json:"native_last_seen"`
	} `json:"harnesses"`
	Dropped []struct {
		Key   string `json:"key"`
		Count uint64 `json:"count"`
	} `json:"dropped"`
}

// Mine reports whether the Ember that answered runs as the current user.
func (s Status) Mine() bool {
	current, err := user.Current()
	return err == nil && s.User != "" && s.User == current.Username
}

// FetchStatus asks the Ember status endpoint at addr (host:port) for its status, waiting at most a second.
func FetchStatus(ctx context.Context, addr string) (Status, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/status", nil)
	if err != nil {
		return Status{}, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Status{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Status{}, fmt.Errorf("GET http://%s/status: %s", addr, resp.Status)
	}
	var st Status
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st); err != nil {
		return Status{}, fmt.Errorf("GET http://%s/status: %w", addr, err)
	}
	return st, nil
}

// probe is FetchStatus after a plain connect with a longer timeout, so a refused connection shows as refused: Windows
// retries a connection to a closed loopback port for about a second per address before refusing it, as long as
// FetchStatus waits for the whole answer.
func probe(ctx context.Context, addr string) (Status, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", addr)
	if err != nil {
		return Status{}, err
	}
	_ = conn.Close() // only probing
	return FetchStatus(ctx, addr)
}
