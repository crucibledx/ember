package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"time"

	"github.com/spf13/cobra"

	"github.com/crucibledx/ember/internal/daemon"
	"github.com/crucibledx/ember/internal/doctor"
	"github.com/crucibledx/ember/internal/setup"
)

func newDoctorCommand(sys System) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check that Ember and every harness are set up and working",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDoctor(cmd.Context(), cmd.OutOrStdout(), sys, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, `print {"checks":[{"id","status","message","fix"}]}`)
	return cmd
}

func runDoctor(ctx context.Context, out io.Writer, sys System, asJSON bool) error {
	home, emberHome, err := sys.homes()
	if err != nil {
		return err
	}
	req := doctor.Request{EmberHome: emberHome, Env: sys.harnessEnv(home), Adapters: sys.Adapters(), LookupEnv: sys.LookupEnv}
	checks := doctor.Run(ctx, req, sys.Files, doctorNetwork{sys: sys})
	if asJSON {
		err = json.NewEncoder(out).Encode(struct {
			Checks []doctor.Check `json:"checks"`
		}{checks})
	} else {
		p := printer{w: out}
		for _, c := range checks {
			if c.Fix == "" {
				p.line("%-4s %s: %s", c.Status, c.ID, c.Message)
			} else {
				p.line("%-4s %s: %s. Fix: %s", c.Status, c.ID, c.Message, c.Fix)
			}
		}
		err = p.err
	}
	if err != nil {
		return err
	}
	if n := doctor.Failed(checks); n > 0 {
		return fmt.Errorf("doctor found %d failing checks", n)
	}
	return nil
}

// doctorNetwork is doctor.Network on the real network, through System.
type doctorNetwork struct {
	sys System
}

func (n doctorNetwork) Status(ctx context.Context, addr string) (doctor.Agent, error) {
	st, err := daemon.FetchStatus(ctx, addr)
	if err != nil {
		return doctor.Agent{}, err
	}
	if st.User == "" {
		return doctor.Agent{}, errors.New("the answer names no user, so it is not Ember")
	}
	agent := doctor.Agent{
		Version: st.Version, Mode: st.Mode, User: st.User, PID: st.PID, Mine: st.Mine(),
		HashKeyID: st.HashKeyID, HashKeyMismatch: st.HashKeyMismatch, NativeLastSeen: map[string]time.Time{},
	}
	for _, h := range st.Harnesses {
		if h.NativeLastSeen != nil {
			agent.NativeLastSeen[h.Name] = *h.NativeLastSeen
		}
	}
	for _, d := range st.Dropped {
		agent.Dropped = append(agent.Dropped, doctor.Dropped{Key: d.Key, Count: d.Count})
	}
	return agent, nil
}

func (n doctorNetwork) CheckPort(addr string) error {
	return n.sys.CheckPort(addr, setup.PortOwner{})
}

func (n doctorNetwork) Reach(ctx context.Context, endpoint, caFile string) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return err
	}
	port := u.Port()
	switch {
	case port != "":
	case u.Scheme == "https":
		port = "443"
	default:
		port = "80"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := n.sys.Dial(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }() // only probing
	if u.Scheme != "https" {
		return nil
	}
	cfg := &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := n.sys.Files.ReadFile(caFile)
		if err != nil {
			return fmt.Errorf("export.tls.ca_file: %w", err)
		}
		cfg.RootCAs = x509.NewCertPool()
		if !cfg.RootCAs.AppendCertsFromPEM(pem) {
			return fmt.Errorf("export.tls.ca_file %s holds no PEM certificate", caFile)
		}
	}
	return tls.Client(conn, cfg).HandshakeContext(ctx)
}
