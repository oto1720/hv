package versiondiff_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/oto1720/hv/internal/expect"
	"github.com/oto1720/hv/internal/model"
	"github.com/oto1720/hv/internal/versiondiff"
)

var t0 = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

func skillDef(name, desc, hash string) model.Definition {
	return model.Definition{Kind: model.DefSkill, Scope: model.ScopeProject, Name: name, Path: ".claude/skills/" + name + "/SKILL.md",
		Description: desc, ModelInvocable: true, UserInvocable: true, Hash: hash}
}

// session builds one ended session; each turn is a list of spans given as
// kind, name, trigger ("" for none).
func session(id string, turns ...[]model.Span) versiondiff.Session {
	end := at(1000)
	s := versiondiff.Session{Session: model.Session{ID: id, CWD: "/w", StartedAt: at(0), EndedAt: &end}}
	s.Spans = append(s.Spans, model.Span{ID: model.MainSpanID(id), SessionID: id, Kind: model.KindAgent, Name: "main", StartedAt: at(0)})
	for i, spans := range turns {
		tid := id + "-t" + string(rune('0'+i))
		s.Turns = append(s.Turns, model.Turn{ID: tid, SessionID: id, Index: i, StartedAt: at(i * 100), EndedAt: &end})
		for j, sp := range spans {
			sp.ID = tid + "-s" + string(rune('0'+j))
			sp.SessionID, sp.TurnID, sp.StartedAt = id, tid, at(i*100+j+1)
			s.Spans = append(s.Spans, sp)
		}
	}
	return s
}

func skill(name string, tr model.Trigger) model.Span {
	return model.Span{Kind: model.KindSkill, Name: name, Trigger: tr}
}

func tool(name string) model.Span { return model.Span{Kind: model.KindTool, Name: name} }

func agent(name string) model.Span { return model.Span{Kind: model.KindAgent, Name: name} }

func f(x float64) *float64 { return &x }

