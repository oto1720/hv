// Package store keeps raw events and the derived projection in SQLite.
package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/oto1720/hv/internal/model"
	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a session does not exist.
var ErrNotFound = errors.New("not found")

// timeFormat is fixed-width UTC so TEXT columns sort chronologically.
const timeFormat = "2006-01-02T15:04:05.000000000Z"

// migrations run in order; schema_version records how many have run.
var migrations = []string{
	`CREATE TABLE raw_events (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		dedup_key    TEXT NOT NULL UNIQUE,
		received_at  TEXT NOT NULL,
		source       TEXT NOT NULL,
		event_name   TEXT NOT NULL,
		session_id   TEXT NOT NULL,
		payload_json TEXT NOT NULL
	);
	CREATE INDEX raw_events_order ON raw_events(received_at, id);
	CREATE INDEX raw_events_session ON raw_events(session_id, received_at);
	CREATE TABLE sessions (
		id                 TEXT PRIMARY KEY,
		cwd                TEXT NOT NULL,
		started_at         TEXT NOT NULL,
		ended_at           TEXT,
		harness_version_id INTEGER
	);
	CREATE TABLE turns (
		session_id      TEXT NOT NULL,
		id              TEXT NOT NULL,
		idx             INTEGER NOT NULL,
		prompt          TEXT,
		origin          TEXT NOT NULL,
		started_at      TEXT NOT NULL,
		ended_at        TEXT,
		prompt_ids_json TEXT NOT NULL,
		PRIMARY KEY (session_id, id)
	);
	CREATE TABLE turn_prompts (
		session_id TEXT NOT NULL,
		prompt_id  TEXT NOT NULL,
		turn_id    TEXT NOT NULL,
		PRIMARY KEY (session_id, prompt_id)
	);
	CREATE TABLE spans (
		session_id TEXT NOT NULL,
		id         TEXT NOT NULL,
		parent_id  TEXT NOT NULL,
		turn_id    TEXT NOT NULL,
		kind       TEXT NOT NULL,
		name       TEXT NOT NULL,
		agent_id   TEXT NOT NULL,
		trigger    TEXT NOT NULL,
		started_at TEXT NOT NULL,
		ended_at   TEXT,
		status     TEXT NOT NULL,
		attrs_json TEXT,
		PRIMARY KEY (session_id, id)
	);
	CREATE TABLE harness_versions (
		id             INTEGER PRIMARY KEY AUTOINCREMENT,
		hash           TEXT NOT NULL,
		git_commit     TEXT,
		captured_at    TEXT NOT NULL,
		inventory_json TEXT NOT NULL
	);
	CREATE TABLE verdicts (
		id                INTEGER PRIMARY KEY AUTOINCREMENT,
		turn_id           TEXT NOT NULL,
		rule_name         TEXT NOT NULL,
		result            TEXT NOT NULL,
		evidence_span_ids TEXT NOT NULL,
		message           TEXT
	);`,
	// How far each transcript file has been imported: only complete lines
	// past offset are read next time.
	`CREATE TABLE transcript_files (
		path     TEXT PRIMARY KEY,
		size     INTEGER NOT NULL,
		mtime_ns INTEGER NOT NULL,
		offset   INTEGER NOT NULL
	);
	CREATE INDEX raw_events_session_source ON raw_events(session_id, source);`,
	// Harness versions are keyed by (cwd, hash): the same content in two
	// projects is two versions (each has its own sessions), and a commit that
	// leaves the harness unchanged is not a new version. Nothing wrote the
	// phase-0 table, so it is replaced. Transcript positions are forgotten so
	// the next import re-reads every file and picks up the listing
	// attachments now imported (records already stored dedup by uuid).
	`DROP TABLE harness_versions;
	CREATE TABLE harness_versions (
		id             INTEGER PRIMARY KEY AUTOINCREMENT,
		cwd            TEXT NOT NULL,
		hash           TEXT NOT NULL,
		git_commit     TEXT NOT NULL,
		captured_at    TEXT NOT NULL,
		last_seen_at   TEXT NOT NULL,
		inventory_json TEXT NOT NULL,
		UNIQUE (cwd, hash)
	);
	CREATE INDEX raw_events_event_name ON raw_events(event_name, session_id);
	CREATE INDEX sessions_cwd ON sessions(cwd);
	DELETE FROM transcript_files;`,
}

