package harness_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/crucibledx/ember/internal/harness"
	"github.com/crucibledx/ember/internal/harness/harnesstest"
)

const (
	claudeSessionID     = "11111111-1111-4111-8111-111111111111"
	claudeAgentID       = "a7f3c9e1"
	claudeSubagentRunID = claudeSessionID + "/" + claudeAgentID
	claudeProjectPath   = ".claude/projects/-workspace-app"
	claudeMainPath      = claudeProjectPath + "/" + claudeSessionID + ".jsonl"
	claudeSubagentPath  = claudeProjectPath + "/" + claudeSessionID + "/subagents/agent-" + claudeAgentID + ".jsonl"
	claudeFixtureSecret = "TOP-SECRET-PROMPT-TEXT"
)

var claudeFixtureStart = time.Date(2026, time.December, 1, 10, 0, 0, 0, time.UTC)

func TestClaudeAdapterConformance(t *testing.T) {
	adapter := claudeAdapterUnderTest(t)
	harnesstest.Run(t, func() harness.Adapter { return adapter })
}

func TestClaudeSessions(t *testing.T) {
	t.Run("fixture", func(t *testing.T) {
		refs, err := claudeAdapterUnderTest(t).Sessions(claudeFixtureEnv())
		if err != nil {
			t.Fatalf("Sessions(): %v", err)
		}
		want := []harness.SessionRef{
			{RunID: claudeSessionID, Files: []string{claudeMainPath}},
			{RunID: claudeSubagentRunID, Files: []string{claudeSubagentPath, claudeMainPath}},
		}
		if !reflect.DeepEqual(refs, want) {
			t.Errorf("Sessions() = %+v, want %+v", refs, want)
		}
	})
	t.Run("other files are ignored", func(t *testing.T) {
		fsys := fstest.MapFS{
			".claude/projects/notes.jsonl":                      {Data: []byte("{}\n")},
			".claude/projects/p/s.jsonl":                        {Data: []byte("{}\n")},
			".claude/projects/p/s.txt":                          {Data: []byte("{}\n")},
			".claude/projects/p/.jsonl":                         {Data: []byte("{}\n")},
			".claude/projects/p/s/subagents/agent-a.jsonl":      {Data: []byte("{}\n")},
			".claude/projects/p/s/subagents/agent-a.meta.json":  {Data: []byte("{}\n")},
			".claude/projects/p/s/subagents/agent-.jsonl":       {Data: []byte("{}\n")},
			".claude/projects/p/s/subagents/other.jsonl":        {Data: []byte("{}\n")},
			".claude/projects/p/s/tool-results/result.jsonl":    {Data: []byte("{}\n")},
			".claude/projects/p/no-subagents/file.txt":          {Data: []byte("{}\n")},
			".claude/projects/p/s/subagents/agent-b.jsonl/file": {Data: []byte("{}\n")},
		}
		refs, err := claudeAdapterUnderTest(t).Sessions(harness.Env{FS: fsys})
		if err != nil {
			t.Fatalf("Sessions(): %v", err)
		}
		want := []harness.SessionRef{
			{RunID: "s", Files: []string{".claude/projects/p/s.jsonl"}},
			{RunID: "s/a", Files: []string{".claude/projects/p/s/subagents/agent-a.jsonl", ".claude/projects/p/s.jsonl"}},
		}
		if !reflect.DeepEqual(refs, want) {
			t.Errorf("Sessions() = %+v, want %+v", refs, want)
		}
	})
	t.Run("no projects directory", func(t *testing.T) {
		refs, err := claudeAdapterUnderTest(t).Sessions(harness.Env{FS: fstest.MapFS{}})
		if err != nil || len(refs) != 0 {
			t.Errorf("Sessions() = %+v, %v; want none and no error", refs, err)
		}
	})
	for _, failed := range []string{".claude/projects", ".claude/projects/p", ".claude/projects/p/s/subagents"} {
		t.Run("read error in "+failed, func(t *testing.T) {
			fsys := readDirErrorFS{
				FS:   fstest.MapFS{".claude/projects/p/s/subagents/agent-a.jsonl": {Data: []byte("{}\n")}},
				path: failed,
			}
			_, err := claudeAdapterUnderTest(t).Sessions(harness.Env{FS: fsys})
			if !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("Sessions() error = %v, want fs.ErrPermission", err)
			}
		})
	}
}

