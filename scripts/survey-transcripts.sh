#!/usr/bin/env bash
# Per Claude Code version, counts how often the transcript fields hv relies
# on are present, across every transcript under a projects directory.
# Usage: survey-transcripts.sh [~/.claude/projects]
set -euo pipefail
ROOT=${1:-$HOME/.claude/projects}
find "$ROOT" -name '*.jsonl' -print0 | xargs -0 cat | jq -c '
  select(.type=="user" or .type=="assistant") | {
    v: (.version // "none"),
    user: (.type=="user"),
    human_text: (.type=="user" and (.message.content|type)=="string"),
    promptId: (.promptId != null),
    turnOrigin: (.turnOrigin != null),
    attrSkill: (.attributionSkill != null),
    attrAgent: (.attributionAgent != null),
    sidechain: (.isSidechain == true),
    cmdName: (.type=="user" and ((.message.content|tostring)|test("<command-name>"))),
    skillTool: (.type=="assistant" and ([.message.content[]?|select(.type=="tool_use" and .name=="Skill")]|length>0)),
    agentTool: (.type=="assistant" and ([.message.content[]?|select(.type=="tool_use" and (.name=="Agent" or .name=="Task"))]|length>0))
  }' 2>/dev/null | jq -rs '
  group_by(.v)[] | . as $g | {
    v: $g[0].v, records: length,
    human_text: map(select(.human_text))|length,
    promptId: map(select(.promptId))|length,
    turnOrigin: map(select(.turnOrigin))|length,
    attrSkill: map(select(.attrSkill))|length,
    attrAgent: map(select(.attrAgent))|length,
    sidechain: map(select(.sidechain))|length,
    cmdName: map(select(.cmdName))|length,
    skillTool: map(select(.skillTool))|length,
    agentTool: map(select(.agentTool))|length
  } | [.v,.records,.human_text,.promptId,.turnOrigin,.attrSkill,.attrAgent,.sidechain,.cmdName,.skillTool,.agentTool] | @tsv' \
| (echo -e "version\trecords\thuman_text\tpromptId\tturnOrigin\tattrSkill\tattrAgent\tsidechain\tcmdName\tskillTool\tagentTool"; cat) | column -t