type Store struct{ db *sql.DB }

// Open opens (creating if needed) the database at path and migrates it.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var v int
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&v); err != nil {
		return err
	}
	for i := v; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_version (version) VALUES (?)`, i+1); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// DedupKey identifies an envelope: sha256(received_at RFC3339Nano + payload).
func DedupKey(env model.Envelope) string {
	h := sha256.New()
	h.Write([]byte(env.ReceivedAt.Format(time.RFC3339Nano)))
	h.Write(env.Payload)
	return hex.EncodeToString(h.Sum(nil))
}

// Raw is one raw_events row to insert. Key dedups it: DedupKey for hook
// envelopes, the record uuid for transcript records.
type Raw struct {
	Key       string
	Env       model.Envelope
	EventName string
	SessionID string
}

const insertRaw = `INSERT INTO raw_events (dedup_key, received_at, source, event_name, session_id, payload_json)
	VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (dedup_key) DO NOTHING`

func insertArgs(r Raw) []any {
	return []any{r.Key, fmtTime(r.Env.ReceivedAt), string(r.Env.Source), r.EventName, r.SessionID, string(r.Env.Payload)}
}

// InsertRaw stores a row unless one with the same key is already stored.
func (s *Store) InsertRaw(r Raw) (id int64, duplicate bool, err error) {
	res, err := s.db.Exec(insertRaw, insertArgs(r)...)
	if err != nil {
		return 0, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, true, nil
	}
	id, err = res.LastInsertId()
	return id, false, err
}

// TranscriptFile is the import position of one transcript file.
type TranscriptFile struct {
	Size    int64
	MtimeNS int64
	Offset  int64
}

// TranscriptFile returns the stored position of path (zero if never seen).
func (s *Store) TranscriptFile(path string) (TranscriptFile, error) {
	var f TranscriptFile
	err := s.db.QueryRow(`SELECT size, mtime_ns, offset FROM transcript_files WHERE path = ?`, path).Scan(&f.Size, &f.MtimeNS, &f.Offset)
	if errors.Is(err, sql.ErrNoRows) {
		return TranscriptFile{}, nil
	}
	return f, err
}

// AddTranscript inserts rows and records path's new position in one
// transaction, so a crash leaves either both or neither. Returns how many
// rows were new.
func (s *Store) AddTranscript(path string, pos TranscriptFile, rows []Raw) (added int, err error) {
	err = s.inTx(func(tx *sql.Tx) error {
		stmt, err := tx.Prepare(insertRaw)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, r := range rows {
			res, err := stmt.Exec(insertArgs(r)...)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				added++
			}
		}
		_, err = tx.Exec(`INSERT INTO transcript_files (path, size, mtime_ns, offset) VALUES (?, ?, ?, ?)
			ON CONFLICT (path) DO UPDATE SET size = excluded.size, mtime_ns = excluded.mtime_ns, offset = excluded.offset`,
			path, pos.Size, pos.MtimeNS, pos.Offset)
		return err
	})
	return added, err
}

// SessionIDs lists every session that has raw events.
func (s *Store) SessionIDs() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT session_id FROM raw_events ORDER BY session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// EachRaw calls fn for every raw event of one session in processing order
// (received_at, then id).
func (s *Store) EachRaw(sessionID string, fn func(id int64, env model.Envelope) error) error {
	rows, err := s.db.Query(`SELECT id, received_at, source, payload_json FROM raw_events
		WHERE session_id = ? ORDER BY received_at, id`, sessionID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var at, source, payload string
		if err := rows.Scan(&id, &at, &source, &payload); err != nil {
			return err
		}
		t, err := time.Parse(timeFormat, at)
		if err != nil {
			return err
		}
		if err := fn(id, model.Envelope{ReceivedAt: t, Source: model.Source(source), Payload: json.RawMessage(payload)}); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ApplyDelta upserts what one event changed.
func (s *Store) ApplyDelta(d model.Delta) error {
	return s.inTx(func(tx *sql.Tx) error { return upsert(tx, d) })
}

var derivedTables = []string{"sessions", "turns", "turn_prompts", "spans"}

// ReplaceDerived swaps the whole projection for ds in one transaction.
func (s *Store) ReplaceDerived(ds []model.Delta) error {
	return s.inTx(func(tx *sql.Tx) error {
		for _, t := range derivedTables {
			if _, err := tx.Exec(`DELETE FROM ` + t); err != nil {
				return err
			}
		}
		for _, d := range ds {
			if err := upsert(tx, d); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReplaceSession swaps one session's projection for d (a whole-session
// delta), so turns and spans a re-derivation no longer produces disappear.
func (s *Store) ReplaceSession(d model.Delta) error {
	return s.inTx(func(tx *sql.Tx) error {
		for _, t := range derivedTables {
			col := "session_id"
			if t == "sessions" {
				col = "id"
			}
			if _, err := tx.Exec(`DELETE FROM `+t+` WHERE `+col+` = ?`, d.SessionID); err != nil {
				return err
			}
		}
		return upsert(tx, d)
	})
}

func (s *Store) inTx(fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func upsert(tx *sql.Tx, d model.Delta) error {
	if ss := d.Session; ss != nil {
		if _, err := tx.Exec(`INSERT INTO sessions (id, cwd, started_at, ended_at, harness_version_id) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET cwd = excluded.cwd, started_at = excluded.started_at,
			ended_at = excluded.ended_at, harness_version_id = excluded.harness_version_id`,
			ss.ID, ss.CWD, fmtTime(ss.StartedAt), fmtTimePtr(ss.EndedAt), ss.HarnessVersionID); err != nil {
			return err
		}
	}
	for _, t := range d.Turns {
		ids, _ := json.Marshal(t.PromptIDs)
		if _, err := tx.Exec(`INSERT INTO turns (session_id, id, idx, prompt, origin, started_at, ended_at, prompt_ids_json)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (session_id, id) DO UPDATE SET idx = excluded.idx, prompt = excluded.prompt, origin = excluded.origin,
			started_at = excluded.started_at, ended_at = excluded.ended_at, prompt_ids_json = excluded.prompt_ids_json`,
			t.SessionID, t.ID, t.Index, t.Prompt, string(t.Origin), fmtTime(t.StartedAt), fmtTimePtr(t.EndedAt), string(ids)); err != nil {
			return err
		}
		for _, pid := range t.PromptIDs {
			if _, err := tx.Exec(`INSERT INTO turn_prompts (session_id, prompt_id, turn_id) VALUES (?, ?, ?)
				ON CONFLICT (session_id, prompt_id) DO UPDATE SET turn_id = excluded.turn_id`, t.SessionID, pid, t.ID); err != nil {
				return err
			}
		}
	}
	for _, sp := range d.Spans {
		var attrs any
		if len(sp.Attrs) > 0 {
			attrs = string(sp.Attrs)
		}
		if _, err := tx.Exec(`INSERT INTO spans (session_id, id, parent_id, turn_id, kind, name, agent_id, trigger, started_at, ended_at, status, attrs_json)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (session_id, id) DO UPDATE SET parent_id = excluded.parent_id, turn_id = excluded.turn_id,
			kind = excluded.kind, name = excluded.name, agent_id = excluded.agent_id, trigger = excluded.trigger,
			started_at = excluded.started_at, ended_at = excluded.ended_at, status = excluded.status, attrs_json = excluded.attrs_json`,
			sp.SessionID, sp.ID, sp.ParentID, sp.TurnID, string(sp.Kind), sp.Name, sp.AgentID, string(sp.Trigger),
			fmtTime(sp.StartedAt), fmtTimePtr(sp.EndedAt), string(sp.Status), attrs); err != nil {
			return err
		}
	}
	return nil
}

// SessionSummary is one row of GET /api/sessions. HasHooks is false for a
// session known only from its transcript (recorded before hooks were set up).
type SessionSummary struct {
	model.Session
	TurnCount   int       `json:"turn_count"`
	SpanCount   int       `json:"span_count"`
	LastEventAt time.Time `json:"last_event_at"`
	HasHooks    bool      `json:"has_hooks"`
}

// ListSessions returns every session, newest first.
func (s *Store) ListSessions() ([]SessionSummary, error) {
	rows, err := s.db.Query(`SELECT s.id, s.cwd, s.started_at, s.ended_at, s.harness_version_id,
		(SELECT COUNT(*) FROM turns t WHERE t.session_id = s.id),
		(SELECT COUNT(*) FROM spans p WHERE p.session_id = s.id),
		COALESCE((SELECT MAX(r.received_at) FROM raw_events r WHERE r.session_id = s.id), s.started_at),
		EXISTS (SELECT 1 FROM raw_events r WHERE r.session_id = s.id AND r.source = 'hook')
		FROM sessions s ORDER BY s.started_at DESC, s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionSummary{}
	for rows.Next() {
		var row SessionSummary
		var started, last string
		var ended sql.NullString
		if err := rows.Scan(&row.ID, &row.CWD, &started, &ended, &row.HarnessVersionID, &row.TurnCount, &row.SpanCount, &last, &row.HasHooks); err != nil {
			return nil, err
		}
		row.StartedAt = parseTime(started)
		row.EndedAt = parseTimePtr(ended)
		row.LastEventAt = parseTime(last)
		out = append(out, row)
	}
	return out, rows.Err()
}

