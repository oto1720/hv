# フェーズ0 調査結果：hook ペイロードとトランスクリプト

調べた環境は Claude Code 2.1.346（macOS）。根拠は、公式ドキュメント（2026-12-12 に読んだもの）と、`testdata/` に保存した実データの2つだけです。フィールド名はすべて実データからそのまま写しています。

## 0. 調べ方と再現手順

| スクリプト | 役割 |
| --- | --- |
| `scripts/mklab.sh` | テスト用プロジェクト `~/hv-lab` を作る。WorktreeCreate を除く全 34 イベントに `hv dump <Event>` を登録し、サブエージェント `lister` と skill を3つ置く |
| `scripts/run-scenario.sh <名前> <プロンプト>` | `claude -p` で1回実行し、hook のダンプを `~/.hv/runs/<名前>/` に移す |
| `scripts/timeline.sh <dir>` | ダンプを時刻順に1行ずつ表示する（agent / tool / skill を識別するフィールドだけ） |
| `scripts/shape.sh <jsonl...>` | トランスクリプトのレコード種別ごとに、キーパスの和集合を出す |
| `scripts/collect-testdata.sh` | ダンプと該当トランスクリプトを `testdata/<シナリオ>/` に写し、個人情報を消す。消し残りがあれば失敗する |

WorktreeCreate だけ登録しなかった理由は、その command hook が worktree のパスを stdout に出す決まりだからです（公式）。何も出さない dump を登録すると、worktree の作成が壊れます。

置いた skill は次の3つです。

- `haiku-poet`：Claude が自分の判断で呼べる
- `count-files`：`disable-model-invocation: true`
- `git-peek`：本文に `` !`git branch --show-current` `` を埋め込んで、PreSkillShellCommand を発火させる

| シナリオ（`testdata/` のディレクトリ名） | 内容 | モード |
| --- | --- | --- |
| `subagent` | `lister` サブエージェントでファイル一覧を出す | `-p` |
| `skill-model` | 「春をテーマに俳句を作って」（Claude が自分の判断で skill を呼ぶ） | `-p` |
| `skill-slash` | `/count-files` | `-p` |
| `slash-model-invocable` | `/haiku-poet 冬`（Claude も呼べる skill を slash で呼ぶ） | `-p` |
| `skill-in-subagent` | サブエージェントの中で skill を呼ぶ | `-p` |
| `shell-slash` / `shell-model` | `git-peek` を slash で呼ぶ場合と、Claude の判断で呼ぶ場合 | `-p` |
| `nested-subagent` | サブエージェントの中で、さらにサブエージェントを起動する | `-p` |
| `parallel-subagents` | 2つのサブエージェントを並列に起動する（結果としてバックグラウンドで動いた） | `-p` |
| `interactive` | 対話モード（tmux）で `/count-files` → 俳句とバックグラウンドのサブエージェント → `/exit` | 対話 |

各ディレクトリには `hooks/<Event>-<UnixNano>.json`（stdin のバイト列そのもの）と、`transcript/<session>.jsonl` と、`transcript/<session>/subagents/` があります。

---

## 1. 5つの問いへの答え

### Q1. サブエージェントの開始と終了は、どの hook のどのフィールドで分かるか

**答え**：開始は `SubagentStart`、終了は `SubagentStop` で分かります。どちらも `agent_id` で同じサブエージェントだと識別でき、種類は `agent_type` に入ります。

- `SubagentStart` が持つのは `session_id`, `prompt_id`, `agent_id`, `agent_type`, `hook_event_name`, `transcript_path`, `cwd` だけです（`testdata/subagent/hooks/SubagentStart-*.json`）。
- `SubagentStop` はこれに加えて、`agent_transcript_path`, `last_assistant_message`, `stop_hook_active`, `background_tasks`, `session_crons` を持ちます。
- `agent_id` の値は `aeca769be508067d1` のような形で、トランスクリプトのファイル名 `subagents/agent-<agent_id>.jsonl` と一致します。

**親子関係（どの Agent ツール呼び出しが、どのサブエージェントを生んだか）**

- `SubagentStart` には `tool_use_id` が**ありません**。
- hook だけで対応づけられるのは、Agent ツールの `PostToolUse` の `tool_response.agentId` です。これは `tool_use_id` と `agentId` を結びます。
  - 同期実行では、この `PostToolUse` はサブエージェントが**終わってから**届きます（`testdata/nested-subagent`）。
  - バックグラウンド実行（`tool_response.status: "async_launched"`, `isAsync: true`）では、すぐに届きます（`testdata/parallel-subagents`）。
