package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oto1720/hv/internal/ingest/ingesttest"
)

type evalRun struct {
	code           int
	stdout, stderr string
}

func runEval(t *testing.T, env []string, args ...string) evalRun {
	t.Helper()
	cmd := exec.Command(buildHV(t), append([]string{"eval"}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var exit *exec.ExitError
	code := 0
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return evalRun{code, out.String(), errb.String()}
}

func writeRules(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "hv.expect.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// The subagent scenario: a lister subagent runs `ls -la`; its Agent call
// has no command input.
const subagentSession = "858e4ad7-6876-4989-a5bb-73dd5304ee00"

func TestEvalExitCodes(t *testing.T) {
	transcript := filepath.Join(ingesttest.Root(), "subagent", "transcript", subagentSession+".jsonl")
	noServer := []string{"HV_ADDR=" + freeAddr(t), "HV_HOME=" + t.TempDir()}
	const (
		violated = "rules:\n  - name: ls を使わない\n    expect: { forbid: { tool: Bash, command_matches: \"^ls\" } }\n"
		met      = "rules:\n  - name: lister を使う\n    expect: { invoked: agent:lister }\n"
		unsure   = met + "  - name: Agent の command\n    expect: { invoked: { tool: Agent, command_matches: x } }\n"
		broken   = "rules:\n  - name: a\n    expect: { invoked: lister }\n"
	)
	cases := []struct {
		name   string
		args   []string
		code   int
		stdout string
		stderr string
	}{
		{"fail", []string{"--rules", writeRules(t, violated), transcript}, 1, "[違反] ls を使わない: 禁止されている Bash(ls -la", ""},
		{"pass", []string{"--rules", writeRules(t, met), transcript}, 0, "[合格] lister を使う", ""},
		{"unknown passes", []string{"--rules", writeRules(t, unsure), transcript}, 0, "[不明] Agent の command", ""},
		{"unknown fails with --strict", []string{"--strict", "--rules", writeRules(t, unsure), transcript}, 1, "[不明]", ""},
		{"yaml error", []string{"--rules", writeRules(t, broken), transcript}, 2, "", "hv.expect.yaml:3: "},
		{"default rules file is missing", []string{transcript}, 2, "", "ルールファイルがありません: /Users/user/hv-lab/.claude/hv.expect.yaml"},
		{"unknown flag", []string{"--nope"}, 2, "", "usage: hv eval"},
		{"no database", []string{"--rules", writeRules(t, met), subagentSession}, 2, "", "データベース"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := runEval(t, noServer, c.args...)
			if r.code != c.code || !strings.Contains(r.stdout, c.stdout) || !strings.Contains(r.stderr, c.stderr) {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", r.code, c.code, r.stdout, r.stderr)
			}
		})
	}
}

// A session ID is read from the database hv import wrote, when hv serve is
// not running.
func TestEvalSessionFromDatabase(t *testing.T) {
	env := []string{"HV_ADDR=" + freeAddr(t), "HV_HOME=" + t.TempDir()}
	imp := exec.Command(buildHV(t), "import", filepath.Join(ingesttest.Root(), "subagent", "transcript", subagentSession+".jsonl"))
	imp.Env = append(os.Environ(), env...)
	if out, err := imp.CombinedOutput(); err != nil {
		t.Fatalf("import: %v\n%s", err, out)
	}
	rules := writeRules(t, "rules:\n  - name: ls を使わない\n    expect: { forbid: { tool: Bash, command_matches: \"^ls\" } }\n")
	r := runEval(t, env, "--rules", rules, subagentSession)
	if r.code != 1 || !strings.Contains(r.stdout, "セッション "+subagentSession) || !strings.Contains(r.stdout, "根拠 toolu_") {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
	}
	if r := runEval(t, env, "--rules", rules, "no-such-session"); r.code != 2 || !strings.Contains(r.stderr, "見つかりません") {
		t.Fatalf("missing session: exit %d, stderr %s", r.code, r.stderr)
	}
}
