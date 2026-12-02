package config

import (
	"strings"
	"testing"
)

func TestStatusAddr(t *testing.T) {
	env := lookupOf(map[string]string{
		"EMBER_STATUS": "127.0.0.1:5000", "EMBER_ANY": "0.0.0.0:5001",
		"EMBER_SECRET_HOST": "Bearer s3cret:4319", "EMBER_SECRET_PORT": "127.0.0.1:s3cret",
	})
	tests := []struct{ status, want, err string }{
		{status: "127.0.0.1:4319", want: "127.0.0.1:4319"},
		{status: "localhost:4319", want: "localhost:4319"},
		{status: "[::1]:4319", want: "[::1]:4319"},
		{status: ":4319", want: "127.0.0.1:4319"},
		{status: "0.0.0.0:4319", want: "127.0.0.1:4319"},
		{status: "[::]:4319", want: "[::1]:4319"},
		{status: "${env:EMBER_STATUS}", want: "127.0.0.1:5000"},
		{status: "${env:EMBER_ANY}", want: "127.0.0.1:5001"},
		{status: "${env:EMBER_UNSET:-:5002}", want: "127.0.0.1:5002"},
		{status: "${env:EMBER_UNSET}", err: "listen.status: ${env:EMBER_UNSET} is not set"},
		{status: "4319", err: `listen.status: "4319" is not host:port (missing port)`},
		{status: "${env:EMBER_SECRET_HOST}", err: `listen.status: "${env:EMBER_SECRET_HOST}" (expanded) is not host:port (bad host)`},
		{status: "${env:EMBER_SECRET_PORT}", err: `listen.status: "${env:EMBER_SECRET_PORT}" (expanded) is not host:port (bad port)`},
	}
	for _, tc := range tests {
		cfg := Default()
		cfg.Listen.Status = tc.status
		got, err := StatusAddr(cfg, env)
		switch {
		case err != nil && strings.Contains(err.Error(), "s3cret"):
			t.Errorf("StatusAddr(%q) error shows the expanded secret: %v", tc.status, err)
		case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
			t.Errorf("StatusAddr(%q) error = %v, want %q", tc.status, err, tc.err)
		case tc.err == "" && (err != nil || got != tc.want):
			t.Errorf("StatusAddr(%q) = %q, %v; want %q", tc.status, got, err, tc.want)
		}
	}
}
