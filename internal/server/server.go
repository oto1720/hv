// Package server is hv's HTTP surface: the API in docs/api.md, the SSE
// stream, and the embedded frontend.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/oto1720/hv/internal/coverage"
	"github.com/oto1720/hv/internal/expect"
	"github.com/oto1720/hv/internal/ingest"
	"github.com/oto1720/hv/internal/model"
	"github.com/oto1720/hv/internal/store"
)

const notBuilt = "フロントがビルドされていません（make web）\n"

// pingInterval is how often the SSE stream sends a keep-alive comment.
const pingInterval = 15 * time.Second

type Server struct {
	svc  *ingest.Service
	st   *store.Store
	hub  *Hub
	dist fs.FS // contents of web/dist
}

// New builds the Echo app. dist is the built frontend root (may hold no
// index.html).
func New(svc *ingest.Service, st *store.Store, hub *Hub, dist fs.FS) *echo.Echo {
	s := &Server{svc: svc, st: st, hub: hub, dist: dist}
	e := echo.New()
	e.HideBanner, e.HidePort = true, true
	e.POST("/api/events", s.postEvent)
	e.POST("/api/import", s.postImport)
	e.GET("/api/sessions", s.listSessions)
	e.GET("/api/sessions/:id", s.getSession)
	e.GET("/api/sessions/:id/verdicts", s.getVerdicts)
	e.GET("/api/stream", s.stream)
	e.GET("/api/projects", s.listProjects)
	e.GET("/api/coverage", s.getCoverage)
	e.POST("/api/index", s.postIndex)
	e.Any("/api/*", func(c echo.Context) error { return echo.ErrNotFound })
	e.GET("/*", s.static)
	return e
}

func (s *Server) postEvent(c echo.Context) error {
	body, err := io.ReadAll(c.Request().Body)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	var env model.Envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "body is not an envelope: "+err.Error())
	}
	if env.ReceivedAt.IsZero() {
		env.ReceivedAt = time.Now()
	}
	dup, err := s.svc.Ingest(env)
	if errors.Is(err, ingest.ErrInvalid) {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]bool{"ok": true, "duplicate": dup})
}

// postImport imports transcripts under a local path (hv import forwards
// here so the server stays the single writer).
func (s *Server) postImport(c echo.Context) error {
	var req struct {
		Path   string `json:"path"`
		Redact bool   `json:"redact"`
	}
	if err := json.NewDecoder(c.Request().Body).Decode(&req); err != nil || !filepath.IsAbs(req.Path) {
		return echo.NewHTTPError(http.StatusBadRequest, "body must be {\"path\": <absolute path>, \"redact\": bool}")
	}
	if _, err := os.Stat(req.Path); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	stats, err := s.svc.ImportTranscripts(req.Path, req.Redact)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, stats)
}

func (s *Server) listSessions(c echo.Context) error {
	list, err := s.st.ListSessions()
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, list)
}

func (s *Server) getSession(c echo.Context) error {
	ss, turns, spans, err := s.st.GetSession(c.Param("id"))
	if errors.Is(err, store.ErrNotFound) {
		return echo.NewHTTPError(http.StatusNotFound, "session not found")
	}
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"session": ss, "turns": turns, "spans": spans})
}

// verdictsResponse is GET /api/sessions/:id/verdicts. A rules file that is
// missing (RulesFound false) or does not parse (Errors) gives no verdicts.
type verdictsResponse struct {
	RulesPath  string          `json:"rules_path"`
	RulesFound bool            `json:"rules_found"`
	RuleCount  int             `json:"rule_count"`
	Errors     []expect.Error  `json:"errors"`
	Verdicts   []model.Verdict `json:"verdicts"`
}

// getVerdicts judges the session against <cwd>/.claude/hv.expect.yaml,
// read fresh on every request so edits show on the next refresh.
func (s *Server) getVerdicts(c echo.Context) error {
	ss, turns, spans, err := s.st.GetSession(c.Param("id"))
	if errors.Is(err, store.ErrNotFound) {
		return echo.NewHTTPError(http.StatusNotFound, "session not found")
	}
	if err != nil {
		return err
	}
	resp := verdictsResponse{Errors: []expect.Error{}, Verdicts: []model.Verdict{}}
	if ss.CWD == "" {
		return c.JSON(http.StatusOK, resp)
	}
	resp.RulesPath = expect.Path(ss.CWD)
	rules, err := expect.Load(resp.RulesPath)
	var perr *expect.Errors
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case errors.As(err, &perr):
		resp.RulesFound, resp.Errors = true, perr.List
	case err != nil:
		resp.RulesFound, resp.Errors = true, []expect.Error{{Message: err.Error()}}
	default:
		resp.RulesFound, resp.RuleCount = true, len(rules)
		resp.Verdicts = expect.Evaluate(rules, ss, turns, spans)
	}
	return c.JSON(http.StatusOK, resp)
}