// GetSession returns a session with its turns (index order) and spans
// (started_at order).
func (s *Store) GetSession(id string) (model.Session, []model.Turn, []model.Span, error) {
	var ss model.Session
	var started string
	var ended sql.NullString
	err := s.db.QueryRow(`SELECT id, cwd, started_at, ended_at, harness_version_id FROM sessions WHERE id = ?`, id).
		Scan(&ss.ID, &ss.CWD, &started, &ended, &ss.HarnessVersionID)
	if errors.Is(err, sql.ErrNoRows) {
		return ss, nil, nil, ErrNotFound
	}
	if err != nil {
		return ss, nil, nil, err
	}
	ss.StartedAt, ss.EndedAt = parseTime(started), parseTimePtr(ended)

	turns := []model.Turn{}
	rows, err := s.db.Query(`SELECT id, idx, prompt, origin, started_at, ended_at, prompt_ids_json
		FROM turns WHERE session_id = ? ORDER BY idx`, id)
	if err != nil {
		return ss, nil, nil, err
	}
	for rows.Next() {
		t := model.Turn{SessionID: id}
		var prompt, ended sql.NullString
		var started, ids string
		if err := rows.Scan(&t.ID, &t.Index, &prompt, &t.Origin, &started, &ended, &ids); err != nil {
			rows.Close()
			return ss, nil, nil, err
		}
		if prompt.Valid {
			t.Prompt = &prompt.String
		}
		t.StartedAt, t.EndedAt = parseTime(started), parseTimePtr(ended)
		_ = json.Unmarshal([]byte(ids), &t.PromptIDs)
		turns = append(turns, t)
	}
	rows.Close()

	spans := []model.Span{}
	rows, err = s.db.Query(`SELECT id, parent_id, turn_id, kind, name, agent_id, trigger, started_at, ended_at, status, attrs_json
		FROM spans WHERE session_id = ? ORDER BY started_at, id`, id)
	if err != nil {
		return ss, nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		sp := model.Span{SessionID: id}
		var started string
		var ended, attrs sql.NullString
		if err := rows.Scan(&sp.ID, &sp.ParentID, &sp.TurnID, &sp.Kind, &sp.Name, &sp.AgentID, &sp.Trigger,
			&started, &ended, &sp.Status, &attrs); err != nil {
			return ss, nil, nil, err
		}
		sp.StartedAt, sp.EndedAt = parseTime(started), parseTimePtr(ended)
		if attrs.Valid {
			sp.Attrs = json.RawMessage(attrs.String)
		}
		spans = append(spans, sp)
	}
	return ss, turns, spans, rows.Err()
}

func fmtTime(t time.Time) string { return t.UTC().Format(timeFormat) }

func fmtTimePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return fmtTime(*t)
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(timeFormat, s)
	return t
}

func parseTimePtr(s sql.NullString) *time.Time {
	if !s.Valid {
		return nil
	}
	t := parseTime(s.String)
	return &t
}
