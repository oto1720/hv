#!/usr/bin/env bash
# Runs one headless Claude Code prompt in the lab and files the hook dumps
# it produced under ~/.hv/runs/<name>/.
set -euo pipefail
NAME=$1; PROMPT=$2
LAB=${LAB:-$HOME/hv-lab}
RAW=$HOME/.hv/raw; OUT=$HOME/.hv/runs/$NAME
mkdir -p "$RAW" "$OUT"
[ -z "$(ls -A "$RAW")" ] || { echo "raw dir not empty; file it first" >&2; exit 1; }
cd "$LAB"
claude -p --model sonnet "$PROMPT" > "$OUT/stdout.txt" 2> "$OUT/stderr.txt" || echo "claude exited $?" >&2
sleep 2 # SessionEnd hooks finish after the process prints its result
mv "$RAW"/* "$OUT"/ 2>/dev/null || true
echo "$NAME: $(ls "$OUT" | grep -c json) dumps"; ls "$OUT" | sed 's/-[0-9]*\.json$//' | sort | uniq -c
