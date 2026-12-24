package harness

import (
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
)

// claudeSyntheticModel marks assistant records Claude Code writes itself, such as API errors; they are not model turns.
const claudeSyntheticModel = "<synthetic>"

// claudeConversational lists the record types that carry a timestamp and make up the conversation. Other types are
// bookkeeping (summary, file-history-snapshot, last-prompt and more) and are read without being used.
var claudeConversational = map[string]bool{"user": true, "assistant": true, "system": true, "attachment": true}

var claudeSpawnStatuses = map[string]RunStatus{"completed": StatusCompleted, "async_launched": StatusRunning}

type claudeRecord struct {
	Type          string          `json:"type"`
	Timestamp     string          `json:"timestamp"`
	Cwd           string          `json:"cwd"`
	GitBranch     string          `json:"gitBranch"`
	Message       json.RawMessage `json:"message"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
}

type claudeMessage struct {
	model string
	usage Usage
}

type claudeSpawn struct {
	callID string
	status RunStatus
	at     time.Time
}

// claudeScan collects what Parse needs from one transcript.
type claudeScan struct {
	sessionID          string
	startedAt, endedAt time.Time
	cwd, branch, model string
	turnTimes          []time.Time
	// messages is keyed by message id: Claude Code writes one record per content block and repeats the message's
	// usage on each, so usage is counted once per message, from its last record.
	messages   map[string]claudeMessage
	calls      map[string]ToolCall
	agentTypes map[string]string
	spawns     map[string]claudeSpawn
	records    int
	skipped    int
}

func newClaudeScan(sessionID string) *claudeScan {
	return &claudeScan{
		sessionID:  sessionID,
		messages:   map[string]claudeMessage{},
		calls:      map[string]ToolCall{},
		agentTypes: map[string]string{},
		spawns:     map[string]claudeSpawn{},
	}
}

// scan counts the non-blank lines it read and those it could not use: lines that are not JSON objects with a type,
// conversational records without a valid timestamp, and user or assistant records whose message has an unknown shape.
func (s *claudeScan) scan(data []byte) {
	for index, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		s.records++
		var record claudeRecord
		if json.Unmarshal([]byte(line), &record) != nil || record.Type == "" {
			s.skipped++
			continue
		}
		if !claudeConversational[record.Type] {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, record.Timestamp)
		if err != nil {
			s.skipped++
			continue
		}
		ok := true
		switch record.Type {
		case "assistant":
			ok = s.applyAssistant(record.Message, at, index)
		case "user":
			ok = s.applyUser(record, at)
		}
		if !ok {
			s.skipped++
			continue
		}
		s.observe(at, record)
	}
}

func (s *claudeScan) observe(at time.Time, record claudeRecord) {
	if s.startedAt.IsZero() || at.Before(s.startedAt) {
		s.startedAt = at
	}
	if s.endedAt.IsZero() || at.After(s.endedAt) {
		s.endedAt = at
	}
	if s.cwd == "" {
		s.cwd = record.Cwd
	}
	// The branch can change during a session; the latest one names the work. A detached HEAD names none.
	if record.GitBranch != "" && record.GitBranch != "HEAD" {
		s.branch = record.GitBranch
	}
}

func (s *claudeScan) applyAssistant(raw json.RawMessage, at time.Time, index int) bool {
	var message struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			Input         int64 `json:"input_tokens"`
			Output        int64 `json:"output_tokens"`
			CacheRead     int64 `json:"cache_read_input_tokens"`
			CacheCreation int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &message) != nil {
		return false
	}
	blocks, ok := claudeBlocks(message.Content)
	if !ok {
		return false
	}
	if message.Model != claudeSyntheticModel {
		id := cmp.Or(message.ID, "line-"+strconv.Itoa(index))
		current, seen := s.messages[id]
		if !seen {
			s.turnTimes = append(s.turnTimes, at)
		}
		current.model = cmp.Or(message.Model, current.model)
		if usage := message.Usage; usage != nil {
			current.usage = Usage{Input: usage.Input, Output: usage.Output, CacheRead: usage.CacheRead, CacheWrite: usage.CacheCreation}
		}
		s.messages[id] = current
		s.model = cmp.Or(message.Model, s.model)
	}
	for _, block := range blocks {
		s.applyToolUse(block, at)
	}
	return true
}

// applyToolUse reads a tool_use block's id and name, and from its input only subagent_type.
func (s *claudeScan) applyToolUse(raw json.RawMessage, at time.Time) {
	var block struct {
		Type  string `json:"type"`
		ID    string `json:"id"`
		Name  string `json:"name"`
		Input struct {
			SubagentType string `json:"subagent_type"`
		} `json:"input"`
	}
	if json.Unmarshal(raw, &block) != nil || block.Type != "tool_use" || block.ID == "" || block.Name == "" {
		return
	}
	if _, seen := s.calls[block.ID]; seen {
		return
	}
	s.calls[block.ID] = ToolCall{ID: block.ID, Name: block.Name, StartedAt: at}
	if block.Input.SubagentType != "" {
		s.agentTypes[block.ID] = block.Input.SubagentType
	}
}

// applyUser accepts a prompt (string content) or a list of blocks, and completes the calls its tool_result blocks name.
func (s *claudeScan) applyUser(record claudeRecord, at time.Time) bool {
	var message struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(record.Message, &message) != nil {
		return false
	}
	var prompt string
	if json.Unmarshal(message.Content, &prompt) == nil {
		return true
	}
	blocks, ok := claudeBlocks(message.Content)
	if !ok {
		return false
	}
	var results []string
	var lastError bool
	for _, raw := range blocks {
		var block struct {
			Type      string `json:"type"`
			ToolUseID string `json:"tool_use_id"`
			IsError   bool   `json:"is_error"`
		}
		if json.Unmarshal(raw, &block) != nil || block.Type != "tool_result" || block.ToolUseID == "" {
			continue
		}
		results = append(results, block.ToolUseID)
		lastError = block.IsError
		if call, ok := s.calls[block.ToolUseID]; ok {
			call.EndedAt = at
			call.IsError = block.IsError
			s.calls[block.ToolUseID] = call
		}
	}
	// toolUseResult describes the record's result as a whole, so it names a subagent only when there is one result.
	if len(results) == 1 {
		s.applySpawn(results[0], lastError, record.ToolUseResult, at)
	}
	return true
}

// applySpawn records the call whose result first names a subagent as its parent. A resumed subagent keeps its agent
// id and gets a later result, so the status and its time come from the latest result.
func (s *claudeScan) applySpawn(callID string, isError bool, raw json.RawMessage, at time.Time) {
	var result struct {
		AgentID string `json:"agentId"`
		Status  string `json:"status"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &result) != nil || result.AgentID == "" {
		return
	}
	status, known := claudeSpawnStatuses[result.Status]
	switch {
	case isError:
		status = StatusFailed
	case !known:
		status = StatusUnknown
	}
	if spawn, exists := s.spawns[result.AgentID]; exists {
		spawn.status, spawn.at = status, at
		s.spawns[result.AgentID] = spawn
		return
	}
	s.spawns[result.AgentID] = claudeSpawn{callID: callID, status: status, at: at}
	if call, ok := s.calls[callID]; ok {
		call.SpawnedSessionIDs = []string{s.sessionID + "/" + result.AgentID}
		s.calls[callID] = call
	}
}

// claudeBlocks reports false unless content is a list, which a format change shows as.
func claudeBlocks(content json.RawMessage) ([]json.RawMessage, bool) {
	var blocks *[]json.RawMessage
	if json.Unmarshal(content, &blocks) != nil || blocks == nil {
		return nil, false
	}
	return *blocks, true
}

func (s *claudeScan) usageByModel() map[string]Usage {
	if len(s.messages) == 0 {
		return nil
	}
	byModel := map[string]Usage{}
	for _, message := range s.messages {
		model := cmp.Or(message.model, "unknown")
		total := byModel[model]
		total.Input += message.usage.Input
		total.Output += message.usage.Output
		total.CacheRead += message.usage.CacheRead
		total.CacheWrite += message.usage.CacheWrite
		byModel[model] = total
	}
	return byModel
}

func (s *claudeScan) toolCalls() []ToolCall {
	calls := make([]ToolCall, 0, len(s.calls))
	for _, call := range s.calls {
		calls = append(calls, call)
	}
	slices.SortFunc(calls, func(a, b ToolCall) int {
		return cmp.Or(a.StartedAt.Compare(b.StartedAt), strings.Compare(a.ID, b.ID))
	})
	return calls
}
