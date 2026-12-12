// Package versiondiff compares how a project behaved under two of its
// harness versions: what changed in .claude/, and per-definition invocation
// rates, per-rule pass rates and tool calls per turn of the sessions linked
// to each version.
package versiondiff

import (
	"encoding/json"
	"sort"

	"github.com/oto1720/hv/internal/coverage"
	"github.com/oto1720/hv/internal/expect"
	"github.com/oto1720/hv/internal/model"
)

// Session is one session linked to a version, whole.
type Session struct {
	Session model.Session
	Turns   []model.Turn
	Spans   []model.Span
}

// Version is one side of a comparison: its inventory and its sessions.
type Version struct {
	Inventory model.Inventory
	Sessions  []Session
}

// Input is everything Compare reads. Listings and Past are the project's
// listing attachments and recorded inventories, which decide whether a name
// no definition has is built-in (see coverage.Compute). Rules judge both
// sides; nil judges nothing.
type Input struct {
	A, B     Version
	Rules    expect.Rules
	Listings []json.RawMessage
	Past     []model.Inventory
}

// Summary is one version's sample and its tool calls per turn. The means are
// nil when the version has no turns.
type Summary struct {
	Sessions           int      `json:"sessions"`
	Turns              int      `json:"turns"`
	ToolCalls          int      `json:"tool_calls"`
	ToolsPerTurnMean   *float64 `json:"tools_per_turn_mean"`
	ToolsPerTurnMedian *float64 `json:"tools_per_turn_median"`
}

// Change is what happened to a file between A and B.
type Change string

const (
	Added   Change = "added"
	Removed Change = "removed"
	Changed Change = "changed"
)

// FileChange is a definition whose file differs between A and B. Bodies are
// not stored, so a changed file shows only what the inventory keeps: hashes,
// descriptions and plugin versions.
type FileChange struct {
	Change       Change        `json:"change"`
	Kind         model.DefKind `json:"kind"`
	Scope        model.Scope   `json:"scope"`
	Plugin       string        `json:"plugin,omitempty"`
	Path         string        `json:"path"`
	Name         string        `json:"name"`
	HashA        string        `json:"hash_a,omitempty"`
	HashB        string        `json:"hash_b,omitempty"`
	DescriptionA string        `json:"description_a,omitempty"`
	DescriptionB string        `json:"description_b,omitempty"`
	VersionA     string        `json:"version_a,omitempty"`
	VersionB     string        `json:"version_b,omitempty"`
}

// Presence says what a name was to one version.
type Presence string

const (
	Defined   Presence = "defined"   // the version's inventory defines it
	BuiltIn   Presence = "builtin"   // not defined, invoked, and Claude Code ships it
	Undefined Presence = "undefined" // not defined, invoked, not known to be built-in
	Absent    Presence = "absent"    // not defined and not invoked
)

// Invocations is one name's use under one version. Turns counts the turns
// that invoked it at least once (SlashTurns / ModelTurns by trigger; a turn
// with both counts in each); Count counts every invocation. Rates are turns
// over the version's turns, nil when it has none.
type Invocations struct {
	Presence   Presence `json:"presence"`
	Count      int      `json:"count"`
	Turns      int      `json:"turns"`
	SlashTurns int      `json:"slash_turns"`
	ModelTurns int      `json:"model_turns"`
	Rate       *float64 `json:"rate"`
	SlashRate  *float64 `json:"slash_rate"`
	ModelRate  *float64 `json:"model_rate"`
}

// InvocationRow is one agent, skill or command across both versions:
// every definition of either inventory, and every other name invoked.
// Kind is the definition kind, or the span kind for a name no definition
// has; Scope is that of the defining version (B's when both define it).
type InvocationRow struct {
	Kind        string      `json:"kind"`
	Name        string      `json:"name"`
	Scope       model.Scope `json:"scope,omitempty"`
	Description string      `json:"description,omitempty"`
	A           Invocations `json:"a"`
	B           Invocations `json:"b"`
}

// Tally is one rule's verdicts under one version. PassRate is
// pass / (pass + fail), nil when both are zero; unknowns stay out of it.
type Tally struct {
	Pass     int      `json:"pass"`
	Fail     int      `json:"fail"`
	Unknown  int      `json:"unknown"`
	PassRate *float64 `json:"pass_rate"`
}

type RuleRow struct {
	Rule string `json:"rule"`
	A    Tally  `json:"a"`
	B    Tally  `json:"b"`
}

