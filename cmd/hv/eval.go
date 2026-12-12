package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/oto1720/hv/internal/expect"
	"github.com/oto1720/hv/internal/ingest"
	"github.com/oto1720/hv/internal/model"
	"github.com/oto1720/hv/internal/store"
)

const evalUsage = "usage: hv eval [--rules path] [--strict] [session-id... | transcript.jsonl...]"

// Exit codes of hv eval, for CI.
const (
	evalOK    = 0 // every verdict passed (unknown passes too, unless --strict)
	evalFail  = 1 // some verdict failed
	evalError = 2 // usage, rules file, or loading error: nothing was judged
)

// evalCmd judges sessions against their project's .claude/hv.expect.yaml:
// hv eval [--rules path] [--strict] [session-id... | transcript.jsonl...].
// A session ID is read from hv serve when it runs, else from the database;
// a .jsonl path is folded in memory. No argument judges the newest session
// with a turn whose cwd is the current directory.
func evalCmd(args []string, stdout, stderr io.Writer) int {
	var rulesPath string
	var strict bool
	var targets []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--strict" || a == "-strict":
			strict = true
		case a == "--rules" || a == "-rules":
			if i+1 == len(args) {
				fmt.Fprintln(stderr, "hv eval: --rules にファイルを指定してください\n"+evalUsage)
				return evalError
			}
			i++
			rulesPath = args[i]
		case strings.HasPrefix(a, "--rules="):
			rulesPath = strings.TrimPrefix(a, "--rules=")
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "hv eval: 知らないオプションです: %s\n%s\n", a, evalUsage)
			return evalError
		default:
			targets = append(targets, a)
		}
	}
	sessions, err := loadSessions(targets)
	if err != nil {
		fmt.Fprintln(stderr, "hv eval:", err)
		return evalError
	}
	if rulesPath != "" {
		if rulesPath, err = filepath.Abs(rulesPath); err != nil {
			fmt.Fprintln(stderr, "hv eval:", err)
			return evalError
		}
	}
	type judged struct {
		d        model.Delta
		path     string
		rules    expect.Rules
		verdicts []model.Verdict
	}
	var all []judged
	for _, d := range sessions {
		path := rulesPath
		if path == "" {
			if d.Session.CWD == "" {
				fmt.Fprintf(stderr, "hv eval: セッション %s の cwd が分からないので --rules を指定してください\n", d.SessionID)
				return evalError
			}
			path = expect.Path(d.Session.CWD)
		}
		rules, err := expect.Load(path)
		if errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(stderr, "hv eval: ルールファイルがありません: %s\n", path)
			return evalError
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return evalError
		}
		all = append(all, judged{d, path, rules, expect.Evaluate(rules, *d.Session, d.Turns, d.Spans)})
	}
	counts := map[model.Result]int{}
	for i, j := range all {
		if i > 0 {
			fmt.Fprintln(stdout)
		}
		printVerdicts(stdout, j.d, j.path, len(j.rules), j.verdicts)
		for _, v := range j.verdicts {
			counts[v.Result]++
		}
	}
	fmt.Fprintf(stdout, "\n合計  違反 %d · 不明 %d · 合格 %d\n", counts[model.ResultFail], counts[model.ResultUnknown], counts[model.ResultPass])
	if counts[model.ResultFail] > 0 || (strict && counts[model.ResultUnknown] > 0) {
		return evalFail
	}
	return evalOK
}

var resultLabel = map[model.Result]string{model.ResultPass: "[合格]", model.ResultFail: "[違反]", model.ResultUnknown: "[不明]"}

func printVerdicts(w io.Writer, d model.Delta, path string, nRules int, verdicts []model.Verdict) {
	fmt.Fprintf(w, "セッション %s（%s）\nルール     %s（%d 件）\n", d.SessionID, d.Session.CWD, path, nRules)
	byTurn := map[string][]model.Verdict{}
	for _, v := range verdicts {
		byTurn[v.TurnID] = append(byTurn[v.TurnID], v)
	}
	if len(verdicts) == 0 {
		fmt.Fprintln(w, "どのターンにも当てはまるルールはありません")
	}
	for _, t := range d.Turns {
		vs := byTurn[t.ID]
		if len(vs) == 0 {
			continue
		}
		prompt := "（本文なし）"
		if t.Prompt != nil {
			prompt = "「" + oneLine(*t.Prompt, 40) + "」"
		}
		fmt.Fprintf(w, "\nターン %d %s\n", t.Index+1, prompt)
		for _, v := range vs {
			fmt.Fprintf(w, "  %s %s: %s\n", resultLabel[v.Result], v.Rule, v.Message)
			if len(v.EvidenceSpanIDs) > 0 {
				fmt.Fprintf(w, "         根拠 %s\n", strings.Join(v.EvidenceSpanIDs, ", "))
			}
		}
	}
}

