// Package coverage matches what a project's sessions invoked against the
// harness it defines: per agent / skill / command invocation counts, what
// was never invoked, and what was invoked without a definition.
package coverage

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/oto1720/hv/internal/model"
)

// Counts splits a definition's invocations by trigger. Agents have no
// trigger, so only Total moves for them.
type Counts struct {
	Total int `json:"total"`
	Slash int `json:"slash"`
	Model int `json:"model"`
}

// Item is one invocable definition with its invocations.
type Item struct {
	model.Definition
	Counts        Counts     `json:"counts"`
	LastInvokedAt *time.Time `json:"last_invoked_at"`
}

// Unmatched is a name spans carry that no definition has.
type Unmatched struct {
	Kind          model.SpanKind `json:"kind"`
	Name          string         `json:"name"`
	Count         int            `json:"count"`
	Sessions      int            `json:"sessions"`
	LastInvokedAt time.Time      `json:"last_invoked_at"`
}

type Report struct {
	Items            []Item      `json:"items"`
	NeverInvoked     []Item      `json:"never_invoked"`
	UndefinedInvoked []Unmatched `json:"undefined_invoked"`
	BuiltinInvoked   []Unmatched `json:"builtin_invoked"`
}

// Compute matches spans (agent and skill spans of the counted sessions)
// against inv. listings are the stored skill_listing / agent_listing_delta
// attachment records of those sessions; past are the project's earlier
// recorded inventories.
//
// Matching: an agent span matches an agent definition, a skill span a skill
// or legacy command definition, by name. A plugin component is defined as
// "<plugin>:<name>"; a span may carry that or the bare name, and the bare
// name matches when exactly one plugin defines it and no non-plugin
// definition has it. A name matching both a skill and a command counts for
// both.
//
// An unmatched name is built-in when Claude Code says so (agent_listing_delta
// builtInTypes, or meta.json isBuiltIn on the span), or when it was listed
// to Claude without a plugin prefix: listed but not defined in any file hv
// reads, now or in a past inventory (a skill since deleted or renamed was
// listed too). Every other unmatched name is undefined.
func Compute(inv model.Inventory, spans []model.Span, listings []json.RawMessage, past []model.Inventory) Report {
	m := NewMatcher(inv, listings, past)
	r := Report{Items: []Item{}, NeverInvoked: []Item{}, UndefinedInvoked: []Unmatched{}, BuiltinInvoked: []Unmatched{}}
	for _, d := range m.Definitions() {
		r.Items = append(r.Items, Item{Definition: d})
	}

	type key struct {
		kind model.SpanKind
		name string
	}
	unmatched := map[key]*Unmatched{}
	unmatchedSessions := map[key]map[string]bool{}
	builtin := map[key]bool{}
	for _, sp := range spans {
		if !Invocation(sp) {
			continue
		}
		if hits := m.Resolve(sp); len(hits) > 0 {
			for _, i := range hits {
				it := &r.Items[i]
				it.Counts.Total++
				switch sp.Trigger {
				case model.TriggerSlash:
					it.Counts.Slash++
				case model.TriggerModel:
					it.Counts.Model++
				}
				if it.LastInvokedAt == nil || sp.StartedAt.After(*it.LastInvokedAt) {
					at := sp.StartedAt
					it.LastInvokedAt = &at
				}
			}
			continue
		}
		k := key{sp.Kind, sp.Name}
		u := unmatched[k]
		if u == nil {
			u = &Unmatched{Kind: sp.Kind, Name: sp.Name}
			unmatched[k] = u
			unmatchedSessions[k] = map[string]bool{}
		}
		u.Count++
		unmatchedSessions[k][sp.SessionID] = true
		u.Sessions = len(unmatchedSessions[k])
		if sp.StartedAt.After(u.LastInvokedAt) {
			u.LastInvokedAt = sp.StartedAt
		}
		builtin[k] = builtin[k] || m.BuiltIn(sp)
	}
	for k, u := range unmatched {
		if builtin[k] {
			r.BuiltinInvoked = append(r.BuiltinInvoked, *u)
		} else {
			r.UndefinedInvoked = append(r.UndefinedInvoked, *u)
		}
	}
	for _, list := range [][]Unmatched{r.BuiltinInvoked, r.UndefinedInvoked} {
		sort.Slice(list, func(i, j int) bool {
			if list[i].Count != list[j].Count {
				return list[i].Count > list[j].Count
			}
			if list[i].Kind != list[j].Kind {
				return list[i].Kind < list[j].Kind
			}
			return list[i].Name < list[j].Name
		})
	}
	for _, it := range r.Items {
		if it.Counts.Total == 0 {
			r.NeverInvoked = append(r.NeverInvoked, it)
		}
	}
	return r
}

// Invocation reports whether sp invokes an agent or a skill: a named agent
// or skill span other than the session's main agent.
func Invocation(sp model.Span) bool {
	return sp.Name != "" && sp.ID != model.MainSpanID(sp.SessionID) && (sp.Kind == model.KindAgent || sp.Kind == model.KindSkill)
}

// Matcher resolves invocation spans against one inventory, with the
// matching and built-in rules Compute documents.
type Matcher struct {
	defs []model.Definition
	idx  index
	seen listed
}

