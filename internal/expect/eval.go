package expect

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oto1720/hv/internal/model"
)

// Evaluate judges every rule on every turn of one session, in turn order
// then rule order. A rule whose when does not apply to a turn (prompt does
// not match, no span matches its span condition yet) gives no verdict for
// that turn.
//
// Scope is one turn: every span whose turn_id is the turn's, subagents
// included. Spans are ordered by started_at, then id.
//
// A turn is settled once the session ended, or the turn has ended (its last
// Stop arrived) and every subagent in it ended before that Stop. A
// background subagent that ends later reports back with a new prompt, which
// reopens the turn (docs/payloads.md §2.1). Until then a result
// that later spans could change is unknown; a forbid violation, a before
// check, and an expectation already met are decided at once.
func Evaluate(rules Rules, session model.Session, turns []model.Turn, spans []model.Span) []model.Verdict {
	byTurn := map[string][]model.Span{}
	for _, sp := range spans {
		if sp.TurnID != "" {
			byTurn[sp.TurnID] = append(byTurn[sp.TurnID], sp)
		}
	}
	ordered := append([]model.Turn(nil), turns...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Index < ordered[j].Index })
	out := []model.Verdict{}
	for _, t := range ordered {
		c := newTurn(session, t, byTurn[t.ID])
		for _, r := range rules {
			o, applies := c.judge(r)
			if !applies {
				continue
			}
			if o.evidence == nil {
				o.evidence = []string{}
			}
			out = append(out, model.Verdict{TurnID: t.ID, Rule: r.Name, Result: o.result, EvidenceSpanIDs: o.evidence, Message: o.message})
		}
	}
	return out
}

// outcome is a verdict before it is tagged with its turn and rule.
type outcome struct {
	result   model.Result
	evidence []string
	message  string
}

func pass(ev []string, format string, args ...any) outcome {
	return outcome{model.ResultPass, ev, fmt.Sprintf(format, args...)}
}

func fail(ev []string, format string, args ...any) outcome {
	return outcome{model.ResultFail, ev, fmt.Sprintf(format, args...)}
}

func unknown(ev []string, format string, args ...any) outcome {
	return outcome{model.ResultUnknown, ev, fmt.Sprintf(format, args...)}
}

// span is a turn span with the inputs targets match on.
type span struct {
	model.Span
	pos     int     // index in turn order
	command *string // attrs.command
	path    *string // attrs.file_path, relative to the session cwd when under it
}

func (s *span) label() string {
	switch s.Kind {
	case model.KindAgent, model.KindSkill:
		return string(s.Kind) + ":" + s.Name
	}
	detail := ""
	if s.path != nil {
		detail = *s.path
	} else if s.command != nil {
		detail = strings.SplitN(*s.command, "\n", 2)[0]
	}
	if r := []rune(detail); len(r) > 40 {
		detail = string(r[:40]) + "…"
	}
	if detail == "" {
		return s.Name
	}
	return s.Name + "(" + detail + ")"
}

type turn struct {
	model.Turn
	spans   []*span
	settled bool
}

func newTurn(session model.Session, t model.Turn, spans []model.Span) *turn {
	sort.SliceStable(spans, func(i, j int) bool {
		if !spans[i].StartedAt.Equal(spans[j].StartedAt) {
			return spans[i].StartedAt.Before(spans[j].StartedAt)
		}
		return spans[i].ID < spans[j].ID
	})
	c := &turn{Turn: t, settled: session.EndedAt != nil || t.EndedAt != nil}
	for i, sp := range spans {
		s := &span{Span: sp, pos: i}
		var a struct {
			Command  *string `json:"command"`
			FilePath *string `json:"file_path"`
		}
		if len(sp.Attrs) > 0 && json.Unmarshal(sp.Attrs, &a) == nil {
			s.command = a.Command
			if a.FilePath != nil {
				p := relative(session.CWD, *a.FilePath)
				s.path = &p
			}
		}
		if sp.Kind == model.KindAgent && session.EndedAt == nil && (sp.EndedAt == nil || (t.EndedAt != nil && sp.EndedAt.After(*t.EndedAt))) {
			c.settled = false // a background subagent still runs, or its report has not reopened the turn yet
		}
		c.spans = append(c.spans, s)
	}
	return c
}

// relative is p from cwd with forward slashes, so a glob written with "/"
// also matches Windows paths.
func relative(cwd, p string) string {
	p, cwd = filepath.ToSlash(p), filepath.ToSlash(cwd)
	if cwd != "" {
		if rest, ok := strings.CutPrefix(p, strings.TrimSuffix(cwd, "/")+"/"); ok {
			return rest
		}
	}
	return p
}

// found is what a target matched in a turn. unsure holds spans the target
// would match on name but whose input the target needs was not recorded;
// why says which.
type found struct {
	hits   []*span
	unsure []*span
	why    string
}

// find matches t against the turn's spans that keep(span) admits (nil: all).
func (c *turn) find(t Target, keep func(*span) bool) found {
	var f found
	for _, s := range c.spans {
		if keep != nil && !keep(s) {
			continue
		}
		switch m, missing := t.match(s); m {
		case yes:
			f.hits = append(f.hits, s)
		case unsure:
			if f.why == "" {
				f.why = fmt.Sprintf("%s の %s が記録されていないため判定できません", s.label(), missing)
			}
			f.unsure = append(f.unsure, s)
		}
	}
	return f
}

