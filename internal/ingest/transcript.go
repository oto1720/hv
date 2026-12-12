package ingest

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/oto1720/hv/internal/model"
	"github.com/oto1720/hv/internal/store"
)

// A transcript directory (docs/payloads.md §4) holds, per project:
//
//	<session>.jsonl
//	<session>/subagents/agent-<id>.jsonl
//	<session>/subagents/agent-<id>.meta.json
//
// and other things hv ignores (tool-results/, memory/, subagents/model-calls/).

type fileKind int

const (
	fileMain fileKind = iota
	fileAgent
	fileMeta
)

// TranscriptFile is one importable file and the session it belongs to.
type TranscriptFile struct {
	Path      string
	SessionID string
	kind      fileKind
	agentID   string // meta files
}

func classify(path string) (TranscriptFile, bool) {
	base, dir := filepath.Base(path), filepath.Dir(path)
	parent := filepath.Base(dir)
	if parent == "subagents" && strings.HasPrefix(base, "agent-") {
		session := filepath.Base(filepath.Dir(dir))
		if !isUUID(session) {
			return TranscriptFile{}, false
		}
		switch {
		case strings.HasSuffix(base, ".meta.json"):
			id := strings.TrimSuffix(strings.TrimPrefix(base, "agent-"), ".meta.json")
			return TranscriptFile{Path: path, SessionID: session, kind: fileMeta, agentID: id}, true
		case strings.HasSuffix(base, ".jsonl"):
			return TranscriptFile{Path: path, SessionID: session, kind: fileAgent}, true
		}
		return TranscriptFile{}, false
	}
	stem := strings.TrimSuffix(base, ".jsonl")
	if stem != base && isUUID(stem) && !isUUID(parent) {
		return TranscriptFile{Path: path, SessionID: stem, kind: fileMain}, true
	}
	return TranscriptFile{}, false
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !strings.ContainsRune("0123456789abcdef", c) {
				return false
			}
		}
	}
	return true
}

// FindTranscripts lists the transcript files under path, grouped by
// session: a session's meta files, then its main file, then its subagent
// files. path is a .jsonl file (a main file brings its subagents), a
// project directory, or a directory of projects.
func FindTranscripts(path string) ([][]TranscriptFile, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	var files []TranscriptFile
	add := func(p string) {
		if f, ok := classify(p); ok {
			files = append(files, f)
		}
	}
	walk := func(root string) error {
		return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if p == root {
					return err
				}
				return nil // unreadable entry: skip it, keep the rest
			}
			if d.IsDir() {
				// Inside a session directory only subagents/ holds transcripts,
				// and nothing below subagents/ does.
				parent := filepath.Base(filepath.Dir(p))
				if p != root && (parent == "subagents" || (isUUID(parent) && d.Name() != "subagents")) {
					return filepath.SkipDir
				}
				return nil
			}
			add(p)
			return nil
		})
	}
	if info.IsDir() {
		if err := walk(path); err != nil {
			return nil, err
		}
	} else {
		add(path)
		if f, ok := classify(path); ok && f.kind == fileMain {
			sub := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
			if _, err := os.Stat(sub); err == nil {
				if err := walk(sub); err != nil {
					return nil, err
				}
			}
		}
	}
	bySession := map[string][]TranscriptFile{}
	for _, f := range files {
		bySession[f.SessionID] = append(bySession[f.SessionID], f)
	}
	ids := make([]string, 0, len(bySession))
	for id := range bySession {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([][]TranscriptFile, 0, len(ids))
	for _, id := range ids {
		g := bySession[id]
		sort.Slice(g, func(i, j int) bool {
			if g[i].kind != g[j].kind {
				return g[i].kind == fileMeta || (g[i].kind == fileMain && g[j].kind == fileAgent)
			}
			return g[i].Path < g[j].Path
		})
		out = append(out, g)
	}
	return out, nil
}

