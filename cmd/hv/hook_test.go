package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oto1720/hv/internal/model"
)

const hookInput = `{"hook_event_name":"PostToolUse","session_id":"s1","prompt_id":"p1","prompt":"secret prompt","tool_name":"Write","tool_use_id":"toolu_1","tool_input":{"file_path":"/w/a.txt","content":"secret body","command":"ls"},"tool_response":{"filePath":"/w/a.txt","content":"secret body"},"last_assistant_message":"secret reply"}`

type hookRun struct {
	stdout  string
	elapsed time.Duration
	spooled []model.Envelope
}

// runHook runs the built binary like Claude Code does and requires exit 0.
func runHook(t *testing.T, bin, addr string, args ...string) hookRun {
	t.Helper()
	home := t.TempDir()
	cmd := exec.Command(bin, append([]string{"hook"}, args...)...)
	cmd.Env = append(os.Environ(), "HV_HOME="+home, "HV_ADDR="+addr)
	cmd.Stdin = strings.NewReader(hookInput)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("want exit 0, got %v", err)
	}
	run := hookRun{stdout: stdout.String(), elapsed: time.Since(start)}
	files, _ := filepath.Glob(filepath.Join(home, "spool", "*.jsonl"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		var env model.Envelope
		if err := json.Unmarshal(bytes.TrimSpace(b), &env); err != nil {
			t.Fatalf("spool %s: %v", f, err)
		}
		run.spooled = append(run.spooled, env)
	}
	return run
}

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func TestHookWithoutServerSpools(t *testing.T) {
	run := runHook(t, buildHV(t), freeAddr(t))
	if run.stdout != "" {
		t.Fatalf("stdout not empty: %q", run.stdout)
	}
	if len(run.spooled) != 1 {
		t.Fatalf("want 1 spooled envelope, got %d", len(run.spooled))
	}
	env := run.spooled[0]
	if env.Source != model.SourceHook || env.ReceivedAt.IsZero() {
		t.Fatalf("envelope = %+v", env)
	}
	var want, got any
	json.Unmarshal([]byte(hookInput), &want)
	json.Unmarshal(env.Payload, &got)
	if !jsonEqual(want, got) {
		t.Fatalf("payload changed: %s", env.Payload)
	}
}

func TestHookGivesUpOnHungServer(t *testing.T) {
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer ts.Close()
	defer close(release)
	run := runHook(t, buildHV(t), ts.Listener.Addr().String())
	if run.elapsed >= 700*time.Millisecond {
		t.Fatalf("hook took %v", run.elapsed)
	}
	if run.stdout != "" || len(run.spooled) != 1 {
		t.Fatalf("stdout %q, spooled %d", run.stdout, len(run.spooled))
	}
}

func receivingServer(t *testing.T) (*httptest.Server, chan model.Envelope) {
	got := make(chan model.Envelope, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var env model.Envelope
		json.Unmarshal(b, &env)
		if r.URL.Path == "/api/events" {
			got <- env
		}
		w.Write([]byte(`{"ok":true,"duplicate":false}`))
	}))
	t.Cleanup(ts.Close)
	return ts, got
}

func TestHookSendsToServer(t *testing.T) {
	ts, got := receivingServer(t)
	run := runHook(t, buildHV(t), ts.Listener.Addr().String())
	if run.stdout != "" || len(run.spooled) != 0 {
		t.Fatalf("stdout %q, spooled %d", run.stdout, len(run.spooled))
	}
	select {
	case env := <-got:
		if !strings.Contains(string(env.Payload), "secret prompt") {
			t.Fatalf("payload = %s", env.Payload)
		}
	default:
		t.Fatal("server received nothing")
	}
}

func TestHookRedact(t *testing.T) {
	ts, got := receivingServer(t)
	runHook(t, buildHV(t), ts.Listener.Addr().String(), "--redact")
	env := <-got
	if strings.Contains(string(env.Payload), "secret") {
		t.Fatalf("redacted payload leaks: %s", env.Payload)
	}
	var p map[string]any
	json.Unmarshal(env.Payload, &p)
	in, _ := p["tool_input"].(map[string]any)
	if p["hook_event_name"] != "PostToolUse" || p["tool_use_id"] != "toolu_1" || in["file_path"] != "/w/a.txt" || in["command"] != "ls" {
		t.Fatalf("redaction removed identifying fields: %s", env.Payload)
	}
	if _, ok := p["prompt"]; ok {
		t.Fatalf("prompt kept: %s", env.Payload)
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}
