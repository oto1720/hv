package expect_test

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oto1720/hv/internal/expect"
	"github.com/oto1720/hv/internal/model"
)

var t0 = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

func ended(sec int) *time.Time { t := at(sec); return &t }

func tool(id, name string, sec int, attrs map[string]string) model.Span {
	var raw json.RawMessage
	if attrs != nil {
		raw, _ = json.Marshal(attrs)
	}
	return model.Span{ID: id, SessionID: "s", TurnID: "t1", Kind: model.KindTool, Name: name, StartedAt: at(sec), EndedAt: ended(sec), Status: model.StatusOK, Attrs: raw}
}

func skill(id, name string, trigger model.Trigger, sec int) model.Span {
	return model.Span{ID: id, SessionID: "s", TurnID: "t1", Kind: model.KindSkill, Name: name, Trigger: trigger, StartedAt: at(sec), EndedAt: ended(sec), Status: model.StatusOK}
}

func agent(id, name string, sec int, running bool) model.Span {
	sp := model.Span{ID: id, SessionID: "s", TurnID: "t1", Kind: model.KindAgent, Name: name, AgentID: id, StartedAt: at(sec), EndedAt: ended(sec + 1), Status: model.StatusOK}
	if running {
		sp.EndedAt, sp.Status = nil, model.StatusRunning
	}
	return sp
}

func ptr(s string) *string { return &s }

type turnState int

const (
	settled turnState = iota
	open              // no Stop yet
)

type row struct {
	name     string
	rule     string // body of one rule, indented under "- name: r"
	spans    []model.Span
	state    turnState
	prompt   *string // nil: "実装して"
	redacted bool    // prompt not stored
	over     bool    // the session ended
	want     model.Result
	evidence []string // nil: not checked
	message  string   // substring; "" not checked
	none     bool     // the rule does not apply: no verdict
}

func run(t *testing.T, rows []row) {
	t.Helper()
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			rules, err := expect.Parse([]byte("rules:\n  - name: r\n"+r.rule), "hv.expect.yaml")
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			turn := model.Turn{ID: "t1", SessionID: "s", Prompt: ptr("実装して"), StartedAt: at(0), EndedAt: ended(100)}
			if r.prompt != nil {
				turn.Prompt = r.prompt
			}
			if r.redacted {
				turn.Prompt = nil
			}
			if r.state == open {
				turn.EndedAt = nil
			}
			session := model.Session{ID: "s", CWD: "/w"}
			if r.over {
				session.EndedAt = ended(200)
			}
			got := expect.Evaluate(rules, session, []model.Turn{turn}, r.spans)
			if r.none {
				if len(got) != 0 {
					t.Fatalf("want no verdict, got %+v", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("want 1 verdict, got %+v", got)
			}
			v := got[0]
			if v.TurnID != "t1" || v.Rule != "r" || v.Result != r.want {
				t.Fatalf("verdict = %+v, want %s", v, r.want)
			}
			if v.EvidenceSpanIDs == nil {
				t.Fatal("evidence_span_ids is nil")
			}
			if r.evidence != nil && !reflect.DeepEqual(v.EvidenceSpanIDs, r.evidence) {
				t.Fatalf("evidence = %v, want %v", v.EvidenceSpanIDs, r.evidence)
			}
			if !strings.Contains(v.Message, r.message) {
				t.Fatalf("message = %q, want it to contain %q", v.Message, r.message)
			}
		})
	}
}