// readTranscript returns the raw_events rows in f that are past the stored
// position, and the new position. Only complete lines are read, so a line
// Claude Code is still writing is picked up next time.
func readTranscript(f TranscriptFile, pos store.TranscriptFile, redact bool) ([]store.Raw, store.TranscriptFile, error) {
	info, err := os.Stat(f.Path)
	if err != nil {
		return nil, pos, err
	}
	next := store.TranscriptFile{Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), Offset: pos.Offset}
	if next.Size == pos.Size && next.MtimeNS == pos.MtimeNS {
		return nil, pos, nil // unchanged
	}
	if f.kind == fileMeta {
		body, err := os.ReadFile(f.Path)
		if err != nil {
			return nil, pos, err
		}
		row, err := metaRow(f, body, info.ModTime())
		if err != nil {
			return nil, next, nil // not JSON (yet): skip, recorded so an unchanged file is not re-read
		}
		next.Offset = next.Size
		return []store.Raw{row}, next, nil
	}
	if next.Size < pos.Offset {
		next.Offset = 0 // rewritten: read again; uuids dedup what was kept
	}
	fh, err := os.Open(f.Path)
	if err != nil {
		return nil, pos, err
	}
	defer fh.Close()
	if _, err := fh.Seek(next.Offset, io.SeekStart); err != nil {
		return nil, pos, err
	}
	var rows []store.Raw
	r := bufio.NewReaderSize(fh, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			break // a partial last line waits for its newline
		}
		if err != nil {
			return nil, pos, err
		}
		next.Offset += int64(len(line))
		if row, ok := recordRow(line, redact); ok {
			rows = append(rows, row)
		}
	}
	return rows, next, nil
}

