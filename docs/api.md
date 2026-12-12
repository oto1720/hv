# hv HTTP API（フェーズ5）

サーバーは `127.0.0.1:7878`（`HV_ADDR` で変更）だけで待ち受ける。型は `internal/model` の JSON タグに従う。

## POST /api/events

本文は `model.Envelope`。

```json
{"received_at": "2026-12-12T10:27:01.123456789+09:00", "source": "hook", "payload": { ...hook の stdin そのまま... }}
```

- 200 `{"ok": true, "duplicate": false}`。同じ envelope の再送は `duplicate: true` で、何も変えない。
- 400：JSON として読めない、`payload.hook_event_name` か `payload.session_id` が無い、`source` が `hook` 以外。

## POST /api/import

`hv import` がサーバー起動中に使う。取り込みをサーバーの中で行い、書き込む人を1人に保つ。

```json
{"path": "/Users/me/.claude/projects", "redact": false}
```

- `path` は絶対パス。`.jsonl` ファイル（main ならその `subagents/` も）、プロジェクトのディレクトリ、プロジェクトを並べたディレクトリのどれか。
- 200 `{"files": 153, "records": 28030, "sessions": 77}`。`records` は新しく保存したレコード数、`sessions` は作り直したセッション数。もう一度呼ぶと `records: 0`。
- 400：本文が読めない、`path` が絶対パスでない、存在しない。

## POST /api/index

`hv index [dir]` がサーバー起動中に使う。プロジェクトのハーネスを読み、バージョンとして記録する。

```json
{"cwd": "/Users/me/proj"}
```

- 200 `HarnessVersion`（`internal/model`）：`{"id", "cwd", "hash", "git_commit", "captured_at", "last_seen_at", "inventory": Inventory}`。
- 同じ内容でもう一度呼ぶと同じ `id` が返り、`last_seen_at` だけが進む。
- 400：本文が読めない、`cwd` が絶対パスでない、ディレクトリが無い。

### ハーネスのバージョン

- `Inventory` は `{"project", "user_root", "hash", "git_commit", "definitions": [Definition...]}`。`Definition` は `{"kind", "scope", "name", "plugin", "version", "path", "description", "model_invocable", "user_invocable", "hash"}`。
  - `kind`：`agent` / `skill` / `command`（`.claude/commands/*.md`）/ `claude_md` / `rule` / `hooks` / `plugin`。
  - `scope`：`project` / `user`（`~/.claude`、`HV_CLAUDE_HOME` で変更）/ `plugin`。
  - `name` は span に出る名前。プラグインのものは `<plugin>:<name>`、`~/.claude/skills/synced/` の skill は `anthropic-skills:<name>`。
  - `path` はスコープの根からの相対パス（プロジェクト、Claude のホーム、プラグインのインストール先）。
- `hash` に入るのは、プロジェクトとユーザーの agents / skills / commands / rules / CLAUDE.md の中身、settings の `hooks` だけ（正規化した JSON）、有効なプラグインの `name@version`。permissions などほかの設定は入らない。プラグインの中のファイルは version を通してだけ効く。
- バージョンは `(cwd, hash)` で1行。同じ内容のまま commit が進んでも新しいバージョンにはしない（フェーズ5で比べたいのはハーネスの違いのため）。`git_commit` は最初に記録したときの commit、`last_seen_at` は最後に見た時刻。cwd ごとの「最新」は `last_seen_at` がいちばん新しいもの。
- `hv serve` は `SessionStart` を受け取るたびに、その `cwd` のハーネスをバックグラウンドで読んで記録し、セッションに紐づける（`session.harness_version_id`。セッションの delta で届く）。紐づけは `source: "hv"`, `event_name: "hv.harness_version"` の raw event として残るので、作り直しても消えない。spool から取り込んだ `SessionStart` は紐づけない（そのときのファイルの状態が分からないため）。

## GET /api/projects

セッションか記録済みのバージョンがある cwd の一覧。最近使った順。

```json
[{"cwd": "/Users/me/proj", "sessions": 11, "last_session_at": "...", "version": VersionRef|null}]
```

`VersionRef` は `{"id", "hash", "git_commit", "captured_at", "last_seen_at"}`。

