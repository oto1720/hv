package ingest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/oto1720/hv/internal/ingest"
	"github.com/oto1720/hv/internal/ingest/ingesttest"
	"github.com/oto1720/hv/internal/model"
	"github.com/oto1720/hv/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "hv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

type sessionDump struct {
	Session model.Session
	Turns   []model.Turn
	Spans   []model.Span
}

// contents reads everything a client can read back through the store.
func contents(t *testing.T, st *store.Store) ([]store.SessionSummary, []sessionDump) {
	t.Helper()
	list, err := st.ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	var out []sessionDump
	for _, s := range list {
		ss, turns, spans, err := st.GetSession(s.ID)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, sessionDump{ss, turns, spans})
	}
	return list, out
}

func ingestAll(t *testing.T, svc *ingest.Service) {
	t.Helper()
	for _, sc := range ingesttest.Scenarios(t) {
		for _, env := range ingesttest.Envelopes(t, sc) {
			if _, err := svc.Ingest(env); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestLiveIngestEqualsRebuildAndIsIdempotent(t *testing.T) {
	st := openStore(t)
	var published int
	svc := ingest.NewService(st, func(model.Delta) { published++ })
	ingestAll(t, svc)
	if published == 0 {
		t.Fatal("no deltas published")
	}
	list1, live := contents(t, st)
	if len(list1) != len(ingesttest.Scenarios(t)) {
		t.Fatalf("want %d sessions, got %d", len(ingesttest.Scenarios(t)), len(list1))
	}

	// Re-sending every envelope is a no-op.
	before := published
	for _, env := range ingesttest.Envelopes(t, "interactive") {
		dup, err := svc.Ingest(env)
		if err != nil || !dup {
			t.Fatalf("resend: dup=%v err=%v", dup, err)
		}
	}
	if published != before {
		t.Fatal("duplicate published a delta")
	}

	for i := 0; i < 2; i++ {
		if err := svc.Rebuild(); err != nil {
			t.Fatal(err)
		}
		list2, rebuilt := contents(t, st)
		if !reflect.DeepEqual(list1, list2) || !reflect.DeepEqual(live, rebuilt) {
			a, _ := json.MarshalIndent(live, "", " ")
			b, _ := json.MarshalIndent(rebuilt, "", " ")
			t.Fatalf("rebuild %d differs from live\nlive: %s\nrebuilt: %s", i, a, b)
		}
	}
}

func TestImportSpoolThenRebuildMatchesLive(t *testing.T) {
	envs := ingesttest.Envelopes(t, "parallel-subagents")

	live := openStore(t)
	liveSvc := ingest.NewService(live, nil)
	for _, env := range envs {
		if _, err := liveSvc.Ingest(env); err != nil {
			t.Fatal(err)
		}
	}

	dir := t.TempDir()
	for i, env := range envs {
		line, _ := json.Marshal(env)
		name := filepath.Join(dir, strconv.Itoa(1000+i)+"-1.jsonl")
		if err := os.WriteFile(name, append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	spooled := openStore(t)
	svc := ingest.NewService(spooled, nil)
	n, err := svc.ImportSpool(dir)
	if err != nil || n != len(envs) {
		t.Fatalf("import: n=%d err=%v", n, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 0 {
		t.Fatalf("spool files left: %v", left)
	}
	if err := svc.Rebuild(); err != nil {
		t.Fatal(err)
	}
	l1, c1 := contents(t, live)
	l2, c2 := contents(t, spooled)
	if !reflect.DeepEqual(l1, l2) || !reflect.DeepEqual(c1, c2) {
		t.Fatal("spool import + rebuild differs from live ingest")
	}
}
