package main

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// hookEvents is every event in https://code.claude.com/docs/en/hooks except
// WorktreeCreate: registering a command hook for it replaces Claude Code's own
// worktree creation, and the hook must print the worktree path on stdout.
var hookEvents = []string{
	"SessionStart", "Setup", "UserPromptSubmit", "UserPromptExpansion", "PreSkillShellCommand",
	"PreToolUse", "PermissionRequest", "PermissionDenied", "PostToolUse", "PostToolUseFailure",
	"PostToolBatch", "Notification", "MessageDisplay", "SubagentStart", "SubagentStop", "TaskCreated",
	"TaskCompleted", "Stop", "StopFailure", "Interrupt", "TeammateIdle", "InstructionsLoaded",
	"ConfigChange", "CwdChanged", "DirectoryAdded", "FileChanged", "WorktreeRemove", "PreCompact",
	"PostCompact", "PreModelSwitch", "PostModelSwitch", "Elicitation", "ElicitationResult", "SessionEnd",
}

func TestPluginHooks(t *testing.T) {
	b, err := os.ReadFile("../../plugin/hooks/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	type handler struct {
		Type    string   `json:"type"`
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	var f struct {
		Hooks map[string][]struct {
			Matcher *string   `json:"matcher"`
			Hooks   []handler `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	var events []string
	for event, groups := range f.Hooks {
		events = append(events, event)
		if len(groups) != 1 || groups[0].Matcher != nil || len(groups[0].Hooks) != 1 {
			t.Errorf("%s: want one matcher-less group with one handler, got %+v", event, groups)
			continue
		}
		if h := groups[0].Hooks[0]; h.Type != "command" || h.Command != "hv" || !slices.Equal(h.Args, []string{"hook"}) {
			t.Errorf("%s: want command hv with args [hook], got %+v", event, h)
		}
	}
	want := slices.Sorted(slices.Values(hookEvents))
	if slices.Sort(events); !slices.Equal(events, want) {
		t.Errorf("events:\n got %v\nwant %v", events, want)
	}
}