## GET /api/coverage?cwd=<絶対パス>&since=<RFC3339>

cwd のハーネスの、定義ごとの呼び出し回数。`since` を省くと全期間。

```json
{"cwd": "...", "since": null, "sessions": 11,
 "version": VersionRef|null, "scanned_now": false, "inventory_error": "...", "hash": "...", "git_commit": "...",
 "items": [{...Definition, "counts": {"total": 5, "slash": 1, "model": 4}, "last_invoked_at": "..."|null}],
 "never_invoked": [item...],
 "undefined_invoked": [{"kind": "skill", "name": "old-poet", "count": 1, "sessions": 1, "last_invoked_at": "..."}],
 "builtin_invoked": [{"kind": "agent", "name": "general-purpose", ...}]}
```

- 定義は cwd の最新のバージョンのもの。記録が無ければその場で読み（`scanned_now: true`、記録はしない）、読めなければ `inventory_error` を付けて定義なしで数える。
- 数えるのは `cwd` が完全に一致するセッション（サブディレクトリは含めない。インベントリはその cwd で読んだものなので、別のディレクトリのセッションは別の定義を見ていた可能性がある）の span のうち、`started_at >= since` のもの。hook 由来とトランスクリプト由来は span の段階で統合済み。`sessions` は期間中に動いていたセッションの数。
- `items` は agent / skill / command だけ。agent の span は agent 定義と、skill の span は skill と command の定義と、名前で突き合わせる。agent には呼ばれ方がないので `total` だけが増える。command の slash は skill と同じく `slash` に数える。
- 名前の正規化：プラグインのものは `<plugin>:<name>` で定義されている。span の名前がこれと一致するか、`<name>` だけで、それを定義しているプラグインが1つで、プラグイン以外に同じ名前の定義が無いときに一致とする。skill と command に同じ名前があれば両方に数える。
- `builtin_invoked`：定義にないが Claude Code のものと分かる名前。agent は `agent_listing_delta.builtInTypes` にあるか meta.json の `isBuiltIn`。skill には目印がないため、トランスクリプトの `skill_listing` に `:` なしで出ていて、今も過去のバージョンにも定義が無いものを組み込みとする（推測）。それ以外は `undefined_invoked`。
- 400：`cwd` が絶対パスでない、`since` が RFC 3339 でない。

## GET /api/versions?cwd=<絶対パス>

cwd の記録済みのバージョン。`last_seen_at` が新しい順。

```json
[{"id": 7, "hash": "...", "git_commit": "...", "captured_at": "...", "last_seen_at": "...", "sessions": 5, "turns": 5}]
```

- `sessions` はそのバージョンに紐づいたセッション（`session.harness_version_id`）の数、`turns` はそのターンの合計。
- 400：`cwd` が絶対パスでない。

## GET /api/compare?cwd=<絶対パス>&a=<id>&b=<id>

同じ cwd の2つのバージョンを比べる。数えるのは、それぞれのバージョンに紐づいたセッションだけ。統計的な検定はしない。

```json
{"cwd": "...",
 "a": {...VersionRef, "sessions": 5, "turns": 5, "tool_calls": 12, "tools_per_turn_mean": 2.4, "tools_per_turn_median": 2},
 "b": {...},
 "rules_path": "/Users/me/proj/.claude/hv.expect.yaml", "rules_found": true, "rule_errors": [],
 "files": [{"change": "changed", "kind": "skill", "scope": "project", "path": ".claude/skills/haiku-poet/SKILL.md", "name": "haiku-poet",
            "hash_a": "...", "hash_b": "...", "description_a": "...", "description_b": "..."}],
 "invocations": [{"kind": "skill", "name": "haiku-poet", "scope": "project", "description": "...",
                  "a": {"presence": "defined", "count": 5, "turns": 5, "slash_turns": 0, "model_turns": 5, "rate": 1, "slash_rate": 0, "model_rate": 1},
                  "b": {...}}],
 "rules": [{"rule": "詩はskillで", "a": {"pass": 5, "fail": 0, "unknown": 0, "pass_rate": 1}, "b": {...}}]}
```

