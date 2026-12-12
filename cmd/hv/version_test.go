package main

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestVersion(t *testing.T) {
	out, err := exec.Command(buildHV(t), "version").Output()
	if err != nil || string(out) != "hv dev\n" {
		t.Fatalf("default build: got %q, %v; want \"hv dev\\n\"", out, err)
	}

	bin := filepath.Join(t.TempDir(), "hv")
	if b, err := exec.Command("go", "build", "-ldflags", "-X main.version=1.2.3", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	for _, arg := range []string{"version", "--version"} {
		out, err := exec.Command(bin, arg).Output()
		if err != nil || string(out) != "hv 1.2.3\n" {
			t.Fatalf("hv %s with injected version: got %q, %v", arg, out, err)
		}
	}
}
