package coverage_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/oto1720/hv/internal/coverage"
	"github.com/oto1720/hv/internal/ingest"
	"github.com/oto1720/hv/internal/ingest/ingesttest"
	"github.com/oto1720/hv/internal/model"
	"github.com/oto1720/hv/internal/store"
)

const lab = "/Users/user/hv-lab" // the cwd of every testdata scenario

// labStore holds every testdata scenario, hooks and transcripts merged.
func labStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "hv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := ingest.NewService(st, nil)
	for _, sc := range ingesttest.Scenarios(t) {
		for _, env := range ingesttest.Envelopes(t, sc) {
			if _, err := svc.Ingest(env); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := svc.ImportTranscripts(filepath.Join(ingesttest.Root(), sc, "transcript"), false); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func def(kind model.DefKind, name string, modelInvocable bool) model.Definition {
	return model.Definition{Kind: kind, Scope: model.ScopeProject, Name: name, ModelInvocable: modelInvocable, UserInvocable: true}
}

// labInventory is ~/hv-lab as scripts/mklab.sh builds it, plus a skill no
// scenario uses.
var labInventory = model.Inventory{Project: lab, Definitions: []model.Definition{
	def(model.DefAgent, "lister", true),
	def(model.DefSkill, "haiku-poet", true),
	def(model.DefSkill, "count-files", false),
	def(model.DefSkill, "git-peek", true),
	def(model.DefSkill, "unused", true),
	{Kind: model.DefClaudeMD, Scope: model.ScopeProject, Name: "CLAUDE.md"},
}}

func report(t *testing.T, st *store.Store, inv model.Inventory, since time.Time, past ...model.Inventory) coverage.Report {
	t.Helper()
	spans, err := st.InvocationSpans(lab, since)
	if err != nil {
		t.Fatal(err)
	}
	listings, err := st.RawPayloads(lab, ingest.EvTranscriptAttachment)
	if err != nil {
		t.Fatal(err)
	}
	return coverage.Compute(inv, spans, listings, past)
}

func counts(r coverage.Report) map[string]coverage.Counts {
	out := map[string]coverage.Counts{}
	for _, it := range r.Items {
		out[string(it.Kind)+" "+it.Name] = it.Counts
	}
	return out
}

func names(items []coverage.Item) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, string(it.Kind)+" "+it.Name)
	}
	return out
}

func unmatched(us []coverage.Unmatched) []string {
	out := []string{}
	for _, u := range us {
		out = append(out, fmt.Sprintf("%s %s x%d in %d", u.Kind, u.Name, u.Count, u.Sessions))
	}
	sort.Strings(out)
	return out
}

// Expected values come from the scenarios (docs/payloads.md, transcript
// trees): lister runs in subagent, nested-subagent, parallel-subagents and
// interactive; haiku-poet is chosen by Claude in skill-model, interactive and
// skill-in-subagent and typed in slash-model-invocable; count-files is typed
// in skill-slash and interactive; git-peek once each way.
func TestCoverageOverScenarios(t *testing.T) {
	st := labStore(t)
	r := report(t, st, labInventory, time.Time{})

	want := map[string]coverage.Counts{
		"agent lister":      {Total: 4},
		"skill haiku-poet":  {Total: 4, Slash: 1, Model: 3},
		"skill count-files": {Total: 2, Slash: 2},
		"skill git-peek":    {Total: 2, Slash: 1, Model: 1},
		"skill unused":      {},
	}
	if got := counts(r); !reflect.DeepEqual(got, want) {
		t.Errorf("counts:\n got %v\nwant %v", got, want)
	}
	if got := names(r.NeverInvoked); !reflect.DeepEqual(got, []string{"skill unused"}) {
		t.Errorf("never invoked: %v", got)
	}
	// general-purpose and Explore are Claude Code's own (builtInTypes,
	// meta.json isBuiltIn); nothing is undefined.
	if got := unmatched(r.BuiltinInvoked); !reflect.DeepEqual(got, []string{"agent Explore x1 in 1", "agent general-purpose x2 in 2"}) {
		t.Errorf("builtin: %v", got)
	}
	if len(r.UndefinedInvoked) != 0 {
		t.Errorf("undefined: %v", unmatched(r.UndefinedInvoked))
	}
	for _, it := range r.Items {
		if it.Counts.Total > 0 && it.LastInvokedAt == nil {
			t.Errorf("%s: invoked but no last_invoked_at", it.Name)
		}
	}
}

