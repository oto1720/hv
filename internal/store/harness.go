package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/oto1720/hv/internal/model"
)

// UpsertHarnessVersion records inv as the harness of cwd, seen at at.
// Recording the same content again keeps the row and only widens
// [captured_at, last_seen_at]; running it twice changes nothing.
func (s *Store) UpsertHarnessVersion(cwd string, inv model.Inventory, at time.Time) (model.HarnessVersion, error) {
	body, err := json.Marshal(inv)
	if err != nil {
		return model.HarnessVersion{}, err
	}
	v := model.HarnessVersion{CWD: cwd, Hash: inv.Hash, Inventory: inv}
	var captured, last string
	err = s.db.QueryRow(`INSERT INTO harness_versions (cwd, hash, git_commit, captured_at, last_seen_at, inventory_json)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (cwd, hash) DO UPDATE SET captured_at = MIN(captured_at, excluded.captured_at),
		last_seen_at = MAX(last_seen_at, excluded.last_seen_at)
		RETURNING id, git_commit, captured_at, last_seen_at, inventory_json`,
		cwd, inv.Hash, inv.GitCommit, fmtTime(at), fmtTime(at), string(body)).Scan(&v.ID, &v.GitCommit, &captured, &last, &body)
	if err != nil {
		return model.HarnessVersion{}, err
	}
	v.CapturedAt, v.LastSeenAt = parseTime(captured), parseTime(last)
	return v, json.Unmarshal(body, &v.Inventory)
}

// LatestHarnessVersion returns the version of cwd seen last; ok is false
// when none was recorded.
func (s *Store) LatestHarnessVersion(cwd string) (v model.HarnessVersion, ok bool, err error) {
	var captured, last, body string
	err = s.db.QueryRow(`SELECT id, cwd, hash, git_commit, captured_at, last_seen_at, inventory_json
		FROM harness_versions WHERE cwd = ? ORDER BY last_seen_at DESC, id DESC LIMIT 1`, cwd).
		Scan(&v.ID, &v.CWD, &v.Hash, &v.GitCommit, &captured, &last, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	v.CapturedAt, v.LastSeenAt = parseTime(captured), parseTime(last)
	return v, true, json.Unmarshal([]byte(body), &v.Inventory)
}

// HarnessInventories returns the inventory of every recorded version of cwd.
func (s *Store) HarnessInventories(cwd string) ([]model.Inventory, error) {
	rows, err := s.db.Query(`SELECT inventory_json FROM harness_versions WHERE cwd = ? ORDER BY id`, cwd)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Inventory
	for rows.Next() {
		var body string
		var inv model.Inventory
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(body), &inv) == nil {
			out = append(out, inv)
		}
	}
	return out, rows.Err()
}

// VersionRef is a harness version without its inventory.
type VersionRef struct {
	ID         int64     `json:"id"`
	Hash       string    `json:"hash"`
	GitCommit  string    `json:"git_commit"`
	CapturedAt time.Time `json:"captured_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

func Ref(v model.HarnessVersion) VersionRef {
	return VersionRef{ID: v.ID, Hash: v.Hash, GitCommit: v.GitCommit, CapturedAt: v.CapturedAt, LastSeenAt: v.LastSeenAt}
}

// Project is one row of GET /api/projects: a cwd that has sessions or a
// recorded harness version.
type Project struct {
	CWD           string      `json:"cwd"`
	Sessions      int         `json:"sessions"`
	LastSessionAt *time.Time  `json:"last_session_at"`
	Version       *VersionRef `json:"version"` // latest recorded; nil if none
}

// Projects lists every cwd, the most recently used first.
func (s *Store) Projects() ([]Project, error) {
	rows, err := s.db.Query(`WITH cwds AS (SELECT cwd FROM sessions WHERE cwd != '' UNION SELECT cwd FROM harness_versions)
		SELECT c.cwd,
			(SELECT COUNT(*) FROM sessions s WHERE s.cwd = c.cwd),
			(SELECT MAX(started_at) FROM sessions s WHERE s.cwd = c.cwd),
			v.id, v.hash, v.git_commit, v.captured_at, v.last_seen_at
		FROM cwds c LEFT JOIN harness_versions v ON v.id =
			(SELECT id FROM harness_versions h WHERE h.cwd = c.cwd ORDER BY last_seen_at DESC, id DESC LIMIT 1)
		ORDER BY 3 DESC, c.cwd`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Project{}
	for rows.Next() {
		var p Project
		var lastSession, hash, commit, captured, seen sql.NullString
		var id sql.NullInt64
		if err := rows.Scan(&p.CWD, &p.Sessions, &lastSession, &id, &hash, &commit, &captured, &seen); err != nil {
			return nil, err
		}
		p.LastSessionAt = parseTimePtr(lastSession)
		if id.Valid {
			p.Version = &VersionRef{ID: id.Int64, Hash: hash.String, GitCommit: commit.String,
				CapturedAt: parseTime(captured.String), LastSeenAt: parseTime(seen.String)}
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// InvocationSpans returns the agent and skill spans of cwd's sessions that
// started at or after since (zero: all), oldest first. Only the fields
// coverage reads are set.
func (s *Store) InvocationSpans(cwd string, since time.Time) ([]model.Span, error) {
	rows, err := s.db.Query(`SELECT p.session_id, p.id, p.kind, p.name, p.trigger, p.started_at, p.attrs_json
		FROM spans p JOIN sessions s ON s.id = p.session_id
		WHERE s.cwd = ? AND p.kind IN ('agent', 'skill') AND p.started_at >= ?
		ORDER BY p.started_at, p.id`, cwd, fmtTime(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Span{}
	for rows.Next() {
		var sp model.Span
		var started string
		var attrs sql.NullString
		if err := rows.Scan(&sp.SessionID, &sp.ID, &sp.Kind, &sp.Name, &sp.Trigger, &started, &attrs); err != nil {
			return nil, err
		}
		sp.StartedAt = parseTime(started)
		if attrs.Valid {
			sp.Attrs = json.RawMessage(attrs.String)
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

// CountSessions counts cwd's sessions active at or after since: still
// running, or ended at or after it.
func (s *Store) CountSessions(cwd string, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE cwd = ? AND (ended_at IS NULL OR ended_at >= ?)`,
		cwd, fmtTime(since)).Scan(&n)
	return n, err
}

