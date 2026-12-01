package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/user"
	"time"
)

// Status is the part of the `ember` extension's GET /status answer that up and down read.
type Status struct {
	Version string `json:"version"`
	Mode    string `json:"mode"`
	PID     int    `json:"pid"`
	User    string `json:"user"`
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
