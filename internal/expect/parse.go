// Package expect parses .claude/hv.expect.yaml and judges each rule on each
// turn of a session. Both steps are pure: callers read the file and the
// session; nothing here touches the database or the network.
package expect

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/oto1720/hv/internal/model"
	"gopkg.in/yaml.v3"
)

// Rules is a parsed hv.expect.yaml, in file order.
type Rules []Rule

// Rule is one entry of rules:. Line is where it starts in the file.
type Rule struct {
	Name   string
	When   When
	Expect Expect
	Line   int
}

// When decides which turns a rule is judged on. Prompt matches the prompt
// that opened the turn. Span, when set, must match a span of the turn; for
// before / after every matching span is an anchor.
type When struct {
	Prompt *regexp.Regexp
	Span   *Target
}

// Kind is what a rule expects.
type Kind string

const (
	KindInvoked    Kind = "invoked"
	KindOrder      Kind = "order"
	KindBefore     Kind = "before"
	KindAfter      Kind = "after"
	KindBeforeStop Kind = "before_stop"
	KindForbid     Kind = "forbid"
)

// kindOrder is the order kinds are listed in error messages.
var kindOrder = []Kind{KindInvoked, KindOrder, KindBefore, KindAfter, KindBeforeStop, KindForbid}

// Expect is a rule's single expectation. Order needs its targets in list
// form; the others take one target or a list.
type Expect struct {
	Kind    Kind
	Targets []Target
}

// Target matches spans. Kind and Name select them (Name "" is any tool, and
// is only allowed with Command or Path); Trigger narrows skills, Command and
// Path narrow tools by their command and file_path input.
type Target struct {
	Kind    model.SpanKind
	Name    string
	Trigger model.Trigger
	Command *regexp.Regexp
	Path    *Glob
	text    string
}

// String is the target as messages show it.
func (t Target) String() string { return t.text }

// Glob is a path pattern: * and ? stay within one path segment, ** crosses
// segments ("**/" also matches no directory), [...] is a character class.
type Glob struct {
	src string
	re  *regexp.Regexp
}

func (g *Glob) Match(p string) bool { return g.re.MatchString(p) }
func (g *Glob) String() string      { return g.src }

// Error is one problem in the file.
type Error struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// Errors is every problem Parse found. Error() prints one per line as
// "<file>:<line>: <message>".
type Errors struct {
	File string
	List []Error
}

func (e *Errors) Error() string {
	lines := make([]string, len(e.List))
	for i, x := range e.List {
		lines[i] = fmt.Sprintf("%s:%d: %s", e.File, x.Line, x.Message)
	}
	return strings.Join(lines, "\n")
}

// Path is where a project keeps its rules.
func Path(cwd string) string { return filepath.Join(cwd, ".claude", "hv.expect.yaml") }

// Load reads and parses the rules file at path. A missing file returns an
// error that matches os.ErrNotExist.
func Load(path string) (Rules, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(src, filepath.Base(path))
}

// Parse reads hv.expect.yaml. On any problem it returns *Errors listing all
// of them with line numbers; filename prefixes each line of Error().
func Parse(src []byte, filename string) (Rules, error) {
	p := &parser{}
	rules := p.file(src)
	if len(p.errs) > 0 {
		return nil, &Errors{File: filename, List: p.errs}
	}
	return rules, nil
}

type parser struct{ errs []Error }

func (p *parser) errorf(n *yaml.Node, format string, args ...any) {
	p.errs = append(p.errs, Error{Line: n.Line, Message: fmt.Sprintf(format, args...)})
}

var yamlLine = regexp.MustCompile(`^line \d+: `)

// syntaxErrorLine finds the line a YAML syntax error is on. yaml.v3 names
// the line where the enclosing block starts (and 0-based), not the bad one,
// so parse growing prefixes: the error is on the first line from which
// every longer prefix fails. (A prefix can also fail inside a multi-line
// flow value that a later line closes; requiring all longer ones to fail
// skips those.)
func syntaxErrorLine(src []byte) int {
	lines := strings.SplitAfter(string(src), "\n")
	line := len(lines)
	for n := len(lines); n >= 1; n-- {
		var doc yaml.Node
		if yaml.Unmarshal([]byte(strings.Join(lines[:n], "")), &doc) == nil {
			break
		}
		line = n
	}
	return line
}

