package harness

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const droidSessionsPath = ".factory/sessions"
const droidTaskInvocationPath = ".factory/state/task-invocations.json"

var (
	droidSessionIDPattern   = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	droidMCPPattern         = regexp.MustCompile(`^(.+?)___(.+)$`)
	droidStatusByInvocation = map[string]RunStatus{
		"completed": StatusCompleted, "running": StatusRunning, "cancelled": StatusCancelled, "failed": StatusFailed, "error": StatusFailed,
	}
)

type droidAdapter struct{}

func init() {
	Register(droidAdapter{})
}

func (droidAdapter) Name() string {
	return "droid"
}

func (droidAdapter) Detect(env Env) Detection {
	onPath := false
	if env.LookPath != nil {
		_, err := env.LookPath("droid")
		onPath = err == nil
	}
	detection := Detection{
		Installed: onPath || (env.FS != nil && droidPathExists(env.FS, ".factory")),
	}
	if !detection.Installed {
		return detection
	}
	detection.ConfigPaths = []string{filepath.Join(env.Home, ".factory", "settings.json")}
	detection.SessionPaths = []string{
		filepath.Join(env.Home, droidSessionsPath),
		filepath.Join(env.Home, droidTaskInvocationPath),
	}
	if onPath && env.Command != nil {
		version, err := env.Command(context.Background(), "droid", "--version")
		if err == nil {
			detection.Version = strings.TrimSpace(version)
		}
	}
	return detection
}

func (droidAdapter) Setup(env Env, opts SetupOptions) []Change {
	changes := droidEnvironmentChanges(EnvShell, "", opts.ListenHTTP, opts.Content)
	if opts.FactoryApp {
		path := filepath.Join(env.Home, ".config", "droid", "daemon.env")
		for _, change := range droidEnvironmentChanges(EnvFile, path, opts.ListenHTTP, opts.Content) {
			change.Note = "restart the Factory App daemon so it reads " + path + " (this file is not in Factory's public docs)"
			changes = append(changes, change)
		}
	}
	return changes
}

func droidEnvironmentChanges(target Target, path, listenHTTP string, content bool) []Change {
	changes := []Change{
		{Target: target, Path: path, Key: "OTEL_TELEMETRY_ENDPOINT", Value: "http://" + listenHTTP, Exclusive: true},
		{Target: target, Path: path, Key: "OTEL_TELEMETRY_FORMAT", Value: "genai"},
	}
	if !content {
		changes = append(changes, Change{Target: target, Path: path, Key: "OTEL_LOG_MESSAGE_CONTENT", Value: "false"})
	}
	return changes
}

func (droidAdapter) Sessions(env Env) ([]SessionRef, error) {
	if env.FS == nil {
		return nil, nil
	}
	projects, err := fs.ReadDir(env.FS, droidSessionsPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read droid sessions directory: %w", err)
	}
	var refs []SessionRef
	for _, project := range projects {
		if !project.IsDir() {
			continue
		}
		projectPath := path.Join(droidSessionsPath, project.Name())
		files, err := fs.ReadDir(env.FS, projectPath)
		if err != nil {
			return nil, fmt.Errorf("read droid session directory %q: %w", projectPath, err)
		}
		for _, file := range files {
			runID := strings.TrimSuffix(file.Name(), ".jsonl")
			if file.IsDir() || runID == file.Name() || runID == "" {
				continue
			}
			sessionPath := path.Join(projectPath, file.Name())
			settingsPath := strings.TrimSuffix(sessionPath, ".jsonl") + ".settings.json"
			refs = append(refs, SessionRef{
				RunID: runID, Files: []string{sessionPath, settingsPath, droidTaskInvocationPath},
			})
		}
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].RunID == refs[j].RunID {
			return refs[i].Files[0] < refs[j].Files[0]
		}
		return refs[i].RunID < refs[j].RunID
	})
	return refs, nil
}

func droidPathExists(fsys fs.FS, name string) bool {
	_, err := fs.Stat(fsys, name)
	return err == nil
}