- `files`：両方のインベントリの定義を `(scope, plugin, path, kind)` で突き合わせ、`hash` が違えば `changed`、片方にしか無ければ `added` / `removed`。本文は保存していないので、行の差分は出せない。変わったのが分かるのは `hash`、`description`、プラグインの `version` だけ。並びは scope、plugin、path の順。
- `invocations`：両方のインベントリの agent / skill / command と、定義にないのに呼ばれた名前を1行ずつ。名前の突き合わせと組み込みの見分け方はカバレッジと同じ。行は `(kind, name)` で、定義にない名前の `kind` は span の種類（`agent` / `skill`）。片方で定義されていて、もう片方で定義なしに呼ばれた名前も1行になる。
  - `presence`：`defined`（そのバージョンが定義している）/ `builtin` / `undefined`（定義になく呼ばれた）/ `absent`（定義になく呼ばれてもいない）。
  - `turns` は1回以上呼んだターンの数、`count` は呼び出しの数。`rate` は `turns / そのバージョンのターン数`。`slash_turns` / `model_turns` は呼ばれ方ごと（同じターンに両方あれば両方に数える）。ターンが0のバージョンでは率は `null`。
  - 並びは agent、skill、command の順、その中は名前順。
- `rules`：**いまの** `hv.expect.yaml` で両方のセッションを判定する（GET /api/sessions/:id/verdicts と同じ判定）。`pass_rate` は `pass / (pass + fail)` で、`unknown` は含めない。どちらも0なら `null`。ファイルが無ければ `rules_found: false`、書き間違いなら `rule_errors` に行番号付きで入り、どちらも `rules: []`。
- `tools_per_turn_*`：そのバージョンのターンごとの `kind: tool` の span の数（サブエージェントの中も含む）の平均と中央値。ターンが0なら `null`。
- ターンは `origin` を問わずすべて数える。セッションはあってもターンが0なら、`sessions` にだけ数える。
- 400：`cwd` が絶対パスでない、`a` か `b` が整数でない。404：バージョンが無い、または別の cwd のもの。

## GET /api/sessions

新しい順。

```json
[{"id": "...", "cwd": "...", "started_at": "...", "ended_at": null,
  "turn_count": 2, "span_count": 14, "last_event_at": "...", "has_hooks": true}]
```

`has_hooks: false` は、トランスクリプトだけから分かったセッション（hook を入れる前の記録）。

## GET /api/sessions/:id

```json
{"session": Session, "turns": [Turn...], "spans": [Span...]}
```

turns は index 順、spans は started_at 順。404：セッションが無い。

## GET /api/sessions/:id/verdicts

セッションを `<session の cwd>/.claude/hv.expect.yaml` で判定した結果。ファイルはリクエストのたびに読み直す。判定は保存しない（毎回計算する）。

```json
{"rules_path": "/Users/me/proj/.claude/hv.expect.yaml", "rules_found": true, "rule_count": 5,
 "errors": [{"line": 12, "message": "..."}],
 "verdicts": [{"turn_id": "...", "rule": "mainに直接pushしない", "result": "fail",
               "evidence_span_ids": ["toolu_..."], "message": "禁止されている Bash(git push origin main) があります"}]}
```

- ファイルが無い：`rules_found: false`、`verdicts: []`。セッションの cwd が分からないときは `rules_path: ""`。
- 書き間違い：HTTP 200 のまま `errors` に行番号付きで全部入り、`verdicts: []`。読めないとき（権限など）は `line: 0`。
- `verdicts` はターンの index 順、その中はファイルのルール順。`when` が当てはまらないターンには、そのルールの判定を出さない。
- `evidence_span_ids` は必ず配列。違反した span、またはルールを満たした span。「呼ばれていない」ことが根拠のときは空。
- 404：セッションが無い。

`hv eval [--rules path] [--strict] [session-id... | transcript.jsonl...]` は同じ判定を CLI で行う。セッション ID は `hv serve` が動いていればそこから、なければデータベースから読む。`.jsonl` はデータベースを使わずにメモリ上で組み立てる。引数なしは、今のディレクトリが cwd のいちばん新しいセッション。終了コードは、違反があれば 1、ルールファイルや引数の誤り・読み込みの失敗は 2、それ以外は 0（`--strict` では不明も 1）。

### hv.expect.yaml

