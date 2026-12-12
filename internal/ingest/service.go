package ingest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/oto1720/hv/internal/model"
	"github.com/oto1720/hv/internal/store"
)

// Service is the single writer: one mutex owns the live projection and every
// DB write, so deltas are persisted and published in processing order.
type Service struct {
	mu      sync.Mutex
	st      *store.Store
	proj    *Projector
	publish func(model.Delta)
	follow  *follower // nil: hook events do not trigger transcript imports
	redact  bool      // strip transcript bodies on every import
}

// RedactTranscripts makes every transcript import strip bodies, whatever
// its caller asks (hv serve --redact).
func (s *Service) RedactTranscripts() { s.redact = true }

// NewService wraps st. publish is called with each delta while the lock is
// held; it must not block.
func NewService(st *store.Store, publish func(model.Delta)) *Service {
	if publish == nil {
		publish = func(model.Delta) {}
	}
	return &Service{st: st, proj: NewProjector(), publish: publish}
}

// Ingest stores env, folds it into the projection, persists and publishes
// the delta. A re-sent envelope returns duplicate=true and changes nothing.
func (s *Service) Ingest(env model.Envelope) (duplicate bool, err error) {
	env, ev, err := normalize(env)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, dup, err := s.st.InsertRaw(store.Raw{Key: store.DedupKey(env), Env: env, EventName: ev.Name, SessionID: ev.SessionID})
	if err != nil || dup {
		return dup, err
	}
	ev.Seq = id
	d := s.proj.Apply(ev)
	if err := s.st.ApplyDelta(d); err != nil {
		return false, err
	}
	s.publish(d)
	if s.follow != nil && followEvents[ev.Name] {
		var p struct {
			TranscriptPath string `json:"transcript_path"`
		}
		if json.Unmarshal(ev.Raw, &p) == nil && filepath.IsAbs(p.TranscriptPath) && strings.HasSuffix(p.TranscriptPath, ".jsonl") {
			s.follow.hint(p.TranscriptPath)
		}
	}
	return false, nil
}

// followEvents are the hook events after which the session's transcript has
// new records worth importing (the turn, or the session, is over).
var followEvents = map[string]bool{"Stop": true, "SessionEnd": true}

// Follow makes Stop and SessionEnd events import their transcript_path (and
// its subagents), delay after the last such event for that file. Call it
// before serving.
func (s *Service) Follow(delay time.Duration, onErr func(error)) {
	s.follow = &follower{delay: delay, timers: map[string]*time.Timer{}, run: func(path string) {
		if _, err := s.ImportTranscripts(path, false); err != nil {
			onErr(fmt.Errorf("import %s: %w", path, err))
		}
	}}
}

// follower debounces imports per transcript path.
type follower struct {
	mu     sync.Mutex
	delay  time.Duration
	timers map[string]*time.Timer
	run    func(path string)
}

func (f *follower) hint(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t := f.timers[path]; t != nil {
		t.Reset(f.delay)
		return
	}
	f.timers[path] = time.AfterFunc(f.delay, func() {
		f.mu.Lock()
		delete(f.timers, path)
		f.mu.Unlock()
		f.run(path)
	})
}

// ImportStats says what one import changed.
type ImportStats struct {
	Files    int `json:"files"`    // transcript files found
	Sessions int `json:"sessions"` // sessions that got new records and were re-derived
	Records  int `json:"records"`  // new raw_events rows
}

// ImportTranscripts imports the transcript files under path (see
// FindTranscripts) past their stored positions. Each session with new
// records is re-derived from raw_events and published as one reset delta,
// as soon as its files are read. Running it again changes nothing.
func (s *Service) ImportTranscripts(path string, redact bool) (ImportStats, error) {
	redact = redact || s.redact
	groups, err := FindTranscripts(path)
	if err != nil {
		return ImportStats{}, err
	}
	var stats ImportStats
	var errs []error
	for _, g := range groups {
		stats.Files += len(g)
		added, err := s.importSession(g, redact)
		if err != nil {
			errs = append(errs, fmt.Errorf("session %s: %w", g[0].SessionID, err))
		}
		if added > 0 {
			stats.Sessions++
			stats.Records += added
		}
	}
	return stats, errors.Join(errs...)
}

