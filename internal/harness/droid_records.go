package harness

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

type droidSessionStart struct {
	CallingSessionID   string
	Cwd, Owner, HostID string
}

// droidScan collects what Parse needs from a session's records.
type droidScan struct {
	start              droidSessionStart
	startedAt, endedAt time.Time
	model              string
	turnTimes          []time.Time
	calls              map[string]ToolCall
	// closedStatus comes from how the last turn ended; any later message means another turn started, which resets it.
	closedStatus     RunStatus
	records, skipped int
}

// scan reads the session's records and counts the non-blank lines it read and those it could not use.
func (s *droidScan) scan(data []byte) {
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		s.records++
		var envelope struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
		}
		if json.Unmarshal([]byte(line), &envelope) != nil || envelope.Type == "" {
			s.skipped++
			continue
		}
		switch envelope.Type {
		case "session_start":
			if parsed, ok := droidParseSessionStart([]byte(line)); ok {
				s.start = parsed
			} else {
				s.skipped++
			}
			continue
		case "agent_turn_outcome":
			// Droid writes this record without a timestamp when a turn ends.
			if status, ok := droidParseTurnOutcome([]byte(line)); ok {
				s.closedStatus = status
			} else {
				s.skipped++
			}
			continue
		case "message":
			s.closedStatus = ""
		}
		at, err := time.Parse(time.RFC3339Nano, envelope.Timestamp)
		if err != nil {
			s.skipped++
			continue
		}
		if s.startedAt.IsZero() || at.Before(s.startedAt) {
			s.startedAt = at
		}
		if s.endedAt.IsZero() || at.After(s.endedAt) {
			s.endedAt = at
		}
		if envelope.Type == "message" && !droidApplyMessage([]byte(line), at, &s.model, &s.turnTimes, s.calls) {
			s.skipped++
		}
	}
}

// droidParseTurnOutcome maps how a turn ended to the status its run takes if no turn follows. An unrecognized reason
// maps to unknown rather than a guess.
func droidParseTurnOutcome(data []byte) (RunStatus, bool) {
	var record struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(data, &record) != nil || record.Reason == "" {
		return "", false
	}
	switch record.Reason {
	case "completed":
		return StatusCompleted, true
	case "cancelled":
		return StatusCancelled, true
	case "permission_rejected", "model_usage_exhausted":
		return StatusFailed, true
	default:
		return StatusUnknown, true
	}
}
func droidParseSessionStart(data []byte) (droidSessionStart, bool) {
	var record struct {
		ID               string  `json:"id"`
		CallingSessionID *string `json:"callingSessionId"`
		Cwd              string  `json:"cwd"`
		Owner            string  `json:"owner"`
		HostID           string  `json:"hostId"`
	}
	if json.Unmarshal(data, &record) != nil || record.ID == "" {
		return droidSessionStart{}, false
	}
	start := droidSessionStart{Cwd: record.Cwd, Owner: record.Owner, HostID: record.HostID}
	if record.CallingSessionID != nil {
		start.CallingSessionID = *record.CallingSessionID
	}
	return start, true
}

// droidApplyMessage reports false for a message whose content is not a list of blocks, which a format change shows as.
func droidApplyMessage(data []byte, at time.Time, model *string, turnTimes *[]time.Time, calls map[string]ToolCall) bool {
	var record struct {
		Message struct {
			Role    string          `json:"role"`
			ModelID string          `json:"modelId"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(data, &record) != nil {
		return false
	}
	var content *[]json.RawMessage
	if json.Unmarshal(record.Message.Content, &content) != nil || content == nil {
		return false
	}
	role := record.Message.Role
	if role == "assistant" {
		*turnTimes = append(*turnTimes, at)
		if record.Message.ModelID != "" {
			*model = record.Message.ModelID
		}
	}
	for _, raw := range *content {
		var block struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &block) != nil {
			continue
		}
		switch block.Type {
		case "tool_use":
			droidApplyToolUse(raw, role, at, calls)
		case "tool_result":
			droidApplyToolResult(raw, role, at, calls)
		}
	}
	return true
}

func droidApplyToolUse(raw json.RawMessage, role string, at time.Time, calls map[string]ToolCall) {
	if role != "assistant" {
		return
	}
	var block struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &block) != nil || block.ID == "" || block.Name == "" {
		return
	}
	calls[block.ID] = ToolCall{ID: block.ID, Name: block.Name, StartedAt: at}
}

func droidApplyToolResult(raw json.RawMessage, role string, at time.Time, calls map[string]ToolCall) {
	if role != "user" {
		return
	}
	var block struct {
		ToolUseID string          `json:"tool_use_id"`
		IsError   bool            `json:"is_error"`
		Content   json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &block) != nil {
		return
	}
	call, ok := calls[block.ToolUseID]
	if !ok {
		return
	}
	call.EndedAt = at
	call.IsError = block.IsError
	if call.Name == "SpawnAgent" {
		call.SpawnedSessionIDs = droidSessionIDs(block.Content)
	}
	calls[block.ToolUseID] = call
}

func droidSessionIDs(content json.RawMessage) []string {
	matches := droidSessionIDPattern.FindAllString(string(content), -1)
	ids := make([]string, 0, len(matches))
	for _, id := range matches {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}
