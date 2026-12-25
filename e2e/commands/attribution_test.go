//go:build e2e

package commands_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRunAttributesTheHumanFromTheLedger runs a Droid session that a ledger line says a Slack user started: its
// segment spans carry that user as ember.human.started_by, with the ledger found through ~ in config.yaml.
func TestRunAttributesTheHumanFromTheLedger(t *testing.T) {
	endpoint := &spanAttrEndpoint{key: "ember.human.started_by"}
	backend := newBackend(t, endpoint)
	home, env := setupHome(t, "127.0.0.1:0")
	writeTestFile(t, filepath.Join(home, ".ember", "config.yaml"), "listen: {grpc: 127.0.0.1:0, http: 127.0.0.1:0, status: 127.0.0.1:0}\n"+
		"export: {endpoint: "+backend+", compression: none}\nprivacy: {human_identity: plain}\nsessions: {poll: 1s, idle: 1m}\n"+
		"attribution: {files: [{path: ~/ledger.jsonl, format: ledger}], default_human: os:nobody}\n")
	id := "00000000-0000-4000-8000-000000000087"
	session := filepath.Join(home, ".factory", "sessions", "ember", id)
	if err := os.MkdirAll(filepath.Dir(session), 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-10 * time.Minute)
	at := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339) }
	writeTestFile(t, filepath.Join(home, "ledger.jsonl"), "not json\n"+
		fmt.Sprintf(`{"at":%q,"event":"agent","user":"U87","agent":%q}`+"\n", at(0), id))
	writeTestFile(t, session+".settings.json", `{"model":"model-1"}`)
	writeTestFile(t, session+".jsonl", fmt.Sprintf(`{"type":"session_start","id":%q}`+"\n", id)+
		fmt.Sprintf(`{"type":"message","id":"m0","timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":"go"}]}}`+"\n", at(0))+
		fmt.Sprintf(`{"type":"message","id":"m1","timestamp":%q,"message":{"role":"assistant","modelId":"model-1","content":[{"type":"text","text":"done"}]}}`+"\n", at(time.Minute))+
		`{"type":"agent_turn_outcome","turnId":"turn-1","reason":"completed","resultKind":"text"}`+"\n")

	run := ember.StartEnv(t, home, env, "run")
	run.WaitFor(t, "Everything is ready", 30*time.Second)
	for deadline := time.Now().Add(30 * time.Second); len(endpoint.values()) == 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no spans with ember.human.started_by\nstderr: %s", run.Stderr())
		}
	}
	for _, got := range endpoint.values() {
		if got != "slack:U87" {
			t.Errorf("ember.human.started_by %q, want slack:U87 from the ledger", got)
		}
	}
}
