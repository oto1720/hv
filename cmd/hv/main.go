package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: hv dump <EventName>")
		os.Exit(2)
	}
	switch os.Args[1] {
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
