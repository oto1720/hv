package ingest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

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
}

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
	id, dup, err := s.st.InsertRaw(env, ev.Name, ev.SessionID)
	if err != nil || dup {
		return dup, err
	}
	ev.Seq = id
	d := s.proj.Apply(ev)
	if err := s.st.ApplyDelta(d); err != nil {
		return false, err
	}
	s.publish(d)
	return false, nil
}

// Rebuild re-derives the whole projection from raw_events and replaces the
// derived tables with it. Running it twice gives identical rows.
func (s *Service) Rebuild() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	proj := NewProjector()
	err := s.st.EachRaw(func(id int64, env model.Envelope) error {
		ev, err := ParseEvent(id, env)
		if err != nil {
			return nil // stored rows passed validation; a later parser may reject: skip, keep raw
		}
		proj.Apply(ev)
		return nil
	})
	if err != nil {
		return err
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
		_, dup, err := s.st.InsertRaw(env, ev.Name, ev.SessionID)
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
// defaults the source, and parses the event.
func normalize(env model.Envelope) (model.Envelope, model.Event, error) {
	payload, err := CompactPayload(env.Payload)
	if err != nil {
		return env, model.Event{}, err
	}
	env.Payload = payload
	if env.Source == "" {
		env.Source = model.SourceHook
	}
	if env.ReceivedAt.IsZero() {
		return env, model.Event{}, errors.Join(ErrInvalid, errors.New("received_at missing"))
	}
	ev, err := ParseEvent(0, env)
	return env, ev, err
}
