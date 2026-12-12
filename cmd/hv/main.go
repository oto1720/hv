package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// version is set at release time with -ldflags "-X main.version=...".
var version = "dev"

const usage = "usage: hv version | hv serve [--addr host:port] [--redact] | hv hook [--redact] | hv import [path] [--redact] | hv index [dir] | hv eval [--rules path] [--strict] [session-id... | transcript.jsonl...] | hv dump <EventName>"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "version", "--version":
		fmt.Println("hv", version)
	case "hook":
		// Fail-open: whatever happens, exit 0 and print nothing to stdout.
		hook(os.Stdin, os.Args[2:])
		os.Exit(0)
	case "serve":
		if err := serve(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "hv serve:", err)
			os.Exit(1)
		}
	case "import":
		if err := importCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "hv import:", err)
			os.Exit(1)
		}
	case "index":
		if err := indexCmd(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "hv index:", err)
			os.Exit(1)
		}
	case "eval":
		os.Exit(evalCmd(os.Args[2:], os.Stdout, os.Stderr))
	case "dump":
		event := "unknown"
		if len(os.Args) > 2 {
			event = os.Args[2]
		}
		if err := dump(os.Stdin, event); err != nil {
			fmt.Fprintln(os.Stderr, "hv dump:", err)
		}
		os.Exit(0)
	default:
		fmt.Fprintln(os.Stderr, "unknown command:", os.Args[1])
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
}

// dump writes stdin verbatim to $HV_HOME/raw/<event>-<unixnano>.json.
// HV_HOME defaults to ~/.hv.
func dump(r io.Reader, event string) error {
	body, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	home, err := hvHome()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, "raw")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := event + "-" + strconv.FormatInt(time.Now().UnixNano(), 10) + ".json"
	return os.WriteFile(filepath.Join(dir, name), body, 0o600)
}

func hvHome() (string, error) {
	if h := os.Getenv("HV_HOME"); h != "" {
		return h, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".hv"), nil
}

func hvAddr() string {
	if a := os.Getenv("HV_ADDR"); a != "" {
		return a
	}
	return "127.0.0.1:7878"
}