func TestInvoked(t *testing.T) {
	const both = "    expect: { invoked: [agent:planner, skill:kotlin-style] }\n"
	run(t, []row{
		{name: "all present", rule: both, spans: []model.Span{agent("a1", "planner", 1, false), skill("k1", "kotlin-style", model.TriggerModel, 2)},
			want: model.ResultPass, evidence: []string{"a1", "k1"}},
		{name: "one missing after the turn", rule: both, spans: []model.Span{agent("a1", "planner", 1, false)},
			want: model.ResultFail, evidence: []string{"a1"}, message: "skill:kotlin-style が呼ばれていません"},
		{name: "missing while the turn runs", rule: both, spans: []model.Span{agent("a1", "planner", 1, false)}, state: open,
			want: model.ResultUnknown, message: "ターンが続いています"},
		{name: "a running background subagent keeps the turn open", rule: both, spans: []model.Span{agent("a1", "planner", 1, true)},
			want: model.ResultUnknown},
		{name: "a subagent that ended after the Stop has a report pending", rule: both,
			spans: []model.Span{func() model.Span { a := agent("a1", "planner", 1, false); a.EndedAt = ended(150); return a }()}, want: model.ResultUnknown},
		{name: "met while the turn runs", rule: both, state: open,
			spans: []model.Span{agent("a1", "planner", 1, false), skill("k1", "kotlin-style", model.TriggerSlash, 2)}, want: model.ResultPass},
		{name: "plugin skill by its short name", rule: "    expect: { invoked: skill:poteto-mode }\n",
			spans: []model.Span{skill("k1", "pstack:poteto-mode", model.TriggerSlash, 1)}, want: model.ResultPass},
		{name: "short span name by the plugin name", rule: "    expect: { invoked: skill:pstack:poteto-mode }\n",
			spans: []model.Span{skill("k1", "poteto-mode", model.TriggerModel, 1)}, want: model.ResultPass},
		{name: "another plugin's skill does not match", rule: "    expect: { invoked: skill:a:x }\n",
			spans: []model.Span{skill("k1", "b:x", model.TriggerModel, 1)}, want: model.ResultFail},
		{name: "trigger narrows", rule: "    expect: { invoked: {skill: kotlin-style, trigger: slash} }\n",
			spans: []model.Span{skill("k1", "kotlin-style", model.TriggerModel, 1)}, want: model.ResultFail},
		{name: "prompt does not match: no verdict", rule: "    when: { prompt_matches: \"レビュー\" }\n" + both, none: true},
		{name: "redacted prompt", rule: "    when: { prompt_matches: \"実装\" }\n" + both, redacted: true,
			want: model.ResultUnknown, message: "prompt_matches"},
		{name: "when tool absent: no verdict", rule: "    when: { tool: Edit }\n" + both, spans: []model.Span{tool("b1", "Bash", 1, map[string]string{"command": "ls"})}, none: true},
	})
}

func TestBeforeStop(t *testing.T) {
	const rule = "    expect: { before_stop: agent:reviewer }\n"
	run(t, []row{
		{name: "present", rule: rule, spans: []model.Span{agent("a1", "reviewer", 5, false)}, want: model.ResultPass, evidence: []string{"a1"}},
		{name: "found mid-turn", rule: rule, state: open, spans: []model.Span{agent("a1", "reviewer", 5, false)}, want: model.ResultPass},
		{name: "absent after the turn", rule: rule, want: model.ResultFail, message: "ターンが終わる前に agent:reviewer がありません"},
		{name: "absent while the turn runs", rule: rule, state: open, want: model.ResultUnknown},
		{name: "started after the last Stop", rule: rule, over: true, spans: []model.Span{agent("a1", "reviewer", 101, false)}, want: model.ResultFail},
		{name: "a session that ended settles an open turn", rule: rule, over: true, state: open, want: model.ResultFail},
	})
}

func TestOrder(t *testing.T) {
	const rule = "    expect: { order: [agent:planner, agent:implementer] }\n"
	run(t, []row{
		{name: "in order", rule: rule, spans: []model.Span{agent("p", "planner", 1, false), agent("i", "implementer", 3, false)},
			want: model.ResultPass, evidence: []string{"p", "i"}, message: "agent:planner → agent:implementer"},
		{name: "subsequence with noise", rule: rule,
			spans: []model.Span{agent("i0", "implementer", 0, false), agent("p", "planner", 1, false), tool("b", "Bash", 2, nil), agent("i", "implementer", 3, false)},
			want:  model.ResultPass, evidence: []string{"p", "i"}},
		{name: "reversed", rule: rule, spans: []model.Span{agent("i", "implementer", 1, false), agent("p", "planner", 3, false)},
			want: model.ResultFail, evidence: []string{"p", "i"}, message: "agent:planner のあとに agent:implementer がありません"},
		{name: "first missing", rule: rule, spans: []model.Span{agent("i", "implementer", 1, false)},
			want: model.ResultFail, message: "agent:planner が呼ばれていません"},
		{name: "second not yet", rule: rule, state: open, spans: []model.Span{agent("p", "planner", 1, false)},
			want: model.ResultUnknown, evidence: []string{"p"}},
		{name: "same start time breaks ties by id", rule: rule, spans: []model.Span{agent("b", "planner", 1, false), agent("a", "implementer", 1, false)},
			want: model.ResultFail},
	})
}

