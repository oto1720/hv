package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/oto1720/hv/internal/ingest"
	"github.com/oto1720/hv/internal/model"
	"github.com/oto1720/hv/internal/store"
)

// indexCmd records the harness version of a project: hv index [dir].
// Like hv import, it goes through hv serve when it is running (the single
// writer), else writes the database directly.
func indexCmd(args []string, out io.Writer) error {
	if len(args) > 1 {
		return fmt.Errorf("unexpected argument %q", args[1])
	}
	dir := "."
	if len(args) == 1 {
		dir = args[0]
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	var v model.HarnessVersion
	if serverUp() {
		v, err = postIndex(dir)
	} else {
		v, err = indexDirect(dir)
	}
	if err != nil {
		return err
	}
	printSummary(out, v)
	return nil
}

func postIndex(dir string) (model.HarnessVersion, error) {
	body, _ := json.Marshal(map[string]string{"cwd": dir})
	resp, err := http.Post("http://"+hvAddr()+"/api/index", "application/json", bytes.NewReader(body))
	if err != nil {
		return model.HarnessVersion{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return model.HarnessVersion{}, fmt.Errorf("server returned %s: %s", resp.Status, bytes.TrimSpace(b))
	}
	var v model.HarnessVersion
	return v, json.Unmarshal(b, &v)
}

func indexDirect(dir string) (model.HarnessVersion, error) {
	home, err := hvHome()
	if err != nil {
		return model.HarnessVersion{}, err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return model.HarnessVersion{}, err
	}
	st, err := store.Open(filepath.Join(home, "hv.db"))
	if err != nil {
		return model.HarnessVersion{}, err
	}
	defer st.Close()
	return ingest.NewService(st, nil).Index(dir, time.Now())
}

func printSummary(w io.Writer, v model.HarnessVersion) {
	inv := v.Inventory
	commit := inv.GitCommit
	if commit == "" {
		commit = "(not a git repository, or no commits)"
	}
	fmt.Fprintf(w, "project  %s\nversion  %d\nhash     %s\ncommit   %s\n", inv.Project, v.ID, inv.Hash, commit)
	counts := map[model.Scope]map[model.DefKind]int{}
	for _, d := range inv.Definitions {
		if counts[d.Scope] == nil {
			counts[d.Scope] = map[model.DefKind]int{}
		}
		counts[d.Scope][d.Kind]++
	}
	for _, scope := range []model.Scope{model.ScopeProject, model.ScopeUser, model.ScopePlugin} {
		var parts []string
		for k, n := range counts[scope] {
			parts = append(parts, fmt.Sprintf("%s %d", k, n))
		}
		sort.Strings(parts)
		if len(parts) == 0 {
			parts = []string{"none"}
		}
		fmt.Fprintf(w, "%-8s %s\n", scope, strings.Join(parts, ", "))
	}
}