func TestClaudeParse(t *testing.T) {
	runs := claudeFixtureRuns(t)

	t.Run("main session", func(t *testing.T) {
		run := runs[claudeSessionID]
		if run.Harness != "claude-code" || run.SessionID != claudeSessionID || run.Kind != harness.KindSession ||
			run.Parent != nil || run.WorkstreamID != "" || run.AgentType != "" {
			t.Errorf("unexpected identity: %+v", run)
		}
		if run.Status != harness.StatusRunning || run.ClosedStatus != harness.StatusCompleted {
			t.Errorf("status %s, closed status %s; want running and completed", run.Status, run.ClosedStatus)
		}
		wantEnd := claudeFixtureStart.Add(10*time.Minute + 500*time.Millisecond)
		if !run.StartedAt.Equal(claudeFixtureStart) || !run.EndedAt.Equal(wantEnd) {
			t.Errorf("lifecycle = %s to %s, want %s to %s", run.StartedAt, run.EndedAt, claudeFixtureStart, wantEnd)
		}
		if run.Cwd != "/workspace/app" || run.Branch != "feature/ENG-42-claude" || run.Owner != "" || run.HostID != "" {
			t.Errorf("unexpected metadata: cwd %q, branch %q, owner %q, host %q", run.Cwd, run.Branch, run.Owner, run.HostID)
		}
		// Usage counts once per message id, from its last record; the synthetic error message is not a model turn.
		wantUsage := map[string]harness.Usage{
			"claude-sonnet-4-5": {Input: 15, Output: 50, CacheRead: 200, CacheWrite: 100},
			"claude-opus-4-1":   {Input: 7, Output: 40},
		}
		if !reflect.DeepEqual(run.Usage, wantUsage) {
			t.Errorf("usage = %+v, want %+v", run.Usage, wantUsage)
		}
		wantTurns := []time.Time{
			claudeFixtureStart.Add(5 * time.Second), claudeFixtureStart.Add(2 * time.Minute), claudeFixtureStart.Add(3 * time.Minute),
		}
		if run.Model != "claude-opus-4-1" || run.LLMTurns != 3 || !reflect.DeepEqual(run.TurnTimes, wantTurns) {
			t.Errorf("model %q, turns %d at %v; want claude-opus-4-1 and 3 at %v", run.Model, run.LLMTurns, run.TurnTimes, wantTurns)
		}
		// The malformed line and the assistant record with a bad timestamp are skipped; bookkeeping lines are not.
		if run.Records != 16 || run.Skipped != 2 {
			t.Errorf("records %d, skipped %d; want 16 and 2", run.Records, run.Skipped)
		}
	})

	t.Run("main session tool calls and MCP names", func(t *testing.T) {
		calls := runs[claudeSessionID].ToolCalls
		want := []harness.ToolCall{
			{ID: "toolu_read", Name: "Read", StartedAt: claudeFixtureStart.Add(6 * time.Second), EndedAt: claudeFixtureStart.Add(66 * time.Second), IsError: true},
			{ID: "toolu_mcp", Name: "mcp__github__create_issue", StartedAt: claudeFixtureStart.Add(2 * time.Minute), EndedAt: claudeFixtureStart.Add(150 * time.Second)},
			{ID: "toolu_agent", Name: "Agent", StartedAt: claudeFixtureStart.Add(3 * time.Minute), EndedAt: claudeFixtureStart.Add(9 * time.Minute),
				SpawnedSessionIDs: []string{claudeSubagentRunID}},
		}
		if !reflect.DeepEqual(calls, want) {
			t.Errorf("tool calls = %+v, want %+v", calls, want)
		}
	})

	t.Run("subagent linked through toolUseResult.agentId", func(t *testing.T) {
		run := runs[claudeSubagentRunID]
		if run.Harness != "claude-code" || run.SessionID != claudeSubagentRunID || run.Kind != harness.KindSubagent ||
			run.AgentType != "code-reviewer" || run.WorkstreamID != "" {
			t.Errorf("unexpected identity: %+v", run)
		}
		if run.Parent == nil || *run.Parent != (harness.ParentRef{SessionID: claudeSessionID, ToolCallID: "toolu_agent"}) {
			t.Errorf("parent = %+v, want the Agent call of the main session", run.Parent)
		}
		if run.Status != harness.StatusCompleted || run.Branch != "feature/ENG-42-claude" || run.Model != "claude-haiku-4-5" {
			t.Errorf("status %s, branch %q, model %q", run.Status, run.Branch, run.Model)
		}
		wantUsage := map[string]harness.Usage{"claude-haiku-4-5": {Input: 5, Output: 13, CacheRead: 50, CacheWrite: 60}}
		if !reflect.DeepEqual(run.Usage, wantUsage) || run.LLMTurns != 2 {
			t.Errorf("usage %+v, turns %d; want %+v and 2", run.Usage, run.LLMTurns, wantUsage)
		}
		if len(run.ToolCalls) != 1 || run.ToolCalls[0].Name != "Grep" || run.ToolCalls[0].EndedAt.Sub(run.ToolCalls[0].StartedAt) != 20*time.Second {
			t.Errorf("tool calls = %+v, want one 20 s Grep", run.ToolCalls)
		}
		if run.Records != 4 || run.Skipped != 0 {
			t.Errorf("records %d, skipped %d; want 4 and 0", run.Records, run.Skipped)
		}
	})

	t.Run("subagent status from the spawning result", func(t *testing.T) {
		for _, tc := range []struct {
			name, result string
			wantCall     string
			wantStatus   harness.RunStatus
		}{
			{"no result yet", "", "", harness.StatusRunning},
			{"completed", claudeAgentResult("toolu_a", false, `{"status":"completed","agentId":"a"}`), "toolu_a", harness.StatusCompleted},
			{"launched in the background", claudeAgentResult("toolu_a", false, `{"status":"async_launched","agentId":"a"}`), "toolu_a", harness.StatusRunning},
			{"error", claudeAgentResult("toolu_a", true, `{"status":"completed","agentId":"a"}`), "toolu_a", harness.StatusFailed},
			{"unrecognized status", claudeAgentResult("toolu_a", false, `{"status":"new_status","agentId":"a"}`), "toolu_a", harness.StatusUnknown},
			{"another agent", claudeAgentResult("toolu_a", false, `{"status":"completed","agentId":"b"}`), "", harness.StatusRunning},
			{"the first result names the call, the latest sets the status", claudeAgentResult("toolu_a", false, `{"status":"completed","agentId":"a"}`) +
				claudeAgentResult("toolu_b", true, `{"status":"completed","agentId":"a"}`), "toolu_a", harness.StatusFailed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				main := claudeLine("assistant", "10:00:00", `{"id":"m","model":"x","content":[{"type":"tool_use","id":"toolu_a","name":"Task","input":{"subagent_type":"worker"}}]}`) + tc.result
				run := claudeParseSubagent(t, fstest.MapFS{"p/s.jsonl": {Data: []byte(main)}})
				wantParent := harness.ParentRef{SessionID: "s", ToolCallID: tc.wantCall}
				if run.Parent == nil || *run.Parent != wantParent || run.Status != tc.wantStatus || run.ClosedStatus != harness.StatusCompleted {
					t.Errorf("parent %+v, status %s, closed status %s; want %+v, %s, completed", run.Parent, run.Status, run.ClosedStatus, wantParent, tc.wantStatus)
				}
				if wantType := map[bool]string{true: "worker"}[tc.wantCall == "toolu_a"]; run.AgentType != wantType {
					t.Errorf("agent type %q, want %q", run.AgentType, wantType)
				}
			})
		}
	})

	t.Run("a resumed subagent runs until its next result", func(t *testing.T) {
		spawn := claudeLine("assistant", "10:00:00", `{"id":"m","model":"x","content":[{"type":"tool_use","id":"toolu_a","name":"Task","input":{"subagent_type":"worker"}}]}`) +
			claudeAgentResultAt("10:05:00", "toolu_a", false, `{"status":"completed","agentId":"a"}`)
		resumed := claudeLine("user", "10:01:00", `{"role":"user","content":"x"}`) + claudeLine("user", "10:10:00", `{"role":"user","content":"more"}`)
		for _, tc := range []struct {
			name, main string
			want       harness.RunStatus
		}{
			{"transcript grew after the result", spawn, harness.StatusRunning},
			{"resumed and completed", spawn + claudeAgentResultAt("10:12:00", "toolu_b", false, `{"status":"completed","agentId":"a"}`), harness.StatusCompleted},
		} {
			t.Run(tc.name, func(t *testing.T) {
				run := claudeParseSubagentTranscript(t, fstest.MapFS{"p/s.jsonl": {Data: []byte(tc.main)}}, resumed)
				if run.Status != tc.want || run.Parent == nil || run.Parent.ToolCallID != "toolu_a" || run.AgentType != "worker" {
					t.Errorf("status %s, parent %+v, agent type %q; want %s, call toolu_a, worker", run.Status, run.Parent, run.AgentType, tc.want)
				}
			})
		}
	})

	t.Run("subagent without its main transcript", func(t *testing.T) {
		run := claudeParseSubagent(t, fstest.MapFS{})
		if run.Kind != harness.KindSubagent || run.Parent == nil || *run.Parent != (harness.ParentRef{SessionID: "s"}) || run.Status != harness.StatusRunning {
			t.Errorf("kind %s, parent %+v, status %s; want subagent of s, running", run.Kind, run.Parent, run.Status)
		}
	})

	t.Run("a result record with two results names no subagent", func(t *testing.T) {
		main := claudeLine("user", "10:01:00", `{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_a"},{"type":"tool_result","tool_use_id":"toolu_b"}]}`)
		main = strings.TrimSuffix(main, "}\n") + `,"toolUseResult":{"status":"completed","agentId":"a"}}` + "\n"
		run := claudeParseSubagent(t, fstest.MapFS{"p/s.jsonl": {Data: []byte(main)}})
		if run.Parent.ToolCallID != "" {
			t.Errorf("parent call = %q, want none", run.Parent.ToolCallID)
		}
	})

	t.Run("records of unknown shape count as skipped", func(t *testing.T) {
		run := claudeParseMain(t, claudeLine("user", "10:00:00", `{"role":"user","content":7}`)+
			claudeLine("assistant", "10:00:01", `{"id":"m","model":"x","content":"text"}`)+
			claudeLine("assistant", "10:00:02", `"not an object"`)+
			claudeLine("system", "10:00:03", `null`)+
			`{"type":"user","message":{"role":"user","content":"no timestamp"}}`+"\n"+
			`{"no":"type"}`+"\n"+
			`{"type":"queue-operation","operation":"enqueue"}`+"\n")
		if run.Records != 7 || run.Skipped != 5 || run.LLMTurns != 0 || run.Model != "" {
			t.Errorf("records %d, skipped %d, turns %d, model %q; want 7, 5, 0 and none", run.Records, run.Skipped, run.LLMTurns, run.Model)
		}
		if want := time.Date(2026, 12, 1, 10, 0, 3, 0, time.UTC); !run.StartedAt.Equal(want) || !run.EndedAt.Equal(want) {
			t.Errorf("lifecycle = %s to %s, want only the usable record's time %s", run.StartedAt, run.EndedAt, want)
		}
	})

	t.Run("a repeated tool_use keeps the call's result", func(t *testing.T) {
		use := `{"id":"m1","model":"x","content":[{"type":"tool_use","id":"toolu_x","name":"Bash","input":{}}]}`
		run := claudeParseMain(t, claudeLine("assistant", "10:00:00", use)+
			claudeLine("user", "10:00:10", `{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_x","is_error":true}]}`)+
			claudeLine("assistant", "10:00:20", use))
		start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		want := []harness.ToolCall{{ID: "toolu_x", Name: "Bash", StartedAt: start, EndedAt: start.Add(10 * time.Second), IsError: true}}
		if !reflect.DeepEqual(run.ToolCalls, want) {
			t.Errorf("tool calls = %+v, want %+v", run.ToolCalls, want)
		}
	})

	t.Run("latest branch wins and a detached HEAD names none", func(t *testing.T) {
		withBranch := func(at, branch string) string {
			return `{"type":"user","timestamp":"2026-12-01T` + at + `Z","cwd":"/w/` + branch + `","gitBranch":"` + branch + `","message":{"role":"user","content":"x"}}` + "\n"
		}
		run := claudeParseMain(t, withBranch("10:00:00", "first")+withBranch("10:01:00", "second")+withBranch("10:02:00", "HEAD"))
		if run.Branch != "second" || run.Cwd != "/w/first" {
			t.Errorf("branch %q, cwd %q; want second and /w/first", run.Branch, run.Cwd)
		}
	})

	t.Run("usage without a model goes under unknown", func(t *testing.T) {
		run := claudeParseMain(t, claudeLine("assistant", "10:00:00", `{"content":[],"usage":{"input_tokens":3}}`))
		if !reflect.DeepEqual(run.Usage, map[string]harness.Usage{"unknown": {Input: 3}}) || run.LLMTurns != 1 {
			t.Errorf("usage %+v, turns %d; want 3 input tokens under unknown and 1 turn", run.Usage, run.LLMTurns)
		}
	})
}