func TestBefore(t *testing.T) {
	const rule = "    when: { tool: Edit, path: \"**/*.kt\" }\n    expect: { before: skill:kotlin-style }\n"
	edit := func(id string, sec int, path string) model.Span {
		return tool(id, "Edit", sec, map[string]string{"file_path": path})
	}
	run(t, []row{
		{name: "skill first", rule: rule, spans: []model.Span{skill("k", "kotlin-style", model.TriggerModel, 1), edit("e", 2, "/w/src/Foo.kt")},
			want: model.ResultPass, evidence: []string{"k"}, message: "Edit(src/Foo.kt) の前に skill:kotlin-style があります"},
		{name: "skill after the edit", rule: rule, spans: []model.Span{edit("e", 1, "/w/src/Foo.kt"), skill("k", "kotlin-style", model.TriggerModel, 2)},
			want: model.ResultFail, evidence: []string{"e"}, message: "Edit(src/Foo.kt) の前に skill:kotlin-style がありません"},
		{name: "decided while the turn runs", rule: rule, state: open, spans: []model.Span{edit("e", 1, "/w/src/Foo.kt")},
			want: model.ResultFail},
		{name: "every anchor is checked", rule: rule,
			spans: []model.Span{edit("e1", 1, "/w/A.kt"), skill("k", "kotlin-style", model.TriggerModel, 2), edit("e2", 3, "/w/B.kt"), edit("e3", 4, "/w/C.kt")},
			want:  model.ResultFail, evidence: []string{"e1"}},
		{name: "two anchors met", rule: rule,
			spans: []model.Span{skill("k", "kotlin-style", model.TriggerModel, 0), edit("e1", 1, "/w/A.kt"), edit("e2", 3, "/w/b/B.kt")},
			want:  model.ResultPass, message: "2 件すべての前に"},
		{name: "outside cwd matched by absolute path", rule: rule, spans: []model.Span{edit("e", 1, "/tmp/X.kt")},
			want: model.ResultFail, message: "Edit(/tmp/X.kt)"},
		{name: "other files: no verdict", rule: rule, spans: []model.Span{edit("e", 1, "/w/README.md")}, none: true},
		{name: "edit without file_path", rule: rule, spans: []model.Span{tool("e", "Edit", 1, nil)},
			want: model.ResultUnknown, message: "file_path が記録されていない"},
		{name: "anchor in a subagent counts", rule: rule,
			spans: []model.Span{agent("a", "implementer", 0, false), func() model.Span { s := edit("e", 2, "/w/A.kt"); s.ParentID, s.AgentID = "a", "a"; return s }()},
			want:  model.ResultFail},
	})
}

func TestAfter(t *testing.T) {
	const rule = "    when: { skill: release-check }\n    expect: { after: { tool: Bash, command_matches: \"test\" } }\n"
	bash := func(id string, sec int, cmd string) model.Span {
		return tool(id, "Bash", sec, map[string]string{"command": cmd})
	}
	run(t, []row{
		{name: "test after", rule: rule, spans: []model.Span{skill("k", "release-check", model.TriggerSlash, 1), bash("b", 2, "go test ./...")},
			want: model.ResultPass, evidence: []string{"b"}},
		{name: "test only before", rule: rule, spans: []model.Span{bash("b", 1, "go test ./..."), skill("k", "release-check", model.TriggerSlash, 2)},
			want: model.ResultFail, evidence: []string{"k"}, message: "skill:release-check のあとに Bash(command~/test/) がありません"},
		{name: "not yet", rule: rule, state: open, spans: []model.Span{skill("k", "release-check", model.TriggerSlash, 1)},
			want: model.ResultUnknown, evidence: []string{"k"}},
		{name: "command not recorded", rule: rule, spans: []model.Span{skill("k", "release-check", model.TriggerSlash, 1), tool("b", "Bash", 2, nil)},
			want: model.ResultUnknown, evidence: []string{"b"}, message: "command"},
	})
}

