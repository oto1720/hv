package ingest

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/oto1720/hv/internal/model"
)

// payload is the part of a hook payload the handlers read beyond
// model.Event. Field names come from docs/payloads.md. Fields whose JSON type
// differs from these (e.g. a string tool_response) are left zero.
type payload struct {
	CWD           string    `json:"cwd"`
	Prompt        *string   `json:"prompt"`
	Source        string    `json:"source"`
	Reason        string    `json:"reason"`
	ExpansionType string    `json:"expansion_type"`
	CommandName   string    `json:"command_name"`
	CommandArgs   *string   `json:"command_args"`
	CommandSource string    `json:"command_source"`
	ToolInput     toolInput `json:"tool_input"`
	ToolResponse  struct {
		AgentID string `json:"agentId"`
	} `json:"tool_response"`
	DurationMS  *float64 `json:"duration_ms"`
	Error       any      `json:"error"`
	IsInterrupt *bool    `json:"is_interrupt"`
}

// toolInput is the part of a tool call's input hv shows: the hook's
// tool_input and the transcript tool_use block's input have the same shape.
type toolInput struct {
	Command         string `json:"command"`
	FilePath        string `json:"file_path"`
	Description     string `json:"description"`
	Skill           string `json:"skill"`
	SubagentType    string `json:"subagent_type"`
	Pattern         string `json:"pattern"`
	URL             string `json:"url"`
	Query           string `json:"query"`
	RunInBackground *bool  `json:"run_in_background"`
}

