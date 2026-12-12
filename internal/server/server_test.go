package server_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/oto1720/hv/internal/ingest"
	"github.com/oto1720/hv/internal/model"
	"github.com/oto1720/hv/internal/server"
	"github.com/oto1720/hv/internal/store"
)

func newServer(t *testing.T, dist fstest.MapFS) *httptest.Server {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "hv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hub := server.NewHub()
	svc := ingest.NewService(st, hub.Publish)
	ts := httptest.NewServer(server.New(svc, st, hub, dist))
	t.Cleanup(ts.Close)
	return ts
}

func envelope(payload string) []byte {
	b, _ := json.Marshal(model.Envelope{
		ReceivedAt: time.Date(2026, 12, 12, 10, 0, 0, 123, time.FixedZone("JST", 9*3600)),
		Source:     model.SourceHook,
		Payload:    json.RawMessage(payload),
	})
	return b
}

func post(t *testing.T, ts *httptest.Server, body []byte) (int, map[string]any) {
	t.Helper()
	resp, err := http.Post(ts.URL+"/api/events", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

const preTool = `{"hook_event_name":"PreToolUse","session_id":"s1","prompt_id":"p1","cwd":"/w","tool_name":"Bash","tool_use_id":"toolu_1","tool_input":{"command":"ls"}}`

func TestPostThenGetSession(t *testing.T) {
	ts := newServer(t, nil)
	code, out := post(t, ts, envelope(preTool))
	if code != 200 || out["ok"] != true || out["duplicate"] != false {
		t.Fatalf("post: %d %v", code, out)
	}
	code, out = post(t, ts, envelope(preTool))
	if code != 200 || out["duplicate"] != true {
		t.Fatalf("duplicate post: %d %v", code, out)
	}

	resp, err := http.Get(ts.URL + "/api/sessions/s1")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Session model.Session `json:"session"`
		Turns   []model.Turn  `json:"turns"`
		Spans   []model.Span  `json:"spans"`
	}
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if got.Session.ID != "s1" || got.Session.CWD != "/w" {
		t.Fatalf("session = %+v", got.Session)
	}
	ids := map[string]model.Span{}
	for _, sp := range got.Spans {
		ids[sp.ID] = sp
	}
	if len(got.Spans) != 2 || ids["main:s1"].Kind != model.KindAgent || ids["toolu_1"].ParentID != "main:s1" ||
		ids["toolu_1"].Status != model.StatusRunning {
		t.Fatalf("spans = %+v", got.Spans)
	}

	resp, _ = http.Get(ts.URL + "/api/sessions")
	var list []map[string]any
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list) != 1 || list[0]["span_count"] != float64(2) || list[0]["last_event_at"] == nil {
		t.Fatalf("list = %v", list)
	}

	resp, _ = http.Get(ts.URL + "/api/sessions/nope")
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("missing session: %d", resp.StatusCode)
	}
}

func TestPostRejectsBadInput(t *testing.T) {
	ts := newServer(t, nil)
	for _, body := range [][]byte{[]byte("not json"), envelope(`{"session_id":"s"}`), envelope(`{"hook_event_name":"Stop"}`)} {
		if code, _ := post(t, ts, body); code != 400 {
			t.Errorf("%s: got %d, want 400", body, code)
		}
	}
}

func TestStreamDeliversDelta(t *testing.T) {
	ts := newServer(t, nil)
	resp, err := http.Get(ts.URL + "/api/stream?session=s1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type %q", ct)
	}
	post(t, ts, envelope(`{"hook_event_name":"Stop","session_id":"other"}`)) // filtered out
	post(t, ts, envelope(preTool))

	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	var event string
	timeout := time.After(5 * time.Second)
	for {
		select {
		case l := <-lines:
			if strings.HasPrefix(l, "event: ") {
				event = strings.TrimPrefix(l, "event: ")
			}
			if strings.HasPrefix(l, "data: ") {
				var d model.Delta
				if err := json.Unmarshal([]byte(strings.TrimPrefix(l, "data: ")), &d); err != nil {
					t.Fatal(err)
				}
				if event != "delta" || d.SessionID != "s1" || len(d.Spans) != 2 || d.Session == nil {
					t.Fatalf("event %q delta %+v", event, d)
				}
				return
			}
		case <-timeout:
			t.Fatal("no delta received")
		}
	}
}

