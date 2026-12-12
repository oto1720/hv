# hv HTTP API（フェーズ3）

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