func TestFiles(t *testing.T) {
	a := model.Inventory{Definitions: []model.Definition{
		skillDef("poet", "Writes haiku about a theme", "h1"),
		skillDef("same", "unchanged", "s"),
		skillDef("gone", "", "g"),
		{Kind: model.DefClaudeMD, Scope: model.ScopeProject, Name: "CLAUDE.md", Path: "CLAUDE.md", Hash: "c1"},
		{Kind: model.DefPlugin, Scope: model.ScopePlugin, Plugin: "p", Name: "p", Version: "1.0", Hash: "p1"},
	}}
	b := model.Inventory{Definitions: []model.Definition{
		skillDef("poet", "Summarizes git logs", "h2"),
		skillDef("same", "unchanged", "s"),
		skillDef("new", "fresh", "n"),
		{Kind: model.DefClaudeMD, Scope: model.ScopeProject, Name: "CLAUDE.md", Path: "CLAUDE.md", Hash: "c2"},
		{Kind: model.DefPlugin, Scope: model.ScopePlugin, Plugin: "p", Name: "p", Version: "1.1", Hash: "p2"},
	}}
	got := versiondiff.Compare(versiondiff.Input{A: versiondiff.Version{Inventory: a}, B: versiondiff.Version{Inventory: b}}).Files
	want := []versiondiff.FileChange{
		{Change: versiondiff.Removed, Kind: model.DefSkill, Scope: model.ScopeProject, Path: ".claude/skills/gone/SKILL.md", Name: "gone", HashA: "g"},
		{Change: versiondiff.Added, Kind: model.DefSkill, Scope: model.ScopeProject, Path: ".claude/skills/new/SKILL.md", Name: "new", HashB: "n", DescriptionB: "fresh"},
		{Change: versiondiff.Changed, Kind: model.DefSkill, Scope: model.ScopeProject, Path: ".claude/skills/poet/SKILL.md", Name: "poet",
			HashA: "h1", HashB: "h2", DescriptionA: "Writes haiku about a theme", DescriptionB: "Summarizes git logs"},
		{Change: versiondiff.Changed, Kind: model.DefClaudeMD, Scope: model.ScopeProject, Path: "CLAUDE.md", Name: "CLAUDE.md", HashA: "c1", HashB: "c2"},
		{Change: versiondiff.Changed, Kind: model.DefPlugin, Scope: model.ScopePlugin, Plugin: "p", Name: "p", HashA: "p1", HashB: "p2", VersionA: "1.0", VersionB: "1.1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("files:\n got %+v\nwant %+v", got, want)
	}
}

func TestInvocations(t *testing.T) {
	inv := model.Inventory{Definitions: []model.Definition{
		skillDef("poet", "", "h"),
		{Kind: model.DefAgent, Scope: model.ScopeProject, Name: "lister", Path: ".claude/agents/lister.md", ModelInvocable: true, UserInvocable: true},
		{Kind: model.DefSkill, Scope: model.ScopePlugin, Plugin: "kit", Name: "kit:review", ModelInvocable: true, UserInvocable: true},
	}}
	// Built-in agent types come from the listing attachments.
	listings := []json.RawMessage{json.RawMessage(`{"attachment":{"type":"agent_listing_delta","builtInTypes":["general-purpose"]}}`)}

	// A: 4 turns. poet by Claude in 2 turns (twice in one of them), by slash
	// in 1; lister once; a bare plugin name; a built-in agent; an undefined skill.
	a := versiondiff.Version{Inventory: inv, Sessions: []versiondiff.Session{
		session("a1",
			[]model.Span{skill("poet", model.TriggerModel), skill("poet", model.TriggerModel), agent("lister")},
			[]model.Span{skill("poet", model.TriggerSlash), skill("review", model.TriggerModel)},
		),
		session("a2",
			[]model.Span{skill("poet", model.TriggerModel), agent("general-purpose")},
			[]model.Span{skill("ghost", model.TriggerModel)},
		),
	}}
	// B: same inventory, 2 turns, poet never invoked.
	b := versiondiff.Version{Inventory: inv, Sessions: []versiondiff.Session{
		session("b1", []model.Span{tool("Bash")}, []model.Span{agent("lister")}),
	}}
	got := map[string]versiondiff.InvocationRow{}
	var order []string
	for _, r := range versiondiff.Compare(versiondiff.Input{A: a, B: b, Listings: listings}).Invocations {
		got[r.Kind+":"+r.Name] = r
		order = append(order, r.Kind+":"+r.Name)
	}
	wantOrder := []string{"agent:general-purpose", "agent:lister", "skill:ghost", "skill:kit:review", "skill:poet"}
	if !reflect.DeepEqual(order, wantOrder) {
		t.Fatalf("order = %v, want %v", order, wantOrder)
	}

	absent2 := versiondiff.Invocations{Presence: versiondiff.Absent, Rate: f(0), SlashRate: f(0), ModelRate: f(0)}
	defined2 := absent2
	defined2.Presence = versiondiff.Defined
	rows := []struct {
		key  string
		a, b versiondiff.Invocations
	}{
		{"skill:poet",
			versiondiff.Invocations{Presence: versiondiff.Defined, Count: 4, Turns: 3, SlashTurns: 1, ModelTurns: 2, Rate: f(0.75), SlashRate: f(0.25), ModelRate: f(0.5)},
			defined2},
		{"agent:lister",
			versiondiff.Invocations{Presence: versiondiff.Defined, Count: 1, Turns: 1, Rate: f(0.25), SlashRate: f(0), ModelRate: f(0)},
			versiondiff.Invocations{Presence: versiondiff.Defined, Count: 1, Turns: 1, Rate: f(0.5), SlashRate: f(0), ModelRate: f(0)}},
		{"skill:kit:review",
			versiondiff.Invocations{Presence: versiondiff.Defined, Count: 1, Turns: 1, ModelTurns: 1, Rate: f(0.25), SlashRate: f(0), ModelRate: f(0.25)},
			defined2},
		{"agent:general-purpose",
			versiondiff.Invocations{Presence: versiondiff.BuiltIn, Count: 1, Turns: 1, Rate: f(0.25), SlashRate: f(0), ModelRate: f(0)},
			absent2},
		{"skill:ghost",
			versiondiff.Invocations{Presence: versiondiff.Undefined, Count: 1, Turns: 1, ModelTurns: 1, Rate: f(0.25), SlashRate: f(0), ModelRate: f(0.25)},
			absent2},
	}
	for _, row := range rows {
		r := got[row.key]
		if !reflect.DeepEqual(r.A, row.a) {
			t.Errorf("%s A:\n got %s\nwant %s", row.key, show(r.A), show(row.a))
		}
		if !reflect.DeepEqual(r.B, row.b) {
			t.Errorf("%s B:\n got %s\nwant %s", row.key, show(r.B), show(row.b))
		}
	}
	if got["skill:poet"].Scope != model.ScopeProject || got["skill:ghost"].Scope != "" {
		t.Errorf("scopes: poet %q ghost %q", got["skill:poet"].Scope, got["skill:ghost"].Scope)
	}
}

func show(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// A skill defined only in A and invoked under B without a definition is one
// row: defined in A, undefined in B.
func TestInvocationsAcrossInventories(t *testing.T) {
	a := versiondiff.Version{Inventory: model.Inventory{Definitions: []model.Definition{skillDef("old", "d", "h")}}}
	b := versiondiff.Version{Sessions: []versiondiff.Session{session("b1", []model.Span{skill("old", model.TriggerSlash)})}}
	rows := versiondiff.Compare(versiondiff.Input{A: a, B: b}).Invocations
	if len(rows) != 1 {
		t.Fatalf("rows = %s", show(rows))
	}
	r := rows[0]
	if r.A.Presence != versiondiff.Defined || r.A.Rate != nil || r.B.Presence != versiondiff.Undefined || *r.B.SlashRate != 1 || r.Description != "d" {
		t.Fatalf("row = %s", show(r))
	}
}

func TestRules(t *testing.T) {
	rules, err := expect.Parse([]byte(`rules:
  - name: 詩はskillで
    when: { prompt_matches: "詩" }
    expect:
      invoked: skill:poet
  - name: Bashを使わない
    expect:
      forbid: tool:Bash
  - name: 誰も当てはまらない
    when: { prompt_matches: "存在しない" }
    expect:
      invoked: agent:x
`), "hv.expect.yaml")
	if err != nil {
		t.Fatal(err)
	}
	prompt := func(s versiondiff.Session, i int, p string) versiondiff.Session {
		s.Turns[i].Prompt = &p
		return s
	}
	running := prompt(prompt(session("a3", []model.Span{tool("Bash")}, []model.Span{tool("Read")}), 0, "ls"), 1, "cat")
	running.Session.EndedAt = nil
	for i := range running.Turns {
		running.Turns[i].EndedAt = nil
	}
	a := versiondiff.Version{Sessions: []versiondiff.Session{
		prompt(prompt(session("a1", []model.Span{skill("poet", model.TriggerModel)}, []model.Span{tool("Bash")}), 0, "詩を書いて"), 1, "詩をもう一つ"),
		prompt(session("a2", []model.Span{skill("poet", model.TriggerModel)}), 0, "詩"),
		running, // forbid: Bash fails at once; the turn without Bash is still running: unknown
	}}
	b := versiondiff.Version{Sessions: []versiondiff.Session{
		prompt(session("b1", []model.Span{tool("Read")}), 0, "詩を書いて"),
	}}
	got := versiondiff.Compare(versiondiff.Input{A: a, B: b, Rules: rules}).Rules
	want := []versiondiff.RuleRow{
		{Rule: "詩はskillで", A: versiondiff.Tally{Pass: 2, Fail: 1, PassRate: f(2.0 / 3)}, B: versiondiff.Tally{Fail: 1, PassRate: f(0)}},
		{Rule: "Bashを使わない", A: versiondiff.Tally{Pass: 2, Fail: 2, Unknown: 1, PassRate: f(0.5)}, B: versiondiff.Tally{Pass: 1, PassRate: f(1)}},
		{Rule: "誰も当てはまらない"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rules:\n got %s\nwant %s", show(got), show(want))
	}
}

func TestToolsPerTurn(t *testing.T) {
	sub := model.Span{Kind: model.KindTool, Name: "Read", AgentID: "ag1"} // inside a subagent
	rows := []struct {
		name string
		v    versiondiff.Version
		want versiondiff.Summary
	}{
		{"empty version", versiondiff.Version{}, versiondiff.Summary{}},
		{"session without turns", versiondiff.Version{Sessions: []versiondiff.Session{session("s")}}, versiondiff.Summary{Sessions: 1}},
		{"odd turns", versiondiff.Version{Sessions: []versiondiff.Session{
			session("s1", []model.Span{tool("Bash"), tool("Read"), agent("x"), sub}, []model.Span{skill("p", model.TriggerModel)}),
			session("s2", []model.Span{tool("Bash")}),
		}}, versiondiff.Summary{Sessions: 2, Turns: 3, ToolCalls: 4, ToolsPerTurnMean: f(4.0 / 3), ToolsPerTurnMedian: f(1)}},
		{"even turns", versiondiff.Version{Sessions: []versiondiff.Session{
			session("s1", []model.Span{tool("Bash")}, []model.Span{tool("Bash"), tool("Bash"), tool("Bash"), tool("Bash"), tool("Bash")}),
		}}, versiondiff.Summary{Sessions: 1, Turns: 2, ToolCalls: 6, ToolsPerTurnMean: f(3), ToolsPerTurnMedian: f(3)}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got := versiondiff.Compare(versiondiff.Input{A: row.v}).A
			if !reflect.DeepEqual(got, row.want) {
				t.Fatalf("got %s, want %s", show(got), show(row.want))
			}
		})
	}
}

func TestEmptyVersionsGiveEmptyLists(t *testing.T) {
	r := versiondiff.Compare(versiondiff.Input{})
	b, _ := json.Marshal(r)
	want := `{"a":{"sessions":0,"turns":0,"tool_calls":0,"tools_per_turn_mean":null,"tools_per_turn_median":null},` +
		`"b":{"sessions":0,"turns":0,"tool_calls":0,"tools_per_turn_mean":null,"tools_per_turn_median":null},` +
		`"files":[],"invocations":[],"rules":[]}`
	if string(b) != want {
		t.Fatalf("got %s", b)
	}
}
