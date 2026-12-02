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

// droidScanRecords reads the session's records and counts the non-blank lines it read and those it could not use.
func droidScanRecords(data []byte, start *droidSessionStart, startedAt, endedAt *time.Time, model *string, turnTimes *[]time.Time, calls map[string]ToolCall) (records, skipped int) {
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		records++
		var envelope struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
		}
		if json.Unmarshal([]byte(line), &envelope) != nil || envelope.Type == "" {
			skipped++
			continue
		}
		if envelope.Type == "session_start" {
			if parsed, ok := droidParseSessionStart([]byte(line)); ok {
				*start = parsed
			} else {
				skipped++
			}
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, envelope.Timestamp)
		if err != nil {
			skipped++
			continue
		}
		if startedAt.IsZero() || at.Before(*startedAt) {
			*startedAt = at
		}
		if endedAt.IsZero() || at.After(*endedAt) {
			*endedAt = at
		}
		if envelope.Type == "message" && !droidApplyMessage([]byte(line), at, model, turnTimes, calls) {
			skipped++
		}
	}
	return records, skipped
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