func TestStaticFallback(t *testing.T) {
	get := func(ts *httptest.Server, path string) (int, string) {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	empty := newServer(t, fstest.MapFS{".gitkeep": {}})
	if code, body := get(empty, "/"); code != 200 || !strings.Contains(body, "make web") {
		t.Fatalf("unbuilt: %d %q", code, body)
	}

	built := newServer(t, fstest.MapFS{
		"index.html":    {Data: []byte("<html>app</html>")},
		"assets/app.js": {Data: []byte("console.log(1)")},
	})
	if code, body := get(built, "/sessions/abc"); code != 200 || body != "<html>app</html>" {
		t.Fatalf("spa fallback: %d %q", code, body)
	}
	if code, body := get(built, "/assets/app.js"); code != 200 || body != "console.log(1)" {
		t.Fatalf("asset: %d %q", code, body)
	}
	if code, _ := get(built, "/api/unknown"); code != 404 {
		t.Fatalf("unknown api: %d", code)
	}
	// After an upgrade the browser must refetch index.html, which names the new bundle.
	resp, err := http.Get(built.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("index.html Cache-Control = %q", cc)
	}
}

func postImport(t *testing.T, ts *httptest.Server, body string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Post(ts.URL+"/api/import", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestImportEndpoint(t *testing.T) {
	ts := newServer(t, nil)
	dir, _ := filepath.Abs(filepath.Join("..", "..", "testdata", "subagent", "transcript"))
	req, _ := json.Marshal(map[string]any{"path": dir})
	code, out := postImport(t, ts, string(req))
	if code != 200 || out["records"].(float64) == 0 || out["sessions"] != float64(1) {
		t.Fatalf("import: %d %v", code, out)
	}
	if code, out = postImport(t, ts, string(req)); code != 200 || out["records"] != float64(0) {
		t.Fatalf("re-import: %d %v", code, out)
	}
	resp, _ := http.Get(ts.URL + "/api/sessions")
	var list []map[string]any
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list) != 1 || list[0]["has_hooks"] != false || list[0]["ended_at"] == nil {
		t.Fatalf("list = %v", list)
	}
	for _, bad := range []string{`not json`, `{"path":"relative/dir"}`, `{"path":"/no/such/dir"}`} {
		if code, _ := postImport(t, ts, bad); code != 400 {
			t.Errorf("%s: got %d, want 400", bad, code)
		}
	}
}

func getJSON(t *testing.T, url string, into any) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	json.NewDecoder(resp.Body).Decode(into)
	return resp.StatusCode
}

type coverageBody struct {
	Sessions   int             `json:"sessions"`
	Version    *map[string]any `json:"version"`
	ScannedNow bool            `json:"scanned_now"`
	Items      []struct {
		Name   string         `json:"name"`
		Counts map[string]int `json:"counts"`
	} `json:"items"`
	NeverInvoked []struct {
		Name string `json:"name"`
	} `json:"never_invoked"`
	UndefinedInvoked []struct {
		Name string `json:"name"`
	} `json:"undefined_invoked"`
}

// Coverage of a project nobody indexed scans it on the spot; once indexed,
// the recorded version is used and shows in the project list.
func TestCoverageEndpoints(t *testing.T) {
	t.Setenv("HV_CLAUDE_HOME", t.TempDir())
	project := t.TempDir()
	for _, name := range []string{"used", "idle"} {
		p := filepath.Join(project, ".claude", "skills", name, "SKILL.md")
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("---\nname: "+name+"\n---\n"), 0o644)
	}
	ts := newServer(t, nil)
	cwd, _ := json.Marshal(project)
	for i, skill := range []string{"used", "ghost"} {
		ev := `{"hook_event_name":"PreToolUse","session_id":"s1","prompt_id":"p1","cwd":` + string(cwd) +
			`,"tool_name":"Skill","tool_use_id":"toolu_` + skill + `","tool_input":{"skill":"` + skill + `"}}`
		if code, _ := post(t, ts, envelope(ev)); code != 200 {
			t.Fatalf("event %d: %d", i, code)
		}
	}

	url := ts.URL + "/api/coverage?cwd=" + project
	var cov coverageBody
	if code := getJSON(t, url, &cov); code != 200 {
		t.Fatalf("coverage: %d", code)
	}
	if !cov.ScannedNow || cov.Version != nil || cov.Sessions != 1 {
		t.Fatalf("unindexed coverage: %+v", cov)
	}
	got := map[string]map[string]int{}
	for _, it := range cov.Items {
		got[it.Name] = it.Counts
	}
	if got["used"]["model"] != 1 || got["idle"]["total"] != 0 || len(cov.NeverInvoked) != 1 || cov.NeverInvoked[0].Name != "idle" {
		t.Fatalf("counts %v, never %v", got, cov.NeverInvoked)
	}
	if len(cov.UndefinedInvoked) != 1 || cov.UndefinedInvoked[0].Name != "ghost" {
		t.Fatalf("undefined %v", cov.UndefinedInvoked)
	}

	body, _ := json.Marshal(map[string]string{"cwd": project})
	resp, err := http.Post(ts.URL+"/api/index", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var v model.HarnessVersion
	json.NewDecoder(resp.Body).Decode(&v)
	resp.Body.Close()
	if resp.StatusCode != 200 || v.ID == 0 || len(v.Inventory.Definitions) != 2 {
		t.Fatalf("index: %d %+v", resp.StatusCode, v)
	}
	cov = coverageBody{}
	getJSON(t, url, &cov)
	if cov.ScannedNow || cov.Version == nil || (*cov.Version)["id"] != float64(v.ID) {
		t.Fatalf("indexed coverage: %+v", cov)
	}
	var projects []map[string]any
	getJSON(t, ts.URL+"/api/projects", &projects)
	if len(projects) != 1 || projects[0]["cwd"] != project || projects[0]["sessions"] != float64(1) || projects[0]["version"] == nil {
		t.Fatalf("projects = %v", projects)
	}

	for _, bad := range []string{"?cwd=relative", "?cwd=" + project + "&since=yesterday"} {
		if code := getJSON(t, ts.URL+"/api/coverage"+bad, &map[string]any{}); code != 400 {
			t.Errorf("%s: got %d, want 400", bad, code)
		}
	}
}

func TestVerdictsEndpoint(t *testing.T) {
	ts := newServer(t, nil)
	cwd := t.TempDir()
	for _, p := range []string{
		`{"hook_event_name":"UserPromptSubmit","session_id":"s1","prompt_id":"p1","cwd":"` + cwd + `","prompt":"一覧を出して"}`,
		`{"hook_event_name":"PreToolUse","session_id":"s1","prompt_id":"p1","cwd":"` + cwd + `","tool_name":"Bash","tool_use_id":"toolu_1","tool_input":{"command":"ls -la"}}`,
		`{"hook_event_name":"Stop","session_id":"s1","prompt_id":"p1","cwd":"` + cwd + `"}`,
	} {
		if code, out := post(t, ts, envelope(p)); code != 200 {
			t.Fatalf("post: %d %v", code, out)
		}
	}
	type response struct {
		RulesPath  string           `json:"rules_path"`
		RulesFound bool             `json:"rules_found"`
		RuleCount  int              `json:"rule_count"`
		Errors     []map[string]any `json:"errors"`
		Verdicts   []model.Verdict  `json:"verdicts"`
	}
	rulesPath := filepath.Join(cwd, ".claude", "hv.expect.yaml")
	get := func() response {
		t.Helper()
		var r response
		if code := getJSON(t, ts.URL+"/api/sessions/s1/verdicts", &r); code != 200 {
			t.Fatalf("status %d", code)
		}
		if r.RulesPath != rulesPath || r.Errors == nil || r.Verdicts == nil {
			t.Fatalf("response = %+v", r)
		}
		return r
	}

	if r := get(); r.RulesFound || len(r.Verdicts) != 0 {
		t.Fatalf("no rules file: %+v", r)
	}

	os.MkdirAll(filepath.Dir(rulesPath), 0o755)
	os.WriteFile(rulesPath, []byte("rules:\n  - name: ls を使わない\n    expect: { forbid: { tool: Bash, command_matches: \"^ls\" } }\n  - name: 計画\n    expect: { invoked: agent:planner }\n"), 0o644)
	r := get()
	if !r.RulesFound || r.RuleCount != 2 || len(r.Verdicts) != 2 {
		t.Fatalf("verdicts: %+v", r)
	}
	if v := r.Verdicts[0]; v.TurnID != "p1" || v.Rule != "ls を使わない" || v.Result != model.ResultFail || len(v.EvidenceSpanIDs) != 1 || v.EvidenceSpanIDs[0] != "toolu_1" {
		t.Fatalf("forbid verdict = %+v", v)
	}
	if v := r.Verdicts[1]; v.Result != model.ResultFail || v.EvidenceSpanIDs == nil {
		t.Fatalf("invoked verdict = %+v", v)
	}

	// Re-read on every request: a broken edit shows as errors with lines.
	os.WriteFile(rulesPath, []byte("rules:\n  - name: a\n    expect: { invoked: planner }\n"), 0o644)
	r = get()
	if !r.RulesFound || len(r.Verdicts) != 0 || len(r.Errors) != 1 || r.Errors[0]["line"] != float64(3) {
		t.Fatalf("yaml error: %+v", r)
	}

	resp, _ := http.Get(ts.URL + "/api/sessions/nope/verdicts")
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("missing session: %d", resp.StatusCode)
	}
}