type match int

const (
	no match = iota
	yes
	unsure
)

// match reports whether s is what t names. An input the target needs but
// s lacks makes the answer unsure when t named the tool, and no when t is
// "any tool with this input".
func (t Target) match(s *span) (match, string) {
	if s.Kind != t.Kind || s.ID == model.MainSpanID(s.SessionID) {
		return no, ""
	}
	switch t.Kind {
	case model.KindAgent:
		return when(nameMatches(t.Name, s.Name)), ""
	case model.KindSkill:
		return when(nameMatches(t.Name, s.Name) && (t.Trigger == "" || t.Trigger == s.Trigger)), ""
	}
	if t.Name != "" && t.Name != s.Name {
		return no, ""
	}
	var missing []string
	if t.Command != nil {
		if s.command == nil {
			missing = append(missing, "command")
		} else if !t.Command.MatchString(*s.command) {
			return no, ""
		}
	}
	if t.Path != nil {
		if s.path == nil {
			missing = append(missing, "file_path")
		} else if !t.Path.Match(*s.path) {
			return no, ""
		}
	}
	if len(missing) == 0 {
		return yes, ""
	}
	if t.Name == "" {
		return no, ""
	}
	return unsure, strings.Join(missing, " と ")
}

func when(b bool) match {
	if b {
		return yes
	}
	return no
}

// nameMatches compares a rule's skill or agent name with a span's. Plugin
// components are "<plugin>:<name>"; either side may carry the plugin prefix
// while the other has the bare name. Unlike coverage this needs no
// inventory, so a bare name matches that name from any plugin.
func nameMatches(want, got string) bool {
	if want == got {
		return true
	}
	if _, bare, ok := strings.Cut(got, ":"); ok && bare == want {
		return true
	}
	_, bare, ok := strings.Cut(want, ":")
	return ok && bare == got
}

// judge applies r's when, then its expectation. applies is false when the
// rule does not concern this turn.
func (c *turn) judge(r Rule) (o outcome, applies bool) {
	if r.When.Prompt != nil {
		if c.Prompt == nil {
			return unknown(nil, "プロンプトが保存されていないため prompt_matches を判定できません"), true
		}
		if !r.When.Prompt.MatchString(*c.Prompt) {
			return outcome{}, false
		}
	}
	var anchors found
	if r.When.Span != nil {
		anchors = c.find(*r.When.Span, nil)
		if len(anchors.hits) == 0 {
			if len(anchors.unsure) == 0 {
				return outcome{}, false
			}
			return unknown(ids(anchors.unsure), "when の %s", anchors.why), true
		}
	}
	return judges[r.Expect.Kind](c, r, anchors), true
}

// judges holds one function per expect kind. anchors are the spans the
// rule's when matched (only before / after read them).
var judges = map[Kind]func(c *turn, r Rule, anchors found) outcome{
	KindInvoked:    judgeInvoked,
	KindBeforeStop: judgeBeforeStop,
	KindOrder:      judgeOrder,
	KindBefore:     func(c *turn, r Rule, a found) outcome { return judgeAround(c, r, a, true) },
	KindAfter:      func(c *turn, r Rule, a found) outcome { return judgeAround(c, r, a, false) },
	KindForbid:     judgeForbid,
}

// present finds the first hit of every target among the spans keep admits.
func (c *turn) present(targets []Target, keep func(*span) bool) (evidence []string, missing []string, why string, unsureIDs []string) {
	for _, t := range targets {
		f := c.find(t, keep)
		if len(f.hits) > 0 {
			evidence = append(evidence, f.hits[0].ID)
			continue
		}
		missing = append(missing, t.String())
		if why == "" {
			why = f.why
		}
		unsureIDs = append(unsureIDs, ids(f.unsure)...)
	}
	return evidence, missing, why, unsureIDs
}

func judgeInvoked(c *turn, r Rule, _ found) outcome {
	ev, missing, why, unsureIDs := c.present(r.Expect.Targets, nil)
	switch {
	case len(missing) == 0:
		return pass(ev, "%s が呼ばれました", targetList(r.Expect.Targets))
	case !c.settled:
		return unknown(ev, "%s はまだ呼ばれていません（ターンが続いています）", strings.Join(missing, "、"))
	case why != "":
		return unknown(append(ev, unsureIDs...), "%s", why)
	}
	return fail(ev, "%s が呼ばれていません", strings.Join(missing, "、"))
}

// judgeBeforeStop counts spans that started before the turn ended; while
// it runs, every span counts.
func judgeBeforeStop(c *turn, r Rule, _ found) outcome {
	var keep func(*span) bool
	if end := c.EndedAt; end != nil {
		keep = func(s *span) bool { return !s.StartedAt.After(*end) }
	}
	ev, missing, why, unsureIDs := c.present(r.Expect.Targets, keep)
	switch {
	case len(missing) == 0:
		return pass(ev, "ターンが終わる前に %s がありました", targetList(r.Expect.Targets))
	case !c.settled:
		return unknown(ev, "%s はまだありません（ターンが続いています）", strings.Join(missing, "、"))
	case why != "":
		return unknown(append(ev, unsureIDs...), "%s", why)
	}
	return fail(ev, "ターンが終わる前に %s がありません", strings.Join(missing, "、"))
}

