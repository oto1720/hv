// Package ingesttest loads the real hook payloads under testdata/ as
// envelopes, in arrival order.
package ingesttest

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oto1720/hv/internal/model"
)

// Root is the repository's testdata directory.
func Root() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "testdata")
}

// Scenarios lists the scenario directory names.
func Scenarios(t testing.TB) []string {
	t.Helper()
	entries, err := os.ReadDir(Root())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

// Envelopes reads testdata/<scenario>/hooks/<Event>-<unixnano>.json sorted by
// unixnano, with received_at set to that time.
func Envelopes(t testing.TB, scenario string) []model.Envelope {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(Root(), scenario, "hooks", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no hooks for %s: %v", scenario, err)
	}
	type item struct {
		ns   int64
		body []byte
	}
	var items []item
	for _, f := range files {
		base := strings.TrimSuffix(filepath.Base(f), ".json")
		ns, err := strconv.ParseInt(base[strings.LastIndex(base, "-")+1:], 10, 64)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, item{ns, body})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ns < items[j].ns })
	out := make([]model.Envelope, len(items))
	for i, it := range items {
		out[i] = model.Envelope{ReceivedAt: time.Unix(0, it.ns), Source: model.SourceHook, Payload: it.body}
	}
	return out
}