func TestClaudeParseNoContent(t *testing.T) {
	for id, run := range claudeFixtureRuns(t) {
		serialized, err := json.Marshal(run)
		if err != nil {
			t.Fatalf("marshal %s: %v", id, err)
		}
		for _, forbidden := range []string{claudeFixtureSecret, "/secret/path"} {
			if strings.Contains(string(serialized), forbidden) {
				t.Errorf("run %s contains forbidden content %q: %s", id, forbidden, serialized)
			}
		}
	}
}

func TestClaudeParseErrors(t *testing.T) {
	adapter := claudeAdapterUnderTest(t)
	t.Run("no usable records", func(t *testing.T) {
		fsys := fstest.MapFS{"p/s.jsonl": {Data: []byte("not json\n{\"type\":\"summary\",\"summary\":\"x\"}\n")}}
		run, err := adapter.Parse(fsys, harness.SessionRef{RunID: "s", Files: []string{"p/s.jsonl"}})
		if !errors.Is(err, harness.ErrNoRecords) || run.Records != 2 || run.Skipped != 1 {
			t.Fatalf("Parse() = %d records, %d skipped, error %v; want 2, 1 and harness.ErrNoRecords", run.Records, run.Skipped, err)
		}
	})
	t.Run("no files", func(t *testing.T) {
		if _, err := adapter.Parse(fstest.MapFS{}, harness.SessionRef{RunID: "s"}); err == nil {
			t.Fatal("Parse() without files returned no error")
		}
	})
	main := []byte(claudeLine("user", "10:00:00", `{"role":"user","content":"x"}`))
	for _, failed := range []string{"p/s/subagents/agent-a.jsonl", "p/s.jsonl"} {
		t.Run("read error in "+failed, func(t *testing.T) {
			fsys := openErrorFS{
				FS:   fstest.MapFS{"p/s/subagents/agent-a.jsonl": {Data: main}, "p/s.jsonl": {Data: main}},
				path: failed,
			}
			_, err := adapter.Parse(fsys, harness.SessionRef{RunID: "s/a", Files: []string{"p/s/subagents/agent-a.jsonl", "p/s.jsonl"}})
			if !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("Parse() error = %v, want fs.ErrPermission", err)
			}
		})
	}
}

