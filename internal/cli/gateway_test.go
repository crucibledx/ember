package cli

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/crucibledx/ember/internal/freeport"
	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/privacy"
	"github.com/crucibledx/ember/internal/tree"
)

const (
	gatewayToken                       = "gateway-token"
	sharedKey                          = "shared-hash-key"
	orchestrator1, agent1, remoteAgent = "10000000-0000-4000-8000-000000000001", "10000000-0000-4000-8000-000000000011", "10000000-0000-4000-8000-000000000014"
	orchestrator2, earlyAgent          = "10000000-0000-4000-8000-000000000002", "10000000-0000-4000-8000-000000000022"
	orchestrator3, nativeAgent         = "10000000-0000-4000-8000-000000000003", "10000000-0000-4000-8000-000000000033"
	otherKeyAgent                      = "10000000-0000-4000-8000-000000000005"
)

// TestGatewayMerge runs a gateway and two agents, one with orchestrators and one with the agents they spawned, as on
// two machines: each agent knows only its own sessions, and the gateway joins them into one trace (spec 0001 §10).
func TestGatewayMerge(t *testing.T) {
	backend := &otlpBackend{}
	server := httptest.NewServer(backend)
	t.Cleanup(server.Close)
	addrs := freeport.Addrs(t, freeport.CLI, 3)
	gatewayHTTP, gatewayStatus, orchestratorHTTP := addrs[0], addrs[1], addrs[2]
	startEmber(t, t.TempDir(), "mode: gateway\nlisten: {grpc: 127.0.0.1:0, http: "+gatewayHTTP+", status: "+gatewayStatus+"}\n"+
		"export: {endpoint: "+server.URL+", compression: none}\n", "EMBER_GATEWAY_TOKEN="+gatewayToken, "EMBER_HASH_KEY="+sharedKey)

	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	orchestrators, agents := droidSessions{t, t.TempDir(), start}, droidSessions{t, t.TempDir(), start}
	orchestrators.write(orchestrator1, "orchestrator", "w-1", "", droidUserText, droidSpawn("toolu_1"), droidSpawned("toolu_1", agent1, remoteAgent))
	agents.write(earlyAgent, "agent", "w-2", orchestrator2, droidUserText)
	agentConfig := func(listenHTTP string) string {
		return "listen: {grpc: 127.0.0.1:0, http: " + listenHTTP + ", status: 127.0.0.1:0}\n" +
			"export: {endpoint: 'http://" + gatewayHTTP + "', compression: none, headers: {Authorization: '${env:EMBER_EXPORT_AUTH}'}}\n" +
			"sessions: {poll: 1s, idle: 5m, native_grace: 0s}\n"
	}
	agentEnv := []string{"EMBER_EXPORT_AUTH=Bearer " + gatewayToken, "EMBER_HASH_KEY=" + sharedKey}
	adapter := sessionAdapter(t, orchestrators.home)
	startEmber(t, orchestrators.home, agentConfig(orchestratorHTTP), agentEnv...)
	startEmber(t, agents.home, agentConfig("127.0.0.1:0"), agentEnv...)

	t.Run("requests without the token get 401", func(t *testing.T) {
		for _, authorization := range []string{"", "Bearer wrong"} {
			if status := postTraces(t, gatewayHTTP, authorization, ptrace.NewTraces()); status != http.StatusUnauthorized {
				t.Errorf("authorization %q: status %d, want 401", authorization, status)
			}
		}
	})

	t.Run("an agent sent after its spawn span is under it, in the orchestrator's trace", func(t *testing.T) {
		spawn := backend.wait(t, "the spawn span", toolSpanOf("toolu_1"))
		if spawn.spawned != agent1+","+remoteAgent {
			t.Fatalf("spawn span spawned %q, want %s and %s", spawn.spawned, agent1, remoteAgent)
		}
		session := backend.wait(t, "the orchestrator's session span", sessionSpanOf(orchestrator1))
		agents.write(agent1, "agent", "w-1", orchestrator1, droidUserText)
		agent := backend.wait(t, "the agent's session span", sessionSpanOf(agent1))
		trace := tree.TraceID(tree.WorkstreamRootKey("w-1"))
		if session.trace != trace || spawn.trace != trace || agent.trace != trace {
			t.Errorf("traces: orchestrator %s, spawn %s, agent %s; want all %s", session.trace, spawn.trace, agent.trace, trace)
		}
		if agent.parent != spawn.id {
			t.Errorf("agent session span's parent %s, want the spawn span %s", agent.parent, spawn.id)
		}
		want := humanHash(adapter.Name() + ":owner-1")
		for _, span := range []backendSpan{session, agent} {
			if span.startedBy != want || span.active != want {
				t.Errorf("session %s: started by %q, active %q; want the shared key's %q from both agents", span.session, span.startedBy, span.active, want)
			}
			if span.hashKeyID != privacy.KeyID(sharedKey) {
				t.Errorf("session %s arrived with hash key id %q, want the shared key's %q", span.session, span.hashKeyID, privacy.KeyID(sharedKey))
			}
		}
	})

	t.Run("a remote run whose spawn span is in another trace is not re-parented", func(t *testing.T) {
		agents.write(remoteAgent, "agent", "w-4", orchestrator1, droidUserText)
		remote := backend.wait(t, "the remote agent's session span", sessionSpanOf(remoteAgent))
		if trace := tree.TraceID(tree.WorkstreamRootKey("w-4")); remote.trace != trace || remote.parent != tree.SessionSpanID(adapter.Name(), orchestrator1) {
			t.Errorf("remote agent span in trace %s under %s, want its own trace %s under the orchestrator's session span", remote.trace, remote.parent, trace)
		}
	})

	t.Run("an agent sent before its spawn span stays under the orchestrator's session span", func(t *testing.T) {
		backend.wait(t, "the early agent's session span", sessionSpanOf(earlyAgent))
		orchestrators.write(orchestrator2, "orchestrator", "w-2", "", droidUserText, droidSpawn("toolu_2"), droidSpawned("toolu_2", earlyAgent))
		spawn := backend.wait(t, "the later spawn span", toolSpanOf("toolu_2"))
		if spawn.spawned != earlyAgent {
			t.Fatalf("spawn span spawned %q, want %s", spawn.spawned, earlyAgent)
		}
		for _, span := range backend.all(sessionSpanOf(earlyAgent)) {
			if span.parent != tree.SessionSpanID(adapter.Name(), orchestrator2) || span.trace != spawn.trace {
				t.Errorf("early agent span under %s in trace %s, want the orchestrator's session span in trace %s", span.parent, span.trace, spawn.trace)
			}
		}
	})

	t.Run("a native spawn span re-parents the agent when the file tool span is suppressed", func(t *testing.T) {
		orchestrators.write(orchestrator3, "orchestrator", "w-3", "", droidUserText)
		backend.wait(t, "the third orchestrator's session span", sessionSpanOf(orchestrator3))
		// Native data seen before the spawn call is parsed: past native_grace, the file tool span is not emitted.
		if status := postTraces(t, orchestratorHTTP, "", droidNative(adapter, orchestrator3, "", start.Add(30*time.Second))); status != http.StatusOK {
			t.Fatalf("native span to the agent: status %d", status)
		}
		orchestrators.append(orchestrator3, 1, droidSpawn("toolu_3"), droidSpawned("toolu_3", nativeAgent))
		// Until the agent has parsed the spawn call, the native span arrives without the spawned agent: resend it.
		spawned := func(s backendSpan) bool { return s.call == "toolu_3" && s.spawned == nativeAgent }
		for deadline := time.Now().Add(30 * time.Second); len(backend.all(spawned)) == 0; time.Sleep(500 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the native spawn span never named the spawned agent; got %+v", backend.all(toolSpanOf("toolu_3")))
			}
			if status := postTraces(t, orchestratorHTTP, "", droidNative(adapter, orchestrator3, "toolu_3", start.Add(time.Minute))); status != http.StatusOK {
				t.Fatalf("native spawn span to the agent: status %d", status)
			}
		}
		spawn := backend.wait(t, "the native spawn span", spawned)
		if want := humanHash("owner-1"); spawn.userID != want {
			t.Errorf("native user.id %q, want the agent's hash %q unchanged", spawn.userID, want)
		}
		agents.write(nativeAgent, "agent", "w-3", orchestrator3, droidUserText)
		agent := backend.wait(t, "the natively spawned agent's session span", sessionSpanOf(nativeAgent))
		if agent.parent != spawn.id || agent.trace != spawn.trace {
			t.Errorf("agent span under %s in trace %s, want the native spawn span %s in trace %s", agent.parent, agent.trace, spawn.id, spawn.trace)
		}
		for _, span := range backend.all(toolSpanOf("toolu_3")) {
			if span.service != adapter.Mapping().Resource["service.name"][0] || span.id != spawn.id {
				t.Errorf("spawn call exported as %+v, want only the native span", span)
			}
		}
	})

	t.Run("an agent with a different key is counted in hash_key_mismatch", func(t *testing.T) {
		if got := hashKeyMismatch(t, gatewayStatus); got != 0 {
			t.Fatalf("hash_key_mismatch = %d with every agent on the shared key", got)
		}
		other := droidSessions{t, t.TempDir(), start}
		other.write(otherKeyAgent, "orchestrator", "w-5", "", droidUserText)
		startEmber(t, other.home, agentConfig("127.0.0.1:0"), "EMBER_EXPORT_AUTH=Bearer "+gatewayToken, "EMBER_HASH_KEY=another-hash-key")
		backend.wait(t, "the other key's session span", sessionSpanOf(otherKeyAgent))
		if got := hashKeyMismatch(t, gatewayStatus); got < 1 {
			t.Errorf("hash_key_mismatch = %d after an agent with another key exported, want at least 1", got)
		}
	})
}

