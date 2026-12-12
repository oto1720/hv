// Package ingest turns raw hook envelopes into sessions, turns and spans.
//
// The reducer (State.Apply) is pure: the projection is a fold of Apply over
// raw_events, so re-running it over the same events gives the same rows.
package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/oto1720/hv/internal/model"
)

// ErrInvalid marks an envelope the server must reject with 400.
var ErrInvalid = errors.New("invalid event")

// ParseEvent lifts the reducer's fields out of an envelope. seq is the
// raw_events id (0 before insertion). It is the boundary: everything past it
// trusts model.Event.
func ParseEvent(seq int64, env model.Envelope) (model.Event, error) {
	var head struct {
		Name      string `json:"hook_event_name"`
		SessionID string `json:"session_id"`
		PromptID  string `json:"prompt_id"`
		AgentID   string `json:"agent_id"`
		AgentType string `json:"agent_type"`
		ToolName  string `json:"tool_name"`
		ToolUseID string `json:"tool_use_id"`
	}
	if err := json.Unmarshal(env.Payload, &head); err != nil {
		return model.Event{}, errors.Join(ErrInvalid, err)
	}
	if head.Name == "" || head.SessionID == "" {
		return model.Event{}, errors.Join(ErrInvalid, errors.New("payload needs hook_event_name and session_id"))
	}
	return model.Event{
		Seq:        seq,
		ReceivedAt: env.ReceivedAt.UTC(),
		Source:     env.Source,
		Name:       head.Name,
		SessionID:  head.SessionID,
		PromptID:   head.PromptID,
		AgentID:    head.AgentID,
		AgentType:  head.AgentType,
		ToolName:   head.ToolName,
		ToolUseID:  head.ToolUseID,
		Raw:        env.Payload,
	}, nil
}

// CompactPayload normalizes payload bytes so a re-sent envelope hashes and
// stores the same however it was re-serialized.
func CompactPayload(raw json.RawMessage) (json.RawMessage, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return nil, errors.Join(ErrInvalid, err)
	}
	return buf.Bytes(), nil
}

// systemPromptPrefixes mark UserPromptSubmit prompts that Claude Code sends
// on its own (background agent reports), not a human. Evidence:
// testdata/parallel-subagents ("<task-notification>"), testdata/interactive
// (hook prompt "<agent-message from=...>"; the transcript wraps the same text
// as "Another Claude session sent a message:").
var systemPromptPrefixes = []string{
	"<task-notification>",
	"<agent-message ",
	"Another Claude session sent a message",
}

// SystemPromptPrefix reports which system-prompt prefix opens prompt.
func SystemPromptPrefix(prompt string) (string, bool) {
	for _, p := range systemPromptPrefixes {
		if strings.HasPrefix(prompt, p) {
			return p, true
		}
	}
	return "", false
}
