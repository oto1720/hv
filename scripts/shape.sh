#!/usr/bin/env bash
# Prints the union of JSON key paths per record kind across transcript JSONL
# files, with the number of records carrying each path. Array indices are
# collapsed to [] and long string values are never printed.
# Usage: shape.sh file.jsonl...    (kind = .type, plus /<content[].type> for messages)
set -euo pipefail
jq -c '
  (.type + (if (.message.content|type)=="array" then "/" + ([.message.content[].type]|unique|join("+")) else "" end)) as $k
  | [paths(scalars, (arrays|select(length==0)), (objects|select(length==0)))
     | map(if type=="number" then "[]" else . end) | join(".")] | unique[]
  | {k: $k, p: .}' "$@" \
| jq -rs 'group_by(.k)[] | "## \(.[0].k)", (group_by(.p)[] | "  \(length)\t\(.[0].p)")'