func NewMatcher(inv model.Inventory, listings []json.RawMessage, past []model.Inventory) *Matcher {
	defs := []model.Definition{}
	for _, d := range inv.Definitions {
		if d.Invocable() {
			defs = append(defs, d)
		}
	}
	sort.SliceStable(defs, func(i, j int) bool {
		a, b := defs[i], defs[j]
		if kindOrder[a.Kind] != kindOrder[b.Kind] {
			return kindOrder[a.Kind] < kindOrder[b.Kind]
		}
		if scopeOrder[a.Scope] != scopeOrder[b.Scope] {
			return scopeOrder[a.Scope] < scopeOrder[b.Scope]
		}
		return a.Name < b.Name
	})
	seen := parseListings(listings)
	for _, p := range past {
		for _, d := range p.Definitions {
			if d.Invocable() {
				seen.defined[d.Name] = true
			}
		}
	}
	return &Matcher{defs: defs, idx: newIndex(defs), seen: seen}
}

// Definitions are the inventory's agents, skills and commands: agents
// first, then skills, then commands; project scope first, then by name.
func (m *Matcher) Definitions() []model.Definition { return m.defs }

// Resolve returns the indexes in Definitions that sp names; none when it
// names no definition.
func (m *Matcher) Resolve(sp model.Span) []int { return m.idx.resolve(sp.Kind, sp.Name) }

// BuiltIn reports whether sp, which names no definition, invokes something
// Claude Code ships.
func (m *Matcher) BuiltIn(sp model.Span) bool {
	return spanBuiltIn(sp) || m.seen.builtIn(sp.Kind, sp.Name)
}

var kindOrder = map[model.DefKind]int{model.DefAgent: 0, model.DefSkill: 1, model.DefCommand: 2}

var scopeOrder = map[model.Scope]int{model.ScopeProject: 0, model.ScopeUser: 1, model.ScopePlugin: 2}

// spanKinds says which definitions a span kind can match.
var spanKinds = map[model.SpanKind][]model.DefKind{
	model.KindAgent: {model.DefAgent},
	model.KindSkill: {model.DefSkill, model.DefCommand},
}

type index struct {
	exact map[model.SpanKind]map[string][]int
	bare  map[model.SpanKind]map[string][]int // plugin components by the name after "<plugin>:"
	defs  []model.Definition
}

func newIndex(defs []model.Definition) index {
	ix := index{exact: map[model.SpanKind]map[string][]int{}, bare: map[model.SpanKind]map[string][]int{}, defs: defs}
	for sk, kinds := range spanKinds {
		ix.exact[sk], ix.bare[sk] = map[string][]int{}, map[string][]int{}
		for i, it := range defs {
			if !contains(kinds, it.Kind) {
				continue
			}
			ix.exact[sk][it.Name] = append(ix.exact[sk][it.Name], i)
			if bare, ok := strings.CutPrefix(it.Name, it.Plugin+":"); it.Plugin != "" && ok {
				ix.bare[sk][bare] = append(ix.bare[sk][bare], i)
			}
		}
	}
	return ix
}

func (ix index) resolve(kind model.SpanKind, name string) []int {
	if hits := ix.exact[kind][name]; len(hits) > 0 {
		return hits
	}
	hits := ix.bare[kind][name]
	for _, i := range hits {
		if ix.defs[i].Plugin != ix.defs[hits[0]].Plugin {
			return nil // two plugins define it: ambiguous
		}
	}
	return hits
}

func contains(kinds []model.DefKind, k model.DefKind) bool {
	for _, x := range kinds {
		if x == k {
			return true
		}
	}
	return false
}

func spanBuiltIn(sp model.Span) bool {
	var a struct {
		BuiltIn bool `json:"builtin"`
	}
	return len(sp.Attrs) > 0 && json.Unmarshal(sp.Attrs, &a) == nil && a.BuiltIn
}

// listed is what the listing attachments showed Claude.
type listed struct {
	skills        map[string]bool
	agents        map[string]bool
	builtInAgents map[string]bool
	defined       map[string]bool // names a past inventory defined
}

func parseListings(raws []json.RawMessage) listed {
	l := listed{skills: map[string]bool{}, agents: map[string]bool{}, builtInAgents: map[string]bool{}, defined: map[string]bool{}}
	for _, raw := range raws {
		var rec struct {
			Attachment struct {
				Type         string   `json:"type"`
				Names        []string `json:"names"`
				AddedTypes   []string `json:"addedTypes"`
				BuiltInTypes []string `json:"builtInTypes"`
			} `json:"attachment"`
		}
		if json.Unmarshal(raw, &rec) != nil {
			continue
		}
		a := rec.Attachment
		for _, n := range a.Names {
			l.skills[n] = true
		}
		for _, n := range a.AddedTypes {
			l.agents[n] = true
		}
		for _, n := range a.BuiltInTypes {
			l.builtInAgents[n] = true
		}
	}
	return l
}

func (l listed) builtIn(kind model.SpanKind, name string) bool {
	if kind == model.KindAgent && l.builtInAgents[name] {
		return true
	}
	if strings.Contains(name, ":") || l.defined[name] {
		return false
	}
	if kind == model.KindAgent {
		return l.agents[name]
	}
	return l.skills[name]
}
