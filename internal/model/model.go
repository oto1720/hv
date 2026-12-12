// Package model holds the core types hv derives from Claude Code hook events
// and transcripts. Field names of external payloads are documented in
// docs/payloads.md; nothing here is guessed.
package model

import (
	"encoding/json"
	"time"
)

// Source says where a raw event came from.
type Source string

const (
	SourceHook       Source = "hook"
	SourceTranscript Source = "transcript"
	SourceHV         Source = "hv" // hv's own observations, e.g. the harness version a session started with
)

// Envelope is what `hv hook` sends to POST /api/events and writes to the
// spool: the hook's stdin JSON untouched, plus the time hv received it
// (hook payloads carry no timestamp).
type Envelope struct {
	ReceivedAt time.Time       `json:"received_at"`
	Source     Source          `json:"source"`
	Payload    json.RawMessage `json:"payload"`
}

// Event is one parsed hook payload. Only the fields the reducer needs are
// lifted out; Raw keeps the whole payload for attrs and re-analysis.
type Event struct {
	Seq        int64 // raw_events.id, defines processing order
	ReceivedAt time.Time
	Source     Source
	Name       string // hook_event_name
	SessionID  string // session_id
	PromptID   string // prompt_id (absent on SessionStart)
	AgentID    string // agent_id: set when fired inside a subagent
	AgentType  string // agent_type
	ToolName   string // tool_name
	ToolUseID  string // tool_use_id
	Raw        json.RawMessage
}

// SpanKind is what a span represents.
type SpanKind string

const (
	KindAgent SpanKind = "agent"
	KindSkill SpanKind = "skill"
	KindTool  SpanKind = "tool"
)

// Trigger says how a skill was invoked. Empty for non-skill spans.
type Trigger string

const (
	TriggerNone  Trigger = ""
	TriggerSlash Trigger = "slash" // UserPromptExpansion, or <command-name> + expansion in the transcript
	TriggerModel Trigger = "model" // Skill tool call chosen by Claude
)

// Status is a span's lifecycle state.
type Status string

const (
	StatusRunning Status = "running"
	StatusOK      Status = "ok"
	StatusError   Status = "error"   // PostToolUseFailure, or tool_result is_error
	StatusPending Status = "pending" // PermissionRequest seen, no result yet
)

// TurnOrigin says who started a turn's first prompt.
type TurnOrigin string

const (
	OriginHuman  TurnOrigin = "human"
	OriginSystem TurnOrigin = "system" // task notifications, agent hand-backs
)

type Session struct {
	ID               string     `json:"id"`
	CWD              string     `json:"cwd"`
	StartedAt        time.Time  `json:"started_at"`
	EndedAt          *time.Time `json:"ended_at,omitempty"`
	HarnessVersionID *int64     `json:"harness_version_id,omitempty"`
}

// Turn is one user request: a human prompt plus every system prompt
// (background reports) that arrives before the next human prompt.
// ID is the prompt_id of the human prompt that opened it.
type Turn struct {
	ID        string     `json:"id"`
	SessionID string     `json:"session_id"`
	Index     int        `json:"index"`
	Prompt    *string    `json:"prompt"` // nil when redacted
	Origin    TurnOrigin `json:"origin"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	PromptIDs []string   `json:"prompt_ids"`
}

// Span IDs are derived from external IDs so re-projection is stable:
//
//	main agent        "main:" + session_id
//	subagent          "agent:" + agent_id
//	tool / model skill tool_use_id
//	slash skill       "slash:" + prompt_id
type Span struct {
	ID        string          `json:"id"`
	ParentID  string          `json:"parent_id,omitempty"`
	SessionID string          `json:"session_id"`
	TurnID    string          `json:"turn_id,omitempty"`
	Kind      SpanKind        `json:"kind"`
	Name      string          `json:"name"`     // tool name, skill name, or agent type ("main" for the main agent)
	AgentID   string          `json:"agent_id"` // agent the span runs in; "" = main
	Trigger   Trigger         `json:"trigger,omitempty"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   *time.Time      `json:"ended_at,omitempty"`
	Status    Status          `json:"status"`
	Attrs     json.RawMessage `json:"attrs,omitempty"`
}

