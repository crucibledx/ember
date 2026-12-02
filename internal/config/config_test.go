package config

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestDecodeKeepsDefaultsAndReferences(t *testing.T) {
	in := "listen: {http: 127.0.0.1:5318}\nexport:\n  endpoint: https://otlp.example.com\n" +
		"  headers: {Authorization: '${env:EMBER_EXPORT_AUTH}'}\n  traces: {headers: {}}\nsessions: {lookback: 24h}\n"
	cfg, err := Decode(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen.HTTP != "127.0.0.1:5318" || cfg.Listen.GRPC != "127.0.0.1:4317" {
		t.Errorf("listen = %+v, want http overridden and grpc default", cfg.Listen)
	}
	if got := cfg.Export.Headers["Authorization"]; got != "${env:EMBER_EXPORT_AUTH}" {
		t.Errorf("header = %q, want the unexpanded reference", got)
	}
	if cfg.Export.Traces.Headers == nil || len(*cfg.Export.Traces.Headers) != 0 || cfg.Export.Logs.Headers != nil {
		t.Errorf("signal headers: traces %v logs %v, want present-empty and absent", cfg.Export.Traces.Headers, cfg.Export.Logs.Headers)
	}
	if cfg.Sessions.Lookback != 24*time.Hour || cfg.Sessions.Poll != 5*time.Second {
		t.Errorf("sessions = %+v", cfg.Sessions)
	}
}

func TestDecodeRejectsUnknownKey(t *testing.T) {
	_, err := Decode(strings.NewReader("exprot: {}\n"))
	if err == nil || !strings.Contains(err.Error(), "exprot") {
		t.Errorf("err = %v, want one naming exprot", err)
	}
}

func TestEncodeRoundTrips(t *testing.T) {
	cfg := Default()
	cfg.Export.Endpoint = "https://otlp.example.com"
	empty := map[string]string{}
	cfg.Export.Metrics.Headers = &empty
	first, err := Encode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(bytes.NewReader(first))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Encode(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Errorf("round trip changed the config:\n%s\n---\n%s", first, second)
	}
	if !strings.Contains(string(first), "lookback: 168h0m0s") {
		t.Errorf("durations are not written as strings:\n%s", first)
	}
}