- 親のエージェントは、Agent ツールの `PreToolUse` に付いている `agent_id` で分かります。付いていなければ main です。入れ子のサブエージェントの例では、2段目の `PreToolUse(Agent)` に、1段目の `agent_id: a5027ca2a0e0ac8d7` が付いていました（`testdata/nested-subagent`）。
- 同期実行の間は、`SubagentStart` がどの `PreToolUse(Agent)` に対応するかを、届いた順番から推測するしかありません。並列に起動すると、この推測は崩れます。最後の `PostToolUse` で確定させる必要があります。
- トランスクリプトの `subagents/agent-<id>.meta.json` には `toolUseId`, `parentAgentId`（2段目以降だけ）, `spawnDepth` があり、最初から確定しています。

**注意：内部エージェント**

- 対話モードでは、`agent_type: ""`（空文字）の `SubagentStop` が `SubagentStart` なしで届きます（`testdata/interactive/hooks/SubagentStop-*.json` のうち3件）。
- `last_assistant_message` の中身は「夏の俳句も作って」のような次の入力の候補で、プロンプト候補の生成だと判断できます。公式も「empty agent_type (internal agents such as prompt suggestions and /btw)」と書いています。
- `agent_transcript_path` のファイルは作られていません。表示から外す必要があります。

### Q2. サブエージェントの中のツール呼び出しに、どのエージェントのものかを示す ID が付くか

**答え**：付きます。サブエージェントの中で起きた `PreToolUse` / `PostToolUse` / `PostToolBatch` / `PermissionRequest` には、`agent_id` と `agent_type` が付きます。main のものには、このキー自体がありません（値が null なのではなく、キーが出てきません）。

- 根拠：`testdata/subagent/hooks/PreToolUse-*.json`（Bash 呼び出しに `"agent_id":"aeca769be508067d1","agent_type":"lister"`）と、`testdata/skill-in-subagent/hooks/PermissionRequest-*.json`。
- 入れ子でも、そのツールを直接呼んだエージェントの id が付きます（`testdata/nested-subagent`）。
- `prompt_id` の扱いに注意が必要です。バックグラウンドのサブエージェントのイベントには、**その時点の main のターンの** `prompt_id` が付きます。サブエージェントを起動したターンの `prompt_id` ではありません（`testdata/parallel-subagents`。起動したターン `a5d36759` が Stop したあとに、Explore のツール呼び出しが `dbdec35e` で届いている）。

### Q3. skill を呼んだことは hook で取れるか

**答え**：Claude の判断で呼んだ場合は取れます。ツール名は `Skill` で、skill 名は `tool_input.skill` に入ります。slash で呼んだ場合、Skill ツールは使われません。

- Claude の判断の場合：`PreToolUse` / `PostToolUse` に `"tool_name":"Skill","tool_input":{"skill":"haiku-poet"}` が付きます。`PostToolUse` の `tool_response` は `{"success":true,"commandName":"haiku-poet"}` です（`testdata/skill-model/hooks/`）。
- サブエージェントの中で呼んだ場合も、同じ形に `agent_id` が加わります（`testdata/skill-in-subagent`）。
- プラグイン由来の skill の名前の形（`plugin:skill` になるか）は、実データでは**未確認**です。公式には `/plugin-name:skill-name` で呼ぶと書かれています。
- `/skill-name` で呼んだ場合は、`UserPromptExpansion` が発火し、`command_name` に skill 名が入ります（Q4）。

### Q4. `/skill-name` と、Claude の判断を見分ける方法

**答え**：どのイベントが来たかで見分けられます。

| 呼ばれ方 | hook で見えるもの | 根拠 |
| --- | --- | --- |
| `/skill-name` | `UserPromptExpansion` に `expansion_type: "slash_command"`, `command_name: "<skill>"`, `command_args`, `command_source: "projectSettings"` が入る。**Skill ツールの PreToolUse は来ない** | `testdata/skill-slash`, `testdata/slash-model-invocable`, `testdata/interactive` |
| Claude の判断 | `PreToolUse` / `PostToolUse` に `tool_name: "Skill"` が入る。`UserPromptExpansion` は来ない | `testdata/skill-model`, `testdata/shell-model` |