func TestClaudeDetect(t *testing.T) {
	adapter := claudeAdapterUnderTest(t)
	t.Run("on PATH", func(t *testing.T) {
		home := t.TempDir()
		var command []string
		detection := adapter.Detect(harness.Env{
			Home:     home,
			LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
			Command: func(_ context.Context, name string, args ...string) (string, error) {
				command = append([]string{name}, args...)
				return "2.1.332 (Claude Code)\n", nil
			},
		})
		if !detection.Installed || detection.Version != "2.1.332" || !reflect.DeepEqual(command, []string{"claude", "--version"}) {
			t.Errorf("Detect() = %+v after %v", detection, command)
		}
		if !reflect.DeepEqual(detection.ConfigPaths, []string{filepath.Join(home, ".claude", "settings.json")}) ||
			!reflect.DeepEqual(detection.SessionPaths, []string{filepath.Join(home, ".claude", "projects")}) {
			t.Errorf("Detect() paths = %v, %v", detection.ConfigPaths, detection.SessionPaths)
		}
	})
	t.Run("from the claude directory", func(t *testing.T) {
		commandCalled := false
		detection := adapter.Detect(harness.Env{
			Home:     "testdata/claude-code",
			FS:       os.DirFS("testdata/claude-code"),
			LookPath: func(string) (string, error) { return "", errors.New("not installed") },
			Command: func(context.Context, string, ...string) (string, error) {
				commandCalled = true
				return "", nil
			},
		})
		if !detection.Installed || detection.Version != "" || commandCalled {
			t.Errorf("Detect() = %+v, command called = %t", detection, commandCalled)
		}
	})
	t.Run("not installed", func(t *testing.T) {
		detection := adapter.Detect(harness.Env{
			FS:       fstest.MapFS{},
			LookPath: func(string) (string, error) { return "", errors.New("not installed") },
		})
		if !reflect.DeepEqual(detection, harness.Detection{}) {
			t.Errorf("Detect() = %+v, want nothing", detection)
		}
	})
}

