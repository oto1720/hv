#!/usr/bin/env bash
# Prints one line per hook dump in a run directory, ordered by dump time,
# with the fields that identify agents, tools and skills.
# Usage: timeline.sh <dir-of-<Event>-<unixnano>.json>
set -euo pipefail
cd "$1"
for f in $(ls *.json | awk -F- '{print $NF" "$0}' | sort -n | cut -d' ' -f2); do
  jq -r --arg f "$f" '[
    ($f|sub("-[0-9]+\\.json$";"")),
    "agent=" + (.agent_id // "main") + (if .agent_type then "(" + .agent_type + ")" else "" end),
    (.tool_name // empty),
    (.tool_use_id // empty | "tuid=" + .[-8:]),
    (.tool_input.skill // .tool_input.subagent_type // .tool_input.command // empty | tostring | "in=" + .[0:60]),
    (.tool_response.agentId // empty | "resp.agentId=" + .),
    (.prompt // empty | "prompt=" + (.[0:60] | gsub("\n";" "))),
    (.command_name // empty | "cmd=" + .), (.command_source // empty | "src=" + .),
    (.invoked_by // empty | "invoked_by=" + .), (.expansion_type // empty),
    (.source // .reason // .notification_type // empty | "src/reason=" + tostring),
    (.prompt_id // empty | "pid=" + .[0:8])
  ] | join("  ")' "$f"
done
