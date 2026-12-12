# SPEC：hv（Harness Visualizer）

## 1. 目的

Claude Code で実装作業をしているときに、次の3つを Web で見られるようにする。

1. どのエージェント（メインとサブエージェント）が、どんな親子関係で動いたか
2. どの skill が、どう呼ばれたか（`/skill-name` で呼んだのか、Claude が自分の判断で呼んだのか）
3. それが**設計した通りだったか**（期待値ファイルとの突き合わせ）

既存ツールの多くは 1 と 2 だけなので、3 の「宣言と実績の突き合わせ」をこのツールの売りにする。

## 2. 絶対に守る制約

- **Claude Code の邪魔をしない（fail-open）**
  - `hv hook` は何があっても exit code 0 で終わる
  - **標準出力には何も出さない**（`UserPromptSubmit` や `SessionStart` の stdout は Claude のコンテキストに注入されるため）。ログは stderr かファイルに出す
  - 1回の実行は 200ms 以内を目標にし、サーバーへの送信は 500ms でタイムアウトする
  - サーバーに届かなかったイベントは `~/.hv/spool/*.jsonl` に追記し、サーバーが起動したときに取り込む
- **ローカル完結**：サーバーは `127.0.0.1` だけで待ち受ける。外部にデータを送らない
- **プライバシー**：`--redact` オプションで、プロンプト本文とツールの入出力本文を保存しないモードを用意する
- **生データを捨てない**：受け取った JSON はそのまま `raw_events` に保存しておく。あとでパーサを直したときに再解析できるようにするため

## 3. 技術スタック

- バックエンド：Go 1.22 以上、Echo、SQLite（cgo を避けるため `modernc.org/sqlite`）
- リアルタイム配信：SSE（Server-Sent Events）
- フロントエンド：Vite + React + TypeScript。木の表示には React Flow を使う。ビルドしたものを `embed` で Go のバイナリに同梱する
- 配布：単一バイナリ `hv` と、hooks の設定を同梱した Claude Code プラグイン
- UI の言語は日本語

## 4. ディレクトリ構成

```
cmd/hv/main.go        サブコマンド: serve / hook / import / index / eval / dump
internal/model/       Session, Turn, Span, Event, HarnessVersion, Verdict
internal/ingest/      hook 受信、spool の取り込み、トランスクリプト JSONL の取り込み
internal/store/       SQLite のスキーマ、マイグレーション、クエリ
internal/inventory/   .claude/ 配下の定義の読み込み、ハーネスのハッシュ計算
internal/expect/      expect.yaml のパーサと判定エンジン
internal/server/      Echo の REST API、SSE
web/                  フロントエンド（ビルドすると web/dist に出力）
plugin/               .claude-plugin/plugin.json、hooks/hooks.json
testdata/             フェーズ0で集めた本物のペイロードとトランスクリプト
docs/                 SPEC.md、payloads.md（フェーズ0で作る）
```

## 5. データモデル（フェーズ0の結果を見て調整してよい）

- `raw_events`：id, received_at, source（hook / transcript）, event_name, session_id, payload_json
- `sessions`：id, cwd, started_at, ended_at, harness_version_id
- `turns`：id, session_id, index, prompt（redact 時は NULL）, started_at, ended_at
- `spans`：id, parent_id, session_id, turn_id, kind（agent / skill / tool）, name, agent_id, trigger（slash / model / null）, started_at, ended_at, status, attrs_json
- `harness_versions`：id, hash, git_commit, captured_at, inventory_json
- `verdicts`：id, turn_id, rule_name, result（pass / fail / unknown）, evidence_span_ids, message

同じ出来事が hook とトランスクリプトの両方から届くことがある。tool_use_id などのキーで重複を取り除くこと。

---

## フェーズ0：調査（コードはダンプ用のものだけ）

**目的**：実際にどんなデータが取れるのかを確かめ、推測で実装しないための根拠を作る。

1. 公式ドキュメント（https://code.claude.com/docs/en/hooks と、サブエージェント・skills・モニタリングのページ）を読み、hook イベントの一覧とペイロードの仕様をまとめる
2. stdin の内容をそのまま `~/.hv/raw/<event>-<timestamp>.json` に保存するだけの `hv dump` を作る
3. 全 hook イベントに `hv dump` を登録したテスト用プロジェクトで、次の3つを実際に動かす
   - サブエージェントを使うタスク
   - Claude が自分の判断で skill を使うタスク
   - `/skill-name` で skill を呼ぶタスク
4. `~/.claude/projects/` のトランスクリプト JSONL と、サブエージェントのトランスクリプトの構造を調べる
5. 結果を `docs/payloads.md` にまとめる。少なくとも次の問いに答えること
   - サブエージェントの開始と終了はどの hook で、どのフィールドで識別できるか
   - サブエージェントの中で起きたツール呼び出しに、どのエージェントのものかを示す ID が付くか
   - skill を呼んだことは hook で取れるか（ツール名と、入力のどこに skill 名が入るか）
   - `/skill-name` で呼んだ場合と、Claude が自分の判断で呼んだ場合を見分ける方法
   - トランスクリプトにしかない情報は何か
6. 集めたデータを個人情報を消してから `testdata/` に保存する

**完了条件**：`docs/payloads.md` に上の問いへの答えが根拠付きで書かれている。分からなかったことは「不明」と書かれている。→ **止まって報告**

## フェーズ1：収集・保存・ライブ表示