// TestClaudeSetupMapping's name puts it under `-run TestClaudeSetup`, the spec's check of the Mapping values; it lives
// in this file because only an adapter's own test file may name the harness.
func TestClaudeSetupMapping(t *testing.T) {
	mapping := claudeAdapterUnderTest(t).Mapping()
	want := harness.Mapping{
		Resource:      map[string][]string{"service.name": {"claude-code", "claude-code-desktop"}},
		SessionKey:    "session.id",
		SubagentKey:   "agent_id",
		ToolCallKeys:  []string{"tool_use_id", "gen_ai.tool.call.id"},
		ToolNameKeys:  []string{"tool_name"},
		ToolSpanName:  "claude_code.tool",
		RedactedTools: []string{"mcp_tool", "mcp_other"},
		MCP:           mapping.MCP,
		NativeAllow: []string{
			"prompt.id", "event.sequence", "agent_id", "parent_agent_id", "tool_use_id", "tool_name", "success",
			"duration_ms", "cost_usd", "input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens",
			"model", "type", "decision", "source", "user.account_uuid", "organization.id", "terminal.type",
		},
		ContentKeys: []string{"prompt", "tool_parameters", "tool_input"},
		OwnerKeys:   []string{"user.account_uuid"},
		Metrics:     harness.NativeMetrics{Cost: "claude_code.cost.usage", CostUnit: "USD"},
	}
	if !reflect.DeepEqual(mapping, want) {
		t.Errorf("Mapping() = %+v, want %+v", mapping, want)
	}
	if mapping.MCP == nil || mapping.MCP.String() != "^mcp__(.+?)__(.+)$" {
		t.Fatalf("MCP regex = %v", mapping.MCP)
	}
	if match := mapping.MCP.FindStringSubmatch("mcp__github__create__issue"); !reflect.DeepEqual(match, []string{"mcp__github__create__issue", "github", "create__issue"}) {
		t.Errorf("MCP match = %v", match)
	}
	if mapping.MCP.MatchString("github__create_issue") {
		t.Error("MCP regex matched a name without the mcp__ prefix")
	}
}

