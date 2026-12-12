package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/oto1720/hv/internal/ingest"
	"github.com/oto1720/hv/internal/store"
)

// importCmd imports Claude Code transcripts: hv import [path] [--redact].
//
// When hv serve is running, the import runs inside it (POST /api/import):
// the server is the single writer and holds the live projection, which a
// second process writing the database would leave stale. Otherwise the
// database is written directly.
func importCmd(args []string) error {
	redactOn := false
	path := ""
	for _, a := range args {
		switch {
		case a == "--redact" || a == "-redact":
			redactOn = true
		case path == "":
			path = a
		default:
			return fmt.Errorf("unexpected argument %q", a)
		}
	}
	if path == "" {
		p, err := claudeProjects()
		if err != nil {
			return err
		}
		path = p
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		return err
	}
	start := time.Now()
	var stats ingest.ImportStats
	if serverUp() {
		stats, err = postImport(path, redactOn)
	} else {
		stats, err = importDirect(path, redactOn)
	}
	fmt.Fprintf(os.Stderr, "hv import: %d files, %d new records, %d sessions updated in %s\n",
		stats.Files, stats.Records, stats.Sessions, time.Since(start).Round(time.Millisecond))
	return err
}

func serverUp() bool {
	c, err := net.DialTimeout("tcp", hvAddr(), 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func postImport(path string, redact bool) (ingest.ImportStats, error) {
	body, _ := json.Marshal(map[string]any{"path": path, "redact": redact})
	resp, err := http.Post("http://"+hvAddr()+"/api/import", "application/json", bytes.NewReader(body))
	if err != nil {
		return ingest.ImportStats{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return ingest.ImportStats{}, fmt.Errorf("server returned %s: %s", resp.Status, bytes.TrimSpace(b))
	}
	var stats ingest.ImportStats
	return stats, json.Unmarshal(b, &stats)
}

func importDirect(path string, redact bool) (ingest.ImportStats, error) {
	home, err := hvHome()
	if err != nil {
		return ingest.ImportStats{}, err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return ingest.ImportStats{}, err
	}
	st, err := store.Open(filepath.Join(home, "hv.db"))
	if err != nil {
		return ingest.ImportStats{}, err
	}
	defer st.Close()
	return ingest.NewService(st, nil).ImportTranscripts(path, redact)
}

// claudeProjects is where Claude Code keeps transcripts: HV_CLAUDE_PROJECTS,
// else ~/.claude/projects.
func claudeProjects() (string, error) {
	if p := os.Getenv("HV_CLAUDE_PROJECTS"); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "projects"), nil
}
