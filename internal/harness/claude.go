package harness

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	claudeName         = "claude-code"
	claudeProjectsPath = ".claude/projects"
	claudeAgentPrefix  = "agent-"
	claudeTranscript   = ".jsonl"
)

var claudeMCPPattern = regexp.MustCompile(`^mcp__(.+?)__(.+)$`)

type claudeAdapter struct{}

func init() {
	Register(claudeAdapter{})
}

func (claudeAdapter) Name() string {
	return claudeName
}

func (claudeAdapter) Detect(env Env) Detection {
	onPath := false
	if env.LookPath != nil {
		_, err := env.LookPath("claude")
		onPath = err == nil
	}
	detection := Detection{
		Installed: onPath || (env.FS != nil && claudePathExists(env.FS, ".claude")),
	}
	if !detection.Installed {
		return detection
	}
	detection.ConfigPaths = []string{filepath.Join(env.Home, ".claude", "settings.json")}
	detection.SessionPaths = []string{filepath.Join(env.Home, filepath.FromSlash(claudeProjectsPath))}
	if onPath && env.Command != nil {
		// `claude --version` prints "2.1.332 (Claude Code)"; the first field is the version.
		output, err := env.Command(context.Background(), "claude", "--version")
		if fields := strings.Fields(output); err == nil && len(fields) > 0 {
			detection.Version = fields[0]
		}
	}
	return detection
}

func (claudeAdapter) Setup(Env, SetupOptions) []Change {
	return nil
}

// Sessions lists main transcripts, ~/.claude/projects/<project>/<session id>.jsonl, and subagent transcripts,
// .../<session id>/subagents/agent-<agent id>.jsonl. A subagent's link to its spawning call is in the main transcript,
// so a subagent ref lists that file too.
func (claudeAdapter) Sessions(env Env) ([]SessionRef, error) {
	if env.FS == nil {
		return nil, nil
	}
	projects, err := fs.ReadDir(env.FS, claudeProjectsPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read claude code projects directory: %w", err)
	}
	var refs []SessionRef
	for _, project := range projects {
		if !project.IsDir() {
			continue
		}
		projectRefs, err := claudeProjectSessions(env.FS, path.Join(claudeProjectsPath, project.Name()))
		if err != nil {
			return nil, err
		}
		refs = append(refs, projectRefs...)
	}
	sort.Slice(refs, func(i, j int) bool {
		return cmp.Or(strings.Compare(refs[i].RunID, refs[j].RunID), strings.Compare(refs[i].Files[0], refs[j].Files[0])) < 0
	})
	return refs, nil
}

func claudeProjectSessions(fsys fs.FS, projectPath string) ([]SessionRef, error) {
	entries, err := fs.ReadDir(fsys, projectPath)
	if err != nil {
		return nil, fmt.Errorf("read claude code project directory %q: %w", projectPath, err)
	}
	var refs []SessionRef
	for _, entry := range entries {
		if entry.IsDir() {
			subagents, err := claudeSubagentSessions(fsys, projectPath, entry.Name())
			if err != nil {
				return nil, err
			}
			refs = append(refs, subagents...)
			continue
		}
		if sessionID, ok := strings.CutSuffix(entry.Name(), claudeTranscript); ok && sessionID != "" {
			refs = append(refs, SessionRef{RunID: sessionID, Files: []string{path.Join(projectPath, entry.Name())}})
		}
	}
	return refs, nil
}

func claudeSubagentSessions(fsys fs.FS, projectPath, sessionID string) ([]SessionRef, error) {
	dir := path.Join(projectPath, sessionID, "subagents")
	entries, err := fs.ReadDir(fsys, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read claude code subagents directory %q: %w", dir, err)
	}
	mainPath := path.Join(projectPath, sessionID+claudeTranscript)
	var refs []SessionRef
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), claudeTranscript)
		agentID, prefixed := strings.CutPrefix(name, claudeAgentPrefix)
		if entry.IsDir() || !ok || !prefixed || agentID == "" {
			continue
		}
		refs = append(refs, SessionRef{
			RunID: sessionID + "/" + agentID,
			Files: []string{path.Join(dir, entry.Name()), mainPath},
		})
	}
	return refs, nil
}

func claudePathExists(fsys fs.FS, name string) bool {
	_, err := fs.Stat(fsys, name)
	return err == nil
}