func TestForbid(t *testing.T) {
	const rule = "    expect: { forbid: [{tool: Bash, command_matches: \"git push.*main\"}, agent:yolo] }\n"
	bash := func(id string, sec int, cmd string) model.Span {
		return tool(id, "Bash", sec, map[string]string{"command": cmd})
	}
	run(t, []row{
		{name: "violated", rule: rule, spans: []model.Span{bash("b1", 1, "git push origin main"), bash("b2", 2, "ls"), agent("y", "yolo", 3, false)},
			want: model.ResultFail, evidence: []string{"b1", "y"}, message: "禁止されている Bash(git push origin main) があります（ほか 1 件）"},
		{name: "violated mid-turn", rule: rule, state: open, spans: []model.Span{bash("b1", 1, "git push origin main")}, want: model.ResultFail},
		{name: "clean", rule: rule, spans: []model.Span{bash("b", 1, "git push origin feature")}, want: model.ResultPass, evidence: []string{}},
		{name: "clean so far", rule: rule, state: open, want: model.ResultUnknown},
		{name: "command not recorded", rule: rule, spans: []model.Span{tool("b", "Bash", 1, nil)}, want: model.ResultUnknown, evidence: []string{"b"}},
		{name: "any tool by input", rule: "    expect: { forbid: { command_matches: \"rm -rf\" } }\n",
			spans: []model.Span{tool("r", "Read", 1, map[string]string{"file_path": "/w/a"}), bash("b", 2, "rm -rf /")},
			want:  model.ResultFail, evidence: []string{"b"}},
	})
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		name, src string
		want      []expect.Error
	}{
		{"yaml syntax", "rules:\n  - name: a\n   expect: x\n", []expect.Error{{Line: 3}}},
		{"unclosed flow mapping", "rules:\n  - name: a\n    expect: {x\n", []expect.Error{{Line: 3, Message: "YAML として読めません"}}},
		{"tab indent after a multi-line flow", "rules:\n  - name: a\n    expect: { invoked:\n      skill:a }\n\t- b\n", []expect.Error{{Line: 5}}},
		{"unknown top key", "rule:\n  - name: a\n", []expect.Error{{Line: 1, Message: "「rule」は書けません"}}},
		{"rules not a list", "rules: {}\n", []expect.Error{{Line: 1, Message: "リスト"}}},
		{"missing name", "rules:\n  - expect: { invoked: skill:a }\n", []expect.Error{{Line: 2, Message: "name がありません"}}},
		{"unknown rule key", "rules:\n  - name: a\n    exepct: { invoked: skill:a }\n", []expect.Error{{Line: 3, Message: "「exepct」は書けません"}}},
		{"no expect kind", "rules:\n  - name: a\n    expect: {}\n", []expect.Error{{Line: 3, Message: "どれかを1つ"}}},
		{"two expect kinds", "rules:\n  - name: a\n    expect:\n      invoked: skill:a\n      forbid: tool:Bash\n", []expect.Error{{Line: 4, Message: "invoked と forbid"}}},
		{"bad target string", "rules:\n  - name: a\n    expect: { invoked: kotlin-style }\n", []expect.Error{{Line: 3, Message: "agent:名前"}}},
		{"bad regex", "rules:\n  - name: a\n    expect:\n      forbid: { tool: Bash, command_matches: \"git push(\" }\n", []expect.Error{{Line: 4, Message: "正規表現"}}},
		{"bad glob", "rules:\n  - name: a\n    when:\n      tool: Edit\n      path: \"src/[a.kt\"\n    expect: { before: skill:k }\n", []expect.Error{{Line: 5, Message: "path のパターン"}}},
		{"order needs a list", "rules:\n  - name: a\n    expect: { order: agent:x }\n", []expect.Error{{Line: 3, Message: "リスト"}}},
		{"before needs a when span", "rules:\n  - name: a\n    when: { prompt_matches: x }\n    expect: { before: skill:k }\n", []expect.Error{{Line: 4, Message: "when"}}},
		{"trigger on a tool", "rules:\n  - name: a\n    expect: { invoked: { tool: Bash, trigger: slash } }\n", []expect.Error{{Line: 3, Message: "trigger は skill"}}},
		{"bad trigger", "rules:\n  - name: a\n    expect:\n      invoked: { skill: x, trigger: auto }\n", []expect.Error{{Line: 4, Message: "slash か model"}}},
		{"tool and skill", "rules:\n  - name: a\n    when: { tool: Edit, skill: x }\n    expect: { invoked: skill:a }\n", []expect.Error{{Line: 3, Message: "tool と skill"}}},
		{"wrong type", "rules:\n  - name: [a]\n    expect: { invoked: skill:a }\n", []expect.Error{{Line: 2, Message: "name には文字列"}}},
		{"duplicate name", "rules:\n  - name: a\n    expect: { invoked: skill:a }\n  - name: a\n    expect: { invoked: skill:b }\n", []expect.Error{{Line: 4, Message: "重複"}}},
		{"errors in two rules", "rules:\n  - name: a\n    expect: {}\n  - name: b\n    expect: { invoked: x }\n", []expect.Error{{Line: 3}, {Line: 5}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := expect.Parse([]byte(c.src), "hv.expect.yaml")
			var errs *expect.Errors
			if !errors.As(err, &errs) {
				t.Fatalf("want *Errors, got %v", err)
			}
			if len(errs.List) != len(c.want) {
				t.Fatalf("errors = %+v, want %d", errs.List, len(c.want))
			}
			for i, w := range c.want {
				g := errs.List[i]
				if g.Line != w.Line || !strings.Contains(g.Message, w.Message) {
					t.Errorf("error %d = %d: %q, want %d: …%s…", i, g.Line, g.Message, w.Line, w.Message)
				}
			}
			if !strings.HasPrefix(err.Error(), "hv.expect.yaml:") {
				t.Errorf("Error() = %q", err.Error())
			}
		})
	}
}

