package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/oto1720/hv/internal/ingest"
	"github.com/oto1720/hv/internal/model"
)

const sendTimeout = 500 * time.Millisecond

// hook forwards one hook payload from stdin to the server, spooling it when
// the server is unreachable. It never writes to stdout and never fails.
func hook(stdin io.Reader, args []string) {
	redactOn := false
	for _, a := range args {
		redactOn = redactOn || a == "--redact"
	}
	received := time.Now()
	body, err := io.ReadAll(stdin)
	if err != nil {
		logf("read stdin: %v", err)
		return
	}
	if redactOn {
		if body, err = redact(body); err != nil {
			logf("redact: %v", err)
			return // never store an unredacted payload in redact mode
		}
	}
	line, err := marshal(model.Envelope{ReceivedAt: received, Source: model.SourceHook, Payload: body})
	if err != nil {
		logf("stdin is not JSON: %v", err)
		return
	}
	if err := send(line); err != nil {
		logf("send: %v; spooling", err)
		if err := spool(line); err != nil {
			logf("spool: %v", err)
		}
	}
}

func send(line []byte) error {
	client := &http.Client{Timeout: sendTimeout}
	resp, err := client.Post("http://"+hvAddr()+"/api/events", "application/json", bytes.NewReader(line))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("server returned %s", resp.Status)
	}
	return nil
}

// spool writes the envelope to its own file, $HV_HOME/spool/<unixnano>-<pid>.jsonl,
// via a temp name so `hv serve` never reads a half-written line.
func spool(line []byte) error {
	home, err := hvHome()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, "spool")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := strconv.FormatInt(time.Now().UnixNano(), 10) + "-" + strconv.Itoa(os.Getpid())
	tmp := filepath.Join(dir, name+".tmp")
	if err := os.WriteFile(tmp, append(line, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, name+".jsonl"))
}

// redactedTop are payload keys holding prompt or tool I/O bodies.
var redactedTop = []string{"prompt", "command_args", "tool_response", "last_assistant_message", "delta"}

// keptToolInput are the only tool_input keys kept under --redact.
var keptToolInput = map[string]bool{"command": true, "file_path": true, "skill": true, "subagent_type": true, "description": true}

// redact strips prompt and tool I/O bodies. Two things survive so the span
// tree stays correct: a system prompt keeps only its prefix (turn grouping),
// and tool_response keeps only agentId (Agent call -> subagent link).
func redact(body []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var p map[string]any
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	prefix := ""
	if s, ok := p["prompt"].(string); ok {
		prefix, _ = ingest.SystemPromptPrefix(s)
	}
	agentID := ""
	if r, ok := p["tool_response"].(map[string]any); ok {
		agentID, _ = r["agentId"].(string)
	}
	for _, k := range redactedTop {
		delete(p, k)
	}
	if prefix != "" {
		p["prompt"] = prefix
	}
	if agentID != "" {
		p["tool_response"] = map[string]any{"agentId": agentID}
	}
	filterToolInput(p)
	if calls, ok := p["tool_calls"].([]any); ok {
		for _, c := range calls {
			if m, ok := c.(map[string]any); ok {
				delete(m, "tool_response")
				filterToolInput(m)
			}
		}
	}
	return marshal(p)
}

// marshal is json.Marshal without HTML escaping, so stored payloads keep
// the hook's own spelling of <, > and &.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func filterToolInput(m map[string]any) {
	in, ok := m["tool_input"].(map[string]any)
	if !ok {
		return
	}
	for k := range in {
		if !keptToolInput[k] {
			delete(in, k)
		}
	}
}

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "hv hook: "+format+"\n", args...)
}