1. `hv serve`：Echo サーバーを起動し、`POST /api/events` と `GET /api/stream`（SSE）を用意する
2. `hv hook`：stdin を読み、セクション2の制約を守ってサーバーに送る
3. 受け取ったイベントから sessions / turns / spans を組み立てて保存する
4. フロント：セッション一覧と、選んだセッションのライブ表示画面。エージェントの親子関係を木またはスイムレーンで表示し、各ノードの下にツール呼び出しと skill を時系列で並べる
5. テスト：`testdata/` のペイロードを流して期待どおりの span 木ができるかを確かめる単体テスト。サーバーを止めた状態で `hv hook` を実行しても exit 0、stdout が空、spool に書かれることを確かめるテスト

**完了条件**：実際の Claude Code セッションを動かしながら、ブラウザでエージェントと skill がリアルタイムに増えていく様子が見える。→ **止まって報告**

## フェーズ2：トランスクリプトの取り込み

1. `hv import [path]`：トランスクリプト JSONL（サブエージェントの分も含む）を読んで取り込む
2. hook では取れず、トランスクリプトにしかない情報（フェーズ0で特定したもの）で span を補う
3. 重複を取り除き、hook 由来とトランスクリプト由来を統合する
4. `hv serve` は起動時に spool と、まだ取り込んでいないトランスクリプトを取り込む

**完了条件**：hook を入れる前の過去のセッションも、木の形で見られる。→ **止まって報告**

## フェーズ3：インベントリとカバレッジ

1. `hv index`：プロジェクトとユーザーの `.claude/` 配下（agents、skills、CLAUDE.md、settings の hooks、プラグイン由来の skill）を読み、インベントリを作る
2. `.claude/` の内容のハッシュと git のコミットを、ハーネスのバージョンとして記録する。`SessionStart` のたびに確認し、セッションに紐づける
3. カバレッジ画面
   - 定義されている agent / skill ごとの呼び出し回数（skill は slash と Claude の判断を分けて表示）
   - 期間中に一度も呼ばれていないもの
   - 定義にないのに呼ばれたもの

**完了条件**：自分のハーネスで「一度も呼ばれていない skill」が一覧で分かる。→ **止まって報告**

## フェーズ4：期待値ファイルと判定（このツールの肝）

1. プロジェクトの `.claude/hv.expect.yaml` を読み込む。書き方の例：

```yaml
rules:
  - name: 実装前に計画を立てる
    when: { prompt_matches: "実装|作って" }
    expect:
      order: [agent:planner, agent:implementer]

  - name: Kotlinを編集したら規約skillを先に読む
    when: { tool: Edit, path: "**/*.kt" }
    expect:
      before: skill:kotlin-style

  - name: 終了前にレビューする
    expect:
      before_stop: agent:reviewer

  - name: mainに直接pushしない
    expect:
      forbid: { tool: Bash, command_matches: "git push.*main" }

  - name: release-checkを使ったらテストを実行する
    when: { skill: release-check }
    expect:
      after: { tool: Bash, command_matches: "test" }
```

2. ルールの意味（スコープは1ターン）
   - `when`：ルールを評価するかどうかの条件。省略したら全ターンが対象
   - `invoked`：指定したものがターン内で呼ばれた
   - `order`：指定した順番で呼ばれた
   - `before` / `after`：`when` に当てはまったイベントの前後に、指定したものがある
   - `before_stop`：ターンが終わる前に、指定したものがある
   - `forbid`：当てはまるイベントが1つもない
3. 判定結果は pass / fail / unknown の3つ。データが足りず判定できないときは、無理に決めず unknown にする。結果には根拠となる span の ID を必ず付ける
4. `hv eval`：CLI からも判定できるようにする（終了コードで fail を返す。CI で使えるように）
5. 判定画面：ターンごとのチェックリスト。fail は赤で表示し、クリックするとライブ表示画面の該当 span に移動する
6. YAML の書き間違いは、行番号付きの分かりやすいエラーにする
7. テスト：ルールの種類ごとに、pass / fail / unknown になるケースの表形式テスト

**完了条件**：サンプルの expect.yaml で、わざと違反させたセッションが fail として表示され、根拠の span に移動できる。→ **止まって報告**

## フェーズ5：バージョン差分

1. ハーネスのバージョンを2つ選ぶと、それぞれのバージョンでの次の数字を並べて比べられる画面
   - agent / skill ごとの呼び出し率
   - ルールごとの pass 率
   - 1ターンあたりのツール呼び出し数
2. 変わった `.claude/` のファイルの一覧（どのファイルを変えたら動きがどう変わったか）

**完了条件**：skill の description を書き換える前と後で、呼び出し率の違いが見える。→ **止まって報告**

## フェーズ6：配布

1. `plugin/` に、hooks の設定を同梱した Claude Code プラグインを作る（形式は公式ドキュメントに従う）
2. GoReleaser などで macOS / Linux / Windows 向けのバイナリをビルドする
3. 日本語の README：インストール方法、expect.yaml の書き方、見え方のスクリーンショット、制約（skill の中の手順そのものは見えず、観測できる行動として書く必要があること）

**完了条件**：別のマシンで README のとおりにインストールでき、すぐに動く。

---

## やらないこと（スコープ外）

- クラウドへの送信、チームでの共有
- 設計どおりかを LLM に判定させる機能（将来の拡張として、設計だけ考えておく）
- skill に観測用のマーカーを出させる方法（観測のためにハーネスの挙動を変えてしまうため）