- Claude も呼べる skill（`haiku-poet`）を slash で呼んでも、Skill ツールは使われませんでした（`testdata/slash-model-invocable`）。この見分け方で二重に数えることはありません。
- skill に `` !`cmd` `` が埋め込まれている場合だけ、`PreSkillShellCommand` の `invoked_by` が `"user"` か `"claude"` かで、直接見分けられます（`testdata/shell-slash`, `testdata/shell-model`）。
- `UserPromptExpansion` は MCP prompt（`expansion_type: "mcp_prompt"`）や、組み込みでないカスタムコマンドでも発火します（公式）。skill かどうかは、`command_source` とインベントリ（フェーズ3）で確かめる必要があります。
- トランスクリプトでは次のように見分けます。
  - slash：`<command-name>/count-files</command-name>` を含む user メッセージと、`isMeta: true` の skill 本文メッセージ（`sourceToolUseID` なし）がある。
  - Claude の判断：`Skill` の tool_use と、`sourceToolUseID` がその tool_use の id になっている `isMeta: true` の本文メッセージがある。

### Q5. トランスクリプトにしかない情報

| 情報 | 場所 | hook での代わり |
| --- | --- | --- |
| サブエージェントを生んだ Agent ツール呼び出し（`toolUseId`）、親（`parentAgentId`）、深さ（`spawnDepth`）、`isBuiltIn`、`description`、`model` | `subagents/agent-<id>.meta.json` | `PostToolUse(Agent).tool_response.agentId` で後から分かる |
| **skill の影響範囲**：skill を読み込んだあとの assistant メッセージに付く `attributionSkill: "<skill>"`（main だけ） | main の `.jsonl` の assistant レコード | なし。hook では、skill のあとのツール呼び出しがその skill によるものかは分からない |
| サブエージェントの中では、`attributionSkill` の代わりに `attributionAgent` が付く。サブエージェントの中で skill を呼んだあとも `attributionSkill` は付かなかった | `subagents/*.jsonl` | なし |
| ターンの起点：`turnOrigin`（`human` / `sdk` / `peer` / `task_notification`）、`origin.kind`、`promptSource`（`typed` / `system` / `sdk`） | user レコード | なし。`UserPromptSubmit.prompt` の先頭が `<task-notification>` や `<agent-message ` かどうかで推測はできる |
| レコードごとの `timestamp`、`uuid` / `parentUuid` の鎖 | 全レコード | **hook のペイロードには時刻がない**。受け取った時刻を hv 側で付ける必要がある |
| assistant の本文、thinking、`message.usage`（トークン数）、`requestId` | assistant レコード | 一部だけ `last_assistant_message` にある |
| `isSidechain: true` と `agentId`（サブエージェントのレコード） | `subagents/*.jsonl` | hook の `agent_id` |
| `gitBranch`, `version`, `entrypoint`（`cli` / `sdk-cli`） | 全レコード | なし |
| skill の一覧、エージェントの一覧（`skill_listing`, `agent_listing_delta` の添付） | attachment レコード | なし（フェーズ3のインベントリの照合に使える） |
| hook の実行結果（`hook_success` 添付。`hookName`, `toolUseID`, `exitCode`, `durationMs`） | attachment レコード | なし |
| 権限で拒否されたツールの結果（`toolUseResult` に "Claude requested permissions ... haven't granted it yet"） | user/tool_result | `PermissionRequest` は来るが、`PostToolUse` も `PostToolUseFailure` も来ない |

逆に、hook にしかない情報は次のとおりです。`SessionStart.source`、`SessionEnd.reason`（`other` / `prompt_input_exit`）、`PermissionRequest`、`Notification`、`InstructionsLoaded`、`PostToolUse.duration_ms`、`UserPromptExpansion.command_source`、`PreSkillShellCommand.invoked_by`、それと内部エージェントの `SubagentStop`。

---

## 2. 実装に効く、ほかの発見

1. **ターンの単位**
   - バックグラウンドのサブエージェントが終わると、その報告が `UserPromptSubmit` として届き、新しい `prompt_id` と `Stop` が来ます。
   - `-p` では `<task-notification>` で届き、対話モードでは `SubagentHandback` ツールのあと、`<agent-message from="<agent_id>">` で始まるプロンプトで届きます（トランスクリプトでは、同じ発言の先頭に `Another Claude session sent a message:` が付く）（`testdata/parallel-subagents`, `testdata/interactive`）。
   - ユーザーのターンだけを数えるには、トランスクリプトの `turnOrigin` を使うのが確実です。hook だけで判断するなら、prompt の先頭の文字列で推測することになります。