type droidSettings struct {
	Model      string `json:"model"`
	TokenUsage *struct {
		InputTokens         int64   `json:"inputTokens"`
		OutputTokens        int64   `json:"outputTokens"`
		CacheReadTokens     int64   `json:"cacheReadTokens"`
		CacheCreationTokens int64   `json:"cacheCreationTokens"`
		FactoryCredits      float64 `json:"factoryCredits"`
	} `json:"tokenUsage"`
	Tags []struct {
		Name     string `json:"name"`
		Metadata struct {
			Kind      string `json:"kind"`
			MissionID string `json:"missionId"`
		} `json:"metadata"`
	} `json:"tags"`
}

type droidInvocation struct {
	ChildSessionID  string `json:"childSessionId"`
	ParentSessionID string `json:"parentSessionId"`
	ParentToolUseID string `json:"parentToolUseId"`
	SubagentType    string `json:"subagentType"`
	Status          string `json:"status"`
}

func (droidAdapter) Parse(fsys fs.FS, ref SessionRef) (Run, error) {
	sessionFile := droidRefFile(ref, ".jsonl")
	if sessionFile == "" {
		return Run{}, fmt.Errorf("parse droid session %q: no session file", ref.RunID)
	}
	data, err := fs.ReadFile(fsys, sessionFile)
	if err != nil {
		return Run{}, fmt.Errorf("read droid session %q: %w", ref.RunID, err)
	}

	settings, err := droidReadSettings(fsys, ref)
	if err != nil {
		return Run{}, fmt.Errorf("parse droid session %q: %w", ref.RunID, err)
	}
	invocations, err := droidReadInvocations(fsys, ref)
	if err != nil {
		return Run{}, fmt.Errorf("parse droid session %q: %w", ref.RunID, err)
	}
	invocation, hasInvocation := invocations[ref.RunID]
	s := droidScan{calls: map[string]ToolCall{}}
	s.scan(data)
	if s.startedAt.IsZero() {
		return Run{Records: s.records, Skipped: s.skipped}, fmt.Errorf("parse droid session %q: %w", ref.RunID, ErrNoRecords)
	}

	kind, workstreamID := droidKindAndWorkstream(settings, ref.RunID, hasInvocation)
	parentSessionID := s.start.CallingSessionID
	parentToolCallID := ""
	if hasInvocation {
		parentSessionID = invocation.ParentSessionID
		parentToolCallID = invocation.ParentToolUseID
	}
	run := Run{
		Harness:      "droid",
		SessionID:    ref.RunID,
		Kind:         kind,
		WorkstreamID: workstreamID,
		Status:       droidRunStatus(invocation.Status, hasInvocation),
		ClosedStatus: cmp.Or(s.closedStatus, StatusCompleted),
		StartedAt:    s.startedAt,
		EndedAt:      s.endedAt,
		Model:        s.model,
		LLMTurns:     len(s.turnTimes),
		TurnTimes:    s.turnTimes,
		ToolCalls:    droidSortedToolCalls(s.calls),
		Cwd:          s.start.Cwd,
		Owner:        s.start.Owner,
		HostID:       s.start.HostID,
		Records:      s.records,
		Skipped:      s.skipped,
	}
	if hasInvocation {
		run.AgentType = invocation.SubagentType
	}
	if parentSessionID != "" {
		run.Parent = &ParentRef{SessionID: parentSessionID, ToolCallID: parentToolCallID}
	}
	if run.Model == "" {
		run.Model = settings.Model
	}
	if settings.TokenUsage != nil {
		usage := settings.TokenUsage
		run.Usage = map[string]Usage{"unknown": {
			Input:      usage.InputTokens,
			Output:     usage.OutputTokens,
			CacheRead:  usage.CacheReadTokens,
			CacheWrite: usage.CacheCreationTokens,
			Credits:    usage.FactoryCredits,
		}}
	}
	return run, nil
}

func droidRefFile(ref SessionRef, suffix string) string {
	for _, name := range ref.Files {
		if strings.HasSuffix(name, suffix) {
			return name
		}
	}
	return ""
}