// Parse reads a main transcript, or a subagent transcript plus the main transcript whose tool result names it.
// Claude Code never records that a session ended, so a main run stays running until sessions.idle passes.
func (claudeAdapter) Parse(fsys fs.FS, ref SessionRef) (Run, error) {
	if len(ref.Files) == 0 {
		return Run{}, fmt.Errorf("parse claude code session %q: no transcript file", ref.RunID)
	}
	data, err := fs.ReadFile(fsys, ref.Files[0])
	if err != nil {
		return Run{}, fmt.Errorf("read claude code session %q: %w", ref.RunID, err)
	}
	sessionID, agentID, isSubagent := strings.Cut(ref.RunID, "/")
	s := newClaudeScan(sessionID)
	s.scan(data)
	if s.startedAt.IsZero() {
		return Run{Records: s.records, Skipped: s.skipped}, fmt.Errorf("parse claude code session %q: %w", ref.RunID, ErrNoRecords)
	}
	run := Run{
		Harness:      claudeName,
		SessionID:    ref.RunID,
		Kind:         KindSession,
		Status:       StatusRunning,
		ClosedStatus: StatusCompleted,
		StartedAt:    s.startedAt,
		EndedAt:      s.endedAt,
		Model:        s.model,
		Usage:        s.usageByModel(),
		LLMTurns:     len(s.turnTimes),
		TurnTimes:    s.turnTimes,
		ToolCalls:    s.toolCalls(),
		Cwd:          s.cwd,
		Branch:       s.branch,
		Records:      s.records,
		Skipped:      s.skipped,
	}
	if isSubagent {
		if err := claudeLinkSubagent(fsys, ref, sessionID, agentID, &run); err != nil {
			return Run{}, fmt.Errorf("parse claude code session %q: %w", ref.RunID, err)
		}
	}
	return run, nil
}

// claudeLinkSubagent finds the main transcript's call whose result has toolUseResult.agentId equal to the agent id. A
// missing main transcript or result leaves the call unknown and the subagent running.
func claudeLinkSubagent(fsys fs.FS, ref SessionRef, sessionID, agentID string, run *Run) error {
	run.Kind = KindSubagent
	run.Parent = &ParentRef{SessionID: sessionID}
	if len(ref.Files) < 2 {
		return nil
	}
	data, err := fs.ReadFile(fsys, ref.Files[1])
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read main transcript: %w", err)
	}
	// The main transcript can be large and changes on every turn, so only the lines naming the agent, then those
	// naming its call, are decoded.
	results := newClaudeScan(sessionID)
	results.scan(claudeLinesWith(data, agentID))
	spawn, ok := results.spawns[agentID]
	if !ok {
		return nil
	}
	call := newClaudeScan(sessionID)
	call.scan(claudeLinesWith(data, spawn.callID))
	run.Parent.ToolCallID = spawn.callID
	run.AgentType = call.agentTypes[spawn.callID]
	// A subagent resumed after its latest result writes to its transcript again until a new result arrives.
	if run.EndedAt.After(spawn.at) {
		return nil
	}
	run.Status = spawn.status
	return nil
}

// claudeLinesWith returns the lines of data that contain needle.
func claudeLinesWith(data []byte, needle string) []byte {
	var lines []byte
	want := []byte(needle)
	for line := range bytes.Lines(data) {
		if bytes.Contains(line, want) {
			lines = append(lines, line...)
		}
	}
	return lines
}

func (claudeAdapter) Mapping() Mapping {
	return Mapping{
		Resource:      map[string][]string{"service.name": {claudeName, "claude-code-desktop"}},
		SessionKey:    "session.id",
		SubagentKey:   "agent_id",
		ToolCallKeys:  []string{"tool_use_id", "gen_ai.tool.call.id"},
		ToolNameKeys:  []string{"tool_name"},
		ToolSpanName:  "claude_code.tool",
		RedactedTools: []string{"mcp_tool", "mcp_other"},
		MCP:           claudeMCPPattern,
		NativeAllow:   strings.Fields("prompt.id event.sequence agent_id parent_agent_id tool_use_id tool_name success duration_ms cost_usd input_tokens output_tokens cache_read_tokens cache_creation_tokens model type decision source user.account_uuid organization.id terminal.type"),
		ContentKeys:   []string{"prompt", "tool_parameters", "tool_input"},
		OwnerKeys:     []string{"user.account_uuid"},
		Metrics:       NativeMetrics{Cost: "claude_code.cost.usage", CostUnit: "USD"},
	}
}