2. **`prompt_id` がターンの ID**
   - `UserPromptSubmit` から `Stop` までのイベントは、同じ `prompt_id` を持ちます。トランスクリプトの `promptId` / `turnPromptId` とも一致します。
   - `SessionStart` には `prompt_id` がありません。
   - `MessageDisplay.turn_id` は `prompt_id` とは別の値でした（19件すべて）。
3. **重複の取り除き**
   - ツールは `tool_use_id`（`toolu_...`）で、hook とトランスクリプトの tool_use の `id` が一致します。
   - サブエージェントは `agent_id` で、`meta.json` のファイル名と一致します。
   - ターンは `prompt_id` で、トランスクリプトの `promptId` と一致します。
4. **`PreSkillShellCommand.tool_use_id`** は、そのままではツール呼び出しの ID ではありません。
   - Claude の判断で呼んだ場合は `<Skill の tool_use_id>:preamble-0` で、Skill の呼び出しに結びつけられます。
   - slash で呼んだ場合は `<UUID>:inner:preamble-0` です（`testdata/shell-model`, `testdata/shell-slash`）。
   - どちらもツール呼び出しとしては数えません。
5. **`SessionStart.model`** は対話モードでだけ届き、`-p` では届きませんでした。
6. **時刻**：hook のペイロードには時刻のフィールドがありません。`hv hook` が受け取った時刻を付ける必要があります。
7. **`PostToolBatch`** は、並列でない場合もツールの後ごとに届きます。`tool_calls` の配列に `tool_response` を含むので、`PostToolUse` と内容が重なります。
8. **`context_window`, `effort`, `model`** は、ツール系のイベントに付きます。公式の「共通フィールド」の一覧にない `context_window` も、実データでは来ています。

## 3. hook イベント一覧（公式）と観測状況

公式には 35 イベントがあります。共通フィールドは `session_id`, `prompt_id`, `transcript_path`, `cwd`, `scratchpad_dir`, `permission_mode`, `effort`, `hook_event_name` です。サブエージェントの中では `agent_id` と `agent_type` も付きます。

| イベント | 主なフィールド（公式） | hv での用途 | 観測 |
| --- | --- | --- | --- |
| SessionStart | `source`, `model`, `agent_type`, `session_title` | セッションの開始、ハーネスのバージョン確認 | ✅ |
| UserPromptSubmit | `prompt` | ターンの開始 | ✅ |
| UserPromptExpansion | `expansion_type`, `command_name`, `command_args`, `command_source`, `prompt` | slash で呼んだ skill | ✅ |
| PreSkillShellCommand | `tool_name`, `tool_input.command`, `tool_use_id`, `command_name`, `command_source`, `invoked_by` | 呼ばれ方の補助 | ✅ |
| PreToolUse | `tool_name`, `tool_input`, `tool_use_id` | ツール / Skill / Agent の開始 | ✅ |
| PermissionRequest | `tool_name`, `tool_input`, `permission_suggestions`（`tool_use_id` なし） | 参考 | ✅ |
| PostToolUse | `tool_name`, `tool_input`, `tool_response`, `tool_use_id`, `duration_ms` | ツールの終了、`agentId` の対応づけ | ✅ |
| PostToolUseFailure | `error`, `is_interrupt`, `duration_ms` | ツールの失敗 | ❌（起きなかった） |
| PostToolBatch | `tool_calls[]` | 使わない予定 | ✅ |
| SubagentStart | `agent_id`, `agent_type` | エージェントの開始 | ✅ |
| SubagentStop | `agent_id`, `agent_type`, `agent_transcript_path`, `last_assistant_message` | エージェントの終了 | ✅ |
| Stop | `stop_hook_active`, `last_assistant_message`, `background_tasks`, `session_crons` | ターンの終了 | ✅ |
| StopFailure | `error`, `error_details` | ターンの異常終了 | ❌ |
| Interrupt | `source`, `reason`, `via` | ユーザーによる中断 | ❌ |
| SessionEnd | `reason` | セッションの終了 | ✅ |
| Notification | `message`, `notification_type` | 参考 | ✅ |
| InstructionsLoaded | `file_path`, `memory_type`, `load_reason` | インベントリ（CLAUDE.md） | ✅ |
| MessageDisplay | `turn_id`, `message_id`, `index`, `final`, `delta` | 使わない予定（量が多い） | ✅ |
| TaskCreated / TaskCompleted / TeammateIdle | `task_id`, `task_subject`, `teammate_name`, `agent_id` | エージェントチーム（今回は対象外） | ❌ |
| PermissionDenied | `tool_name`, `tool_use_id`, `reason` | auto モードでの拒否 | ❌ |
| PreCompact / PostCompact | `trigger`, `custom_instructions` / `compact_summary` | 参考 | ❌ |
| ConfigChange, CwdChanged, DirectoryAdded, FileChanged, WorktreeCreate, WorktreeRemove, PreModelSwitch, PostModelSwitch, Elicitation, ElicitationResult, Setup | 公式の一覧を参照 | 使わない予定 | ❌ |

