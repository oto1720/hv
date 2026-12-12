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

// Transcript event names. A transcript record has no hook_event_name; its
// kind comes from the record's type (docs/payloads.md §4).
const (
	EvTranscriptUser       = "transcript.user"
	EvTranscriptAssistant  = "transcript.assistant"
	EvSubagentMeta         = "transcript.subagent_meta" // subagents/agent-<id>.meta.json, wrapped
	EvTranscriptAttachment = "transcript.attachment"    // a skill_listing or agent_listing_delta attachment, trimmed
)

// EvHarnessVersion is hv's own record that a session started with a harness
// version (source "hv"): {"event", "session_id", "harness_version_id", "hash", "cwd"}.
// The scan that found it cannot be repeated later, so it is a raw event the
// projection folds, not a derived column.
const EvHarnessVersion = "hv.harness_version"

// transcriptKinds maps a record's type to its event name. Of the other types
// (attachment, system, api-request, ...) only the listing attachments are
// imported (listingAttachments).
var transcriptKinds = map[string]string{
	"user":      EvTranscriptUser,
	"assistant": EvTranscriptAssistant,
}

// ParseEvent lifts the reducer's fields out of an envelope. seq is the
// raw_events id (0 before insertion). It is the boundary: everything past it
// trusts model.Event.
func ParseEvent(seq int64, env model.Envelope) (model.Event, error) {
	switch env.Source {
	case model.SourceTranscript:
		return parseTranscriptEvent(seq, env)
	case model.SourceHV:
		return parseHVEvent(seq, env)
	}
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

// metaPayload is how a subagent's meta.json is stored: the file's JSON as
// meta, plus the IDs its path carries.
type metaPayload struct {
	AgentID   string          `json:"agentId"`
	SessionID string          `json:"sessionId"`
	Meta      json.RawMessage `json:"meta"`
}

func parseTranscriptEvent(seq int64, env model.Envelope) (model.Event, error) {
	var head struct {
		Type        string          `json:"type"`
		SessionID   string          `json:"sessionId"`
		PromptID    string          `json:"promptId"`
		AgentID     string          `json:"agentId"`
		IsSidechain bool            `json:"isSidechain"`
		Meta        json.RawMessage `json:"meta"`
	}
	if err := json.Unmarshal(env.Payload, &head); err != nil {
		return model.Event{}, errors.Join(ErrInvalid, err)
	}
	ev := model.Event{Seq: seq, ReceivedAt: env.ReceivedAt.UTC(), Source: env.Source, SessionID: head.SessionID, Raw: env.Payload}
	switch {
	case head.Type == "" && head.Meta != nil:
		ev.Name, ev.AgentID = EvSubagentMeta, head.AgentID
	case transcriptKinds[head.Type] != "":
		ev.Name, ev.PromptID = transcriptKinds[head.Type], head.PromptID
		if head.IsSidechain {
			ev.AgentID = head.AgentID
		}
	case head.Type == "attachment":
		ev.Name = EvTranscriptAttachment
		if head.IsSidechain {
			ev.AgentID = head.AgentID
		}
	default:
		return model.Event{}, errors.Join(ErrInvalid, errors.New("not an imported transcript record: "+head.Type))
	}
	if ev.SessionID == "" || (ev.Name == EvSubagentMeta && ev.AgentID == "") {
		return model.Event{}, errors.Join(ErrInvalid, errors.New("transcript record needs sessionId (and agentId for meta)"))
	}
	return ev, nil
}

func parseHVEvent(seq int64, env model.Envelope) (model.Event, error) {
	var head struct {
		Event     string `json:"event"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(env.Payload, &head); err != nil {
		return model.Event{}, errors.Join(ErrInvalid, err)
	}
	if head.Event == "" || head.SessionID == "" {
		return model.Event{}, errors.Join(ErrInvalid, errors.New("hv event needs event and session_id"))
	}
	return model.Event{Seq: seq, ReceivedAt: env.ReceivedAt.UTC(), Source: env.Source, Name: head.Event, SessionID: head.SessionID, Raw: env.Payload}, nil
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
//
// In the transcript, turnOrigin says this outright when present
// (turnOrigins); the prefixes are the fallback for versions without it.
var systemPromptPrefixes = []string{
	"<task-notification>",
	"<agent-message ",
	"Another Claude session sent a message",
}

// turnOrigins maps the transcript's turnOrigin to hv's origin. Values not
// listed fall back to systemPromptPrefixes. auto_continuation is the record
// Claude Code writes when a usage limit resets (seen in 2.1.325).
var turnOrigins = map[string]model.TurnOrigin{
	"human":             model.OriginHuman,
	"sdk":               model.OriginHuman,
	"peer":              model.OriginSystem,
	"task_notification": model.OriginSystem,
	"auto_continuation": model.OriginSystem,
}

// localPromptPrefixes open user records that the user ran locally (bash
// mode, builtin command output) rather than sent to Claude: no turn.
var localPromptPrefixes = []string{"<local-command-", "<bash-input>", "<bash-stdout>", "<bash-stderr>"}

// SystemPromptPrefix reports which system-prompt prefix opens prompt.
func SystemPromptPrefix(prompt string) (string, bool) {
	for _, p := range systemPromptPrefixes {
		if strings.HasPrefix(prompt, p) {
			return p, true
		}
	}
	return "", false
}
