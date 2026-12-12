package inventory_test

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/oto1720/hv/internal/inventory"
	"github.com/oto1720/hv/internal/model"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeTree lays out a project, a Claude home and three installed plugins:
// "kit" (enabled), "off" (disabled) and "gone" (enabled, not on disk).
func fakeTree(t *testing.T) (project, claude string) {
	t.Helper()
	root := t.TempDir()
	project, claude = filepath.Join(root, "proj"), filepath.Join(root, "claude")
	kit := filepath.Join(root, "cache", "kit", "1.2.0")
	off := filepath.Join(root, "cache", "off", "0.1.0")

	write(t, filepath.Join(project, "CLAUDE.md"), "# project\n")
	write(t, filepath.Join(project, ".claude/agents/lister.md"), "---\nname: lister\ndescription: Lists files\n---\nbody\n")
	write(t, filepath.Join(project, ".claude/agents/team/reviewer.md"), "---\nname: reviewer\ndescription: \"Reviews: carefully\"\n---\n")
	write(t, filepath.Join(project, ".claude/agents/notes.md"), "no frontmatter, not an agent\n")
	write(t, filepath.Join(project, ".claude/skills/haiku-poet/SKILL.md"), "---\nname: haiku-poet\ndescription: Writes haiku\n---\n")
	write(t, filepath.Join(project, ".claude/skills/count-files/SKILL.md"), "---\ndescription: Counts files\ndisable-model-invocation: true\n---\n")
	write(t, filepath.Join(project, ".claude/skills/hidden/SKILL.md"), "---\nname: hidden\nuser-invocable: false\n---\n")
	write(t, filepath.Join(project, ".claude/commands/deploy.md"), "---\ndescription: Deploys\n---\nDeploy it.\n")
	write(t, filepath.Join(project, ".claude/settings.json"), `{"permissions":{"allow":["Bash(ls)"]},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"hv hook"}]}]},"enabledPlugins":{"off@mk":false}}`)
	write(t, filepath.Join(project, ".claude/settings.local.json"), `{"permissions":{"allow":["Read"]}}`)

	write(t, filepath.Join(claude, "CLAUDE.md"), "# me\n")
	write(t, filepath.Join(claude, "rules/models.md"), "rule\n")
	write(t, filepath.Join(claude, "skills/helper/SKILL.md"), "---\nname: helper\ndescription: Helps\n---\n")
	write(t, filepath.Join(claude, "skills/synced/bucket-1/pdf/SKILL.md"), "---\nname: pdf\ndescription: PDFs\n---\n")
	write(t, filepath.Join(claude, "projects/x/session.jsonl"), "{}\n") // not a definition
	write(t, filepath.Join(claude, "settings.json"), `{"model":"opus","enabledPlugins":{"kit@mk":true,"off@mk":true,"gone@mk":true}}`)
	write(t, filepath.Join(claude, "plugins/installed_plugins.json"), `{"version":2,"plugins":{
		"kit@mk":[{"installPath":"`+kit+`","version":"1.2.0","scope":"user"}],
		"off@mk":[{"installPath":"`+off+`","version":"0.1.0","scope":"user"}],
		"gone@mk":[{"installPath":"`+filepath.Join(root, "missing")+`","version":"9","scope":"user"}]}}`)

	write(t, filepath.Join(kit, ".claude-plugin/plugin.json"), `{"name":"kit","version":"1.2.0"}`)
	write(t, filepath.Join(kit, "skills/plan/SKILL.md"), "---\nname: plan\ndescription: Plans\n---\n")
	write(t, filepath.Join(kit, "agents/coder.md"), "---\nname: coder\n---\n")
	write(t, filepath.Join(kit, "agents/review/strict.md"), "---\nname: strict\n---\n")
	write(t, filepath.Join(kit, "commands/ship.md"), "Ship it.\n")
	write(t, filepath.Join(kit, "hooks/hooks.json"), `{"hooks":{"SessionStart":[]}}`)
	write(t, filepath.Join(off, "skills/never/SKILL.md"), "---\nname: never\n---\n")
	return project, claude
}

