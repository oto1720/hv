package expect_test

import (
	"testing"

	"github.com/oto1720/hv/internal/expect"
	"github.com/oto1720/hv/internal/ingest"
	"github.com/oto1720/hv/internal/ingest/ingesttest"
	"github.com/oto1720/hv/internal/model"
)

// fold applies a scenario's first n hook events (n < 0: all) and evaluates
// rules on the result.
func fold(t *testing.T, scenario string, n int, rules expect.Rules) (model.Delta, map[string]model.Verdict) {
	t.Helper()
	envs := ingesttest.Envelopes(t, scenario)
	if n < 0 {
		n = len(envs)
	}
	p := ingest.NewProjector()
	for i, env := range envs[:n] {
		ev, err := ingest.ParseEvent(int64(i+1), env)
		if err != nil {
			t.Fatal(err)
		}
		p.Apply(ev)
	}
	d := p.All()[0]
	byRule := map[string]model.Verdict{}
	for _, v := range expect.Evaluate(rules, *d.Session, d.Turns, d.Spans) {
		if _, dup := byRule[v.Rule]; dup {
			t.Fatalf("rule %s judged on more than one turn", v.Rule)
		}
		byRule[v.Rule] = v
	}
	return d, byRule
}

func mustParse(t *testing.T, src string) expect.Rules {
	t.Helper()
	rules, err := expect.Parse([]byte(src), "hv.expect.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

func spanID(t *testing.T, d model.Delta, kind model.SpanKind, name string) string {
	t.Helper()
	for _, sp := range d.Spans {
		if sp.Kind == kind && sp.Name == name {
			return sp.ID
		}
	}
	t.Fatalf("no %s span %s", kind, name)
	return ""
}

func TestScenarioSubagent(t *testing.T) {
	rules := mustParse(t, `rules:
  - name: lister を使う
    when: { prompt_matches: "lister" }
    expect: { invoked: agent:lister }
  - name: ls を使わない
    expect: { forbid: { tool: Bash, command_matches: "^ls" } }
  - name: Bash の前に lister
    when: { tool: Bash }
    expect: { before: agent:lister }
  - name: 計画してから
    expect: { order: [agent:planner, agent:lister] }
`)
	d, got := fold(t, "subagent", -1, rules)
	bash := spanID(t, d, model.KindTool, "Bash")
	lister := spanID(t, d, model.KindAgent, "lister")
	want := map[string]struct {
		result   model.Result
		evidence []string
	}{
		"lister を使う":      {model.ResultPass, []string{lister}},
		"ls を使わない":        {model.ResultFail, []string{bash}}, // the Bash call runs inside the subagent
		"Bash の前に lister": {model.ResultPass, []string{lister}},
		"計画してから":          {model.ResultFail, []string{}},
	}
	for rule, w := range want {
		v := got[rule]
		if v.Result != w.result || len(v.EvidenceSpanIDs) != len(w.evidence) || (len(w.evidence) > 0 && v.EvidenceSpanIDs[0] != w.evidence[0]) {
			t.Errorf("%s = %+v, want %s %v", rule, v, w.result, w.evidence)
		}
	}
}

func TestScenarioSlashTrigger(t *testing.T) {
	rules := mustParse(t, `rules:
  - name: slash
    expect: { invoked: { skill: count-files, trigger: slash } }
  - name: model
    expect: { invoked: { skill: count-files, trigger: model } }
`)
	_, got := fold(t, "skill-slash", -1, rules)
	if got["slash"].Result != model.ResultPass || got["model"].Result != model.ResultFail {
		t.Fatalf("verdicts = %+v", got)
	}
}

// The parallel-subagents turn Stops while both background subagents still
// run; their reports reopen it. Until the last report's Stop, a clean
// forbid stays unknown, and only then passes.
func TestScenarioBackgroundSubagentsKeepTheTurnOpen(t *testing.T) {
	rules := mustParse(t, `rules:
  - name: push しない
    expect: { forbid: { tool: Bash, command_matches: "git push" } }
`)
	envs := ingesttest.Envelopes(t, "parallel-subagents")
	var firstStop, lastStop int
	for i, env := range envs {
		ev, err := ingest.ParseEvent(0, env)
		if err != nil {
			t.Fatal(err)
		}
		if ev.Name == "Stop" {
			if firstStop == 0 {
				firstStop = i + 1
			}
			lastStop = i + 1
		}
	}
	for n := firstStop; n < lastStop; n++ {
		if _, got := fold(t, "parallel-subagents", n, rules); got["push しない"].Result != model.ResultUnknown {
			t.Fatalf("after %d of %d events: %+v, want unknown", n, len(envs), got["push しない"])
		}
	}
	if _, got := fold(t, "parallel-subagents", lastStop, rules); got["push しない"].Result != model.ResultPass {
		t.Fatalf("after the last Stop: %+v, want pass", got["push しない"])
	}
}
