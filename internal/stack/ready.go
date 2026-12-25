package stack

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// check is one program's readiness: an HTTP URL that answers 200 once it is ready, or a TCP address that accepts.
type check struct {
	title, name, url, tcp string
}

func (s Stack) checks() []check {
	return []check{
		{title: "Prometheus", name: "prometheus", url: "http://" + loopback(s.Ports.Prometheus) + "/-/ready"},
		{title: "Loki", name: "loki", url: "http://" + loopback(s.Ports.Loki) + "/ready"},
		{title: "Tempo", name: "tempo", url: "http://" + loopback(s.Ports.Tempo) + "/ready"},
		{title: "Tempo OTLP", name: "tempo", tcp: loopback(s.Ports.TempoOTLP)},
		{title: "Grafana", name: "grafana", url: "http://" + loopback(s.Ports.Grafana) + "/api/health"},
	}
}

// Wait returns once every program answers as ready in the same pass, or, when ctx ends first, an error naming those
// that did not in the last complete pass and their logs. Every pass checks every program, since one that answered
// earlier may have exited since. Loki reports ready only some seconds after it starts, and Grafana's first start
// migrates its database, so ctx should allow a minute or more.
func (s Stack) Wait(ctx context.Context, client *http.Client) error {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	var last []check // pending in the last pass that ctx did not cut short
	for {
		var pending []check
		for _, c := range s.checks() {
			if !c.ready(ctx, client) {
				pending = append(pending, c)
			}
		}
		if len(pending) == 0 {
			return nil
		}
		if ctx.Err() == nil || last == nil {
			last = pending
		}
		select {
		case <-ctx.Done():
			var lines []string
			for _, c := range last {
				lines = append(lines, fmt.Sprintf("%s (%s%s; log %s)", c.title, c.url, c.tcp, s.log(c.name)))
			}
			return fmt.Errorf("the local stack is not ready: %s does not answer yet", strings.Join(lines, ", "))
		case <-tick.C:
		}
	}
}

// Listening reports whether anything accepts connections on one of the stack's ports, as a stack that is still
// starting does.
func (s Stack) Listening(ctx context.Context) bool {
	for _, o := range s.Ports.all() {
		if (check{tcp: loopback(o.port)}).ready(ctx, nil) {
			return true
		}
	}
	return false
}

func (c check) ready(ctx context.Context, client *http.Client) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if c.tcp != "" {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", c.tcp)
		if err == nil {
			_ = conn.Close() // only probing
		}
		return err == nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close() // only the status matters
	return resp.StatusCode == http.StatusOK
}