// record is the part of a transcript user/assistant record the handlers
// read (docs/payloads.md §4). Content is a string (a typed prompt) or a
// list of blocks.
type record struct {
	CWD              string `json:"cwd"`
	IsMeta           bool   `json:"isMeta"`
	IsCompactSummary bool   `json:"isCompactSummary"`
	SourceToolUseID  string `json:"sourceToolUseID"`
	TurnOrigin       string `json:"turnOrigin"`
	AttributionSkill string `json:"attributionSkill"`
	AttributionAgent string `json:"attributionAgent"`
	Message          struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type block struct {
	Type      string    `json:"type"` // text | thinking | tool_use | tool_result | image
	Text      string    `json:"text"`
	ID        string    `json:"id"`   // tool_use
	Name      string    `json:"name"` // tool_use
	Input     toolInput `json:"input"`
	ToolUseID string    `json:"tool_use_id"` // tool_result
	IsError   bool      `json:"is_error"`    // tool_result
}

// content returns a record's blocks, and its text: the string content, or
// the text blocks joined.
func (r *record) content() (blocks []block, text string) {
	c := bytes.TrimSpace(r.Message.Content)
	if len(c) > 0 && c[0] == '"' {
		_ = json.Unmarshal(c, &text)
		return nil, text
	}
	_ = json.Unmarshal(c, &blocks) // type mismatches inside a block leave zero values
	var b strings.Builder
	for _, bl := range blocks {
		if bl.Type == "text" {
			b.WriteString(bl.Text)
		}
	}
	return blocks, b.String()
}

type metaFile struct {
	AgentType   string `json:"agentType"`
	Description string `json:"description"`
	ToolUseID   string `json:"toolUseId"`
	IsBuiltIn   bool   `json:"isBuiltIn"`
}

// command is a typed slash command from the transcript, waiting for its
// expansion to prove it is a skill or custom command, not a builtin.
type command struct {
	name, args string
	at         time.Time
}

var (
	commandName = regexp.MustCompile(`<command-name>/?([^<]*)</command-name>`)
	commandArgs = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
)

func parseCommand(text string) (command, bool) {
	if !strings.HasPrefix(text, "<command-name>") && !strings.HasPrefix(text, "<command-message>") {
		return command{}, false
	}
	m := commandName.FindStringSubmatch(text)
	if m == nil {
		return command{}, false
	}
	c := command{name: strings.TrimSpace(m[1])}
	if a := commandArgs.FindStringSubmatch(text); a != nil {
		c.args = strings.TrimSpace(a[1])
	}
	return c, true
}

func (c command) prompt() string {
	if c.args == "" {
		return "/" + c.name
	}
	return "/" + c.name + " " + c.args
}

type span struct {
	model.Span
	toolName     string         // tool_name for tool and model-skill spans
	subagentType string         // Agent tool spans: tool_input.subagent_type
	attrs        map[string]any // marshaled into Span.Attrs
}

// State is the projection of one session. Apply is its only mutator.
type State struct {
	started bool
	session model.Session
	turns   []*model.Turn
	turnOf  map[string]*model.Turn // prompt_id -> turn holding it
	spans   map[string]*span
	order   []string // span IDs in creation order

	agentTools []string          // Agent tool span IDs in start order
	spawnedBy  map[string]string // agent_id -> Agent tool_use_id (definitive: PostToolUse or meta.json)
	claimed    map[string]string // Agent tool_use_id -> agent_id, the reverse of spawnedBy
	childOf    map[string]string // Agent tool_use_id -> agent_id linked to it (provisional or definitive)

	// Facts from the transcript that hold wherever they arrive in the fold
	// (learn records them; Project learns every event before folding).
	origins    map[string]model.TurnOrigin // prompt_id -> transcript turnOrigin
	agentTypes map[string]string           // agent_id -> meta.json agentType
	builtIn    map[string]bool             // agent_id -> meta.json isBuiltIn

	hooked     bool                // a hook event has been applied
	curPrompt  map[string]string   // agent_id -> promptId of its latest transcript user record
	pendingCmd map[string]*command // prompt_id -> typed command awaiting its expansion
	lastSkill  map[string]string   // skillKey -> newest skill span with that name

	dirtySession bool
	dirtyTurns   []string
	dirtySpans   []string
}

func NewState(sessionID string) *State {
	return &State{
		session:    model.Session{ID: sessionID},
		turnOf:     map[string]*model.Turn{},
		spans:      map[string]*span{},
		spawnedBy:  map[string]string{},
		claimed:    map[string]string{},
		childOf:    map[string]string{},
		origins:    map[string]model.TurnOrigin{},
		agentTypes: map[string]string{},
		builtIn:    map[string]bool{},
		curPrompt:  map[string]string{},
		pendingCmd: map[string]*command{},
		lastSkill:  map[string]string{},
	}
}

// Project folds one session's events (in processing order) into a fresh
// state. Transcript facts are learned first, so a fact decides the outcome
// even when the event that carries it sorts after the events it governs
// (turnOrigin beats the prompt-prefix guess; meta.json beats the guessed
// Agent call).
func Project(sessionID string, events []model.Event) *State {
	s := NewState(sessionID)
	for _, ev := range events {
		s.learn(ev)
	}
	for _, ev := range events {
		s.Apply(ev)
	}
	return s
}

// learn records the order-independent facts an event carries. Idempotent.
func (s *State) learn(ev model.Event) {
	switch ev.Name {
	case EvSubagentMeta:
		var m metaPayload
		var f metaFile
		if json.Unmarshal(ev.Raw, &m) != nil || json.Unmarshal(m.Meta, &f) != nil {
			return
		}
		if f.AgentType != "" {
			s.agentTypes[ev.AgentID] = f.AgentType
		}
		if f.IsBuiltIn {
			s.builtIn[ev.AgentID] = true
		}
		if f.ToolUseID != "" && s.spawnedBy[ev.AgentID] == "" {
			s.spawnedBy[ev.AgentID] = f.ToolUseID
			s.claimed[f.ToolUseID] = ev.AgentID
		}
	case EvTranscriptUser:
		var r struct {
			TurnOrigin string `json:"turnOrigin"`
		}
		// Most user records are tool results with large bodies and no
		// turnOrigin: skip parsing them here.
		if ev.AgentID == "" && ev.PromptID != "" && bytes.Contains(ev.Raw, []byte(`"turnOrigin"`)) && json.Unmarshal(ev.Raw, &r) == nil {
			if o, ok := turnOrigins[r.TurnOrigin]; ok {
				s.origins[ev.PromptID] = o
			}
		}
	}
}

type handler func(s *State, ev model.Event, p *payload)

// handlers maps hook_event_name to its effect on the projection. Events not
// listed (PostToolBatch, MessageDisplay, Notification, ...) only create the
// session; they stay in raw_events.
var handlers = map[string]handler{
	"SessionStart":        (*State).onSessionStart,
	"SessionEnd":          (*State).onSessionEnd,
	"UserPromptSubmit":    (*State).onPrompt,
	"UserPromptExpansion": (*State).onExpansion,
	"PreToolUse":          (*State).onPreTool,
	"PostToolUse":         (*State).onPostTool,
	"PostToolUseFailure":  (*State).onToolFailure,
	"PermissionRequest":   (*State).onPermission,
	"SubagentStart":       (*State).onSubagentStart,
	"SubagentStop":        (*State).onSubagentStop,
	"Stop":                (*State).onStop,
}

// toolSpans overrides kind, name and trigger for tools that are not plain
// tool calls.
var toolSpans = map[string]struct {
	kind    model.SpanKind
	trigger model.Trigger
	name    func(in *toolInput) string
}{
	"Skill": {model.KindSkill, model.TriggerModel, func(in *toolInput) string { return in.Skill }},
}

// Apply folds one event of this session into the state and returns what
// changed.
func (s *State) Apply(ev model.Event) model.Delta {
	s.learn(ev)
	switch {
	case ev.Name == EvTranscriptAttachment:
		return s.flush() // listings feed coverage straight from raw_events
	case ev.Source == model.SourceHV:
		s.applyHV(ev)
		return s.flush()
	case ev.Source == model.SourceTranscript:
		s.applyTranscript(ev)
		return s.flush()
	}
	var p payload
	_ = json.Unmarshal(ev.Raw, &p) // validated JSON; type mismatches leave zero values
	s.ensureSession(ev, p.CWD)
	s.onHook()
	// Internal agents (prompt suggestions, /btw) carry agent_id with an
	// empty agent_type and get no spans (docs/payloads.md Q1).
	internal := ev.AgentID != "" && ev.AgentType == ""
	if h := handlers[ev.Name]; h != nil && !internal {
		h(s, ev, &p)
	}
	return s.flush()
}

// applyHV folds hv's own records: the harness version the session started
// with (the latest link wins, so a resumed session moves to its new version).
func (s *State) applyHV(ev model.Event) {
	if ev.Name != EvHarnessVersion || !s.started {
		return
	}
	var p struct {
		ID int64 `json:"harness_version_id"`
	}
	if json.Unmarshal(ev.Raw, &p) != nil || p.ID == 0 {
		return
	}
	if cur := s.session.HarnessVersionID; cur == nil || *cur != p.ID {
		s.session.HarnessVersionID = &p.ID
		s.dirtySession = true
	}
}

// onHook marks the session as hook-observed. Until then the transcript is
// the only witness, so its last record ends the session (see seenAt); once
// hooks report, ends come from Stop / SubagentStop / SessionEnd.
func (s *State) onHook() {
	if s.hooked {
		return
	}
	s.hooked = true
	if s.session.EndedAt != nil {
		s.session.EndedAt = nil
		s.dirtySession = true
		main := s.spans[model.MainSpanID(s.session.ID)]
		main.EndedAt, main.Status = nil, model.StatusRunning
		s.touch(main.ID)
	}
}

func (s *State) ensureSession(ev model.Event, cwd string) {
	if !s.started {
		s.started = true
		s.session.StartedAt = ev.ReceivedAt
		s.addSpan(&span{Span: model.Span{
			ID:        model.MainSpanID(ev.SessionID),
			SessionID: ev.SessionID,
			Kind:      model.KindAgent,
			Name:      "main",
			StartedAt: ev.ReceivedAt,
			Status:    model.StatusRunning,
		}})
		s.dirtySession = true
	}
	if s.session.CWD == "" && cwd != "" {
		s.session.CWD = cwd
		s.dirtySession = true
	}
}

func (s *State) onSessionStart(ev model.Event, p *payload) {
	main := s.spans[model.MainSpanID(ev.SessionID)]
	if p.CWD != "" && s.session.CWD != p.CWD {
		s.session.CWD = p.CWD
		s.dirtySession = true
	}
	if s.session.EndedAt != nil { // resumed after SessionEnd
		s.session.EndedAt = nil
		s.dirtySession = true
		main.EndedAt = nil
		main.Status = model.StatusRunning
	}
	if p.Source != "" {
		main.attrs = setAttr(main.attrs, "source", p.Source)
	}
	s.touch(main.ID)
}

func (s *State) onSessionEnd(ev model.Event, p *payload) {
	t := ev.ReceivedAt
	s.session.EndedAt = &t
	s.dirtySession = true
	main := s.spans[model.MainSpanID(ev.SessionID)]
	main.EndedAt = &t
	main.Status = model.StatusOK
	if p.Reason != "" {
		main.attrs = setAttr(main.attrs, "end_reason", p.Reason)
	}
	s.touch(main.ID)
}

func (s *State) onPrompt(ev model.Event, p *payload) { s.openTurn(ev, p.Prompt) }

// openTurn implements the turn rule: a human prompt opens a turn; a system
// prompt joins the current turn, or opens one if there is none yet. The
// first prompt seen for a prompt_id (hook or transcript) wins. A joining
// prompt reopens the turn: it runs until that prompt's Stop.
func (s *State) openTurn(ev model.Event, prompt *string) {
	if ev.PromptID == "" || s.turnOf[ev.PromptID] != nil {
		return
	}
	system := s.isSystem(ev.PromptID, prompt)
	if system && len(s.turns) > 0 {
		t := s.turns[len(s.turns)-1]
		t.PromptIDs = append(t.PromptIDs, ev.PromptID)
		t.EndedAt = nil
		s.turnOf[ev.PromptID] = t
		s.touchTurn(t.ID)
		return
	}
	origin := model.OriginHuman
	if system {
		origin = model.OriginSystem
	}
	t := &model.Turn{
		ID:        ev.PromptID,
		SessionID: ev.SessionID,
		Index:     len(s.turns),
		Prompt:    prompt,
		Origin:    origin,
		StartedAt: ev.ReceivedAt,
		PromptIDs: []string{ev.PromptID},
	}
	s.turns = append(s.turns, t)
	s.turnOf[ev.PromptID] = t
	s.touchTurn(t.ID)
}

// isSystem: the transcript's turnOrigin when known, else the prefix guess.
func (s *State) isSystem(promptID string, prompt *string) bool {
	if o, ok := s.origins[promptID]; ok {
		return o == model.OriginSystem
	}
	if prompt == nil {
		return false
	}
	_, system := SystemPromptPrefix(*prompt)
	return system
}

func (s *State) onStop(ev model.Event, _ *payload) {
	if t := s.turnFor(ev.PromptID); t != nil {
		if t.EndedAt == nil || ev.ReceivedAt.After(*t.EndedAt) {
			end := ev.ReceivedAt
			t.EndedAt = &end
			s.touchTurn(t.ID)
		}
	}
	if sp := s.spans[model.SlashSpanID(ev.PromptID)]; sp != nil && sp.Status == model.StatusRunning {
		s.end(sp, ev.ReceivedAt, model.StatusOK)
	}
}

func (s *State) onExpansion(ev model.Event, p *payload) {
	if p.ExpansionType != "slash_command" {
		return
	}
	var attrs map[string]any
	if p.CommandSource != "" {
		attrs = setAttr(attrs, "command_source", p.CommandSource)
	}
	if p.CommandArgs != nil && *p.CommandArgs != "" {
		attrs = setAttr(attrs, "args", *p.CommandArgs)
	}
	s.addSlash(ev, p.CommandName, ev.ReceivedAt, attrs)
}

// addSlash creates the span of a slash-invoked skill unless one exists for
// the prompt.
func (s *State) addSlash(ev model.Event, name string, at time.Time, attrs map[string]any) {
	id := model.SlashSpanID(ev.PromptID)
	if ev.PromptID == "" || s.spans[id] != nil {
		return
	}
	s.addSpan(&span{Span: model.Span{
		ID:        id,
		ParentID:  model.MainSpanID(ev.SessionID),
		SessionID: ev.SessionID,
		TurnID:    s.spanTurnID(ev),
		Kind:      model.KindSkill,
		Name:      name,
		Trigger:   model.TriggerSlash,
		StartedAt: at,
		Status:    model.StatusRunning,
	}, attrs: attrs})
}

func (s *State) onPreTool(ev model.Event, p *payload) { s.hookTool(ev, p) }

func (s *State) hookTool(ev model.Event, p *payload) *span {
	return s.startTool(ev, ev.ToolUseID, ev.ToolName, &p.ToolInput)
}

func (s *State) onPostTool(ev model.Event, p *payload) {
	sp := s.hookTool(ev, p)
	if sp == nil {
		return
	}
	s.end(sp, ev.ReceivedAt, model.StatusOK)
	if p.DurationMS != nil {
		sp.attrs = setAttr(sp.attrs, "duration_ms", *p.DurationMS)
	}
	if isAgentTool(ev.ToolName) && p.ToolResponse.AgentID != "" {
		s.link(p.ToolResponse.AgentID, sp.ID)
	}
}

func (s *State) onToolFailure(ev model.Event, p *payload) {
	sp := s.hookTool(ev, p)
	if sp == nil {
		return
	}
	s.end(sp, ev.ReceivedAt, model.StatusError)
	if p.DurationMS != nil {
		sp.attrs = setAttr(sp.attrs, "duration_ms", *p.DurationMS)
	}
	if p.Error != nil {
		sp.attrs = setAttr(sp.attrs, "error", p.Error)
	}
	if p.IsInterrupt != nil && *p.IsInterrupt {
		sp.attrs = setAttr(sp.attrs, "is_interrupt", true)
	}
}

// onPermission marks the newest running call of the same tool in the same
// agent as pending. PermissionRequest carries no tool_use_id.
func (s *State) onPermission(ev model.Event, _ *payload) {
	for i := len(s.order) - 1; i >= 0; i-- {
		sp := s.spans[s.order[i]]
		if sp.toolName == ev.ToolName && sp.AgentID == ev.AgentID && sp.Status == model.StatusRunning {
			sp.Status = model.StatusPending
			s.touch(sp.ID)
			return
		}
	}
}

func (s *State) onSubagentStart(ev model.Event, _ *payload) { s.agentSpan(ev) }

func (s *State) onSubagentStop(ev model.Event, _ *payload) {
	if sp := s.agentSpan(ev); sp != nil {
		s.end(sp, ev.ReceivedAt, model.StatusOK)
	}
}

// isAgentTool: the tool that spawns a subagent ("Task" in older versions).
func isAgentTool(name string) bool { return name == "Agent" || name == "Task" }

// startTool returns the span for tool call id, creating it if this is the
// first event seen for that call. A later sighting only moves the start
// earlier (the transcript's tool_use is written before PreToolUse fires).
func (s *State) startTool(ev model.Event, id, toolName string, in *toolInput) *span {
	if id == "" {
		return nil
	}
	if sp := s.spans[id]; sp != nil {
		if ev.ReceivedAt.Before(sp.StartedAt) {
			sp.StartedAt = ev.ReceivedAt
			s.touch(sp.ID)
		}
		return sp
	}
	parent := s.agentSpan(ev)
	kind, name, trigger := model.KindTool, toolName, model.TriggerNone
	if ts, ok := toolSpans[toolName]; ok {
		kind, name, trigger = ts.kind, ts.name(in), ts.trigger
	}
	sp := &span{
		Span: model.Span{
			ID:        id,
			ParentID:  parent.ID,
			SessionID: ev.SessionID,
			TurnID:    s.spanTurnID(ev),
			Kind:      kind,
			Name:      name,
			AgentID:   ev.AgentID,
			Trigger:   trigger,
			StartedAt: ev.ReceivedAt,
			Status:    model.StatusRunning,
		},
		toolName: toolName,
		attrs:    toolInputAttrs(in),
	}
	if isAgentTool(toolName) {
		sp.subagentType = in.SubagentType
		s.agentTools = append(s.agentTools, sp.ID)
	}
	s.addSpan(sp)
	return sp
}

// agentSpan returns the span of the agent ev runs in (main when agent_id is
// absent), creating a subagent span on first sight.
func (s *State) agentSpan(ev model.Event) *span {
	if ev.AgentID == "" {
		return s.spans[model.MainSpanID(ev.SessionID)]
	}
	id := model.AgentSpanID(ev.AgentID)
	if sp := s.spans[id]; sp != nil {
		return sp
	}
	name := ev.AgentType
	if name == "" {
		name = s.agentTypes[ev.AgentID]
	}
	sp := &span{Span: model.Span{
		ID:        id,
		ParentID:  model.MainSpanID(ev.SessionID),
		SessionID: ev.SessionID,
		TurnID:    s.turnID(ev.PromptID),
		Kind:      model.KindAgent,
		Name:      name,
		AgentID:   ev.AgentID,
		StartedAt: ev.ReceivedAt,
		Status:    model.StatusRunning,
	}}
	s.addSpan(sp)
	tool := s.spawnedBy[ev.AgentID]
	if tool == "" {
		tool = s.unmatchedAgentTool(name)
	}
	if tool != "" {
		s.childOf[tool] = ev.AgentID
		sp.ParentID = tool
		if t := s.spans[tool]; t != nil {
			sp.TurnID = t.TurnID
		}
	}
	return sp
}

// unmatchedAgentTool is the provisional parent of a new subagent: the
// earliest Agent call for that agent type not yet linked to an agent nor
// known to belong to another.
func (s *State) unmatchedAgentTool(agentType string) string {
	for _, id := range s.agentTools {
		if s.childOf[id] == "" && s.claimed[id] == "" && s.spans[id].subagentType == agentType {
			return id
		}
	}
	return ""
}

// link records the definitive Agent call -> subagent pair from
// PostToolUse.tool_response.agentId and repairs provisional guesses.
func (s *State) link(agentID, tool string) {
	s.spawnedBy[agentID] = tool
	s.claimed[tool] = agentID
	agent := s.spans[model.AgentSpanID(agentID)]
	if agent != nil && agent.ParentID != tool && s.childOf[agent.ParentID] == agentID {
		delete(s.childOf, agent.ParentID) // free the call it was guessed under
	}
	displaced := s.childOf[tool]
	s.childOf[tool] = agentID
	if agent != nil && agent.ParentID != tool {
		agent.ParentID = tool
		s.touch(agent.ID)
	}
	if displaced == "" || displaced == agentID || s.spawnedBy[displaced] != "" {
		return
	}
	// The displaced agent's guess was wrong; guess again.
	other := s.spans[model.AgentSpanID(displaced)]
	other.ParentID = model.MainSpanID(s.session.ID)
	if t := s.unmatchedAgentTool(other.Name); t != "" {
		s.childOf[t] = displaced
		other.ParentID = t
	}
	s.touch(other.ID)
}

// spanTurnID: spans inside a subagent belong to the turn of that subagent
// (background agents fire under later prompt_ids); others to their prompt's.
func (s *State) spanTurnID(ev model.Event) string {
	if ev.AgentID != "" {
		return s.agentSpan(ev).TurnID
	}
	return s.turnID(ev.PromptID)
}

func (s *State) turnID(promptID string) string {
	if t := s.turnFor(promptID); t != nil {
		return t.ID
	}
	return ""
}

// turnFor maps a prompt_id to its turn, falling back to the latest turn for
// prompt_ids no UserPromptSubmit announced.
func (s *State) turnFor(promptID string) *model.Turn {
	if t := s.turnOf[promptID]; t != nil {
		return t
	}
	if len(s.turns) > 0 {
		return s.turns[len(s.turns)-1]
	}
	return nil
}

// end merges an end report into sp: the latest end wins, and an error from
// either source sticks (hook and transcript may both report one call).
func (s *State) end(sp *span, at time.Time, status model.Status) {
	if sp.EndedAt == nil || at.After(*sp.EndedAt) {
		sp.EndedAt = &at
	}
	if sp.Status != model.StatusError {
		sp.Status = status
	}
	s.touch(sp.ID)
}

func (s *State) addSpan(sp *span) {
	s.spans[sp.ID] = sp
	s.order = append(s.order, sp.ID)
	if sp.Kind == model.KindSkill {
		s.lastSkill[skillKey(sp.AgentID, sp.TurnID, sp.Name)] = sp.ID
	}
	s.touch(sp.ID)
}

func skillKey(agentID, turnID, name string) string { return agentID + "\x00" + turnID + "\x00" + name }

func (s *State) touch(spanID string) { s.dirtySpans = appendOnce(s.dirtySpans, spanID) }

func (s *State) touchTurn(turnID string) { s.dirtyTurns = appendOnce(s.dirtyTurns, turnID) }

func appendOnce(ids []string, id string) []string {
	for _, x := range ids {
		if x == id {
			return ids
		}
	}
	return append(ids, id)
}

func (s *State) flush() model.Delta {
	d := model.Delta{SessionID: s.session.ID, Turns: []model.Turn{}, Spans: []model.Span{}}
	if s.dirtySession {
		sess := s.session
		d.Session = &sess
	}
	turnByID := map[string]*model.Turn{}
	for _, t := range s.turns {
		turnByID[t.ID] = t
	}
	for _, id := range s.dirtyTurns {
		d.Turns = append(d.Turns, copyTurn(turnByID[id]))
	}
	for _, id := range s.dirtySpans {
		d.Spans = append(d.Spans, s.spans[id].snapshot())
	}
	s.dirtySession, s.dirtyTurns, s.dirtySpans = false, nil, nil
	return d
}

// All returns the whole projection as one delta. A session no event started
// (its raw events are all listings) has no session row.
func (s *State) All() model.Delta {
	d := model.Delta{SessionID: s.session.ID, Turns: []model.Turn{}, Spans: []model.Span{}}
	if s.started {
		sess := s.session
		d.Session = &sess
	}
	for _, t := range s.turns {
		d.Turns = append(d.Turns, copyTurn(t))
	}
	for _, id := range s.order {
		d.Spans = append(d.Spans, s.spans[id].snapshot())
	}
	return d
}

func copyTurn(t *model.Turn) model.Turn {
	c := *t
	c.PromptIDs = append([]string(nil), t.PromptIDs...)
	return c
}

func (sp *span) snapshot() model.Span {
	out := sp.Span
	out.Attrs = nil
	if len(sp.attrs) > 0 {
		out.Attrs, _ = json.Marshal(sp.attrs) // map keys marshal sorted: stable bytes
	}
	return out
}

func setAttr(m map[string]any, k string, v any) map[string]any {
	if m == nil {
		m = map[string]any{}
	}
	m[k] = v
	return m
}

func toolInputAttrs(in *toolInput) map[string]any {
	var m map[string]any
	for k, v := range map[string]string{
		"command":       in.Command,
		"file_path":     in.FilePath,
		"description":   in.Description,
		"subagent_type": in.SubagentType,
		"pattern":       in.Pattern,
		"url":           in.URL,
		"query":         in.Query,
	} {
		if v != "" {
			m = setAttr(m, k, v)
		}
	}
	if b := in.RunInBackground; b != nil && *b {
		m = setAttr(m, "background", true)
	}
	return m
}

// --- transcript records -------------------------------------------------
//
// Transcript records map onto the same spans as hook events, with merge
// semantics: create the span if absent, else enrich it. Keys are shared
// (tool_use_id, agent_id, prompt_id), so a session seen by both sources
// gets one span per call.

func (s *State) applyTranscript(ev model.Event) {
	var r record
	if ev.Name != EvSubagentMeta {
		_ = json.Unmarshal(ev.Raw, &r)
	}
	s.ensureSession(ev, r.CWD)
	if ev.PromptID != "" {
		s.curPrompt[ev.AgentID] = ev.PromptID
	} else if ev.Name == EvTranscriptAssistant {
		ev.PromptID = s.curPrompt[ev.AgentID] // assistant records carry no promptId
	}
	if ev.AgentID != "" && ev.AgentType == "" {
		ev.AgentType = s.agentTypes[ev.AgentID]
		if ev.AgentType == "" {
			ev.AgentType = r.AttributionAgent
		}
	}
	switch ev.Name {
	case EvSubagentMeta:
		s.onSubagentMeta(ev)
		return // meta.json has no time of its own: it ends nothing
	case EvTranscriptUser:
		s.onTranscriptUser(ev, &r)
	case EvTranscriptAssistant:
		s.onTranscriptAssistant(ev, &r)
	}
	s.seenAt(ev)
}

// onSubagentMeta: meta.json names the Agent call that spawned the agent.
// learn already recorded it; link repairs a guess made before it arrived.
func (s *State) onSubagentMeta(ev model.Event) {
	sp := s.agentSpan(ev)
	if tool := s.spawnedBy[ev.AgentID]; tool != "" && sp.ParentID != tool {
		s.link(ev.AgentID, tool)
	}
	if sp.Name == "" && s.agentTypes[ev.AgentID] != "" {
		sp.Name = s.agentTypes[ev.AgentID]
		s.touch(sp.ID)
	}
	if s.builtIn[ev.AgentID] && sp.attrs["builtin"] != true {
		sp.attrs = setAttr(sp.attrs, "builtin", true)
		s.touch(sp.ID)
	}
}

// onTranscriptUser classifies a user record: tool results end tool spans;
// in the main agent, a typed prompt opens a turn and a typed command plus
// its expansion makes a slash skill span.
func (s *State) onTranscriptUser(ev model.Event, r *record) {
	blocks, text := r.content()
	results := false
	for _, b := range blocks {
		if b.Type == "tool_result" {
			results = true
			if sp := s.spans[b.ToolUseID]; sp != nil {
				status := model.StatusOK
				if b.IsError {
					status = model.StatusError
				}
				s.end(sp, ev.ReceivedAt, status)
			}
		}
	}
	if results {
		return
	}
	if ev.AgentID != "" {
		s.agentSpan(ev) // the subagent's task prompt
		return
	}
	prompt := &text
	if text == "" {
		prompt = nil // stripped by --redact
	}
	switch {
	case r.IsCompactSummary:
	case r.IsMeta:
		// isMeta text is Claude Code's, not the user's: a skill body, a
		// caveat, a reminder. Two kinds matter.
		if r.SourceToolUseID != "" {
			return // expansion of a model Skill call: the tool_use made the span
		}
		if c := s.pendingCmd[ev.PromptID]; c != nil && !isLocal(text) {
			delete(s.pendingCmd, ev.PromptID)
			p := c.prompt()
			s.openTurn(ev, &p)
			var attrs map[string]any
			if c.args != "" {
				attrs = setAttr(attrs, "args", c.args)
			}
			s.addSlash(ev, c.name, c.at, attrs)
			return
		}
		if _, ok := s.origins[ev.PromptID]; ok || s.isSystem(ev.PromptID, prompt) {
			s.openTurn(ev, prompt) // agent hand-back ("peer"), usage-limit continuation
		}
	default:
		if c, ok := parseCommand(text); ok {
			if ev.PromptID != "" {
				c.at = ev.ReceivedAt
				s.pendingCmd[ev.PromptID] = &c // a builtin (/model) never gets an expansion
			}
			return
		}
		if !isLocal(text) {
			s.openTurn(ev, prompt)
		}
	}
}

// isLocal: text of a command the user ran locally, or its caveat or output.
// Its caveat is isMeta and can sort after the command (same promptId), so it
// must not pass for the command's expansion.
func isLocal(text string) bool {
	for _, p := range localPromptPrefixes {
		if strings.HasPrefix(text, p) {
			return true
		}
	}
	return false
}

// onTranscriptAssistant: each tool_use starts (or enriches) its tool span.
// attributionSkill names the skill whose instructions produced the call;
// the call nests under that skill's newest span in the same agent and turn.
func (s *State) onTranscriptAssistant(ev model.Event, r *record) {
	blocks, _ := r.content()
	for i := range blocks {
		b := &blocks[i]
		if b.Type != "tool_use" {
			continue
		}
		sp := s.startTool(ev, b.ID, b.Name, &b.Input)
		if sp == nil {
			continue
		}
		for k, v := range toolInputAttrs(&b.Input) {
			if _, ok := sp.attrs[k]; !ok {
				sp.attrs = setAttr(sp.attrs, k, v)
				s.touch(sp.ID)
			}
		}
		if r.AttributionSkill == "" {
			continue
		}
		skill := s.lastSkill[skillKey(sp.AgentID, sp.TurnID, r.AttributionSkill)]
		if parent := s.spans[sp.ParentID]; skill != "" && skill != sp.ID && parent != nil && parent.Kind == model.KindAgent {
			sp.ParentID = skill
			s.touch(sp.ID)
		}
	}
}

// seenAt: until a hook reports, the transcript is the only witness of how
// long things ran, so each record extends the session, its main span, its
// turn, its slash skill and its subagent to the record's time.
func (s *State) seenAt(ev model.Event) {
	if s.hooked {
		return
	}
	at := ev.ReceivedAt
	if s.session.EndedAt == nil || at.After(*s.session.EndedAt) {
		s.session.EndedAt = &at
		s.dirtySession = true
	}
	s.end(s.spans[model.MainSpanID(s.session.ID)], at, model.StatusOK)
	if ev.AgentID != "" {
		s.end(s.agentSpan(ev), at, model.StatusOK)
		return
	}
	if t := s.turnFor(ev.PromptID); t != nil && (t.EndedAt == nil || at.After(*t.EndedAt)) {
		t.EndedAt = &at
		s.touchTurn(t.ID)
	}
	if sp := s.spans[model.SlashSpanID(ev.PromptID)]; sp != nil {
		s.end(sp, at, model.StatusOK)
	}
}

// Projector holds the state of every session and routes events to it.
type Projector struct {
	states map[string]*State
	order  []string
}

func NewProjector() *Projector { return &Projector{states: map[string]*State{}} }

func (p *Projector) Apply(ev model.Event) model.Delta {
	st := p.states[ev.SessionID]
	if st == nil {
		st = NewState(ev.SessionID)
		p.states[ev.SessionID] = st
		p.order = append(p.order, ev.SessionID)
	}
	return st.Apply(ev)
}

// Set replaces one session's state (after it was re-projected).
func (p *Projector) Set(st *State) {
	if p.states[st.session.ID] == nil {
		p.order = append(p.order, st.session.ID)
	}
	p.states[st.session.ID] = st
}

// All returns every session's full projection, in first-seen order.
func (p *Projector) All() []model.Delta {
	out := make([]model.Delta, 0, len(p.order))
	for _, id := range p.order {
		out = append(out, p.states[id].All())
	}
	return out
}