// recordRow turns one transcript line into a raw_events row, or reports
// that hv does not import it (other record types, torn lines).
func recordRow(line []byte, redact bool) (store.Raw, bool) {
	var head struct {
		Type       string `json:"type"`
		UUID       string `json:"uuid"`
		Timestamp  string `json:"timestamp"`
		SessionID  string `json:"sessionId"`
		Attachment struct {
			Type string `json:"type"`
		} `json:"attachment"`
	}
	line = bytes.TrimSpace(line)
	if json.Unmarshal(line, &head) != nil || head.UUID == "" || head.SessionID == "" {
		return store.Raw{}, false
	}
	name, trim := transcriptKinds[head.Type], trimRecord
	if head.Type == "attachment" && listingAttachments[head.Attachment.Type] {
		name, trim = EvTranscriptAttachment, trimListing
	}
	if name == "" {
		return store.Raw{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, head.Timestamp)
	if err != nil {
		return store.Raw{}, false
	}
	payload, err := trim(line, redact)
	if err != nil {
		return store.Raw{}, false
	}
	return store.Raw{
		Key:       "transcript:" + head.UUID,
		Env:       model.Envelope{ReceivedAt: at.UTC(), Source: model.SourceTranscript, Payload: payload},
		EventName: name,
		SessionID: head.SessionID,
	}, true
}

// listingAttachments are the attachments that say what Claude could see:
// skill_listing ({names}) and agent_listing_delta ({addedTypes, removedTypes,
// builtInTypes}). Coverage reads them to tell built-ins from undefined names.
var listingAttachments = map[string]bool{"skill_listing": true, "agent_listing_delta": true}

// listingKeys are the attachment fields kept, redact or not: names only.
// Descriptions (content, addedLines) and the rendered reminder are dropped;
// the transcript on disk keeps them.
var listingKeys = []string{"type", "names", "isInitial", "addedTypes", "removedTypes", "builtInTypes", "builtInPluginTypes"}

func trimListing(line []byte, _ bool) ([]byte, error) {
	var rec map[string]json.RawMessage
	if err := json.Unmarshal(line, &rec); err != nil {
		return nil, err
	}
	var att map[string]json.RawMessage
	if err := json.Unmarshal(rec["attachment"], &att); err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, k := range redactKeys {
		if v, ok := rec[k]; ok {
			out[k] = v
		}
	}
	kept := map[string]json.RawMessage{}
	for _, k := range listingKeys {
		if v, ok := att[k]; ok {
			kept[k] = v
		}
	}
	out["attachment"] = kept
	return marshalNoEscape(out)
}

// metaRow wraps a meta.json as {agentId, sessionId, meta}. meta.json has no
// timestamp; its mtime stands in (the fold uses it only for ordering, and
// learn applies its facts regardless).
func metaRow(f TranscriptFile, body []byte, mtime time.Time) (store.Raw, error) {
	meta, err := CompactPayload(body)
	if err != nil {
		return store.Raw{}, err
	}
	payload, err := marshalNoEscape(metaPayload{AgentID: f.agentID, SessionID: f.SessionID, Meta: meta})
	if err != nil {
		return store.Raw{}, err
	}
	sum := sha256.Sum256(meta)
	return store.Raw{
		Key:       "meta:" + f.agentID + ":" + hex.EncodeToString(sum[:]),
		Env:       model.Envelope{ReceivedAt: mtime.UTC(), Source: model.SourceTranscript, Payload: payload},
		EventName: EvSubagentMeta,
		SessionID: f.SessionID,
	}, nil
}

// trimRecord is the record as stored. Always dropped, because hv never reads
// them and the transcript on disk keeps them: a thinking block's signature
// (opaque base64, ~6% of record bytes) and toolUseResult (a structured copy
// of tool_result.content, ~30% of stored bytes). Under redact
// the record is rebuilt from redactKeys only (fail-closed: a field Claude
// Code adds later, like wireToolInputs that copies tool inputs, is dropped),
// and its content keeps only what classifies it: a system prompt's prefix,
// a typed command's name, tool names and keptToolInput.
func trimRecord(line []byte, redact bool) ([]byte, error) {
	if !redact && !bytes.Contains(line, []byte(`"signature"`)) && !bytes.Contains(line, []byte(`"toolUseResult"`)) {
		return line, nil // verbatim: the common case costs no re-encode
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var rec map[string]any
	if err := dec.Decode(&rec); err != nil {
		return nil, err
	}
	delete(rec, "toolUseResult")
	msg, _ := rec["message"].(map[string]any)
	if msg != nil {
		blocks, _ := msg["content"].([]any)
		for _, b := range blocks {
			if m, ok := b.(map[string]any); ok && m["type"] == "thinking" {
				delete(m, "signature")
			}
		}
	}
	if redact {
		rec = redactRecord(rec, msg)
	}
	return marshalNoEscape(rec)
}

// redactKeys are the record fields kept under --redact: the ones the
// reducer reads, plus the record's identity.
var redactKeys = []string{
	"type", "uuid", "parentUuid", "timestamp", "sessionId", "promptId", "agentId", "isSidechain",
	"isMeta", "isCompactSummary", "sourceToolUseID", "turnOrigin", "attributionSkill", "attributionAgent",
	"cwd", "version",
}

// keptToolInput are the only tool input keys kept under --redact: what the
// span attrs show.
var keptToolInput = map[string]bool{
	"command": true, "file_path": true, "skill": true, "subagent_type": true,
	"description": true, "pattern": true, "url": true, "query": true,
}

func redactRecord(rec, msg map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range redactKeys {
		if v, ok := rec[k]; ok {
			out[k] = v
		}
	}
	if msg == nil {
		return out
	}
	m := map[string]any{"role": msg["role"]}
	out["message"] = m
	if text, ok := msg["content"].(string); ok {
		m["content"] = redactText(text)
		return out
	}
	blocks, _ := msg["content"].([]any)
	kept := []any{}
	for _, b := range blocks {
		bl, ok := b.(map[string]any)
		if !ok {
			continue
		}
		switch bl["type"] {
		case "text":
			s, _ := bl["text"].(string)
			kept = append(kept, map[string]any{"type": "text", "text": redactText(s)})
		case "thinking":
			kept = append(kept, map[string]any{"type": "thinking"})
		case "tool_use":
			in := map[string]any{}
			if src, ok := bl["input"].(map[string]any); ok {
				for k, v := range src {
					if keptToolInput[k] {
						in[k] = v
					}
				}
			}
			kept = append(kept, map[string]any{"type": "tool_use", "id": bl["id"], "name": bl["name"], "input": in})
		case "tool_result":
			kept = append(kept, map[string]any{"type": "tool_result", "tool_use_id": bl["tool_use_id"], "is_error": bl["is_error"]})
		}
	}
	m["content"] = kept
	return out
}

// redactText keeps only what the reducer needs to classify a prompt.
func redactText(s string) string {
	if c, ok := parseCommand(s); ok {
		return "<command-name>/" + c.name + "</command-name>"
	}
	if p, ok := SystemPromptPrefix(s); ok {
		return p
	}
	for _, p := range localPromptPrefixes {
		if strings.HasPrefix(s, p) {
			return p
		}
	}
	return ""
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// ProjectTranscripts derives the sessions in the transcript files under path
// (see FindTranscripts) in memory, without a database: the same projection
// hv import stores, one delta per session that has a session row.
func ProjectTranscripts(path string) ([]model.Delta, error) {
	groups, err := FindTranscripts(path)
	if err != nil {
		return nil, err
	}
	var out []model.Delta
	for _, g := range groups {
		seen := map[string]bool{}
		var rows []store.Raw
		for _, f := range g {
			rs, _, err := readTranscript(f, store.TranscriptFile{}, false)
			if err != nil {
				return nil, err
			}
			for _, r := range rs {
				if !seen[r.Key] {
					seen[r.Key] = true
					rows = append(rows, r)
				}
			}
		}
		// The order EachRaw reads stored rows in: received_at, then insertion.
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Env.ReceivedAt.Before(rows[j].Env.ReceivedAt) })
		events := make([]model.Event, 0, len(rows))
		for i, r := range rows {
			if ev, err := ParseEvent(int64(i+1), r.Env); err == nil {
				events = append(events, ev)
			}
		}
		if d := Project(g[0].SessionID, events).All(); d.Session != nil {
			out = append(out, d)
		}
	}
	return out, nil
}