// importSession stores one session's new records and, if there were any,
// re-derives the session. Files are read outside the lock.
func (s *Service) importSession(files []TranscriptFile, redact bool) (int, error) {
	type batch struct {
		path string
		pos  store.TranscriptFile
		rows []store.Raw
	}
	var batches []batch
	var errs []error
	for _, f := range files {
		pos, err := s.st.TranscriptFile(f.Path)
		if err != nil {
			return 0, err
		}
		rows, next, err := readTranscript(f, pos, redact)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if next != pos {
			batches = append(batches, batch{f.Path, next, rows})
		}
	}
	if len(batches) == 0 {
		return 0, errors.Join(errs...)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	added := 0
	for _, b := range batches {
		n, err := s.st.AddTranscript(b.path, b.pos, b.rows)
		if err != nil {
			return added, err
		}
		added += n
	}
	if added > 0 {
		if err := s.reproject(files[0].SessionID); err != nil {
			return added, err
		}
	}
	return added, errors.Join(errs...)
}

// reproject re-derives one session from raw_events, replaces its rows and
// publishes it whole. Caller holds s.mu.
func (s *Service) reproject(sessionID string) error {
	st, err := s.projectSession(sessionID)
	if err != nil {
		return err
	}
	d := st.All()
	d.Reset = true
	if err := s.st.ReplaceSession(d); err != nil {
		return err
	}
	s.proj.Set(st)
	s.publish(d)
	return nil
}

func (s *Service) projectSession(sessionID string) (*State, error) {
	var events []model.Event
	err := s.st.EachRaw(sessionID, func(id int64, env model.Envelope) error {
		ev, err := ParseEvent(id, env)
		if err != nil {
			return nil // stored rows passed validation; a later parser may reject: skip, keep raw
		}
		events = append(events, ev)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return Project(sessionID, events), nil
}

// Rebuild re-derives the whole projection from raw_events and replaces the
// derived tables with it. Running it twice gives identical rows.
func (s *Service) Rebuild() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids, err := s.st.SessionIDs()
	if err != nil {
		return err
	}
	proj := NewProjector()
	for _, id := range ids {
		st, err := s.projectSession(id)
		if err != nil {
			return err
		}
		proj.Set(st)
	}
	if err := s.st.ReplaceDerived(proj.All()); err != nil {
		return err
	}
	s.proj = proj
	return nil
}

// ImportSpool inserts every envelope in dir/*.jsonl into raw_events and
// deletes each file once its lines are stored. Call Rebuild afterwards.
// Crash-safe: a file replayed after a crash dedups.
func (s *Service) ImportSpool(dir string) (int, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return 0, err
	}
	sort.Strings(files)
	n := 0
	var errs []error
	for _, f := range files {
		added, err := s.importFile(f)
		n += added
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f, err))
			continue
		}
		if err := os.Remove(f); err != nil {
			errs = append(errs, err)
		}
	}
	return n, errors.Join(errs...)
}

func (s *Service) importFile(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var env model.Envelope
		if err := json.Unmarshal(sc.Bytes(), &env); err != nil {
			continue // a torn or foreign line: nothing to recover
		}
		env, ev, err := normalize(env)
		if err != nil {
			continue
		}
		_, dup, err := s.st.InsertRaw(store.Raw{Key: store.DedupKey(env), Env: env, EventName: ev.Name, SessionID: ev.SessionID})
		if err != nil {
			return n, err
		}
		if !dup {
			n++
		}
	}
	return n, sc.Err()
}

// normalize compacts the payload (so the dedup key ignores formatting),
// defaults the source, and parses the event. Envelopes carry hook payloads
// only; transcripts come in through ImportTranscripts.
func normalize(env model.Envelope) (model.Envelope, model.Event, error) {
	payload, err := CompactPayload(env.Payload)
	if err != nil {
		return env, model.Event{}, err
	}
	env.Payload = payload
	if env.Source == "" {
		env.Source = model.SourceHook
	}
	if env.Source != model.SourceHook {
		return env, model.Event{}, errors.Join(ErrInvalid, errors.New("envelopes carry hook payloads; import transcripts with hv import"))
	}
	if env.ReceivedAt.IsZero() {
		return env, model.Event{}, errors.Join(ErrInvalid, errors.New("received_at missing"))
	}
	ev, err := ParseEvent(0, env)
	return env, ev, err
}