// judgeOrder looks for the targets as a subsequence, each at its earliest
// span after the previous one.
func judgeOrder(c *turn, r Rule, _ found) outcome {
	var ev []string
	prev := -1
	for i, t := range r.Expect.Targets {
		after := prev
		f := c.find(t, func(s *span) bool { return s.pos > after })
		if len(f.hits) > 0 {
			ev = append(ev, f.hits[0].ID)
			prev = f.hits[0].pos
			continue
		}
		earlier := c.find(t, nil).hits // out of order: shown as evidence
		switch {
		case !c.settled && i == 0:
			return unknown(ev, "%s はまだ呼ばれていません（ターンが続いています）", t)
		case !c.settled:
			return unknown(ev, "%s のあとの %s はまだありません（ターンが続いています）", r.Expect.Targets[i-1], t)
		case f.why != "":
			return unknown(append(ev, ids(f.unsure)...), "%s", f.why)
		case i == 0 || len(earlier) == 0:
			return fail(ev, "%s が呼ばれていません", t)
		}
		return fail(append(ev, ids(earlier)...), "%s のあとに %s がありません（%s より前にだけあります）", r.Expect.Targets[i-1], t, r.Expect.Targets[i-1])
	}
	return pass(ev, "%s の順に呼ばれました", joinTargets(r.Expect.Targets, " → "))
}

// judgeAround checks every anchor has each target before it (before) or
// after it (after). What precedes an anchor is already known, so before
// never waits for the turn to end.
func judgeAround(c *turn, r Rule, anchors found, before bool) outcome {
	word := "のあと"
	if before {
		word = "の前"
	}
	var failing []*span
	var failMissing string
	var why string
	var unsureIDs []string
	used := map[string]bool{}
	var ev []string
	for _, a := range anchors.hits {
		side := func(s *span) bool { return s.pos > a.pos }
		if before {
			side = func(s *span) bool { return s.pos < a.pos }
		}
		hits, missing, w, u := c.present(r.Expect.Targets, side)
		if len(missing) == 0 {
			for _, id := range hits {
				if !used[id] {
					used[id] = true
					ev = append(ev, id)
				}
			}
			continue
		}
		if w != "" {
			if why == "" {
				why = w
			}
			unsureIDs = append(unsureIDs, u...)
			continue
		}
		if failMissing == "" {
			failMissing = strings.Join(missing, "、")
		}
		failing = append(failing, a)
	}
	switch {
	case len(failing) > 0 && (before || c.settled):
		return fail(ids(failing), "%s %sに %s がありません%s", failing[0].label(), word, failMissing, more(len(failing)))
	case len(failing) > 0:
		return unknown(ids(failing), "%s %sの %s はまだありません（ターンが続いています）%s", failing[0].label(), word, failMissing, more(len(failing)))
	case why != "":
		return unknown(unsureIDs, "%s", why)
	case len(anchors.unsure) > 0:
		return unknown(ids(anchors.unsure), "when の %s", anchors.why)
	case len(anchors.hits) == 1:
		return pass(ev, "%s %sに %s があります", anchors.hits[0].label(), word, targetList(r.Expect.Targets))
	}
	return pass(ev, "%s に当てはまる %d 件すべての%sに %s があります", r.When.Span, len(anchors.hits), strings.TrimPrefix(word, "の"), targetList(r.Expect.Targets))
}

func judgeForbid(c *turn, r Rule, _ found) outcome {
	var hits []*span
	var why string
	var unsureIDs []string
	for _, t := range r.Expect.Targets {
		f := c.find(t, nil)
		hits = append(hits, f.hits...)
		if why == "" {
			why = f.why
		}
		unsureIDs = append(unsureIDs, ids(f.unsure)...)
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].pos < hits[j].pos })
	switch {
	case len(hits) > 0:
		return fail(ids(hits), "禁止されている %s があります%s", hits[0].label(), more(len(hits)))
	case why != "":
		return unknown(unsureIDs, "%s", why)
	case !c.settled:
		return unknown(nil, "%s はまだありません（ターンが続いています）", targetList(r.Expect.Targets))
	}
	return pass(nil, "%s はありませんでした", targetList(r.Expect.Targets))
}

func ids(spans []*span) []string {
	out := make([]string, 0, len(spans))
	for _, s := range spans {
		out = append(out, s.ID)
	}
	return out
}

func more(n int) string {
	if n <= 1 {
		return ""
	}
	return fmt.Sprintf("（ほか %d 件）", n-1)
}

func targetList(ts []Target) string { return joinTargets(ts, "、") }

func joinTargets(ts []Target, sep string) string {
	s := make([]string, len(ts))
	for i, t := range ts {
		s[i] = t.String()
	}
	return strings.Join(s, sep)
}
