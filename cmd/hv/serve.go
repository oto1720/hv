package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/oto1720/hv/internal/ingest"
	"github.com/oto1720/hv/internal/server"
	"github.com/oto1720/hv/internal/store"
	"github.com/oto1720/hv/web"
)

func serve(args []string) error {
	fl := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fl.String("addr", hvAddr(), "listen address (loopback only)")
	redactOn := fl.Bool("redact", false, "strip prompt and tool bodies from imported transcripts")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if err := requireLoopback(*addr); err != nil {
		return err
	}
	home, err := hvHome()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(home, "hv.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	hub := server.NewHub()
	svc := ingest.NewService(st, hub.Publish)
	if *redactOn {
		svc.RedactTranscripts()
	}
	logErr := func(err error) { fmt.Fprintln(os.Stderr, "hv serve:", err) }
	svc.Follow(transcriptDebounce, logErr)
	svc.IndexSessions(nil, logErr)
	n, err := svc.ImportSpool(filepath.Join(home, "spool"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "hv serve: spool:", err) // files left in place are retried next start
	}
	if err := svc.Rebuild(); err != nil {
		return err
	}
	dist, err := fs.Sub(web.Dist, "dist")
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "hv serve: http://%s (imported %d spooled events)\n", ln.Addr(), n)
	go importOnStart(svc, logErr)
	return http.Serve(ln, server.New(svc, st, hub, dist))
}

// transcriptDebounce is how long after the last Stop / SessionEnd of a
// session its transcript is imported: Claude Code may still be appending.
const transcriptDebounce = 2 * time.Second

// importOnStart imports transcripts not yet (fully) imported, in the
// background: each session appears as soon as its files are read.
func importOnStart(svc *ingest.Service, logErr func(error)) {
	root, err := claudeProjects()
	if err != nil {
		logErr(err)
		return
	}
	if _, err := os.Stat(root); err != nil {
		return // no transcripts on this machine
	}
	start := time.Now()
	stats, err := svc.ImportTranscripts(root, false)
	if err != nil {
		logErr(err)
	}
	fmt.Fprintf(os.Stderr, "hv serve: transcripts: %d files, %d new records, %d sessions updated in %s\n",
		stats.Files, stats.Records, stats.Sessions, time.Since(start).Round(time.Millisecond))
}

// requireLoopback refuses any listen address that is not 127.0.0.1, ::1 or
// localhost: hv never listens beyond this machine.
func requireLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return errors.New("refusing to listen on " + addr + ": loopback addresses only")
}