func (s *Server) listProjects(c echo.Context) error {
	list, err := s.st.Projects()
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, list)
}

// coverageResponse is GET /api/coverage: the report plus what it was
// computed from. Version is nil when no version of cwd was recorded and the
// inventory was scanned for this request (ScannedNow), or could not be
// (InventoryError: every invocation is then unmatched).
type coverageResponse struct {
	CWD            string            `json:"cwd"`
	Since          *time.Time        `json:"since"`
	Sessions       int               `json:"sessions"`
	Version        *store.VersionRef `json:"version"`
	ScannedNow     bool              `json:"scanned_now"`
	InventoryError string            `json:"inventory_error,omitempty"`
	Hash           string            `json:"hash"`
	GitCommit      string            `json:"git_commit"`
	coverage.Report
}

func (s *Server) getCoverage(c echo.Context) error {
	cwd := c.QueryParam("cwd")
	if !filepath.IsAbs(cwd) {
		return echo.NewHTTPError(http.StatusBadRequest, "cwd must be an absolute path")
	}
	resp := coverageResponse{CWD: cwd}
	var since time.Time
	if q := c.QueryParam("since"); q != "" {
		t, err := time.Parse(time.RFC3339, q)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "since must be RFC 3339: "+err.Error())
		}
		since, resp.Since = t, &t
	}
	v, ok, err := s.st.LatestHarnessVersion(cwd)
	if err != nil {
		return err
	}
	inv := v.Inventory
	if ok {
		ref := store.Ref(v)
		resp.Version = &ref
	} else if inv, err = s.svc.Scan(cwd); err != nil {
		resp.InventoryError = err.Error()
	} else {
		resp.ScannedNow = true
	}
	resp.Hash, resp.GitCommit = inv.Hash, inv.GitCommit
	spans, err := s.st.InvocationSpans(cwd, since)
	if err != nil {
		return err
	}
	listings, err := s.st.RawPayloads(cwd, ingest.EvTranscriptAttachment)
	if err != nil {
		return err
	}
	if resp.Sessions, err = s.st.CountSessions(cwd, since); err != nil {
		return err
	}
	past, err := s.st.HarnessInventories(cwd)
	if err != nil {
		return err
	}
	resp.Report = coverage.Compute(inv, spans, listings, past)
	return c.JSON(http.StatusOK, resp)
}

// postIndex records the harness version of a project (hv index forwards
// here when the server is running).
func (s *Server) postIndex(c echo.Context) error {
	var req struct {
		CWD string `json:"cwd"`
	}
	if err := json.NewDecoder(c.Request().Body).Decode(&req); err != nil || !filepath.IsAbs(req.CWD) {
		return echo.NewHTTPError(http.StatusBadRequest, "body must be {\"cwd\": <absolute path>}")
	}
	v, err := s.svc.Index(req.CWD, time.Now())
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	return c.JSON(http.StatusOK, v)
}

func (s *Server) stream(c echo.Context) error {
	cl := s.hub.subscribe(c.QueryParam("session")) // before headers: a client that saw 200 gets every later delta
	defer s.hub.unsubscribe(cl)
	w := c.Response()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	w.Flush()

	ping := time.NewTicker(pingInterval)
	defer ping.Stop()
	ctx := c.Request().Context()
	for {
		select {
		case <-ctx.Done():
			return nil
		case msg, ok := <-cl.ch:
			if !ok {
				return nil // dropped as too slow
			}
			if _, err := fmt.Fprintf(w, "event: delta\ndata: %s\n\n", msg); err != nil {
				return nil
			}
			w.Flush()
		case <-ping.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return nil
			}
			w.Flush()
		}
	}
}

// static serves web/dist with SPA fallback to index.html.
func (s *Server) static(c echo.Context) error {
	index, err := fs.ReadFile(s.dist, "index.html")
	if err != nil {
		return c.String(http.StatusOK, notBuilt)
	}
	name := strings.TrimPrefix(path.Clean("/"+c.Param("*")), "/")
	if name != "" && name != "index.html" {
		if st, err := fs.Stat(s.dist, name); err == nil && !st.IsDir() {
			http.ServeFileFS(c.Response(), c.Request(), s.dist, name)
			return nil
		}
	}
	// index.html names the hashed bundle, so a cached copy keeps loading the
	// previous build after hv is upgraded. Assets are content-hashed and may cache.
	c.Response().Header().Set("Cache-Control", "no-cache")
	return c.HTMLBlob(http.StatusOK, index)
}