func droidReadSettings(fsys fs.FS, ref SessionRef) (droidSettings, error) {
	var settings droidSettings
	name := droidRefFile(ref, ".settings.json")
	if name == "" {
		return settings, nil
	}
	data, err := fs.ReadFile(fsys, name)
	if errors.Is(err, fs.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return settings, fmt.Errorf("read droid settings: %w", err)
	}
	if json.Unmarshal(data, &settings) != nil {
		return droidSettings{}, nil
	}
	return settings, nil
}

func droidReadInvocations(fsys fs.FS, ref SessionRef) (map[string]droidInvocation, error) {
	byChild := map[string]droidInvocation{}
	if !slices.Contains(ref.Files, droidTaskInvocationPath) {
		return byChild, nil
	}
	data, err := fs.ReadFile(fsys, droidTaskInvocationPath)
	if errors.Is(err, fs.ErrNotExist) {
		return byChild, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read droid task invocations: %w", err)
	}
	var file struct {
		Invocations []json.RawMessage `json:"invocations"`
	}
	if json.Unmarshal(data, &file) != nil {
		return byChild, nil
	}
	for _, raw := range file.Invocations {
		var invocation droidInvocation
		if json.Unmarshal(raw, &invocation) != nil || invocation.ChildSessionID == "" ||
			invocation.ParentSessionID == "" || invocation.ParentToolUseID == "" {
			continue
		}
		if _, exists := byChild[invocation.ChildSessionID]; !exists {
			byChild[invocation.ChildSessionID] = invocation
		}
	}
	return byChild, nil
}

func droidKindAndWorkstream(settings droidSettings, sessionID string, hasInvocation bool) (AgentKind, string) {
	missionID := ""
	missionKind := ""
	missionSeen := false
	subagent := hasInvocation
	for _, tag := range settings.Tags {
		switch tag.Name {
		case "mission-v2":
			if !missionSeen {
				missionID = tag.Metadata.MissionID
				missionKind = tag.Metadata.Kind
				missionSeen = true
			}
		case "subagent":
			subagent = true
		}
	}
	switch {
	case missionKind == string(KindOrchestrator):
		if missionID == "" {
			missionID = sessionID
		}
		return KindOrchestrator, missionID
	case missionKind == string(KindAgent):
		return KindAgent, missionID
	case subagent:
		return KindSubagent, missionID
	default:
		return KindSession, missionID
	}
}

// droidRunStatus keeps a Task invocation's status. A run without one is running: Droid's files never record that a
// session ended, so the run stays open until sessions.idle passes and it takes its ClosedStatus.
func droidRunStatus(status string, present bool) RunStatus {
	if !present {
		return StatusRunning
	}
	if normalized, ok := droidStatusByInvocation[status]; ok {
		return normalized
	}
	return StatusUnknown
}

func droidSortedToolCalls(calls map[string]ToolCall) []ToolCall {
	result := make([]ToolCall, 0, len(calls))
	for _, call := range calls {
		result = append(result, call)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].StartedAt.Equal(result[j].StartedAt) {
			return result[i].ID < result[j].ID
		}
		return result[i].StartedAt.Before(result[j].StartedAt)
	})
	return result
}

func (droidAdapter) Mapping() Mapping {
	return Mapping{
		Resource:     map[string][]string{"service.name": {"cli"}},
		SessionKey:   "session.id",
		ToolCallKeys: []string{"gen_ai.tool.call.id"},
		ToolNameKeys: []string{"gen_ai.tool.name"},
		ToolSpanName: "execute_tool ",
		MCP:          droidMCPPattern,
		NativeAllow:  strings.Fields("user.id organization.id model.id parent_session.id gen_ai.operation.name gen_ai.request.model gen_ai.response.model gen_ai.provider.name gen_ai.tool.type gen_ai.agent.name tool.category tool.runtime tool.succeeded session.autonomy_mode environment.type skill.location hook.event_name mcp.server terminal.type"),
		OwnerKeys:    []string{"user.id"},
		WaitTools:    []string{"AskUser", "ExitSpecMode"},
	}
}
