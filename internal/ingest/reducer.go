package ingest

import (
	"encoding/json"
	"time"

	"github.com/oto1720/hv/internal/model"
)

// payload is the part of a hook payload the handlers read beyond
// model.Event. Field names come from docs/payloads.md. Fields whose JSON type
// differs from these (e.g. a string tool_response) are left zero.
type payload struct {
	CWD           string  `json:"cwd"`
	Prompt        *string `json:"prompt"`
	Source        string  `json:"source"`
	Reason        string  `json:"reason"`
	ExpansionType string  `json:"expansion_type"`
	CommandName   string  `json:"command_name"`
	CommandArgs   *string `json:"command_args"`
	CommandSource string  `json:"command_source"`
	ToolInput     struct {
		Command         string `json:"command"`
		FilePath        string `json:"file_path"`
		Description     string `json:"description"`
		Skill           string `json:"skill"`
		SubagentType    string `json:"subagent_type"`
		Pattern         string `json:"pattern"`
		URL             string `json:"url"`
		Query           string `json:"query"`
		RunInBackground *bool  `json:"run_in_background"`
	} `json:"tool_input"`
	ToolResponse struct {
		AgentID string `json:"agentId"`
	} `json:"tool_response"`
	DurationMS  *float64 `json:"duration_ms"`
	Error       any      `json:"error"`
	IsInterrupt *bool    `json:"is_interrupt"`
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
	spawnedBy  map[string]string // agent_id -> Agent tool_use_id (definitive, PostToolUse)
	childOf    map[string]string // Agent tool_use_id -> agent_id linked to it (provisional or definitive)

	dirtySession bool
	dirtyTurns   []string
	dirtySpans   []string
}

