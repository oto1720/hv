#!/usr/bin/env bash
# Copies each phase-0 run (hook dumps + its session transcripts) into
# testdata/<run>/ with personal data removed, then fails if any known
# personal string survives.
#
# Transcript records dropped (huge and full of the user's global config,
# not needed for parsing): type api-request*, and attachment types
# prompt_snapshot, session_context, instructions, credential_org,
# mcp_instructions_delta, deferred_tools_delta, remote_session_change.
set -euo pipefail
RUNS=${RUNS:-$HOME/.hv/runs}
LAB=${LAB:-$HOME/hv-lab}
PROJ=${PROJ:-$HOME/.claude/projects/$(printf %s "$LAB" | tr /. --)}
OUT=${OUT:-$(cd "$(dirname "$0")/.." && pwd)/testdata}
USER_NAME=$(id -un)
EMAIL=$(git config user.email || true)

redact() {
  sed -E \
    -e "s#/Users/${USER_NAME}#/Users/user#g" \
    -e "s#-Users-${USER_NAME}-#-Users-user-#g" \
    -e "s#${USER_NAME}#user#g" \
    ${EMAIL:+-e "s#${EMAIL}#user@example.com#g"} \
    -e 's#[A-Za-z0-9._%+-]+@gmail\.com#user@example.com#g' \
    -e 's#"(organizationUuid|accountUuid)":"[^"]*"#"\1":"00000000-0000-0000-0000-000000000000"#g'
}

DROP='select((.type|tostring|startswith("api-request")) | not)
  | select((.attachment.type // "") | IN("prompt_snapshot","session_context","instructions","credential_org","mcp_instructions_delta","deferred_tools_delta","remote_session_change") | not)'

rm -rf "$OUT"; mkdir -p "$OUT"
for run in "$RUNS"/*/; do
  name=$(basename "$run")
  mkdir -p "$OUT/$name/hooks" "$OUT/$name/transcript"
  for f in "$run"*.json; do redact < "$f" > "$OUT/$name/hooks/$(basename "$f")"; done
  for sid in $(jq -r '.session_id' "$run"*.json | sort -u); do
    [ -f "$PROJ/$sid.jsonl" ] || continue
    jq -c "$DROP" "$PROJ/$sid.jsonl" | redact > "$OUT/$name/transcript/$sid.jsonl"
    if [ -d "$PROJ/$sid/subagents" ]; then
      mkdir -p "$OUT/$name/transcript/$sid/subagents"
      for s in "$PROJ/$sid/subagents"/*; do
        case $s in
          *.jsonl) jq -c "$DROP" "$s" | redact ;;
          *) redact < "$s" ;;
        esac > "$OUT/$name/transcript/$sid/subagents/$(basename "$s")"
      done
    fi
  done
done

leaks=$(grep -rliE "${USER_NAME}${EMAIL:+|$EMAIL}|@gmail\.com|(organizationUuid|accountUuid)\":\"[1-9a-f]" "$OUT" || true)
if [ -n "$leaks" ]; then echo "LEAK in:"; echo "$leaks"; exit 1; fi
echo "testdata ok: $(find "$OUT" -type f | wc -l | tr -d ' ') files, $(du -sh "$OUT" | cut -f1)"