func (p *parser) file(src []byte) Rules {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		msg := yamlLine.ReplaceAllString(strings.TrimPrefix(err.Error(), "yaml: "), "")
		p.errs = append(p.errs, Error{Line: syntaxErrorLine(src), Message: "YAML として読めません: " + msg})
		return nil
	}
	if len(doc.Content) == 0 {
		return Rules{} // empty file
	}
	root := doc.Content[0]
	fields, ok := p.mapping(root, "ファイルの一番上", "rules")
	if !ok {
		return nil
	}
	list := fields["rules"]
	if list == nil {
		p.errorf(root, "rules: がありません")
		return nil
	}
	if list.Kind != yaml.SequenceNode {
		p.errorf(list, "rules: はルールのリスト（- で始まる行）で書いてください")
		return nil
	}
	rules := Rules{}
	names := map[string]int{}
	for _, n := range list.Content {
		r, ok := p.rule(n)
		if !ok {
			continue
		}
		if first, dup := names[r.Name]; dup {
			p.errorf(n, "ルール名「%s」が重複しています（%d 行目と同じ）", r.Name, first)
			continue
		}
		names[r.Name] = r.Line
		rules = append(rules, r)
	}
	return rules
}

// mapping checks n is a mapping whose keys are all in allowed, and returns
// its values by key.
func (p *parser) mapping(n *yaml.Node, what string, allowed ...string) (map[string]*yaml.Node, bool) {
	if n.Kind != yaml.MappingNode {
		p.errorf(n, "%sは「キー: 値」の形で書いてください", what)
		return nil, false
	}
	out := map[string]*yaml.Node{}
	ok := true
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if !contains(allowed, k.Value) {
			p.errorf(k, "%sに「%s」は書けません（書けるのは %s）", what, k.Value, strings.Join(allowed, " / "))
			ok = false
			continue
		}
		if _, dup := out[k.Value]; dup {
			p.errorf(k, "%sに「%s」が2回あります", what, k.Value)
			ok = false
			continue
		}
		out[k.Value] = v
	}
	return out, ok
}

func (p *parser) str(n *yaml.Node, key string) (string, bool) {
	if n.Kind != yaml.ScalarNode || n.Tag == "!!null" || n.Value == "" {
		p.errorf(n, "%s には文字列を書いてください", key)
		return "", false
	}
	return n.Value, true
}

func (p *parser) regex(n *yaml.Node, key string) (*regexp.Regexp, bool) {
	s, ok := p.str(n, key)
	if !ok {
		return nil, false
	}
	re, err := regexp.Compile(s)
	if err != nil {
		p.errorf(n, "%s の正規表現が正しくありません: %v", key, err)
		return nil, false
	}
	return re, true
}

func (p *parser) glob(n *yaml.Node) (*Glob, bool) {
	s, ok := p.str(n, "path")
	if !ok {
		return nil, false
	}
	g, err := CompileGlob(s)
	if err != nil {
		p.errorf(n, "path のパターンが正しくありません: %v", err)
		return nil, false
	}
	return g, true
}

func (p *parser) rule(n *yaml.Node) (Rule, bool) {
	fields, ok := p.mapping(n, "ルール", "name", "when", "expect")
	if !ok {
		return Rule{}, false
	}
	r := Rule{Line: n.Line}
	if v := fields["name"]; v == nil {
		p.errorf(n, "ルールに name がありません")
		ok = false
	} else {
		r.Name, ok = p.str(v, "name")
	}
	if v := fields["when"]; v != nil && !p.when(v, &r.When) {
		ok = false
	}
	if v := fields["expect"]; v == nil {
		p.errorf(n, "ルールに expect がありません")
		ok = false
	} else if !p.expect(v, &r.Expect) {
		ok = false
	}
	if ok && (r.Expect.Kind == KindBefore || r.Expect.Kind == KindAfter) && r.When.Span == nil {
		p.errorf(fields["expect"], "%s は when の tool / skill / agent に当てはまる span の前後を調べます。when にどれかを書いてください", r.Expect.Kind)
		ok = false
	}
	return r, ok
}

