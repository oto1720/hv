#!/usr/bin/env bash
# Builds the phase-0 lab project: every hook event runs `hv dump <Event>`,
# (or `hv hook` for every event with MODE=hook),
# plus one subagent and two skills (one model-invocable, one slash-only).
set -euo pipefail
LAB=${1:-$HOME/hv-lab}
HV=${HV_BIN:-$(command -v hv)}
MODE=${MODE:-dump}

# The events are the plugin's (plugin/hooks/hooks.json), which leaves out
# WorktreeCreate: its command hook must print the worktree path on stdout,
# so a silent hook would break worktree creation.
HOOKS_JSON=$(cd "$(dirname "$0")/.." && pwd)/plugin/hooks/hooks.json

mkdir -p "$LAB/.claude/agents" "$LAB/.claude/skills/haiku-poet" "$LAB/.claude/skills/count-files" "$LAB/.claude/skills/git-peek"
cd "$LAB"
[ -d .git ] || git init -q

jq --arg hv "$HV" --arg mode "$MODE" '.hooks | keys | {
  permissions: {allow: ["Bash(ls *)", "Bash(ls)", "Bash(wc *)", "Bash(git branch *)", "Write", "Edit", "Read"]},
  hooks: (map({key: ., value: [{matcher: "*", hooks: [{type: "command", command: $hv, args: (if $mode == "hook" then ["hook"] else ["dump", .] end)}]}]}) | from_entries)
}' "$HOOKS_JSON" > .claude/settings.json

cat > .claude/agents/lister.md <<'EOF'
---
name: lister
description: Lists the files in the current directory and reports them. Use when asked to inventory files.
tools: Bash, Read
---
Run `ls -la` with the Bash tool, then reply with a one-line summary of the files.
EOF

cat > .claude/skills/haiku-poet/SKILL.md <<'EOF'
---
name: haiku-poet
description: Use this skill whenever the user asks for a haiku, 俳句, or a short poem. It defines the required format.
---
Write exactly one haiku (5-7-5) about the requested topic.
Save it to haiku.txt with the Write tool, then reply with the haiku.
EOF

cat > .claude/skills/count-files/SKILL.md <<'EOF'
---
name: count-files
description: Counts files in the current directory.
disable-model-invocation: true
---
Run `ls | wc -l` with the Bash tool and reply with the number only.
EOF

# Injects a shell command, so PreSkillShellCommand fires with invoked_by.
cat > .claude/skills/git-peek/SKILL.md <<'SKILL_EOF'
---
name: git-peek
description: Use when the user asks about the git state of this repo.
---
Current branch: !`git branch --show-current`
Reply with the branch name in one sentence.
SKILL_EOF

echo "lab ready at $LAB (hv=$HV)"
