# hv HTTP API（フェーズ2）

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
