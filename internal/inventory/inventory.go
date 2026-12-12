// Package inventory reads the harness definitions a project runs with:
// the project's and the user's .claude directories and the enabled plugins.
// Layouts are the ones observed on disk (docs/payloads.md §7).
package inventory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/oto1720/hv/internal/model"
	"gopkg.in/yaml.v3"
)

// Options says where to look. Project is the project directory (the
// session's cwd). ClaudeHome is the user scope root; empty means
// $HV_CLAUDE_HOME, else ~/.claude. Plugins are read from
// <ClaudeHome>/plugins/installed_plugins.json.
type Options struct {
	Project    string
	ClaudeHome string
}

// ClaudeHome is the default user scope root: $HV_CLAUDE_HOME, else ~/.claude.
func ClaudeHome() (string, error) {
	if h := os.Getenv("HV_CLAUDE_HOME"); h != "" {
		return h, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude"), nil
}

// gitTimeout bounds `git rev-parse HEAD`.
const gitTimeout = time.Second

// Scan reads the inventory of opts.Project. Unreadable or malformed files
// are skipped; only a missing project directory is an error.
//
// Inventory.Hash is the sha256 over the sorted (scope, kind, name, path,
// hash) of every definition except plugin components: a plugin counts as
// name@version, so its files enter the hash only through its version.
func Scan(opts Options) (model.Inventory, error) {
	project, err := filepath.Abs(opts.Project)
	if err != nil {
		return model.Inventory{}, err
	}
	if info, err := os.Stat(project); err != nil || !info.IsDir() {
		return model.Inventory{}, fmt.Errorf("project directory %s: %w", project, errors.Join(err, fs.ErrNotExist))
	}
	claude := opts.ClaudeHome
	if claude == "" {
		if claude, err = ClaudeHome(); err != nil {
			return model.Inventory{}, err
		}
	}
	var defs []model.Definition

	p := scanner{scope: model.ScopeProject, root: project}
	p.files(model.DefClaudeMD, "CLAUDE.md", ".claude/CLAUDE.md")
	p.dir(".claude")
	p.rules(".claude/rules")
	p.hooks(".claude/settings.json", ".claude/settings.local.json")
	defs = append(defs, p.defs...)

	u := scanner{scope: model.ScopeUser, root: claude}
	u.files(model.DefClaudeMD, "CLAUDE.md")
	u.dir("")
	u.rules("rules")
	u.hooks("settings.json", "settings.local.json")
	u.synced()
	defs = append(defs, u.defs...)

	defs = append(defs, plugins(project, claude)...)

	sort.Slice(defs, func(i, j int) bool {
		a, b := defs[i], defs[j]
		if a.Scope != b.Scope {
			return scopeOrder[a.Scope] < scopeOrder[b.Scope]
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Path < b.Path
	})
	if defs == nil {
		defs = []model.Definition{}
	}
	return model.Inventory{
		Project:     project,
		UserRoot:    tilde(claude),
		Hash:        overallHash(defs),
		GitCommit:   gitCommit(project),
		Definitions: defs,
	}, nil
}

var scopeOrder = map[model.Scope]int{model.ScopeProject: 0, model.ScopeUser: 1, model.ScopePlugin: 2}

func overallHash(defs []model.Definition) string {
	var lines []string
	for _, d := range defs {
		if d.Scope == model.ScopePlugin && d.Kind != model.DefPlugin {
			continue
		}
		lines = append(lines, strings.Join([]string{string(d.Scope), string(d.Kind), d.Name, d.Path, d.Hash}, "\x00"))
	}
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// scanner collects one scope root's definitions. plugin, when set, prefixes
// invocable names with "<plugin>:".
type scanner struct {
	scope  model.Scope
	root   string
	plugin string
	defs   []model.Definition
}

func (s *scanner) add(d model.Definition, rel string, body []byte) {
	d.Scope, d.Plugin, d.Path = s.scope, s.plugin, filepath.ToSlash(rel)
	if d.Hash == "" {
		d.Hash = sum(body)
	}
	s.defs = append(s.defs, d)
}

func (s *scanner) read(rel string) ([]byte, bool) {
	b, err := os.ReadFile(filepath.Join(s.root, rel))
	return b, err == nil
}

func (s *scanner) name(n string) string {
	if s.plugin == "" {
		return n
	}
	return s.plugin + ":" + n
}

// files adds each existing file as a definition named after its base name.
func (s *scanner) files(kind model.DefKind, rels ...string) {
	for _, rel := range rels {
		if b, ok := s.read(rel); ok {
			s.add(model.Definition{Kind: kind, Name: filepath.Base(rel)}, rel, b)
		}
	}
}

// dir adds the agents, skills and commands under base (relative to root).
//
//	agents/**/*.md          name from frontmatter; files without one are skipped.
//	                        In a plugin, subfolders become part of the name.
//	skills/<dir>/SKILL.md   name from frontmatter, else <dir>
//	commands/*.md           name is the file name
func (s *scanner) dir(base string) {
	agents := filepath.Join(base, "agents")
	s.walk(agents, func(rel string, b []byte) {
		f := frontmatter(b)
		if f.Name == "" {
			return
		}
		name := f.Name
		if sub := filepath.Dir(strings.TrimPrefix(rel, agents+string(filepath.Separator))); s.plugin != "" && sub != "." {
			name = strings.ReplaceAll(filepath.ToSlash(sub), "/", ":") + ":" + name
		}
		s.add(model.Definition{Kind: model.DefAgent, Name: s.name(name), Description: f.Description, ModelInvocable: true, UserInvocable: true}, rel, b)
	})
	skills, _ := filepath.Glob(filepath.Join(s.root, base, "skills", "*", "SKILL.md"))
	for _, abs := range skills {
		rel, _ := filepath.Rel(s.root, abs)
		b, ok := s.read(rel)
		if !ok {
			continue
		}
		f := frontmatter(b)
		name := f.Name
		if name == "" {
			name = filepath.Base(filepath.Dir(abs))
		}
		s.add(f.definition(model.DefSkill, s.name(name)), rel, b)
	}
	commands, _ := filepath.Glob(filepath.Join(s.root, base, "commands", "*.md"))
	for _, abs := range commands {
		rel, _ := filepath.Rel(s.root, abs)
		b, ok := s.read(rel)
		if !ok {
			continue
		}
		s.add(frontmatter(b).definition(model.DefCommand, s.name(strings.TrimSuffix(filepath.Base(abs), ".md"))), rel, b)
	}
}

// rules adds base/**/*.md, named by their path under base.
func (s *scanner) rules(base string) {
	s.walk(base, func(rel string, b []byte) {
		name := strings.TrimSuffix(filepath.ToSlash(strings.TrimPrefix(rel, base+string(filepath.Separator))), ".md")
		s.add(model.Definition{Kind: model.DefRule, Name: name}, rel, b)
	})
}

// walk calls fn for every readable .md file under base (relative to root).
func (s *scanner) walk(base string, fn func(rel string, body []byte)) {
	_ = filepath.WalkDir(filepath.Join(s.root, base), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		rel, _ := filepath.Rel(s.root, p)
		if b, ok := s.read(rel); ok {
			fn(rel, b)
		}
		return nil
	})
}

// hooks adds the hooks section of each settings file that has one, hashed
// as canonical JSON: permissions and every other setting stay out of the
// harness version.
func (s *scanner) hooks(rels ...string) {
	for _, rel := range rels {
		b, ok := s.read(rel)
		if !ok {
			continue
		}
		var settings struct {
			Hooks json.RawMessage `json:"hooks"`
		}
		if json.Unmarshal(b, &settings) != nil || len(settings.Hooks) == 0 || string(settings.Hooks) == "null" {
			continue
		}
		canon, err := canonical(settings.Hooks)
		if err != nil {
			continue
		}
		s.add(model.Definition{Kind: model.DefHooks, Name: s.name("hooks"), Hash: sum(canon)}, rel, nil)
	}
}

// synced adds the account skills Claude Code syncs into
// skills/synced/<bucket>/<name>/SKILL.md; they are invoked as
// anthropic-skills:<name>.
func (s *scanner) synced() {
	found, _ := filepath.Glob(filepath.Join(s.root, "skills", "synced", "*", "*", "SKILL.md"))
	for _, abs := range found {
		rel, _ := filepath.Rel(s.root, abs)
		b, ok := s.read(rel)
		if !ok {
			continue
		}
		f := frontmatter(b)
		name := f.Name
		if name == "" {
			name = filepath.Base(filepath.Dir(abs))
		}
		s.add(f.definition(model.DefSkill, syncedPrefix+":"+name), rel, b)
		s.defs[len(s.defs)-1].Plugin = syncedPrefix // add stamps the scanner's plugin, none for the user scope
	}
}

const syncedPrefix = "anthropic-skills"

// plugins returns the definitions of every enabled, installed plugin:
// the plugin itself (hashed as name@version) and its components.
//
// enabledPlugins merges user settings, then project settings, later files
// winning per key. installed_plugins.json is
// {"plugins": {"<name>@<marketplace>": [{installPath, version, scope, projectPath}]}};
// an entry applies when its scope is user or its projectPath is the project.
func plugins(project, claude string) []model.Definition {
	enabled := map[string]bool{}
	for _, f := range []string{
		filepath.Join(claude, "settings.json"),
		filepath.Join(claude, "settings.local.json"),
		filepath.Join(project, ".claude", "settings.json"),
		filepath.Join(project, ".claude", "settings.local.json"),
	} {
		var settings struct {
			EnabledPlugins map[string]any `json:"enabledPlugins"`
		}
		if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &settings) == nil {
			for k, v := range settings.EnabledPlugins {
				enabled[k] = v == true
			}
		}
	}
	var installed struct {
		Plugins map[string][]struct {
			InstallPath string `json:"installPath"`
			Version     string `json:"version"`
			Scope       string `json:"scope"`
			ProjectPath string `json:"projectPath"`
		} `json:"plugins"`
	}
	b, err := os.ReadFile(filepath.Join(claude, "plugins", "installed_plugins.json"))
	if err != nil || json.Unmarshal(b, &installed) != nil {
		return nil
	}
	keys := make([]string, 0, len(installed.Plugins))
	for k := range installed.Plugins {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var defs []model.Definition
	for _, key := range keys {
		if !enabled[key] {
			continue
		}
		for _, e := range installed.Plugins[key] {
			if e.Scope != "user" && e.ProjectPath != project {
				continue
			}
			if info, err := os.Stat(e.InstallPath); err != nil || !info.IsDir() {
				continue // listed but not on disk
			}
			name, _, _ := strings.Cut(key, "@")
			var manifest struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			}
			if b, err := os.ReadFile(filepath.Join(e.InstallPath, ".claude-plugin", "plugin.json")); err == nil && json.Unmarshal(b, &manifest) == nil && manifest.Name != "" {
				name = manifest.Name
			}
			ps := scanner{scope: model.ScopePlugin, root: e.InstallPath, plugin: name}
			ps.add(model.Definition{Kind: model.DefPlugin, Name: name, Version: e.Version, Description: manifest.Description,
				Hash: sum([]byte(name + "@" + e.Version))}, "", nil)
			ps.dir("")
			ps.hooks(filepath.Join("hooks", "hooks.json"))
			defs = append(defs, ps.defs...)
			break
		}
	}
	return defs
}

// front is the part of a definition's YAML frontmatter hv reads.
type front struct {
	Name                   string `yaml:"name"`
	Description            string `yaml:"description"`
	DisableModelInvocation *bool  `yaml:"disable-model-invocation"`
	UserInvocable          *bool  `yaml:"user-invocable"`
}

// definition applies the skill invocation defaults: Claude may invoke it
// unless disable-model-invocation, the user may unless user-invocable: false.
func (f front) definition(kind model.DefKind, name string) model.Definition {
	return model.Definition{
		Kind:           kind,
		Name:           name,
		Description:    f.Description,
		ModelInvocable: f.DisableModelInvocation == nil || !*f.DisableModelInvocation,
		UserInvocable:  f.UserInvocable == nil || *f.UserInvocable,
	}
}

// frontmatter parses the leading "---" block. YAML that does not decode
// falls back to top-level "key: value" lines, so a stray colon in a
// description does not hide the name.
func frontmatter(b []byte) front {
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	rest, ok := bytes.CutPrefix(b, []byte("---\n"))
	if !ok {
		return front{}
	}
	block, _, ok := bytes.Cut(rest, []byte("\n---"))
	if !ok {
		return front{}
	}
	var f front
	if yaml.Unmarshal(block, &f) == nil {
		return f
	}
	f = front{}
	for _, line := range strings.Split(string(block), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok || strings.HasPrefix(k, " ") {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "name":
			f.Name = v
		case "description":
			f.Description = v
		case "disable-model-invocation":
			t := v == "true"
			f.DisableModelInvocation = &t
		case "user-invocable":
			t := v != "false"
			f.UserInvocable = &t
		}
	}
	return f
}

// canonical re-encodes JSON with sorted keys and no whitespace.
func canonical(raw json.RawMessage) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func gitCommit(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--verify", "-q", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func tilde(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
		return "~/" + filepath.ToSlash(rest)
	}
	return p
}
