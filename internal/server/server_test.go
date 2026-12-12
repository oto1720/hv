package server_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
