package stack

import (
	"fmt"
	"path/filepath"
)

// Ports are where the stack listens, all on 127.0.0.1. The first five are spec 0001 §14's, which setup's export
// endpoints and doctor name; the rest are the programs' internal ports.
type Ports struct {
	Grafana, Prometheus, Loki, Tempo, TempoOTLP int
	LokiGRPC, TempoGRPC, TempoMemberlist        int
}

// DefaultPorts are the stack's fixed ports.
func DefaultPorts() Ports {
	return Ports{Grafana: 13000, Prometheus: 19090, Loki: 13100, Tempo: 13200, TempoOTLP: 14317,
		LokiGRPC: 19095, TempoGRPC: 19096, TempoMemberlist: 17947}
}

// owner names a port and the program that listens on it.
type owner struct {
	port  int
	title string
}

func (p Ports) all() []owner {
	return []owner{{p.Grafana, "Grafana"}, {p.Prometheus, "Prometheus"}, {p.Loki, "Loki"}, {p.LokiGRPC, "Loki"},
		{p.Tempo, "Tempo"}, {p.TempoOTLP, "Tempo"}, {p.TempoGRPC, "Tempo"}, {p.TempoMemberlist, "Tempo"}}
}

func loopback(port int) string {
	return fmt.Sprintf("127.0.0.1:%d", port)
}

// Stack is the local stack of one EMBER_HOME.
type Stack struct {
	// Dir is EMBER_HOME/stack: the unpacked parts, conf/ (rendered on every start) and data/.
	Dir string
	// LogDir gets one log per program, stack-<name>.log.
	LogDir string
	Parts  []Part
	Ports  Ports
}

// GrafanaURL is where the stack's dashboards are.
func (s Stack) GrafanaURL() string {
	return "http://" + loopback(s.Ports.Grafana)
}

func (s Stack) conf(elem ...string) string {
	return filepath.Join(append([]string{s.Dir, "conf"}, elem...)...)
}

func (s Stack) data(elem ...string) string {
	return filepath.Join(append([]string{s.Dir, "data"}, elem...)...)
}

func (s Stack) log(name string) string {
	return filepath.Join(s.LogDir, "stack-"+name+".log")
}

// Missing returns the titles of the parts that are not unpacked yet.
func (s Stack) Missing() ([]string, error) {
	missing, err := missingParts(s.Dir, s.Parts)
	titles := make([]string, len(missing))
	for i, p := range missing {
		titles[i] = p.Title
	}
	return titles, err
}