func TestParseSpecExample(t *testing.T) {
	src := `rules:
  - name: 実装前に計画を立てる
    when: { prompt_matches: "実装|作って" }
    expect:
      order: [agent:planner, agent:implementer]
  - name: Kotlinを編集したら規約skillを先に読む
    when: { tool: Edit, path: "**/*.kt" }
    expect:
      before: skill:kotlin-style
  - name: 終了前にレビューする
    expect:
      before_stop: agent:reviewer
  - name: mainに直接pushしない
    expect:
      forbid: { tool: Bash, command_matches: "git push.*main" }
  - name: release-checkを使ったらテストを実行する
    when: { skill: release-check }
    expect:
      after: { tool: Bash, command_matches: "test" }
`
	rules, err := expect.Parse([]byte(src), "hv.expect.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var lines []int
	for _, r := range rules {
		lines = append(lines, r.Line)
	}
	if !reflect.DeepEqual(lines, []int{2, 6, 10, 13, 16}) {
		t.Fatalf("rule lines = %v", lines)
	}
	if rules, err := expect.Parse(nil, "x"); err != nil || len(rules) != 0 {
		t.Fatalf("empty file: %v %v", rules, err)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := expect.Load(expect.Path(t.TempDir())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v", err)
	}
}

func TestGlob(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"**/*.kt", "Foo.kt", true},
		{"**/*.kt", "src/a/Foo.kt", true},
		{"**/*.kt", "/tmp/Foo.kt", true},
		{"**/*.kt", "src/Foo.kts", false},
		{"src/*.kt", "src/a/Foo.kt", false},
		{"src/**", "src/a/b.go", true},
		{"src/**/test_*.py", "src/test_a.py", true},
		{"?.md", "a.md", true},
		{"?.md", "ab.md", false},
		{"[!a]x", "bx", true},
		{"[!a]x", "ax", false},
		{"a.b(c)+", "a.b(c)+", true},
		{"ドキュメント/*.md", "ドキュメント/読む.md", true},
	}
	for _, c := range cases {
		g, err := expect.CompileGlob(c.pattern)
		if err != nil {
			t.Fatalf("%s: %v", c.pattern, err)
		}
		if got := g.Match(c.path); got != c.want {
			t.Errorf("%s ~ %s = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}

// Verdicts come per turn in index order, then in rule order, and turns a
// rule does not concern are left out.
func TestEvaluateOrdersByTurnThenRule(t *testing.T) {
	rules, err := expect.Parse([]byte(`rules:
  - name: b
    expect: { forbid: tool:Bash }
  - name: a
    when: { prompt_matches: "^2" }
    expect: { invoked: tool:Bash }
`), "x")
	if err != nil {
		t.Fatal(err)
	}
	turns := []model.Turn{
		{ID: "t2", Index: 1, Prompt: ptr("2nd"), EndedAt: ended(20)},
		{ID: "t1", Index: 0, Prompt: ptr("1st"), EndedAt: ended(10)},
	}
	b := tool("x", "Bash", 15, map[string]string{"command": "ls"})
	b.TurnID = "t2"
	got := expect.Evaluate(rules, model.Session{ID: "s"}, turns, []model.Span{b})
	var keys []string
	for _, v := range got {
		keys = append(keys, v.TurnID+"/"+v.Rule+"/"+string(v.Result))
	}
	want := []string{"t1/b/pass", "t2/b/fail", "t2/a/pass"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("verdicts = %v, want %v", keys, want)
	}
}