type Report struct {
	A           Summary         `json:"a"`
	B           Summary         `json:"b"`
	Files       []FileChange    `json:"files"`
	Invocations []InvocationRow `json:"invocations"`
	Rules       []RuleRow       `json:"rules"`
}

// Compare measures A and B. Files are ordered by scope, plugin, path;
// invocation rows by kind (agent, skill, command), then name; rules in file
// order.
func Compare(in Input) Report {
	r := Report{A: summarize(in.A), B: summarize(in.B), Files: diffFiles(in.A.Inventory, in.B.Inventory)}
	r.Invocations = invocations(in)
	r.Rules = rules(in)
	return r
}

func turnCount(v Version) int {
	n := 0
	for _, s := range v.Sessions {
		n += len(s.Turns)
	}
	return n
}

// summarize counts tool spans per turn, subagents' included. A tool span
// outside every turn is not a call of any turn and is left out.
func summarize(v Version) Summary {
	sum := Summary{Sessions: len(v.Sessions)}
	var perTurn []int
	for _, s := range v.Sessions {
		tools := map[string]int{}
		for _, sp := range s.Spans {
			if sp.Kind == model.KindTool && sp.TurnID != "" {
				tools[sp.TurnID]++
			}
		}
		for _, t := range s.Turns {
			perTurn = append(perTurn, tools[t.ID])
			sum.ToolCalls += tools[t.ID]
		}
	}
	sum.Turns = len(perTurn)
	if len(perTurn) == 0 {
		return sum
	}
	sort.Ints(perTurn)
	mean := float64(sum.ToolCalls) / float64(len(perTurn))
	mid := len(perTurn) / 2
	median := float64(perTurn[mid])
	if len(perTurn)%2 == 0 {
		median = float64(perTurn[mid-1]+perTurn[mid]) / 2
	}
	sum.ToolsPerTurnMean, sum.ToolsPerTurnMedian = &mean, &median
	return sum
}

type fileKey struct {
	scope        model.Scope
	plugin, path string
	kind         model.DefKind
}

func diffFiles(a, b model.Inventory) []FileChange {
	index := func(inv model.Inventory) map[fileKey]model.Definition {
		m := map[fileKey]model.Definition{}
		for _, d := range inv.Definitions {
			m[fileKey{d.Scope, d.Plugin, d.Path, d.Kind}] = d
		}
		return m
	}
	ia, ib := index(a), index(b)
	out := []FileChange{}
	for k, da := range ia {
		db, ok := ib[k]
		switch {
		case !ok:
			out = append(out, FileChange{Change: Removed, Kind: da.Kind, Scope: da.Scope, Plugin: da.Plugin, Path: da.Path, Name: da.Name,
				HashA: da.Hash, DescriptionA: da.Description, VersionA: da.Version})
		case da.Hash != db.Hash:
			out = append(out, FileChange{Change: Changed, Kind: db.Kind, Scope: db.Scope, Plugin: db.Plugin, Path: db.Path, Name: db.Name,
				HashA: da.Hash, HashB: db.Hash, DescriptionA: da.Description, DescriptionB: db.Description, VersionA: da.Version, VersionB: db.Version})
		}
	}
	for k, db := range ib {
		if _, ok := ia[k]; !ok {
			out = append(out, FileChange{Change: Added, Kind: db.Kind, Scope: db.Scope, Plugin: db.Plugin, Path: db.Path, Name: db.Name,
				HashB: db.Hash, DescriptionB: db.Description, VersionB: db.Version})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if scopeOrder[x.Scope] != scopeOrder[y.Scope] {
			return scopeOrder[x.Scope] < scopeOrder[y.Scope]
		}
		if x.Plugin != y.Plugin {
			return x.Plugin < y.Plugin
		}
		if x.Path != y.Path {
			return x.Path < y.Path
		}
		return x.Kind < y.Kind
	})
	return out
}

var scopeOrder = map[model.Scope]int{model.ScopeProject: 0, model.ScopeUser: 1, model.ScopePlugin: 2}

var kindOrder = map[string]int{string(model.DefAgent): 0, string(model.DefSkill): 1, string(model.DefCommand): 2}

type rowKey struct{ kind, name string }

// tally is one version's invocations of one row, before rates.
type tally struct {
	presence                      Presence
	count                         int
	turns, slashTurns, modelTurns map[string]bool
}

func (t *tally) add(sp model.Span) {
	t.count++
	if sp.TurnID == "" {
		return
	}
	turn := sp.SessionID + "\x00" + sp.TurnID
	t.turns[turn] = true
	switch sp.Trigger {
	case model.TriggerSlash:
		t.slashTurns[turn] = true
	case model.TriggerModel:
		t.modelTurns[turn] = true
	}
}

