package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func buildHV(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "hv")
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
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