stdout が Claude のコンテキストに入るのは SessionStart / UserPromptSubmit / UserPromptExpansion / PostModelSwitch です（公式）。`hv hook` は、どのイベントでも stdout に何も出しません。

## 4. トランスクリプトの構造

- main は `~/.claude/projects/<cwd の / と . を - にしたもの>/<session_id>.jsonl` です。サブエージェントは、入れ子かどうかに関係なく、すべて `<session_id>/subagents/agent-<agent_id>.jsonl` と `.meta.json` に平らに並びます。
- レコードの `type` は次のとおりです（`scripts/shape.sh` で集計）。
  - `user`（`user/text`, `user/tool_result`）
  - `assistant`（`assistant/text`, `assistant/thinking`, `assistant/tool_use`）
  - `attachment`（`attachment.type` が `hook_success`, `skill_listing`, `agent_listing_delta`, `environment` など）
  - `system`（`subtype: stop_hook_summary`）
  - そのほか `queue-operation`, `last-prompt`, `tools-used`, `api-request*`, `cost-state`, `atis-latch`, `data-flow-records`, `session-owner`, `derived-from`
- 1つの assistant メッセージは、content ブロックごとに別のレコードになります（同じ `message.id` で、`apiBlockIndex` が違う）。
- `testdata/` では、`api-request*` と、ユーザーのグローバル設定を丸ごと含む添付（`prompt_snapshot`, `session_context`, `instructions`, `credential_org`, `mcp_instructions_delta`, `deferred_tools_delta`, `remote_session_change`）を除いています。`api-request*` は量が多く、パースにも使いません。

## 5. フェーズ1以降への影響（データモデルの調整案）

- `turns.id` には `prompt_id` を使います。`turns` に `origin`（human / system）を持たせ、hook から推測した値を、トランスクリプトの `turnOrigin` で上書きします。
- `spans.agent_id` はそのまま使います。エージェントの span の `parent_id` は、Agent ツールの span（`tool_use_id`）にします。この対応は `PostToolUse.tool_response.agentId` か `meta.json.toolUseId` で決め、決まるまでは仮置きにします。
- skill の span は2通りで作ります。
  - Skill ツールの `PreToolUse`（`trigger = model`）
  - `UserPromptExpansion`（`trigger = slash`）
- `agent_type == ""` の `SubagentStop` は、内部エージェントとして表示から外します（raw_events には残します）。
- `raw_events.received_at` は hv が付けます。hook には時刻がないためです。
- 重複を取り除くキーは、ツールが `tool_use_id`、エージェントが `agent_id`、ターンが `prompt_id` です。

## 6. 不明なこと

- **プラグイン由来の skill**：トランスクリプトの `<command-name>` では `/pstack:poteto-mode` の形でした（フェーズ2で過去のトランスクリプトから確認）。トランスクリプトの Skill の `input.skill` も `anthropic-skills:pptx` や `pm-marketing-growth:product-name` の形でした（フェーズ3）。hook の `command_name` と `tool_input.skill` での形は**未確認**です。カバレッジは `<plugin>:<name>` と `<name>` のどちらでも突き合わせます（docs/api.md）。
- **同期実行のサブエージェントを並列に起動した場合**：`SubagentStart` の順番が Agent の `PreToolUse` の順番どおりかは**不明**です（今回の並列はバックグラウンドで動いた）。
- **PostToolUseFailure、StopFailure、Interrupt、PreCompact / PostCompact、PermissionDenied** の実際のペイロードは**未観測**です（公式の仕様のみ）。
- **エージェントチーム**（TaskCreated / TeammateIdle）は、今回の対象外として**未観測**です。
- **サブエージェントの中で読み込んだ skill の影響範囲**：サブエージェントのトランスクリプトに `attributionSkill` が付かないため、skill のあとのツール呼び出しを skill に結びつける方法は**不明**です。
- **`/skill-name` を、ほかのテキストの途中に書いた場合**：公式によると、Claude に呼んでよいと伝えるだけで直接は実行されません。そのときに Skill ツールが呼ばれるかは**未確認**です。