func NewState(sessionID string) *State {
	return &State{
		session:   model.Session{ID: sessionID},
		turnOf:    map[string]*model.Turn{},
		spans:     map[string]*span{},
		spawnedBy: map[string]string{},
		childOf:   map[string]string{},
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
	name    func(p *payload) string
}{
	"Skill": {model.KindSkill, model.TriggerModel, func(p *payload) string { return p.ToolInput.Skill }},
}

// Apply folds one event of this session into the state and returns what
// changed.
func (s *State) Apply(ev model.Event) model.Delta {
	var p payload
	_ = json.Unmarshal(ev.Raw, &p) // validated JSON; type mismatches leave zero values
	s.ensureSession(ev, &p)
	// Internal agents (prompt suggestions, /btw) carry agent_id with an
	// empty agent_type and get no spans (docs/payloads.md Q1).
	internal := ev.AgentID != "" && ev.AgentType == ""
	if h := handlers[ev.Name]; h != nil && !internal {
		h(s, ev, &p)
	}
	return s.flush()
}

func (s *State) ensureSession(ev model.Event, p *payload) {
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
	if s.session.CWD == "" && p.CWD != "" {
		s.session.CWD = p.CWD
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

// onPrompt implements the turn rule: a human prompt opens a turn; a system
// prompt joins the current turn, or opens one if there is none yet.
func (s *State) onPrompt(ev model.Event, p *payload) {
	if ev.PromptID == "" || s.turnOf[ev.PromptID] != nil {
		return
	}
	system := false
	if p.Prompt != nil {
		_, system = SystemPromptPrefix(*p.Prompt)
	}
	if system && len(s.turns) > 0 {
		t := s.turns[len(s.turns)-1]
		t.PromptIDs = append(t.PromptIDs, ev.PromptID)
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
		Prompt:    p.Prompt,
		Origin:    origin,
		StartedAt: ev.ReceivedAt,
		PromptIDs: []string{ev.PromptID},
	}
	s.turns = append(s.turns, t)
	s.turnOf[ev.PromptID] = t
	s.touchTurn(t.ID)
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
	id := model.SlashSpanID(ev.PromptID)
	if p.ExpansionType != "slash_command" || ev.PromptID == "" || s.spans[id] != nil {
		return
	}
	var attrs map[string]any
	if p.CommandSource != "" {
		attrs = setAttr(attrs, "command_source", p.CommandSource)
	}
	if p.CommandArgs != nil && *p.CommandArgs != "" {
		attrs = setAttr(attrs, "args", *p.CommandArgs)
	}
	s.addSpan(&span{Span: model.Span{
		ID:        id,
		ParentID:  model.MainSpanID(ev.SessionID),
		SessionID: ev.SessionID,
		TurnID:    s.spanTurnID(ev),
		Kind:      model.KindSkill,
		Name:      p.CommandName,
		Trigger:   model.TriggerSlash,
		StartedAt: ev.ReceivedAt,
		Status:    model.StatusRunning,
	}, attrs: attrs})
}

func (s *State) onPreTool(ev model.Event, p *payload) { s.startTool(ev, p) }

func (s *State) onPostTool(ev model.Event, p *payload) {
	sp := s.startTool(ev, p)
	if sp == nil {
		return
	}
	s.end(sp, ev.ReceivedAt, model.StatusOK)
	if p.DurationMS != nil {
		sp.attrs = setAttr(sp.attrs, "duration_ms", *p.DurationMS)
	}
	if ev.ToolName == "Agent" && p.ToolResponse.AgentID != "" {
		s.link(p.ToolResponse.AgentID, sp.ID)
	}
}

func (s *State) onToolFailure(ev model.Event, p *payload) {
	sp := s.startTool(ev, p)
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

// startTool returns the span for ev.ToolUseID, creating it if this is the
// first event seen for that call.
func (s *State) startTool(ev model.Event, p *payload) *span {
	if ev.ToolUseID == "" {
		return nil
	}
	if sp := s.spans[ev.ToolUseID]; sp != nil {
		return sp
	}
	parent := s.agentSpan(ev)
	kind, name, trigger := model.KindTool, ev.ToolName, model.TriggerNone
	if ts, ok := toolSpans[ev.ToolName]; ok {
		kind, name, trigger = ts.kind, ts.name(p), ts.trigger
	}
	sp := &span{
		Span: model.Span{
			ID:        ev.ToolUseID,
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
		toolName: ev.ToolName,
		attrs:    toolInputAttrs(p),
	}
	if ev.ToolName == "Agent" {
		sp.subagentType = p.ToolInput.SubagentType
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
	sp := &span{Span: model.Span{
		ID:        id,
		ParentID:  model.MainSpanID(ev.SessionID),
		SessionID: ev.SessionID,
		TurnID:    s.turnID(ev.PromptID),
		Kind:      model.KindAgent,
		Name:      ev.AgentType,
		AgentID:   ev.AgentID,
		StartedAt: ev.ReceivedAt,
		Status:    model.StatusRunning,
	}}
	s.addSpan(sp)
	tool := s.spawnedBy[ev.AgentID]
	if tool == "" {
		tool = s.unmatchedAgentTool(ev.AgentType)
	}
	if tool != "" {
		s.childOf[tool] = ev.AgentID
		sp.ParentID = tool
		sp.TurnID = s.spans[tool].TurnID
	}
	return sp
}

// unmatchedAgentTool is the provisional parent of a new subagent: the
// earliest Agent call for that agent type not yet linked to an agent.
func (s *State) unmatchedAgentTool(agentType string) string {
	for _, id := range s.agentTools {
		if s.childOf[id] == "" && s.spans[id].subagentType == agentType {
			return id
		}
	}
	return ""
}

// link records the definitive Agent call -> subagent pair from
// PostToolUse.tool_response.agentId and repairs provisional guesses.
func (s *State) link(agentID, tool string) {
	s.spawnedBy[agentID] = tool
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

func (s *State) end(sp *span, at time.Time, status model.Status) {
	sp.EndedAt = &at
	sp.Status = status
	s.touch(sp.ID)
}

func (s *State) addSpan(sp *span) {
	s.spans[sp.ID] = sp
	s.order = append(s.order, sp.ID)
	s.touch(sp.ID)
}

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

// All returns the whole projection as one delta.
func (s *State) All() model.Delta {
	sess := s.session
	d := model.Delta{SessionID: s.session.ID, Session: &sess, Turns: []model.Turn{}, Spans: []model.Span{}}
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

func toolInputAttrs(p *payload) map[string]any {
	var m map[string]any
	for k, v := range map[string]string{
		"command":       p.ToolInput.Command,
		"file_path":     p.ToolInput.FilePath,
		"description":   p.ToolInput.Description,
		"subagent_type": p.ToolInput.SubagentType,
		"pattern":       p.ToolInput.Pattern,
		"url":           p.ToolInput.URL,
		"query":         p.ToolInput.Query,
	} {
		if v != "" {
			m = setAttr(m, k, v)
		}
	}
	if b := p.ToolInput.RunInBackground; b != nil && *b {
		m = setAttr(m, "background", true)
	}
	return m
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

// All returns every session's full projection, in first-seen order.
func (p *Projector) All() []model.Delta {
	out := make([]model.Delta, 0, len(p.order))
	for _, id := range p.order {
		out = append(out, p.states[id].All())
	}
	return out
}