func MainSpanID(sessionID string) string { return "main:" + sessionID }
func AgentSpanID(agentID string) string  { return "agent:" + agentID }
func SlashSpanID(promptID string) string { return "slash:" + promptID }

// Delta is what one processed event changed: the SSE "delta" message and the
// unit the store upserts. Turns and Spans replace same-ID rows whole. Reset
// means the delta is the whole session: drop every turn and span not in it
// (sent after a transcript import re-derives the session).
type Delta struct {
	SessionID string   `json:"session_id"`
	Session   *Session `json:"session"`
	Turns     []Turn   `json:"turns"`
	Spans     []Span   `json:"spans"`
	Reset     bool     `json:"reset,omitempty"`
}

// DefKind is what a harness definition is.
type DefKind string

const (
	DefAgent    DefKind = "agent"
	DefSkill    DefKind = "skill"
	DefCommand  DefKind = "command" // legacy .claude/commands/*.md, invoked like a slash skill
	DefClaudeMD DefKind = "claude_md"
	DefRule     DefKind = "rule"
	DefHooks    DefKind = "hooks" // the hooks section of a settings file, or a plugin's hooks.json
	DefPlugin   DefKind = "plugin"
)

// Scope is where a definition lives.
type Scope string

const (
	ScopeProject Scope = "project" // <project>/.claude, <project>/CLAUDE.md
	ScopeUser    Scope = "user"    // ~/.claude (HV_CLAUDE_HOME)
	ScopePlugin  Scope = "plugin"  // an enabled plugin's install directory
)

// Definition is one piece of the harness. Name is what a span carries when
// it is invoked: plugin components are "<plugin>:<name>". Path is relative to
// the scope root (the project, the Claude home, or the plugin's install
// directory). Hash is the sha256 of the file; for settings files, of the
// canonical JSON of their hooks section only; for plugins, of name@version.
type Definition struct {
	Kind           DefKind `json:"kind"`
	Scope          Scope   `json:"scope"`
	Name           string  `json:"name"`
	Plugin         string  `json:"plugin,omitempty"`
	Version        string  `json:"version,omitempty"` // plugins
	Path           string  `json:"path"`
	Description    string  `json:"description,omitempty"`
	ModelInvocable bool    `json:"model_invocable"`
	UserInvocable  bool    `json:"user_invocable"`
	Hash           string  `json:"hash"`
}

// Invocable reports whether spans can name the definition.
func (d Definition) Invocable() bool {
	return d.Kind == DefAgent || d.Kind == DefSkill || d.Kind == DefCommand
}

// Inventory is the harness one project runs with. Hash identifies its
// contents (see inventory.Scan); UserRoot shows the home directory as ~.
type Inventory struct {
	Project     string       `json:"project"`
	UserRoot    string       `json:"user_root"`
	Hash        string       `json:"hash"`
	GitCommit   string       `json:"git_commit"`
	Definitions []Definition `json:"definitions"`
}

// HarnessVersion is a recorded inventory. One row per (cwd, hash): commits
// that leave the harness unchanged do not make a new version. GitCommit is
// the commit when the version was first captured; LastSeenAt moves each time
// it is captured again, so the latest version of a cwd is the one seen last.
type HarnessVersion struct {
	ID         int64     `json:"id"`
	CWD        string    `json:"cwd"`
	Hash       string    `json:"hash"`
	GitCommit  string    `json:"git_commit"`
	CapturedAt time.Time `json:"captured_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	Inventory  Inventory `json:"inventory"`
}

// Result is a verdict's outcome. Unknown means hv cannot decide yet: the
// turn is still running and the outcome could change, or data the rule
// needs was not recorded (redacted prompt, missing tool input).
type Result string

const (
	ResultPass    Result = "pass"
	ResultFail    Result = "fail"
	ResultUnknown Result = "unknown"
)

// Verdict is one rule of .claude/hv.expect.yaml judged on one turn. It is
// computed on demand and never stored. EvidenceSpanIDs are the spans the
// result rests on (the violating calls, or the calls that satisfied the
// rule); empty when the evidence is an absence.
type Verdict struct {
	TurnID          string   `json:"turn_id"`
	Rule            string   `json:"rule"`
	Result          Result   `json:"result"`
	EvidenceSpanIDs []string `json:"evidence_span_ids"`
	Message         string   `json:"message"`
}