// spanKeys are the keys of a target in object form; when takes them too.
var spanKeys = []string{"tool", "skill", "agent", "command_matches", "path", "trigger"}

func (p *parser) when(n *yaml.Node, w *When) bool {
	fields, ok := p.mapping(n, "when", append([]string{"prompt_matches"}, spanKeys...)...)
	if !ok {
		return false
	}
	if v := fields["prompt_matches"]; v != nil {
		if w.Prompt, ok = p.regex(v, "prompt_matches"); !ok {
			return false
		}
		delete(fields, "prompt_matches")
	}
	if len(fields) == 0 {
		return true
	}
	t, ok := p.targetFields(n, fields, "when")
	if ok {
		w.Span = &t
	}
	return ok
}

func (p *parser) expect(n *yaml.Node, e *Expect) bool {
	keys := make([]string, len(kindOrder))
	for i, k := range kindOrder {
		keys[i] = string(k)
	}
	fields, ok := p.mapping(n, "expect", keys...)
	if !ok {
		return false
	}
	var found []Kind
	for _, k := range kindOrder {
		if fields[string(k)] != nil {
			found = append(found, k)
		}
	}
	switch len(found) {
	case 0:
		p.errorf(n, "expect に %s のどれかを1つ書いてください", strings.Join(keys, " / "))
		return false
	case 1:
	default:
		names := make([]string, len(found))
		for i, k := range found {
			names[i] = string(k)
		}
		p.errorf(n, "expect に書けるのは1種類だけです（%s が書かれています）", strings.Join(names, " と "))
		return false
	}
	e.Kind = found[0]
	v := fields[string(e.Kind)]
	if e.Kind == KindOrder && v.Kind != yaml.SequenceNode {
		p.errorf(v, "order には順番を [a, b] のリストで書いてください")
		return false
	}
	var items []*yaml.Node
	if v.Kind == yaml.SequenceNode {
		items = v.Content
		if len(items) == 0 {
			p.errorf(v, "%s のリストが空です", e.Kind)
			return false
		}
	} else {
		items = []*yaml.Node{v}
	}
	ok = true
	for _, it := range items {
		t, good := p.target(it, string(e.Kind))
		if good {
			e.Targets = append(e.Targets, t)
		}
		ok = ok && good
	}
	return ok
}

var stringKinds = map[string]model.SpanKind{"agent": model.KindAgent, "skill": model.KindSkill, "tool": model.KindTool}

// target parses "agent:NAME" / "skill:NAME" / "tool:NAME", or the object form.
func (p *parser) target(n *yaml.Node, key string) (Target, bool) {
	switch n.Kind {
	case yaml.ScalarNode:
		s, ok := p.str(n, key)
		if !ok {
			return Target{}, false
		}
		kind, name, _ := strings.Cut(s, ":")
		sk, known := stringKinds[kind]
		if !known || name == "" {
			p.errorf(n, "「%s」は agent:名前 / skill:名前 / tool:名前 のどれかの形で書いてください", s)
			return Target{}, false
		}
		return Target{Kind: sk, Name: name, text: s}, true
	case yaml.MappingNode:
		fields, ok := p.mapping(n, key, spanKeys...)
		if !ok {
			return Target{}, false
		}
		return p.targetFields(n, fields, key)
	}
	p.errorf(n, "%s には agent:名前 のような文字列か、{tool: Bash, command_matches: ...} の形を書いてください", key)
	return Target{}, false
}