// A skill that is no longer defined is undefined, even though old sessions
// listed it to Claude, when a past inventory defined it. Without that
// history, a listed name without a plugin prefix reads as built-in.
func TestRemovedSkillIsUndefined(t *testing.T) {
	st := labStore(t)
	now := model.Inventory{Project: lab, Definitions: labInventory.Definitions[:1]} // git-peek and the others removed
	r := report(t, st, now, time.Time{}, labInventory)
	got := unmatched(r.UndefinedInvoked)
	want := []string{"skill count-files x2 in 2", "skill git-peek x2 in 2", "skill haiku-poet x4 in 4"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("undefined with history: %v", got)
	}

	r = report(t, st, now, time.Time{})
	if got := unmatched(r.BuiltinInvoked); len(got) != 4 { // the two agents, haiku-poet and git-peek: listed
		t.Errorf("builtin without history: %v", got)
	}
	// count-files is slash-only, so it was never listed: undefined either way.
	if got := unmatched(r.UndefinedInvoked); !reflect.DeepEqual(got, []string{"skill count-files x2 in 2"}) {
		t.Errorf("undefined without history: %v", got)
	}
}

func TestSinceDropsOlderInvocations(t *testing.T) {
	st := labStore(t)
	r := report(t, st, labInventory, time.Now())
	if got := names(r.NeverInvoked); len(got) != len(r.Items) {
		t.Errorf("everything is older than now, got never invoked %v", got)
	}
	if len(r.BuiltinInvoked)+len(r.UndefinedInvoked) != 0 {
		t.Error("unmatched invocations outside the period")
	}
}

// Plugin components are defined as "<plugin>:<name>"; spans may carry
// either form. A bare name two plugins define is ambiguous.
func TestPluginNamesMatchBareOrPrefixed(t *testing.T) {
	plugin := func(kind model.DefKind, p, name string) model.Definition {
		return model.Definition{Kind: kind, Scope: model.ScopePlugin, Plugin: p, Name: p + ":" + name, ModelInvocable: true, UserInvocable: true}
	}
	inv := model.Inventory{Definitions: []model.Definition{
		plugin(model.DefSkill, "kit", "plan"),
		plugin(model.DefCommand, "kit", "ship"),
		plugin(model.DefSkill, "kit", "review"),
		plugin(model.DefSkill, "other", "review"),
		plugin(model.DefAgent, "kit", "coder"),
	}}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	span := func(id string, kind model.SpanKind, name string, trigger model.Trigger) model.Span {
		return model.Span{ID: id, SessionID: "s1", Kind: kind, Name: name, Trigger: trigger, StartedAt: at}
	}
	r := coverage.Compute(inv, []model.Span{
		span("1", model.KindSkill, "kit:plan", model.TriggerSlash),
		span("2", model.KindSkill, "plan", model.TriggerModel),
		span("3", model.KindSkill, "ship", model.TriggerSlash),
		span("4", model.KindSkill, "review", model.TriggerModel),
		span("5", model.KindAgent, "coder", ""),
		span("main:s1", model.KindAgent, "main", ""),
	}, []json.RawMessage{}, nil)
	want := map[string]coverage.Counts{
		"agent kit:coder":    {Total: 1},
		"skill kit:plan":     {Total: 2, Slash: 1, Model: 1},
		"skill kit:review":   {},
		"skill other:review": {},
		"command kit:ship":   {Total: 1, Slash: 1},
	}
	if got := counts(r); !reflect.DeepEqual(got, want) {
		t.Errorf("counts:\n got %v\nwant %v", got, want)
	}
	if got := unmatched(r.UndefinedInvoked); !reflect.DeepEqual(got, []string{"skill review x1 in 1"}) {
		t.Errorf("undefined: %v", got)
	}
}