## 7. ハーネスの定義（フェーズ3で確認）

このマシンの `~/.claude` と `~/hv-lab` で確かめた形です。`internal/inventory` はこれだけを読みます。

| 場所 | 中身 | 名前 |
| --- | --- | --- |
| `<project>/.claude/agents/**/*.md`, `~/.claude/agents/**/*.md` | agent。frontmatter の `name`, `description` | frontmatter の `name`。無いファイルは agent ではない |
| `.claude/skills/<dir>/SKILL.md` | skill。frontmatter の `name`, `description`, `disable-model-invocation`（既定 false）, `user-invocable`（既定 true） | `name`、無ければ `<dir>` |
| `.claude/commands/*.md` | 旧形式のコマンド | ファイル名 |
| `CLAUDE.md`, `.claude/CLAUDE.md`, `~/.claude/CLAUDE.md`, `.claude/rules/**/*.md`, `~/.claude/rules/**/*.md` | 指示 | — |
| `.claude/settings.json`, `.claude/settings.local.json`（ユーザー側も同じ） | `hooks` だけを使う | — |
| `~/.claude/skills/synced/<bucket>/<name>/SKILL.md` | claude.ai から同期された skill | `anthropic-skills:<name>` |
| `~/.claude/plugins/installed_plugins.json` | `{"version", "plugins": {"<name>@<marketplace>": [{"installPath", "version", "scope", "projectPath"}]}}` | — |
| `enabledPlugins`（settings.json のユーザー → プロジェクト、後のものが勝つ） | 有効なプラグイン | — |
| `<installPath>/.claude-plugin/plugin.json` | `name`, `version`, `description`（無いプラグインもある。`swift-lsp` など） | プラグイン名。無ければキーの `@` の前 |
| `<installPath>/skills/<dir>/SKILL.md`, `agents/*.md`, `commands/*.md`, `hooks/hooks.json`（`{"hooks": {...}}`） | プラグインの中身 | `<plugin>:<name>`（例 `pstack:poteto-mode`, `stripe:Company Researcher`）。agents のサブフォルダは名前に入る（`<plugin>:<sub>:<name>`。このマシンには例がなく未確認） |

`~/.claude` にはほかに `projects/`, `cache/`, `plugins/cache/` などがありますが、定義ではないので読みません。`installPath` が無いプラグインは飛ばします。

**トランスクリプトの一覧の添付**（`type: "attachment"`）。Claude に見えていたものが分かります。`hv import` は、この2種類だけを名前の部分に削って `transcript.attachment` として保存します（説明文 `content` / `addedLines` と `rendered` は捨てる。ディスクのトランスクリプトには残る）。

- `skill_listing`：`names`（skill と command の名前の配列）, `skillCount`, `isInitial`, `content`（`- <name>: <description>` の行）, `digests`。`isInitial: false` のものは途中で増えた分。`disable-model-invocation: true` の skill は載りません（`~/hv-lab` の `count-files`、pstack の slash 専用 skill）。Claude Code 組み込みの skill（`update-config`, `simplify`, `init`, `claude-in-chrome` など）は `:` なしで載ります。
- `agent_listing_delta`：`addedTypes`, `removedTypes`, `isInitial`, `addedLines`, 2.1.3xx からは `builtInTypes`（`claude`, `Explore`, `general-purpose`, `Plan`, `statusline-setup`, `web-fetch`, `claude-code-guide`）と `builtInPluginTypes`。2.1.163 には `builtInTypes` がありませんでした。
- サブエージェントのトランスクリプトにも付きます（`isSidechain: true`, `agentId` あり）。

2026-12-12 の `~/hv-lab` のセッションでは、`skill_listing.names` と hv のインベントリの差は「組み込み skill（一覧にだけある）」と「slash 専用 skill（インベントリにだけある）」だけでした。agent も、一覧から `builtInTypes` を除くとインベントリと一致しました。