// RawPayloads returns the payloads of every raw event named eventName in
// cwd's sessions.
func (s *Store) RawPayloads(cwd, eventName string) ([]json.RawMessage, error) {
	rows, err := s.db.Query(`SELECT r.payload_json FROM raw_events r JOIN sessions s ON s.id = r.session_id
		WHERE s.cwd = ? AND r.event_name = ? ORDER BY r.received_at, r.id`, cwd, eventName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []json.RawMessage
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, json.RawMessage(p))
	}
	return out, rows.Err()
}

// VersionStats is one row of GET /api/versions: a recorded version of a cwd
// with the sessions linked to it and their turns.
type VersionStats struct {
	VersionRef
	Sessions int `json:"sessions"`
	Turns    int `json:"turns"`
}

// Versions lists cwd's recorded versions, the one seen last first.
func (s *Store) Versions(cwd string) ([]VersionStats, error) {
	rows, err := s.db.Query(`SELECT v.id, v.hash, v.git_commit, v.captured_at, v.last_seen_at,
			(SELECT COUNT(*) FROM sessions s WHERE s.harness_version_id = v.id),
			(SELECT COUNT(*) FROM turns t JOIN sessions s ON s.id = t.session_id WHERE s.harness_version_id = v.id)
		FROM harness_versions v WHERE v.cwd = ? ORDER BY v.last_seen_at DESC, v.id DESC`, cwd)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VersionStats{}
	for rows.Next() {
		var v VersionStats
		var captured, seen string
		if err := rows.Scan(&v.ID, &v.Hash, &v.GitCommit, &captured, &seen, &v.Sessions, &v.Turns); err != nil {
			return nil, err
		}
		v.CapturedAt, v.LastSeenAt = parseTime(captured), parseTime(seen)
		out = append(out, v)
	}
	return out, rows.Err()
}

// HarnessVersion returns the version with id; ErrNotFound when there is none.
func (s *Store) HarnessVersion(id int64) (model.HarnessVersion, error) {
	var v model.HarnessVersion
	var captured, last, body string
	err := s.db.QueryRow(`SELECT id, cwd, hash, git_commit, captured_at, last_seen_at, inventory_json
		FROM harness_versions WHERE id = ?`, id).
		Scan(&v.ID, &v.CWD, &v.Hash, &v.GitCommit, &captured, &last, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrNotFound
	}
	if err != nil {
		return v, err
	}
	v.CapturedAt, v.LastSeenAt = parseTime(captured), parseTime(last)
	return v, json.Unmarshal([]byte(body), &v.Inventory)
}

// VersionSessionIDs returns the sessions linked to version id, oldest first.
func (s *Store) VersionSessionIDs(id int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT id FROM sessions WHERE harness_version_id = ? ORDER BY started_at, id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			return nil, err
		}
		out = append(out, sid)
	}
	return out, rows.Err()
}
