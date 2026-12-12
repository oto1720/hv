package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

var (
	buildOnce sync.Once
	builtBin  string
	buildErr  error
)

// buildHV builds the binary once per test run and runs it once, so timed
// runs do not include macOS's first-launch check of a new binary (~270ms).
func buildHV(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "hv-test")
		if err != nil {
			buildErr = err
			return
		}
		builtBin = filepath.Join(dir, "hv")
		if out, err := exec.Command("go", "build", "-o", builtBin, ".").CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("build: %v\n%s", err, out)
			return
		}
		exec.Command(builtBin).Run() // warm-up: prints usage, exits 2
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return builtBin
}

func TestDumpWritesStdinVerbatimAndStaysSilent(t *testing.T) {
	bin := buildHV(t)
	home := t.TempDir()
	input := []byte(`{"hook_event_name":"PreToolUse","x":"日本語"}` + "\n")

	cmd := exec.Command(bin, "dump", "PreToolUse")
	cmd.Env = append(os.Environ(), "HV_HOME="+home)
	cmd.Stdin = bytes.NewReader(input)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("exit: %v", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout not empty: %q", stdout.String())
	}
	files, _ := filepath.Glob(filepath.Join(home, "raw", "PreToolUse-*.json"))
	if len(files) != 1 {
		t.Fatalf("want 1 file, got %v", files)
	}
	got, _ := os.ReadFile(files[0])
	if !bytes.Equal(got, input) {
		t.Fatalf("content mismatch: %q", got)
	}
}

func TestDumpExitsZeroWhenUnwritable(t *testing.T) {
	bin := buildHV(t)
	blocker := filepath.Join(t.TempDir(), "file")
	os.WriteFile(blocker, nil, 0o600)

	cmd := exec.Command(bin, "dump", "Stop")
	cmd.Env = append(os.Environ(), "HV_HOME="+filepath.Join(blocker, "sub"))
	cmd.Stdin = bytes.NewReader([]byte("{}"))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("want exit 0, got %v", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout not empty: %q", stdout.String())
	}
}

func TestMain(m *testing.M) {
	code := m.Run()
	if builtBin != "" {
		os.RemoveAll(filepath.Dir(builtBin))
	}
	os.Exit(code)
}
