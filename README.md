# hv（Harness Visualizer）

hv は、Claude Code が実際に何をしたかをブラウザで見せるツールです。見られるものは次の3つです。

1. どのエージェントが動いたか。メインとサブエージェントの親子関係を木で表示します。
2. どの skill が、どう呼ばれたか。`/skill-name` で人が呼んだのか、Claude が自分の判断で呼んだのかを分けて表示します。
3. 動きが設計どおりだったか。`.claude/hv.expect.yaml` に書いたルールと実際の動きを突き合わせ、合格、違反、不明で判定します。

データは自分のマシンの中だけで扱います。サーバーは `127.0.0.1` だけで待ち受け、外には何も送りません。

![セッションの木](docs/images/tree.jpg)

## インストール

hv は2つの部品でできています。

- `hv` コマンド。イベントを受け取って保存し、画面を出します。
- Claude Code プラグイン。Claude Code の hook イベントをすべて `hv hook` に渡します。

### 1. `hv` コマンドを入れる

[Releases](https://github.com/oto1720/hv/releases) から、使っている OS と CPU のアーカイブをダウンロードします。

| OS | CPU | ファイル |
| --- | --- | --- |
| macOS | Apple シリコン | `hv_<版>_darwin_arm64.tar.gz` |
| macOS | Intel | `hv_<版>_darwin_amd64.tar.gz` |
| Linux | x86-64 | `hv_<版>_linux_amd64.tar.gz` |
| Linux | ARM64 | `hv_<版>_linux_arm64.tar.gz` |
| Windows | x86-64 | `hv_<版>_windows_amd64.zip` |
| Windows | ARM64 | `hv_<版>_windows_arm64.zip` |

展開した `hv`（Windows では `hv.exe`）を、`PATH` の通ったディレクトリに置きます。macOS と Linux の例です。

```sh
VERSION=0.1.1
OS=darwin    # Linux なら linux
ARCH=arm64   # Intel や x86-64 なら amd64
curl -fsSL -o hv.tar.gz "https://github.com/oto1720/hv/releases/download/v${VERSION}/hv_${VERSION}_${OS}_${ARCH}.tar.gz"
tar xzf hv.tar.gz hv
mkdir -p ~/.local/bin
mv hv ~/.local/bin/
hv version
```

`hv version` が `hv 0.1.1` と表示すれば完了です。`command not found` と出たら、`~/.local/bin` を `PATH` に足してください。

macOS でブラウザからダウンロードした場合は、Gatekeeper が実行を止めます。署名をしていないためです。次のコマンドで止めないようにできます。

```sh
xattr -d com.apple.quarantine ~/.local/bin/hv
```

Windows では `hv.exe` を好きなフォルダに置き、そのフォルダをユーザー環境変数の `Path` に足します。

アーカイブの中身が正しいかは、同じリリースの `checksums.txt` で確かめられます（`shasum -a 256 -c checksums.txt --ignore-missing`）。

`go install github.com/oto1720/hv/cmd/hv@latest` でも入りますが、この方法では画面が入りません。画面はビルド時に `web/dist` から埋め込むためです。画面が必要なら、リリースのバイナリを使うか、リポジトリを clone して `make build` を実行してください（Go と Node.js が必要です）。

### 2. プラグインを入れる

Claude Code の中で次の2行を実行します。

```text
/plugin marketplace add oto1720/hv
/plugin install hv@hv
```

シェルからなら次のとおりです。

```sh
claude plugin marketplace add oto1720/hv
claude plugin install hv@hv
```

プラグインは、`WorktreeCreate` を除くすべての hook イベントで `hv hook` を実行します。`WorktreeCreate` を除くのは、この hook を登録すると Claude Code 自身の worktree 作成が置き換わるためです。

入れたあとに始めたセッションから記録されます。`hv` が `PATH` に無いと、Claude Code は hook のエラーを表示します。エラーは作業を止めません。表示が出たら、手順1をやり直してください。

## 使い方

### 画面を開く

```sh
hv serve
```

ブラウザで <http://127.0.0.1:7878> を開きます。`hv serve` は自分で起動してください。自動では起動しません。

`hv serve` が止まっている間のイベントは `~/.hv/spool/` にたまります。次に `hv serve` を起動したときに取り込みます。`hv hook` は何があっても終了コード 0 で終わり、標準出力には何も書きません。Claude Code の動きは変わりません。

起動時には、`~/.claude/projects/` にあるトランスクリプトのうち、まだ取り込んでいないものも取り込みます。

### セッションの木

左がセッションの一覧です。セッションを選ぶと、エージェントの木が出ます。セッションが動いている間は、イベントが届くたびに木が伸びます。

- 箱が1つのエージェントです。サブエージェントは、呼び出した `Agent` ツールから線でつながります。
- 箱の中に、skill とツール呼び出しが時刻順に並びます。
- skill の色が呼ばれ方を表します。緑の `skill · slash` は `/skill-name` で人が呼んだもの、紫の `skill · 自動（Claude判断）` は Claude が自分で呼んだものです。
- 赤い点は失敗したツール呼び出しです。
- 上のボタンで、ターンごとに絞り込めます。一覧の「履歴」は、hook ではなくトランスクリプトだけから組み立てたセッションです。

### 判定

![判定](docs/images/eval.jpg)

セッションの「判定」タブに、`.claude/hv.expect.yaml` のルールごとの結果をターンごとに並べます。違反は赤です。根拠の span をクリックすると、木の該当する場所に移動します。ルールファイルはリクエストのたびに読み直します。書き換えたら画面を開き直すだけで反映されます。

### カバレッジ

![カバレッジ](docs/images/coverage.jpg)

プロジェクトで定義している agent と skill が、それぞれ何回呼ばれたかを表示します。skill は slash と自動を分けて数えます。一度も呼ばれていない定義と、定義にないのに呼ばれた名前も一覧にします。期間（7日、30日、すべて）と、スコープ（プロジェクト、ユーザー、プラグイン）で絞り込めます。

### バージョン比較

![バージョン比較](docs/images/versions.jpg)

hv は、プロジェクトの `.claude/` の中身のハッシュを「ハーネスのバージョン」として記録します。2つのバージョンを選ぶと、次のものを並べて比べます。

- 変わったファイルと、変わった description
- agent と skill ごとの呼び出し率（呼ばれたターン数をターン数で割った値）
- ルールごとの pass 率
- 1ターンあたりのツール呼び出し数

skill の description を書き換えたら、呼び出し率がどう変わったかをここで確かめます。差の統計的な検定はしません。ターンが10未満のときは警告を出します。

## コマンド

| コマンド | すること |
| --- | --- |
| `hv serve [--addr host:port] [--redact]` | サーバーと画面を起動します |
| `hv hook [--redact]` | hook の入力を標準入力から読み、サーバーに送ります。プラグインが呼びます |
| `hv import [path] [--redact]` | トランスクリプトを取り込みます |
| `hv index [dir]` | プロジェクトのハーネスを読み、バージョンとして記録します |
| `hv eval [--rules path] [--strict] [session-id... \| transcript.jsonl...]` | ルールで判定し、結果を終了コードで返します |
| `hv version` | 版を表示します |

### hv import

```sh
hv import                                  # ~/.claude/projects をすべて
hv import ~/.claude/projects/-Users-me-proj  # 1つのプロジェクト
hv import ~/.claude/projects/-Users-me-proj/<session>.jsonl
```

プラグインを入れる前のセッションも、トランスクリプトから木にできます。同じものを何度取り込んでも重複しません。hook から届いた分とは、ツール呼び出しの ID などで突き合わせて1つにまとめます。`hv serve` が動いていれば、取り込みはサーバーの中で行います。

### hv index

```sh
hv index ~/proj
```

プロジェクトとユーザーの `.claude/` を読み、ハーネスのバージョンを記録します。読むものは agents、skills、commands、rules、CLAUDE.md、settings の hooks、有効なプラグインの名前と版です。`hv serve` は `SessionStart` を受け取るたびに同じことをして、セッションにバージョンを紐づけます。普段は手で実行しなくてかまいません。

### hv eval と CI

`hv eval` は画面の判定と同じ判定をコマンドラインで行います。

```sh
hv eval                   # 今のディレクトリで、いちばん新しいセッション
hv eval <session-id>
hv eval path/to/session.jsonl
```

終了コードは次のとおりです。

| 終了コード | 意味 |
| --- | --- |
| 0 | 違反なし。不明は合格として扱います |
| 1 | 違反あり。`--strict` を付けると不明も 1 にします |
| 2 | ルールファイルの書き間違い、引数の誤り、読み込みの失敗。何も判定していません |

`.jsonl` を渡すと、データベースも `hv serve` も使いません。CI ではこの形が使えます。

```sh
SID=$(uuidgen | tr 'A-Z' 'a-z')
claude -p "春の俳句を作って" --session-id "$SID"
hv eval "$(find ~/.claude/projects -name "$SID.jsonl")"
```

ルールファイルは、セッションの cwd の `.claude/hv.expect.yaml` を使います。別のファイルを使うときは `--rules` で指定します。

## hv.expect.yaml の書き方

プロジェクトの `.claude/hv.expect.yaml` にルールを書きます。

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

- `name` は必須です。同じ名前は2つ書けません。
- `when` はルールを評価する条件です。省くと、すべてのターンが対象です。
- `expect` には種類を1つだけ書きます。
- 範囲は1ターンです。1ターンは、人のプロンプトから、そのあとに届くバックグラウンドのサブエージェントの報告までです。サブエージェントの中の動きも含みます。
- 書き間違いは、行番号付きのエラーになります。

### 対象の書き方

| 書き方 | 当てはまるもの |
| --- | --- |
| `agent:名前` | その種類のエージェント（`agent_type`） |
| `skill:名前` | その名前の skill |
| `tool:名前` | その名前のツール呼び出し |
| `{tool: Bash, command_matches: "正規表現"}` | コマンドが正規表現に当てはまる Bash |
| `{tool: Edit, path: "glob"}` | `file_path` が glob に当てはまる Edit |
| `{skill: x, trigger: slash}` | `/x` で人が呼んだ skill。`trigger: model` は Claude が自分で呼んだもの |
| `{agent: x}` | `agent:x` と同じ |

- `tool` を省いて `command_matches` か `path` だけを書くと、その入力を持つどのツールにも当てはまります。
- 正規表現は Go の RE2 です。
- `path` は、cwd の下のファイルなら cwd からの相対パスで照合します。cwd の外なら絶対パスのままです。glob の `*` と `?` は `/` をまたぎません。`**` はまたぎます。`**/` は0階層にも当てはまります。
- プラグインの skill は `プラグイン名:名前` と `名前` のどちらで書いても当てはまります。

### when の書き方

`when` のキーはすべて AND です。

- `prompt_matches`：ターンを始めたプロンプトに対する正規表現です。
- `tool`、`skill`、`agent`（と `path`、`command_matches`、`trigger`）：ターンの中のどれかの span に当てはまることです。

`before` と `after` には、`when` に span の条件が必要です。当てはまった span の1つずつが基準になります。

### ルールの種類

| 種類 | 値 | 合格 | 違反 | 不明 |
| --- | --- | --- | --- | --- |
| `invoked` | 1つかリスト | すべてある | ターンが終わって、どれかが無い | ターンが続いていて、まだ無い |
| `order` | リスト | その順に現れる（間に別のものがあってよい） | ターンが終わって、その順に並ばない | ターンが続いていて、まだ揃わない |
| `before` | 1つかリスト | どの基準の前にも、すべてある | 前に無い基準がある。ターンの途中でもすぐ決まる | なし |
| `after` | 1つかリスト | どの基準のあとにも、すべてある | ターンが終わって、あとに無い基準がある | ターンが続いていて、まだ無い |
| `before_stop` | 1つかリスト | ターンの最後の Stop より前に、すべてある | ターンが終わって、どれかが無い | ターンが続いていて、まだ無い |
| `forbid` | 1つかリスト | ターンが終わって、1つも無い | どれかがある。すぐ決まる | ターンが続いていて、まだ無い |

順番は span の開始時刻で決めます。「ターンが終わった」は、セッションが終わったか、ターンの最後の Stop が届いていて、ターンの中のサブエージェントがすべてその Stop より前に終わっていることです。

判定に必要なデータが無いときも不明にします。たとえば `--redact` でプロンプトを保存していないときの `prompt_matches` です。データが足りないときに無理に合格や違反にはしません。

## 判定できること、できないこと

hv が判定できるのは、外から観測できる行動だけです。

skill の中に書いた手順そのものは見えません。hv に見えるのは、skill が呼ばれたことと、そのあとに起きたツール呼び出しやサブエージェントです。そのため、ルールは観測できる行動として書きます。

- 書けない例：「haiku-poet の手順どおりに 5-7-5 で書いた」
- 書ける例：「俳句を頼まれたら `skill:haiku-poet` を呼ぶ」「`skill:haiku-poet` を呼んだら、そのあとに `Write` がある」

ほかの制約は次のとおりです。

- ローカルだけで動きます。チームでの共有や、クラウドへの送信はしません。
- プラグインを入れる前のセッションは、トランスクリプトから取り込んだ分だけが見えます。hook でしか取れない情報は含みません。
- ハーネスのバージョンとセッションの紐づけは、`hv serve` が動いている間に始まったセッションだけです。spool から取り込んだセッションと、トランスクリプトから取り込んだセッションは、どのバージョンにも紐づきません。バージョン比較の数字は、紐づいたセッションだけで数えます。

## プライバシー（--redact）

`--redact` を付けると、プロンプトの本文とツールの入出力の本文を保存しません。

- `hv hook --redact`：hook のイベントから本文を消してから送ります。ツールの入力は `command`、`file_path`、`skill`、`subagent_type`、`description` だけを残します。
- `hv serve --redact` と `hv import --redact`：トランスクリプトを取り込むときに同じように消します。

プラグインの hook は `hv hook` を `--redact` なしで呼びます。hook でも redact したいときは、プラグインを入れずに、`~/.claude/settings.json` の `hooks` に `--redact` 付きの設定を書きます。次のコマンドで、このリポジトリの `plugin/hooks/hooks.json` から作れます。

```sh
jq '.hooks |= map_values(map(.hooks |= map(.args = ["hook", "--redact"])))' plugin/hooks/hooks.json
```

出力の `hooks` の中身を、settings.json の `hooks` に入れてください。

## データの場所

| もの | 場所 | 変える方法 |
| --- | --- | --- |
| データベース | `~/.hv/hv.db` | `HV_HOME` |
| サーバーに届かなかったイベント | `~/.hv/spool/` | `HV_HOME` |
| 待ち受けるアドレス | `127.0.0.1:7878` | `HV_ADDR` か `hv serve --addr`。ループバックのアドレスしか受け付けません |
| 読むトランスクリプト | `~/.claude/projects/` | `HV_CLAUDE_PROJECTS` |
| ユーザーの `.claude` | `~/.claude/` | `HV_CLAUDE_HOME` |

`HV_ADDR` を変えたときは、`hv hook` を実行する環境にも同じ値を設定してください。`hv hook` も `HV_ADDR` を見て送り先を決めます。

すべて消すときは、`hv serve` を止めて `~/.hv` を削除します。

## ライセンス

MIT。[LICENSE](LICENSE) を見てください。