func claudeAdapterUnderTest(t *testing.T) harness.Adapter {
	t.Helper()
	adapter, ok := harness.Lookup("claude-code")
	if !ok {
		t.Fatal("claude-code adapter is not registered")
	}
	return adapter
}

func claudeFixtureEnv() harness.Env {
	return harness.Env{Home: "testdata/claude-code", FS: os.DirFS("testdata/claude-code")}
}

func claudeFixtureRuns(t *testing.T) map[string]harness.Run {
	t.Helper()
	adapter := claudeAdapterUnderTest(t)
	env := claudeFixtureEnv()
	refs, err := adapter.Sessions(env)
	if err != nil {
		t.Fatalf("Sessions(): %v", err)
	}
	runs := map[string]harness.Run{}
	for _, ref := range refs {
		run, err := adapter.Parse(env.FS, ref)
		if err != nil {
			t.Fatalf("Parse(%s): %v", ref.RunID, err)
		}
		runs[ref.RunID] = run
	}
	if len(runs) != 2 {
		t.Fatalf("fixture runs = %d, want the main session and its subagent", len(runs))
	}
	return runs
}

// claudeLine is one transcript record of the given type at a time on the fixture day.
func claudeLine(recordType, at, message string) string {
	return `{"type":"` + recordType + `","timestamp":"2026-12-01T` + at + `Z","message":` + message + "}\n"
}