```yaml
rules:
  - name: Kotlinを編集したら規約skillを先に読む   # 必須。重複は不可
    when: { tool: Edit, path: "**/*.kt" }          # 省略すると全ターン
    expect:
      before: skill:kotlin-style                   # 種類は1つだけ
```

- 対象の書き方：文字列 `agent:名前` / `skill:名前` / `tool:名前`、または `{tool: Bash, command_matches: "正規表現", path: "glob"}`、`{skill: x, trigger: slash|model}`、`{agent: x}`。`tool` を省いて `command_matches` / `path` だけを書くと「その入力を持つどのツールでも」。
- `when` のキーはすべて AND。`prompt_matches` はターンを開いたプロンプトに対する正規表現（Go の RE2）。`tool` / `skill` / `agent`（と `path` / `command_matches` / `trigger`）は、ターンのどれかの span に当てはまること。`before` / `after` には `when` の span 条件が必須で、当てはまった span ひとつひとつが基準になる。
- 名前の突き合わせ：agent は `agent_type`、skill は名前。プラグインのものは `<plugin>:<name>` と `<name>` のどちらで書いても一致する（インベントリを使わないので、`<name>` はどのプラグインのものにも一致する）。`path` は `file_path` を、cwd の下ならそこからの相対パスに、外なら絶対パスのまま照合する（どちらも区切りは `/`。Windows の `\` は `/` にしてから比べる）。glob の `*` と `?` は `/` をまたがず、`**` はまたぐ（`**/` は 0 階層にも一致）。
- 範囲は1ターン（人のプロンプトと、そのあとに届くバックグラウンドの報告まで）。サブエージェントの中の span も含む。順番は span の `started_at`、同じなら id 順。

| 種類 | 値 | 合格 | 違反 | 不明 |
| --- | --- | --- | --- | --- |
| `invoked` | 1つかリスト | すべてある | ターンが終わってどれかが無い | ターンが続いていて、まだ無い |
| `order` | リスト | その順に部分列として現れる | ターンが終わって順に並ばない | ターンが続いていて、まだ揃わない |
| `before` | 1つかリスト | 基準のすべてについて、その前にすべてある | 前に無い基準がある（ターン中でもすぐ決まる） | — |
| `after` | 1つかリスト | 基準のすべてについて、そのあとにすべてある | ターンが終わって、あとに無い基準がある | ターンが続いていて、まだ無い |
| `before_stop` | 1つかリスト | ターンが終わる前（最後の Stop より前に始まった span）にすべてある | ターンが終わってどれかが無い | ターンが続いていて、まだ無い |
| `forbid` | 1つかリスト | ターンが終わって1つも無い | どれかがある（すぐ決まる） | ターンが続いていて、まだ無い |

- 「ターンが終わった」は、セッションが終わったか、ターンの最後の Stop が届いていて、ターンの中のサブエージェントがすべてその Stop より前に終わっていること。あとで終わったバックグラウンドのサブエージェントは報告のプロンプトでターンを開き直すので、それまでは終わっていない扱い。
- 判定に必要なデータが無いときも不明：redact でプロンプトが無いときの `prompt_matches`、`command_matches` / `path` で名前を指定したツールに `command` / `file_path` が記録されていないとき。

## GET /api/stream?session=<id>

SSE。`session` を省くと全セッションを流す。1つのイベントを処理するたびに、変わったものだけを1メッセージで送る。

```
event: delta
data: {"session_id": "...", "session": Session|null, "turns": [Turn...], "spans": [Span...], "reset": true}
```

- 同じ ID の Turn / Span は丸ごと置き換える（upsert）。
- `reset: true` の delta はセッション全体を持つ。クライアントはそのセッションの Turn / Span を、この delta の中身だけに置き換える（含まれないものは消す）。トランスクリプトを取り込んでセッションを作り直したときに送る。
- 接続直後はスナップショットを送らない。クライアントは先に GET /api/sessions/:id を読み、そのあと delta を当てる。
- 15 秒ごとに `: ping` コメントを送る。

## 静的ファイル

`/` 以下は `web/dist` を返す。未知のパスは `index.html`（SPA）。dist が空なら 200 で「フロントがビルドされていません（make web）」を返す。
