package ingest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/oto1720/hv/internal/ingest"
	"github.com/oto1720/hv/internal/ingest/ingesttest"
	"github.com/oto1720/hv/internal/model"
	"github.com/oto1720/hv/internal/store"
)

func transcriptDir(scenario string) string {
	return filepath.Join(ingesttest.Root(), scenario, "transcript")
}

// importScenario imports a scenario into a fresh store, hooks first when
// withHooks, and returns the single session as a client reads it back.
func importScenario(t *testing.T, scenario string, withHooks, redact bool) (model.Delta, *store.Store) {
	t.Helper()
	st := openStore(t)
	svc := ingest.NewService(st, nil)
	if withHooks {
		for _, env := range ingesttest.Envelopes(t, scenario) {
			if _, err := svc.Ingest(env); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := svc.ImportTranscripts(transcriptDir(scenario), redact); err != nil {
		t.Fatal(err)
	}
	_, dumps := contents(t, st)
	if len(dumps) != 1 {
		t.Fatalf("want 1 session, got %d", len(dumps))
	}
	d := dumps[0]
	return model.Delta{SessionID: d.Session.ID, Session: &d.Session, Turns: d.Turns, Spans: d.Spans}, st
}

// The transcript alone gives the hook tree (TestSpanTrees), except that a
// tool call made under a skill's instructions (attributionSkill) nests under
// that skill, and a permission-blocked Write ends in error (its tool_result
// says is_error) instead of staying pending.
var transcriptTrees = map[string]string{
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
    tool Write error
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
    tool Write error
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
	// The transcript also records a task notification queued just before
	// /exit (prompt 08d342bf, never answered, no UserPromptSubmit): a third
	// system prompt in turn 1.
	"interactive": `
agent main ok
turn 0 human prompts=1
  skill count-files slash ok
    tool Bash ok
turn 1 human prompts=3
  skill haiku-poet model ok
    tool Write ok
    tool Agent ok
      agent lister ok
        tool Bash ok
        tool SubagentHandback ok
`,
	// No attributionSkill inside subagents, so no nesting there.
	"skill-in-subagent": `
agent main ok
turn 0 human prompts=1
  tool Agent ok
    agent general-purpose ok
      skill haiku-poet model ok
      tool Write error
`,
}

func TestTranscriptOnlyTrees(t *testing.T) {
	for _, sc := range ingesttest.Scenarios(t) {
		want, ok := transcriptTrees[sc]
		if !ok {
			t.Errorf("scenario %s has no expected transcript tree", sc)
			continue
		}
		t.Run(sc, func(t *testing.T) {
			d, _ := importScenario(t, sc, false, false)
			if got := render(d); got != strings.TrimPrefix(want, "\n") {
				t.Errorf("tree mismatch\n--- got\n%s--- want\n%s", got, strings.TrimPrefix(want, "\n"))
			}
			if d.Session.EndedAt == nil {
				t.Error("a transcript-only session should end at its last record")
			}
		})
	}
}

// hv eval folds a transcript in memory; it must give what hv import stores.
func TestProjectTranscriptsMatchesImport(t *testing.T) {
	for _, sc := range ingesttest.Scenarios(t) {
		t.Run(sc, func(t *testing.T) {
			mains, _ := filepath.Glob(filepath.Join(ingesttest.Root(), sc, "transcript", "*.jsonl"))
			if len(mains) != 1 {
				t.Fatalf("main transcripts: %v", mains)
			}
			ds, err := ingest.ProjectTranscripts(mains[0])
			if err != nil || len(ds) != 1 {
				t.Fatalf("got %d sessions, err %v", len(ds), err)
			}
			if got, want := render(ds[0]), strings.TrimPrefix(transcriptTrees[sc], "\n"); got != want {
				t.Errorf("tree mismatch\n--- got\n%s--- want\n%s", got, want)
			}
		})
	}
}

func spanIDs(d model.Delta) []string {
	var ids []string
	for _, sp := range d.Spans {
		ids = append(ids, sp.ID)
	}
	sort.Strings(ids)
	return ids
}

// Hooks and transcript of one session merge into one span per call: the
// span set is the union of what each source alone yields, and the tree is
// the transcript tree.
func TestHookAndTranscriptMerge(t *testing.T) {
	for _, sc := range ingesttest.Scenarios(t) {
		t.Run(sc, func(t *testing.T) {
			hookOnly := project(t, sc)
			transcriptOnly, _ := importScenario(t, sc, false, false)
			merged, _ := importScenario(t, sc, true, false)

			union := map[string]bool{}
			for _, id := range append(spanIDs(hookOnly), spanIDs(transcriptOnly)...) {
				union[id] = true
			}
			if got := spanIDs(merged); len(got) != len(union) {
				t.Errorf("merged has %d spans, union of sources has %d: %v", len(got), len(union), got)
			}
			if got, want := render(merged), strings.TrimPrefix(transcriptTrees[sc], "\n"); got != want {
				t.Errorf("merged tree\n--- got\n%s--- want\n%s", got, want)
			}
		})
	}
}

func hookEv(t *testing.T, at time.Time, payload string) model.Event {
	t.Helper()
	ev, err := ingest.ParseEvent(0, model.Envelope{ReceivedAt: at, Source: model.SourceHook, Payload: []byte(payload)})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func trEv(t *testing.T, at time.Time, payload string) model.Event {
	t.Helper()
	ev, err := ingest.ParseEvent(0, model.Envelope{ReceivedAt: at, Source: model.SourceTranscript, Payload: []byte(payload)})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

var t0 = time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

// meta.json names the Agent call that spawned each agent, even when the
// hooks alone would guess wrong (two calls of one type, starts out of order,
// no PostToolUse yet).
func TestMetaJSONParentIsDefinitive(t *testing.T) {
	events := []model.Event{
		hookEv(t, at(0), `{"hook_event_name":"UserPromptSubmit","session_id":"s","prompt_id":"p","prompt":"go"}`),
		hookEv(t, at(1), `{"hook_event_name":"PreToolUse","session_id":"s","prompt_id":"p","tool_name":"Agent","tool_use_id":"T1","tool_input":{"subagent_type":"lister"}}`),
		hookEv(t, at(2), `{"hook_event_name":"PreToolUse","session_id":"s","prompt_id":"p","tool_name":"Agent","tool_use_id":"T2","tool_input":{"subagent_type":"lister"}}`),
		hookEv(t, at(3), `{"hook_event_name":"SubagentStart","session_id":"s","prompt_id":"p","agent_id":"B","agent_type":"lister"}`),
		hookEv(t, at(4), `{"hook_event_name":"SubagentStart","session_id":"s","prompt_id":"p","agent_id":"A","agent_type":"lister"}`),
		trEv(t, at(9), `{"agentId":"A","sessionId":"s","meta":{"agentType":"lister","description":"x","toolUseId":"T1"}}`),
		trEv(t, at(9), `{"agentId":"B","sessionId":"s","meta":{"agentType":"lister","description":"y","toolUseId":"T2"}}`),
	}
	parents := map[string]string{}
	for _, sp := range ingest.Project("s", events).All().Spans {
		parents[sp.ID] = sp.ParentID
	}
	if parents["agent:A"] != "T1" || parents["agent:B"] != "T2" {
		t.Fatalf("parents = %v", parents)
	}
}

func turnShape(d model.Delta) []string {
	var out []string
	for _, tr := range d.Turns {
		out = append(out, string(tr.Origin)+":"+strings.Join(tr.PromptIDs, ","))
	}
	return out
}

// The transcript's turnOrigin decides whether a prompt opens a turn, over
// the hook-side prefix guess, wherever the record sorts in the fold.
func TestTurnOriginBeatsPrefixGuess(t *testing.T) {
	// A peer message whose text has no known system prefix: the hook alone
	// takes it for a human prompt.
	hookPrompt := `{"hook_event_name":"UserPromptSubmit","session_id":"s","prompt_id":"p2","prompt":"[Subagent hand-back] done"}`
	events := []model.Event{
		hookEv(t, at(0), `{"hook_event_name":"UserPromptSubmit","session_id":"s","prompt_id":"p1","prompt":"build it"}`),
		hookEv(t, at(10), hookPrompt),
	}
	if got := turnShape(ingest.Project("s", events).All()); !reflect.DeepEqual(got, []string{"human:p1", "human:p2"}) {
		t.Fatalf("hook only: %v", got)
	}
	transcript := trEv(t, at(11), `{"type":"user","uuid":"u2","timestamp":"x","sessionId":"s","promptId":"p2","turnOrigin":"peer","isMeta":true,"message":{"role":"user","content":"[Subagent hand-back] done"}}`)
	got := turnShape(ingest.Project("s", append(events, transcript)).All())
	if want := []string{"human:p1,p2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("with transcript: %v, want %v", got, want)
	}
}

// Without turnOrigin (2.1.163), the prefix table decides, for transcript
// prompts as for hook prompts.
func TestNoTurnOriginFallsBackToPrefixes(t *testing.T) {
	user := func(sec int, uuid, prompt, text string) model.Event {
		b, _ := json.Marshal(map[string]any{"type": "user", "uuid": uuid, "sessionId": "s", "promptId": prompt,
			"message": map[string]any{"role": "user", "content": text}})
		return trEv(t, at(sec), string(b))
	}
	events := []model.Event{
		user(0, "u1", "p1", "次のタスクを実装してほしい"),
		user(5, "u2", "p2", "<task-notification>\n<task-id>b1</task-id>"),
		user(9, "u3", "p3", "お願いします"),
	}
	got := turnShape(ingest.Project("s", events).All())
	if want := []string{"human:p1,p2", "human:p3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("turns = %v, want %v", got, want)
	}
}

// A typed command is a slash skill only when its expansion follows; a
// builtin such as /model has none and leaves no span and no turn.
func TestSlashDetection(t *testing.T) {
	rec := func(sec int, uuid, prompt string, meta bool, text string) model.Event {
		b, _ := json.Marshal(map[string]any{"type": "user", "uuid": uuid, "sessionId": "s", "promptId": prompt, "isMeta": meta,
			"message": map[string]any{"role": "user", "content": text}})
		return trEv(t, at(sec), string(b))
	}
	// The caveat of a builtin can carry a later timestamp than the command
	// itself (seen with /reload-plugins), and old builtins (/login, 2.1.163)
	// carry no promptId at all.
	events := []model.Event{
		rec(1, "u2", "p1", false, "<command-name>/model</command-name>\n<command-message>model</command-message>\n<command-args></command-args>"),
		rec(2, "u1", "p1", true, "<local-command-caveat>Caveat: ...</local-command-caveat>"),
		rec(3, "u3", "p1", false, "<local-command-stdout>Set model to Fable</local-command-stdout>"),
		rec(4, "u6", "", false, "<command-name>/login</command-name>\n<command-message>login</command-message>"),
		rec(5, "u7", "", true, "<local-command-caveat>Caveat: ...</local-command-caveat>"),
		rec(10, "u4", "p2", false, "<command-message>pstack:poteto-mode</command-message>\n<command-name>/pstack:poteto-mode</command-name>\n<command-args>fix it</command-args>"),
		rec(11, "u5", "p2", true, "Base directory for this skill: ..."),
	}
	d := ingest.Project("s", events).All()
	var skills []string
	for _, sp := range d.Spans {
		if sp.Kind == model.KindSkill {
			skills = append(skills, sp.ID+" "+sp.Name+" "+string(sp.Trigger))
		}
	}
	if want := []string{"slash:p2 pstack:poteto-mode slash"}; !reflect.DeepEqual(skills, want) {
		t.Fatalf("skills = %v, want %v", skills, want)
	}
	if len(d.Turns) != 1 || d.Turns[0].ID != "p2" || *d.Turns[0].Prompt != "/pstack:poteto-mode fix it" {
		t.Fatalf("turns = %+v", d.Turns)
	}
}

// copyTree copies dir to a temp dir and returns the copy.
func copyTree(t *testing.T, dir string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// Importing a growing transcript in steps stores each record once and ends
// where a one-shot import of the final files ends. A re-run changes nothing.
func TestIncrementalImport(t *testing.T) {
	src := transcriptDir("parallel-subagents")
	work := copyTree(t, src)
	mains, _ := filepath.Glob(filepath.Join(work, "*.jsonl"))
	full, err := os.ReadFile(mains[0])
	if err != nil {
		t.Fatal(err)
	}
	// Cut mid-line: the torn last line must wait for its newline.
	cut := len(full) / 2
	if err := os.WriteFile(mains[0], full[:cut], 0o600); err != nil {
		t.Fatal(err)
	}

	st := openStore(t)
	var resets int
	svc := ingest.NewService(st, func(d model.Delta) {
		if d.Reset {
			resets++
		}
	})
	first, err := svc.ImportTranscripts(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mains[0], full, 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := svc.ImportTranscripts(work, false)
	if err != nil {
		t.Fatal(err)
	}
	if second.Records == 0 || resets != 2 {
		t.Fatalf("second import: %+v, resets=%d", second, resets)
	}

	oneShot := openStore(t)
	want, err := ingest.NewService(oneShot, nil).ImportTranscripts(src, false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Records+second.Records != want.Records {
		t.Fatalf("stepwise stored %d+%d records, one-shot %d", first.Records, second.Records, want.Records)
	}
	l1, c1 := contents(t, st)
	l2, c2 := contents(t, oneShot)
	if !reflect.DeepEqual(c1, c2) || len(l1) != len(l2) {
		t.Fatal("stepwise import differs from one-shot import")
	}

	again, err := svc.ImportTranscripts(work, false)
	if err != nil {
		t.Fatal(err)
	}
	_, c3 := contents(t, st)
	if again.Records != 0 || again.Sessions != 0 || resets != 2 || !reflect.DeepEqual(c1, c3) {
		t.Fatalf("re-run changed something: %+v resets=%d", again, resets)
	}
}

// Under redact, prompt and tool bodies never reach the database, and the
// tree is unchanged.
func TestRedactedImport(t *testing.T) {
	d, st := importScenario(t, "skill-model", false, true)
	if got := render(d); got != strings.TrimPrefix(transcriptTrees["skill-model"], "\n") {
		t.Fatalf("redacted tree:\n%s", got)
	}
	if d.Turns[0].Prompt != nil {
		t.Errorf("prompt stored: %q", *d.Turns[0].Prompt)
	}
	err := st.EachRaw(d.SessionID, func(_ int64, env model.Envelope) error {
		for _, secret := range []string{"春をテーマに", "春風", `"content":"/Users`, "signature"} {
			if strings.Contains(string(env.Payload), secret) {
				t.Errorf("stored payload contains %q: %s", secret, env.Payload)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Without redact, records are kept except the fields hv never reads and the
// transcript on disk still has: toolUseResult and thinking signatures.
func TestImportDropsUnreadCopies(t *testing.T) {
	d, st := importScenario(t, "skill-model", false, false)
	if got := render(d); got != strings.TrimPrefix(transcriptTrees["skill-model"], "\n") {
		t.Fatalf("tree changed:\n%s", got)
	}
	sawToolResult := false
	err := st.EachRaw(d.SessionID, func(_ int64, env model.Envelope) error {
		p := string(env.Payload)
		for _, dropped := range []string{`"toolUseResult"`, `"signature"`} {
			if strings.Contains(p, dropped) {
				t.Errorf("stored payload contains %s", dropped)
			}
		}
		sawToolResult = sawToolResult || strings.Contains(p, `"tool_result"`)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sawToolResult {
		t.Fatal("tool_result blocks were dropped too")
	}
}
