package ingest_test

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/oto1720/hv/internal/ingest"
	"github.com/oto1720/hv/internal/ingest/ingesttest"
	"github.com/oto1720/hv/internal/model"
)

// project folds a scenario's events and returns its single session.
func project(t *testing.T, scenario string) model.Delta {
	t.Helper()
	p := ingest.NewProjector()
	for i, env := range ingesttest.Envelopes(t, scenario) {
		ev, err := ingest.ParseEvent(int64(i+1), env)
		if err != nil {
			t.Fatal(err)
		}
		p.Apply(ev)
	}
	all := p.All()
	if len(all) != 1 {
		t.Fatalf("want 1 session, got %d", len(all))
	}
	return all[0]
}

// render prints the span tree grouped by turn: the main span, then for each
// turn the spans of that turn as a tree rooted where the parent lies outside
// the turn.
func render(d model.Delta) string {
	byID := map[string]model.Span{}
	children := map[string][]model.Span{}
	for _, sp := range d.Spans {
		byID[sp.ID] = sp
		children[sp.ParentID] = append(children[sp.ParentID], sp)
	}
	for _, c := range children {
		sort.SliceStable(c, func(i, j int) bool { return c[i].StartedAt.Before(c[j].StartedAt) })
	}
	line := func(sp model.Span) string {
		f := []string{string(sp.Kind), sp.Name}
		if sp.Trigger != "" {
			f = append(f, string(sp.Trigger))
		}
		return strings.Join(append(f, string(sp.Status)), " ")
	}
	var b strings.Builder
	var walk func(sp model.Span, turn string, depth int)
	walk = func(sp model.Span, turn string, depth int) {
		fmt.Fprintf(&b, "%s%s\n", strings.Repeat("  ", depth), line(sp))
		for _, c := range children[sp.ID] {
			if c.TurnID == turn {
				walk(c, turn, depth+1)
			}
		}
	}
	groups := []string{""}
	for _, t := range d.Turns {
		groups = append(groups, t.ID)
	}
	for _, turn := range groups {
		var roots []model.Span
		for _, sp := range d.Spans {
			parent, ok := byID[sp.ParentID]
			if sp.TurnID == turn && (!ok || parent.TurnID != turn) {
				roots = append(roots, sp)
			}
		}
		if turn != "" {
			for _, t := range d.Turns {
				if t.ID == turn {
					fmt.Fprintf(&b, "turn %d %s prompts=%d\n", t.Index, t.Origin, len(t.PromptIDs))
				}
			}
		}
		for _, r := range roots {
			depth := 1
			if turn == "" {
				depth = 0
			}
			walk(r, turn, depth)
		}
	}
	return b.String()
}

func TestSpanTrees(t *testing.T) {
	cases := map[string]string{
		"subagent": `
agent main ok
turn 0 human prompts=1
  tool Agent ok
    agent lister ok
      tool Bash ok
`,
		"nested-subagent": `
agent main ok
turn 0 human prompts=1
  tool Agent ok
    agent general-purpose ok
      tool Agent ok
        agent lister ok
          tool Bash ok
`,
		// Both background reports join the one human turn; Explore's tools
		// fired under later prompt_ids stay in it.
		"parallel-subagents": `
agent main ok
turn 0 human prompts=3
  tool Agent ok
    agent lister ok
      tool Bash ok
  tool Agent ok
    agent Explore ok
      tool Bash ok
      tool Bash ok
      tool Bash ok
`,
		"skill-model": `
agent main ok
turn 0 human prompts=1
  skill haiku-poet model ok
  tool Write pending
`,
		"skill-slash": `
agent main ok
turn 0 human prompts=1
  skill count-files slash ok
  tool Bash ok
`,
		"slash-model-invocable": `
agent main ok
turn 0 human prompts=1
  skill haiku-poet slash ok
  tool Write pending
`,
		"shell-model": `
agent main ok
turn 0 human prompts=1
  skill git-peek model ok
`,
		"shell-slash": `
agent main ok
turn 0 human prompts=1
  skill git-peek slash ok
`,
		// Internal agents (agent_type "") are absent; the hand-back prompt
		// merges into the second turn.
		"interactive": `
agent main ok
turn 0 human prompts=1
  skill count-files slash ok
  tool Bash ok
turn 1 human prompts=2
  skill haiku-poet model ok
  tool Write ok
  tool Agent ok
    agent lister ok
      tool Bash ok
      tool SubagentHandback ok
`,
		"skill-in-subagent": `
agent main ok
turn 0 human prompts=1
  tool Agent ok
    agent general-purpose ok
      skill haiku-poet model ok
      tool Write pending
`,
	}
	for _, scenario := range ingesttest.Scenarios(t) {
		want, ok := cases[scenario]
		if !ok {
			t.Errorf("scenario %s has no expected tree", scenario)
			continue
		}
		t.Run(scenario, func(t *testing.T) {
			got := render(project(t, scenario))
			if got != strings.TrimPrefix(want, "\n") {
				t.Errorf("tree mismatch\n--- got\n%s--- want\n%s", got, strings.TrimPrefix(want, "\n"))
			}
		})
	}
}