// targetFields builds a target from object-form keys (already checked to
// be spanKeys).
func (p *parser) targetFields(n *yaml.Node, f map[string]*yaml.Node, key string) (Target, bool) {
	var t Target
	var named []string
	for _, k := range []string{"tool", "skill", "agent"} {
		if f[k] != nil {
			named = append(named, k)
		}
	}
	if len(named) > 1 {
		p.errorf(n, "%s に %s は同時に書けません", key, strings.Join(named, " と "))
		return t, false
	}
	ok := true
	switch {
	case len(named) == 1:
		t.Kind = stringKinds[named[0]]
		t.Name, ok = p.str(f[named[0]], named[0])
	case f["command_matches"] != nil || f["path"] != nil:
		t.Kind = model.KindTool // any tool with that input
	default:
		p.errorf(n, "%s に tool / skill / agent のどれかを書いてください", key)
		return t, false
	}
	if !ok {
		return t, false
	}
	for _, k := range []string{"command_matches", "path"} {
		if f[k] != nil && t.Kind != model.KindTool {
			p.errorf(f[k], "%s は tool と一緒にだけ書けます", k)
			ok = false
		}
	}
	if f["trigger"] != nil && t.Kind != model.KindSkill {
		p.errorf(f["trigger"], "trigger は skill と一緒にだけ書けます")
		ok = false
	}
	if !ok {
		return t, false
	}
	if v := f["command_matches"]; v != nil {
		if t.Command, ok = p.regex(v, "command_matches"); !ok {
			return t, false
		}
	}
	if v := f["path"]; v != nil {
		if t.Path, ok = p.glob(v); !ok {
			return t, false
		}
	}
	if v := f["trigger"]; v != nil {
		s, good := p.str(v, "trigger")
		if !good {
			return t, false
		}
		if s != string(model.TriggerSlash) && s != string(model.TriggerModel) {
			p.errorf(v, "trigger は slash か model のどちらかです（「%s」と書かれています）", s)
			return t, false
		}
		t.Trigger = model.Trigger(s)
	}
	t.text = describe(t)
	return t, true
}

// describe renders an object-form target: skill:x(slash),
// Bash(command~/git push/), Edit(path=**/*.kt), ツール(path=...).
func describe(t Target) string {
	var head string
	switch {
	case t.Kind != model.KindTool:
		head = string(t.Kind) + ":" + t.Name
	case t.Name != "":
		head = t.Name
	default:
		head = "ツール"
	}
	var conds []string
	if t.Command != nil {
		conds = append(conds, "command~/"+t.Command.String()+"/")
	}
	if t.Path != nil {
		conds = append(conds, "path="+t.Path.String())
	}
	if t.Trigger != "" {
		conds = append(conds, string(t.Trigger))
	}
	if len(conds) == 0 {
		if t.Kind == model.KindTool {
			return "tool:" + t.Name
		}
		return head
	}
	return head + "(" + strings.Join(conds, ", ") + ")"
}

// CompileGlob turns a path pattern into a Glob. Implemented here (not
// path.Match) because ** must cross directories.
func CompileGlob(pattern string) (*Glob, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); {
		rest := pattern[i:]
		switch {
		case strings.HasPrefix(rest, "**/"):
			b.WriteString("(?:.*/)?")
			i += 3
		case strings.HasPrefix(rest, "**"):
			b.WriteString(".*")
			i += 2
		case rest[0] == '*':
			b.WriteString("[^/]*")
			i++
		case rest[0] == '?':
			b.WriteString("[^/]")
			i++
		case rest[0] == '[':
			end := strings.IndexByte(rest[1:], ']')
			if end < 0 {
				return nil, errors.New("[ が ] で閉じていません")
			}
			class := rest[1 : 1+end]
			if class == "" || class == "!" || class == "^" {
				return nil, errors.New("[] の中が空です")
			}
			if class[0] == '!' {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += end + 2
		default:
			_, size := utf8.DecodeRuneInString(rest)
			b.WriteString(regexp.QuoteMeta(rest[:size]))
			i += size
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, err
	}
	return &Glob{src: pattern, re: re}, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