// measure resolves v's invocation spans with the same rules as the coverage
// view. A span naming a definition counts for every definition it names; any
// other span counts for its own name.
func measure(v Version, listings []json.RawMessage, past []model.Inventory) (map[rowKey]*tally, map[rowKey]model.Definition) {
	m := coverage.NewMatcher(v.Inventory, listings, past)
	defs := map[rowKey]model.Definition{}
	out := map[rowKey]*tally{}
	get := func(k rowKey, p Presence) *tally {
		t := out[k]
		if t == nil {
			t = &tally{presence: p, turns: map[string]bool{}, slashTurns: map[string]bool{}, modelTurns: map[string]bool{}}
			out[k] = t
		}
		return t
	}
	for _, d := range m.Definitions() {
		k := rowKey{string(d.Kind), d.Name}
		get(k, Defined)
		if _, ok := defs[k]; !ok {
			defs[k] = d
		}
	}
	for _, s := range v.Sessions {
		for _, sp := range s.Spans {
			if !coverage.Invocation(sp) {
				continue
			}
			hits := m.Resolve(sp)
			named := map[rowKey]bool{}
			for _, i := range hits {
				d := m.Definitions()[i]
				named[rowKey{string(d.Kind), d.Name}] = true
			}
			for k := range named {
				get(k, Defined).add(sp)
			}
			if len(hits) > 0 {
				continue
			}
			p := Undefined
			if m.BuiltIn(sp) {
				p = BuiltIn
			}
			t := get(rowKey{string(sp.Kind), sp.Name}, p)
			if p == BuiltIn {
				t.presence = BuiltIn
			}
			t.add(sp)
		}
	}
	return out, defs
}

func rate(n, of int) *float64 {
	if of == 0 {
		return nil
	}
	r := float64(n) / float64(of)
	return &r
}

func (t *tally) invocations(turns int) Invocations {
	if t == nil {
		return Invocations{Presence: Absent, Rate: rate(0, turns), SlashRate: rate(0, turns), ModelRate: rate(0, turns)}
	}
	return Invocations{Presence: t.presence, Count: t.count, Turns: len(t.turns), SlashTurns: len(t.slashTurns), ModelTurns: len(t.modelTurns),
		Rate: rate(len(t.turns), turns), SlashRate: rate(len(t.slashTurns), turns), ModelRate: rate(len(t.modelTurns), turns)}
}

func invocations(in Input) []InvocationRow {
	ta, da := measure(in.A, in.Listings, in.Past)
	tb, db := measure(in.B, in.Listings, in.Past)
	na, nb := turnCount(in.A), turnCount(in.B)
	keys := map[rowKey]bool{}
	for k := range ta {
		keys[k] = true
	}
	for k := range tb {
		keys[k] = true
	}
	out := []InvocationRow{}
	for k := range keys {
		row := InvocationRow{Kind: k.kind, Name: k.name, A: ta[k].invocations(na), B: tb[k].invocations(nb)}
		d, ok := db[k]
		if !ok {
			d, ok = da[k]
		}
		if ok {
			row.Scope, row.Description = d.Scope, d.Description
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if kindOrder[x.Kind] != kindOrder[y.Kind] {
			return kindOrder[x.Kind] < kindOrder[y.Kind]
		}
		return x.Name < y.Name
	})
	return out
}

func rules(in Input) []RuleRow {
	out := []RuleRow{}
	at := map[string]int{}
	for _, r := range in.Rules {
		at[r.Name] = len(out)
		out = append(out, RuleRow{Rule: r.Name})
	}
	judge := func(v Version, side func(*RuleRow) *Tally) {
		for _, s := range v.Sessions {
			for _, vd := range expect.Evaluate(in.Rules, s.Session, s.Turns, s.Spans) {
				t := side(&out[at[vd.Rule]])
				switch vd.Result {
				case model.ResultPass:
					t.Pass++
				case model.ResultFail:
					t.Fail++
				default:
					t.Unknown++
				}
			}
		}
	}
	judge(in.A, func(r *RuleRow) *Tally { return &r.A })
	judge(in.B, func(r *RuleRow) *Tally { return &r.B })
	for i := range out {
		for _, t := range []*Tally{&out[i].A, &out[i].B} {
			t.PassRate = rate(t.Pass, t.Pass+t.Fail)
		}
	}
	return out
}