// sessionAdapter is the registered adapter that finds the session files under home.
func sessionAdapter(t *testing.T, home string) harness.Adapter {
	t.Helper()
	for _, adapter := range harness.Adapters() {
		if refs, err := adapter.Sessions(harness.Env{Home: home, FS: os.DirFS(home)}); err == nil && len(refs) > 0 {
			return adapter
		}
	}
	t.Fatal("no adapter reads the session files")
	return nil
}

// droidNative is a native Droid span of session: a spawn tool span for call, else a model call.
func droidNative(adapter harness.Adapter, session, call string, start time.Time) ptrace.Traces {
	traces := ptrace.NewTraces()
	resource := traces.ResourceSpans().AppendEmpty()
	resource.Resource().Attributes().PutStr("service.name", adapter.Mapping().Resource["service.name"][0])
	span := resource.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetTraceID(pcommon.TraceID{0xd5, 1})
	span.SetSpanID(pcommon.SpanID{0xd5, byte(len(call))})
	span.SetName("chat model-1")
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(start))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(start.Add(time.Minute)))
	span.Attributes().PutStr("session.id", session)
	span.Attributes().PutStr("user.id", "owner-1")
	if call != "" {
		span.SetName("execute_tool SpawnAgent")
		span.Attributes().PutStr("gen_ai.tool.call.id", call)
		span.Attributes().PutStr("gen_ai.tool.name", "SpawnAgent")
	}
	return traces
}

// humanHash is spec 0001 §8's hashed human id under the shared key.
func humanHash(id string) string {
	mac := hmac.New(sha256.New, []byte(sharedKey))
	_, _ = mac.Write([]byte(id))
	return "h1:" + hex.EncodeToString(mac.Sum(nil)[:8])
}

func hashKeyMismatch(t *testing.T, status string) uint64 {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+status+"/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Mode     string `json:"mode"`
		Mismatch uint64 `json:"hash_key_mismatch"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Mode != "gateway" {
		t.Fatalf("gateway /status: %v, mode %q", err, body.Mode)
	}
	return body.Mismatch
}