func TestTurnPromptsAndSessionFields(t *testing.T) {
	d := project(t, "interactive")
	if d.Session.CWD == "" || d.Session.EndedAt == nil {
		t.Fatalf("session cwd/ended_at not set: %+v", d.Session)
	}
	if got := *d.Turns[0].Prompt; got != "/count-files" {
		t.Errorf("turn 0 prompt = %q", got)
	}
	if d.Turns[1].EndedAt == nil {
		t.Error("turn 1 has no ended_at")
	}
	for _, sp := range d.Spans {
		if sp.Kind == model.KindTool && sp.Name == "Bash" && sp.AgentID == "" {
			if !strings.Contains(string(sp.Attrs), `"command":"ls | wc -l"`) || !strings.Contains(string(sp.Attrs), `"duration_ms"`) {
				t.Errorf("main Bash attrs = %s", sp.Attrs)
			}
		}
	}
}

// A system prompt as the first prompt of a session opens a system turn.
func TestSystemPromptWithoutTurnOpensSystemTurn(t *testing.T) {
	p := ingest.NewProjector()
	ev, err := ingest.ParseEvent(1, model.Envelope{Payload: []byte(
		`{"hook_event_name":"UserPromptSubmit","session_id":"s","prompt_id":"p1","prompt":"<task-notification>x"}`)})
	if err != nil {
		t.Fatal(err)
	}
	d := p.Apply(ev)
	if len(d.Turns) != 1 || d.Turns[0].Origin != model.OriginSystem || d.Turns[0].ID != "p1" {
		t.Fatalf("turns = %+v", d.Turns)
	}
}

// A background report joins the ended turn and reopens it until its own Stop.
func TestSystemPromptReopensTurnUntilItsStop(t *testing.T) {
	p := ingest.NewProjector()
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	var turn model.Turn
	for i, e := range []string{
		`{"hook_event_name":"UserPromptSubmit","session_id":"s","prompt_id":"p1","prompt":"go"}`,
		`{"hook_event_name":"Stop","session_id":"s","prompt_id":"p1"}`,
		`{"hook_event_name":"UserPromptSubmit","session_id":"s","prompt_id":"p2","prompt":"<task-notification>done"}`,
		`{"hook_event_name":"Stop","session_id":"s","prompt_id":"p2"}`,
	} {
		ev, err := ingest.ParseEvent(int64(i+1), model.Envelope{ReceivedAt: at.Add(time.Duration(i) * time.Second), Payload: []byte(e)})
		if err != nil {
			t.Fatal(err)
		}
		p.Apply(ev)
		turns := p.All()[0].Turns
		if len(turns) != 1 {
			t.Fatalf("after event %d: %d turns", i, len(turns))
		}
		turn = turns[0]
		if open := turn.EndedAt == nil; open != (i%2 == 0) {
			t.Fatalf("after event %d: ended_at = %v", i, turn.EndedAt)
		}
	}
	if !turn.EndedAt.Equal(at.Add(3 * time.Second)) {
		t.Fatalf("ended_at = %v, want the second Stop", turn.EndedAt)
	}
}

// With two Agent calls of the same type, the provisional guess may pick the
// wrong one; PostToolUse(Agent).tool_response.agentId repairs it.
func TestAgentParentIsRepairedByPostToolUse(t *testing.T) {
	events := []string{
		`{"hook_event_name":"UserPromptSubmit","session_id":"s","prompt_id":"p","prompt":"go"}`,
		`{"hook_event_name":"PreToolUse","session_id":"s","prompt_id":"p","tool_name":"Agent","tool_use_id":"T1","tool_input":{"subagent_type":"lister"}}`,
		`{"hook_event_name":"PreToolUse","session_id":"s","prompt_id":"p","tool_name":"Agent","tool_use_id":"T2","tool_input":{"subagent_type":"lister"}}`,
		`{"hook_event_name":"SubagentStart","session_id":"s","prompt_id":"p","agent_id":"B","agent_type":"lister"}`,
		`{"hook_event_name":"SubagentStart","session_id":"s","prompt_id":"p","agent_id":"A","agent_type":"lister"}`,
		`{"hook_event_name":"PostToolUse","session_id":"s","prompt_id":"p","tool_name":"Agent","tool_use_id":"T1","tool_response":{"agentId":"A"}}`,
	}
	p := ingest.NewProjector()
	var last model.Delta
	for i, e := range events {
		ev, err := ingest.ParseEvent(int64(i+1), model.Envelope{Payload: []byte(e)})
		if err != nil {
			t.Fatal(err)
		}
		last = p.Apply(ev)
	}
	parents := map[string]string{}
	for _, sp := range p.All()[0].Spans {
		parents[sp.ID] = sp.ParentID
	}
	if parents["agent:A"] != "T1" || parents["agent:B"] != "T2" {
		t.Fatalf("parents = %v", parents)
	}
	changed := map[string]bool{}
	for _, sp := range last.Spans {
		changed[sp.ID] = true
	}
	if !changed["agent:A"] || !changed["agent:B"] {
		t.Fatalf("repair delta lacks agent spans: %+v", last.Spans)
	}
}