func oneLine(s string, n int) string {
	s = strings.SplitN(s, "\n", 2)[0]
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// loadSessions resolves eval's arguments to sessions.
func loadSessions(targets []string) ([]model.Delta, error) {
	var out []model.Delta
	var src sessionSource
	source := func() (sessionSource, error) {
		if src != nil {
			return src, nil
		}
		var err error
		if serverUp() {
			src = httpSessions{}
		} else {
			src, err = openDBSessions()
		}
		return src, err
	}
	if len(targets) == 0 {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		s, err := source()
		if err != nil {
			return nil, err
		}
		list, err := s.list()
		if err != nil {
			return nil, err
		}
		for _, row := range list {
			if row.CWD == cwd && row.TurnCount > 0 {
				targets = []string{row.ID}
				break
			}
		}
		if len(targets) == 0 {
			return nil, fmt.Errorf("%s のセッションが見つかりません（セッション ID か transcript.jsonl を指定してください）\n%s", cwd, evalUsage)
		}
	}
	for _, t := range targets {
		if strings.HasSuffix(t, ".jsonl") {
			path, err := filepath.Abs(t)
			if err != nil {
				return nil, err
			}
			ds, err := ingest.ProjectTranscripts(path)
			if err != nil {
				return nil, err
			}
			if len(ds) == 0 {
				return nil, fmt.Errorf("%s はトランスクリプトではありません（<session-id>.jsonl のファイルを指定してください）", t)
			}
			out = append(out, ds...)
			continue
		}
		s, err := source()
		if err != nil {
			return nil, err
		}
		d, err := s.get(t)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

type sessionSource interface {
	list() ([]store.SessionSummary, error)
	get(id string) (model.Delta, error)
}

// httpSessions reads from a running hv serve, which holds the live
// projection.
type httpSessions struct{}

func (httpSessions) fetch(path string, into any) error {
	resp, err := http.Get("http://" + hvAddr() + path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return store.ErrNotFound
	}
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("server returned %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(into)
}

func (h httpSessions) list() ([]store.SessionSummary, error) {
	var list []store.SessionSummary
	return list, h.fetch("/api/sessions", &list)
}

func (h httpSessions) get(id string) (model.Delta, error) {
	var d struct {
		Session model.Session `json:"session"`
		Turns   []model.Turn  `json:"turns"`
		Spans   []model.Span  `json:"spans"`
	}
	if err := h.fetch("/api/sessions/"+url.PathEscape(id), &d); err != nil {
		return model.Delta{}, notFound(id, err)
	}
	return model.Delta{SessionID: d.Session.ID, Session: &d.Session, Turns: d.Turns, Spans: d.Spans}, nil
}

// dbSessions reads the database directly when hv serve is not running.
type dbSessions struct{ st *store.Store }

func openDBSessions() (sessionSource, error) {
	home, err := hvHome()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(home, "hv.db")
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("hv のデータベース %s がありません（hv serve か hv import を先に実行してください）", path)
	}
	st, err := store.Open(path)
	if err != nil {
		return nil, err
	}
	return dbSessions{st}, nil
}

func (d dbSessions) list() ([]store.SessionSummary, error) { return d.st.ListSessions() }

func (d dbSessions) get(id string) (model.Delta, error) {
	ss, turns, spans, err := d.st.GetSession(id)
	if err != nil {
		return model.Delta{}, notFound(id, err)
	}
	return model.Delta{SessionID: ss.ID, Session: &ss, Turns: turns, Spans: spans}, nil
}

func notFound(id string, err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("セッション %s が見つかりません", id)
	}
	return err
}