func claudeAgentResult(callID string, isError bool, toolUseResult string) string {
	return claudeAgentResultAt("10:05:00", callID, isError, toolUseResult)
}

func claudeAgentResultAt(at, callID string, isError bool, toolUseResult string) string {
	isErrorJSON := map[bool]string{true: "true", false: "false"}[isError]
	return `{"type":"user","timestamp":"2026-12-01T` + at + `Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` +
		callID + `","is_error":` + isErrorJSON + `}]},"toolUseResult":` + toolUseResult + "}\n"
}

func claudeParseMain(t *testing.T, transcript string) harness.Run {
	t.Helper()
	run, err := claudeAdapterUnderTest(t).Parse(fstest.MapFS{"p/s.jsonl": {Data: []byte(transcript)}},
		harness.SessionRef{RunID: "s", Files: []string{"p/s.jsonl"}})
	if err != nil {
		t.Fatalf("Parse(synthetic): %v", err)
	}
	return run
}

// claudeParseSubagent parses subagent a of session s with a one-turn transcript, next to whatever main transcript fsys
// holds at p/s.jsonl.
func claudeParseSubagent(t *testing.T, fsys fstest.MapFS) harness.Run {
	t.Helper()
	return claudeParseSubagentTranscript(t, fsys, claudeLine("user", "10:01:00", `{"role":"user","content":"x"}`))
}

func claudeParseSubagentTranscript(t *testing.T, fsys fstest.MapFS, transcript string) harness.Run {
	t.Helper()
	fsys["p/s/subagents/agent-a.jsonl"] = &fstest.MapFile{Data: []byte(transcript)}
	run, err := claudeAdapterUnderTest(t).Parse(fsys, harness.SessionRef{RunID: "s/a", Files: []string{"p/s/subagents/agent-a.jsonl", "p/s.jsonl"}})
	if err != nil {
		t.Fatalf("Parse(synthetic subagent): %v", err)
	}
	return run
}