// Two sessions start under two versions of one skill's description; the
// comparison shows the changed file, the invocation rates, and the rule
// pass rates of each.
func TestVersionsAndCompare(t *testing.T) {
	t.Setenv("HV_CLAUDE_HOME", t.TempDir())
	project := t.TempDir()
	skillPath := filepath.Join(project, ".claude", "skills", "poet", "SKILL.md")
	os.MkdirAll(filepath.Dir(skillPath), 0o755)
	writeSkill := func(desc string) {
		os.WriteFile(skillPath, []byte("---\nname: poet\ndescription: "+desc+"\n---\nbody\n"), 0o644)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "hv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hub := server.NewHub()
	svc := ingest.NewService(st, hub.Publish)
	svc.IndexSessions(nil, func(err error) { t.Error(err) })
	ts := httptest.NewServer(server.New(svc, st, hub, nil))
	t.Cleanup(ts.Close)

	cwd, _ := json.Marshal(project)
	send := func(sec int, payload string) {
		t.Helper()
		b, _ := json.Marshal(model.Envelope{ReceivedAt: time.Date(2026, 12, 12, 10, 0, sec, 0, time.UTC), Source: model.SourceHook, Payload: json.RawMessage(payload)})
		if code, out := post(t, ts, b); code != 200 {
			t.Fatalf("post %s: %d %v", payload, code, out)
		}
	}
	session := func(sec int, id, tool string) {
		t.Helper()
		head := `{"session_id":"` + id + `","cwd":` + string(cwd) + `,"prompt_id":"p-` + id + `",`
		send(sec, head+`"hook_event_name":"SessionStart","source":"startup"}`)
		svc.Wait() // the version is read at SessionStart, before the file changes again
		send(sec+1, head+`"hook_event_name":"UserPromptSubmit","prompt":"秋の詩を書いて"}`)
		send(sec+2, head+`"hook_event_name":"PreToolUse",`+tool)
		send(sec+3, head+`"hook_event_name":"Stop"}`)
	}
	writeSkill("Writes haiku about a theme")
	session(0, "s1", `"tool_name":"Skill","tool_use_id":"toolu_1","tool_input":{"skill":"poet"}}`)
	writeSkill("Summarizes git logs")
	session(10, "s2", `"tool_name":"Bash","tool_use_id":"toolu_2","tool_input":{"command":"ls"}}`)
	rulesPath := filepath.Join(project, ".claude", "hv.expect.yaml")
	os.WriteFile(rulesPath, []byte("rules:\n  - name: 詩はskillで\n    when: { prompt_matches: \"詩\" }\n    expect: { invoked: skill:poet }\n"), 0o644)

	var versions []store.VersionStats
	if code := getJSON(t, ts.URL+"/api/versions?cwd="+project, &versions); code != 200 || len(versions) != 2 {
		t.Fatalf("versions: %d %+v", code, versions)
	}
	b, a := versions[0], versions[1] // seen last first
	if a.Sessions != 1 || a.Turns != 1 || b.Sessions != 1 || b.Turns != 1 || a.ID == b.ID {
		t.Fatalf("versions = %+v", versions)
	}

	type invocations struct {
		Presence string   `json:"presence"`
		Turns    int      `json:"turns"`
		Rate     *float64 `json:"rate"`
	}
	type side struct {
		ID        int64 `json:"id"`
		Sessions  int   `json:"sessions"`
		Turns     int   `json:"turns"`
		ToolCalls int   `json:"tool_calls"`
	}
	type response struct {
		A, B       side
		RulesFound bool             `json:"rules_found"`
		RuleErrors []map[string]any `json:"rule_errors"`
		Files      []struct {
			Change       string `json:"change"`
			Path         string `json:"path"`
			DescriptionA string `json:"description_a"`
			DescriptionB string `json:"description_b"`
		} `json:"files"`
		Invocations []struct {
			Kind string      `json:"kind"`
			Name string      `json:"name"`
			A    invocations `json:"a"`
			B    invocations `json:"b"`
		} `json:"invocations"`
		Rules []struct {
			Rule string         `json:"rule"`
			A    map[string]any `json:"a"`
			B    map[string]any `json:"b"`
		} `json:"rules"`
	}
	url := fmt.Sprintf("%s/api/compare?cwd=%s&a=%d&b=%d", ts.URL, project, a.ID, b.ID)
	var r response
	if code := getJSON(t, url, &r); code != 200 {
		t.Fatalf("compare: %d", code)
	}
	if r.A.ID != a.ID || r.B.ID != b.ID || r.A.Sessions != 1 || r.B.Turns != 1 || r.B.ToolCalls != 1 || r.A.ToolCalls != 0 {
		t.Fatalf("sides: %+v %+v", r.A, r.B)
	}
	if len(r.Files) != 1 || r.Files[0].Change != "changed" || r.Files[0].Path != ".claude/skills/poet/SKILL.md" ||
		r.Files[0].DescriptionA != "Writes haiku about a theme" || r.Files[0].DescriptionB != "Summarizes git logs" {
		t.Fatalf("files = %+v", r.Files)
	}
	if len(r.Invocations) != 1 || r.Invocations[0].Name != "poet" || *r.Invocations[0].A.Rate != 1 || *r.Invocations[0].B.Rate != 0 ||
		r.Invocations[0].B.Presence != "defined" {
		t.Fatalf("invocations = %+v", r.Invocations)
	}
	if !r.RulesFound || len(r.Rules) != 1 || r.Rules[0].A["pass"] != float64(1) || r.Rules[0].A["pass_rate"] != float64(1) ||
		r.Rules[0].B["fail"] != float64(1) || r.Rules[0].B["pass_rate"] != float64(0) {
		t.Fatalf("rules = %+v", r.Rules)
	}

	// A broken rules file empties the rules and says why.
	os.WriteFile(rulesPath, []byte("rules:\n  - name: a\n    expect: { invoked: planner }\n"), 0o644)
	r = response{}
	getJSON(t, url, &r)
	if !r.RulesFound || len(r.Rules) != 0 || len(r.RuleErrors) != 1 || r.RuleErrors[0]["line"] != float64(3) || len(r.Invocations) != 1 {
		t.Fatalf("broken rules: %+v", r)
	}

	other := t.TempDir()
	body, _ := json.Marshal(map[string]string{"cwd": other})
	resp, err := http.Post(ts.URL+"/api/index", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var ov model.HarnessVersion
	json.NewDecoder(resp.Body).Decode(&ov)
	resp.Body.Close()
	for q, want := range map[string]int{
		"/api/versions?cwd=relative":                                       400,
		"/api/compare?cwd=relative&a=1&b=2":                                400,
		fmt.Sprintf("/api/compare?cwd=%s&a=x&b=%d", project, b.ID):         400,
		fmt.Sprintf("/api/compare?cwd=%s&a=%d", project, a.ID):             400,
		fmt.Sprintf("/api/compare?cwd=%s&a=999&b=%d", project, b.ID):       404,
		fmt.Sprintf("/api/compare?cwd=%s&a=%d&b=%d", project, a.ID, ov.ID): 404, // another project's version
	} {
		if code := getJSON(t, ts.URL+q, &map[string]any{}); code != want {
			t.Errorf("%s: got %d, want %d", q, code, want)
		}
	}
}