func scan(t *testing.T, project, claude string) model.Inventory {
	t.Helper()
	inv, err := inventory.Scan(inventory.Options{Project: project, ClaudeHome: claude})
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func summary(inv model.Inventory) []string {
	var out []string
	for _, d := range inv.Definitions {
		line := strings.Join([]string{string(d.Scope), string(d.Kind), d.Name, d.Path}, " ")
		if d.Invocable() {
			if d.ModelInvocable {
				line += " model"
			}
			if d.UserInvocable {
				line += " user"
			}
		}
		out = append(out, line)
	}
	sort.Strings(out)
	return out
}

func TestScanFindsDefinitions(t *testing.T) {
	project, claude := fakeTree(t)
	inv := scan(t, project, claude)
	want := []string{
		"plugin agent kit:coder agents/coder.md model user",
		"plugin agent kit:review:strict agents/review/strict.md model user",
		"plugin command kit:ship commands/ship.md model user",
		"plugin hooks kit:hooks hooks/hooks.json",
		"plugin plugin kit ",
		"plugin skill kit:plan skills/plan/SKILL.md model user",
		"project agent lister .claude/agents/lister.md model user",
		"project agent reviewer .claude/agents/team/reviewer.md model user",
		"project claude_md CLAUDE.md CLAUDE.md",
		"project command deploy .claude/commands/deploy.md model user",
		"project hooks hooks .claude/settings.json",
		"project skill count-files .claude/skills/count-files/SKILL.md user",
		"project skill haiku-poet .claude/skills/haiku-poet/SKILL.md model user",
		"project skill hidden .claude/skills/hidden/SKILL.md model",
		"user claude_md CLAUDE.md CLAUDE.md",
		"user rule models rules/models.md",
		"user skill anthropic-skills:pdf skills/synced/bucket-1/pdf/SKILL.md model user",
		"user skill helper skills/helper/SKILL.md model user",
	}
	if got := summary(inv); !reflect.DeepEqual(got, want) {
		t.Fatalf("definitions:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, d := range inv.Definitions {
		if d.Name == "reviewer" && d.Description != "Reviews: carefully" {
			t.Errorf("description %q", d.Description)
		}
		if d.Kind == model.DefPlugin && d.Version != "1.2.0" {
			t.Errorf("plugin version %q", d.Version)
		}
	}
	if inv.GitCommit != "" {
		t.Errorf("not a repo, got commit %q", inv.GitCommit)
	}
}

func TestHashTracksHarnessNotPermissions(t *testing.T) {
	project, claude := fakeTree(t)
	base := scan(t, project, claude).Hash
	if again := scan(t, project, claude).Hash; again != base {
		t.Fatal("hash is not stable")
	}

	// Permissions and other settings are not the harness.
	write(t, filepath.Join(project, ".claude/settings.json"), `{"permissions":{"allow":["Bash(rm *)"]},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"hv hook"}]}]},"model":"x","enabledPlugins":{"off@mk":false}}`)
	write(t, filepath.Join(project, ".claude/settings.local.json"), `{"permissions":{"deny":["Write"]}}`)
	write(t, filepath.Join(claude, "settings.json"), `{"model":"sonnet","permissions":{"allow":["Edit"]},"enabledPlugins":{"kit@mk":true,"off@mk":true,"gone@mk":true}}`)
	if h := scan(t, project, claude).Hash; h != base {
		t.Fatal("permissions changed the hash")
	}

	changes := map[string]func(){
		"hook": func() {
			write(t, filepath.Join(project, ".claude/settings.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"other"}]}]},"enabledPlugins":{"off@mk":false}}`)
		},
		"local hook": func() {
			write(t, filepath.Join(project, ".claude/settings.local.json"), `{"hooks":{"Stop":[]}}`)
		},
		"skill": func() {
			write(t, filepath.Join(project, ".claude/skills/haiku-poet/SKILL.md"), "---\nname: haiku-poet\ndescription: Writes better haiku\n---\n")
		},
		"user rule": func() { write(t, filepath.Join(claude, "rules/new.md"), "x\n") },
		"plugin enabled": func() {
			write(t, filepath.Join(claude, "settings.json"), `{"enabledPlugins":{"kit@mk":false}}`)
		},
	}
	// Each change runs on a fresh tree: the closures read project and claude
	// when called.
	for name, change := range changes {
		project, claude = fakeTree(t)
		before := scan(t, project, claude).Hash
		change()
		if after := scan(t, project, claude).Hash; after == before {
			t.Errorf("%s: hash did not change", name)
		}
	}
}

func TestMissingProjectIsAnError(t *testing.T) {
	if _, err := inventory.Scan(inventory.Options{Project: filepath.Join(t.TempDir(), "nope"), ClaudeHome: t.TempDir()}); err == nil {
		t.Fatal("want an error for a missing project")
	}
}
