# Nakama リファレンス

[English](reference.md) | [简体中文](reference.zh-CN.md) | 日本語

このページには、設定・コマンド・状態・復元に関する完全なルールをまとめています。問題を調査する場合や、実装上の制約を知りたい場合に参照してください。はじめての方は [README](../README.ja.md) をご覧ください。

## エンジン選択画面と `up`

対象 pane で `prefix+u` を押すとエンジン選択画面（overlay）が開きます。Owner のエンジン、Worker のエンジン、Worker 数（1〜4）の順に選び、続けて Advisor のエンジンを選びます。Advisor が `none` でない場合のみ Advisor 数（1〜4）を入力します（Enter で既定値。`engine_map` の短縮名か完全な `<launcher>/<model>[:effort]` を入力でき、Advisor は `none` も可）、概要を確認すると、キーを押した時点でフォーカスされていた pane をアンカーとしてチームを作成します。`Ctrl-C` でキャンセル（確認前は何も作成されません）。その pane があるチームのアンカーまたはロール pane である場合は、そのチームの管理メニュー（Worker / Advisor の追加・削除・交代、タスクディレクトリの削除。「途中でのロールの追加・削除・交代」参照）を表示します。例外として、Herdr は閉じた workspace の pane ID を新しい pane に割り当てるため、その pane の terminal がチームの記録と異なり、かつチームの他の pane がすべて閉じられている場合は残存した古いチームと判断し、確認後に解散（アーカイブ）してそのまま新規作成に進みます。再起動後はメンバー pane が残っているため該当しません。在籍インスタンスのエンジンは固定のままで、モデルを変えるにはインスタンスを交代させます。新規作成のフローは新規作成専用です。確認中にその pane にチーム（作りかけを含む）が現れた場合も拒否し、復旧や引き継ぎはしません。作成中にシグナルを受けると、実行中の操作を永続化してから非ゼロで終了し、結果画面には留まりません。エージェントの起動を確認したら `prefix+i` で初期化します。結果は `herdr plugin action invoke status --plugin forsakesoul.nakama` または `herdr plugin log list --plugin forsakesoul.nakama` で確認できます。

> `up` アクションは従来の動作（`default_profile` に従ってチームを作成、または CLI で `--owner/--worker/--advisor` を指定）を維持し、作りかけのチームの再開にも使います。シェルからの `herdr plugin action invoke up/init/pick` は呼び出し元の pane を渡さず、UI で現在フォーカスされている pane をアンカーにするため、`pick` / `up` / `init` はキーバインドで（または対象 pane にフォーカスがある状態で）実行してください。

## 必要環境

- macOS
- Go ツールチェーン（バイナリのビルド用。go.mod は 1.24 を宣言）、`git`
- Ruby / YAML / jq は不要（共有プロトコルとロールプロンプトは `prompts/<lang>/*.md`）

## ディレクトリ構成

```
herdr-plugin.toml       manifest（actions: up / init / status / rebind / version / update / pick、pane: picker）
cmd/nakama/      実装（package main：config / engine / state / lock / identity / prompts / team …）
bin/nakama       ビルド成果物（コミットしない。下記参照）
prompts/{en,zh,ja}/      言語ごとの protocol.md + owner.md / worker.md / advisor.md
config.example.json     設定例（個人の provider / 認証情報は含まない）
cmd/nakama/*_test.go  go test（テストバイナリ自身が偽の herdr として argv を JSON 行で記録）
tests/fixtures/         実際の Herdr 0.9.3 の出力（匿名化済み）
```

## ビルド、インストール / リンク

manifest の `[[build]]` は `herdr plugin install` 時のみ実行されます。`herdr plugin link` は登録のみで**ビルドしません**（Herdr 0.9.3 `plugin.rs`）。ローカルでリンクする前に同じビルドコマンドを手動で実行してください：

```sh
go build -trimpath -o bin/nakama ./cmd/nakama
herdr plugin link /path/to/nakama
herdr plugin action list --plugin forsakesoul.nakama
```

`up` / `init` には pane コンテキスト（`contexts = ["pane"]`）が必要です。`status` はグローバルかつ読み取り専用です。

メンテナー向け：リリースするには PR で `herdr-plugin.toml` の `version` を変更します。PR が `main` にマージされると `.github/workflows/release.yml` が `v<version>` のリリースを作成し、パッケージを自動で添付します。手動でタグを打つ必要はありません。

## 設定

設定ディレクトリ：`$HERDR_PLUGIN_CONFIG_DIR`（Herdr が注入）、なければ `${XDG_CONFIG_HOME:-$HOME/.config}/nakama`。
[config.example.json](../config.example.json) をこのディレクトリの `config.local.json` にコピーし、ロールの既定値、モデルの別名、provider、ローカルパスを設定します。`config.local.json` がなければ、同じディレクトリの既存の `config.json` を読み込みます。

- **言語**：CLI の出力とエージェントのプロンプトは `NAKAMA_LANG=en|zh|ja` で選び、未設定なら `LC_ALL` / `LC_MESSAGES` / `LANG`（`zh*`、`ja*`）の順に参照し、それ以外は英語です。この変数はプラグインのプロセスが読むため、Herdr を起動する環境で設定してください。新しいチームは `up` 時に選んだ言語のテンプレートを保持します。スナップショットのない旧チームでは元の言語を使用してください。
- 優先順位：CLI > `default_profile` > 組み込みの中立な既定値（設定がなければエラー。個人の provider は組み込まない）。
- **`compact_pct`**：`default_profile.compact_pct` でロールごとの整理の閾値（有効ウィンドウに対する割合、1–90 の整数）を設定します。例：`{"owner": 35, "advisor": 30, "worker": 40, "worker_codex": 60}`。書かなかったロールは既定値を使い、既定値はこの 4 つの数です。`worker_codex` は Codex エンジンの Worker だけに使い、その他の Worker は `worker` を使います。Codex は圧縮後もウィンドウの約 15%（Claude は約 2%）が残るため、40% では Codex Worker が 5–8 分ごとに圧縮していました（#44 の実測）。Owner の既定値は以前 20% でしたが、#44 で Claude Owner が 20% ではほとんど整理せず、多くは 50% のフォールバックで圧縮されていたため、35% に変更しました。アップグレード時の注意：`fallback` だけを 35 以下で書いている古い設定では、`"owner": 20` も書く（または `fallback` を 35 より大きくする）必要があります。そうしないと `up` がエラーになります。`status` は毎回設定を読むため、変更はチームを作り直さなくても `OVER` の判定にすぐ反映されます。Worker のネイティブ閾値は起動時に設定するので、変更はその後に起動する Worker から有効です。`fallback`（既定 50）は Owner と Advisor の起動時に設定するネイティブ自動圧縮のフォールバック割合です。通常は安全な停止点で上記の閾値に従い long-task で整理し、それが漏れたとき（ユーザーとの長い直接の対話で読み値を見なかった場合など）はエンジンがこの割合で自ら圧縮します。`owner` と `advisor` より大きくする必要があり、これもその後に起動するロールから有効です。不正な値（オブジェクトでない、未知のキー、1–90 の範囲外、整数でない、`fallback` が `owner`/`advisor` 以下）では `up` がエラーになり、`status` は既定値に戻します。`default_profile.compact_pct_by_engine` でエンジンごとに上書きできます。キーはロールの完全なエンジン文字列の空でない前方一致（例：`cc/haiku`、`codex/gpt-6-luna`、`agy/gemini-4-`）、値は `owner`、`worker`、`advisor`、`fallback`（1–90 の整数）をキーとするオブジェクトです。例：`{"codex/": {"worker": 45}, "cc/haiku": {"owner": 20, "fallback": 70}}`。最長一致のエントリを採用し、そのロールのキーは `compact_pct` より、`compact_pct` は既定値より優先されます。Codex Worker はエントリ内で `worker` を使い（エントリ内の `worker_codex` は不可）、エントリに `worker` がなければ `compact_pct.worker_codex` が引き続き有効です。Owner と Advisor の起動時の `fallback` は自身のエンジンのエントリから決まります。各エントリの有効な `fallback` は有効な `owner` と `advisor` より大きい必要があります。不正なエントリでは `up` がエラーになり、`status` はその設定を無視します。`default_profile.model_windows` はモデルのウィンドウを登録します。モデル名の前方一致（記録中の実際のモデルまたは設定のモデルと比較。組み込みの表と同じ扱い）から正の整数のトークン数へのオブジェクトで、組み込みの表より優先されます（最長一致）。ただしエンジンの `[1M]` 接尾辞とセッションが報告するウィンドウには優先しません。Codex に設定する `model_auto_compact_token_limit` もこれに従います。不正な値では `up` がエラーになり、`status` はその設定を無視します。JSON にはコメントがないため、値を選んだ理由を残したいときは、本プラグインが読まないキー（例：`"_compact_pct_note": "…"`）を追加してください。
- **`auto_init`**：`default_profile.auto_init: true` の場合、`up`（新規作成したチーム）と `add` / `swap` は、起動に成功すると自分のロックを先に解放してから続けて `init` を実行します。既定ではオフです。2 段階に分けているのは、prompt を送る前に各 pane のモデルと権限を確認できるようにするためです。`up` で再開した半端なチームは自動では初期化されません。
- エンジン記法：`<launcher>/<model>[:effort]`、または `engine_map` の短縮名。
- `cc` の別名を設定していない場合、`cc` はローカルの Claude Code の既定値を使います。`cc/<model>` でモデルを指定でき、effort は明示するか Claude の既定値に任せます。Codex と Pi では effort を省略すると `medium` が使われます。
- **provider**：`pi` ロールの provider は `default_profile.pi_provider` から取得します（非公開、コミット禁止）。未設定なら `up` は split の前に拒否します。
- **`ccenv` ランチャー**：pane 内で env ファイルを `source`（例：`ANTHROPIC_BASE_URL` などで自前のゲートウェイを指定）してから `cc --model <model>` を起動します。`model` は必須で effort は受け付けません。`default_profile.cc_env_file` はこのマシン上の通常の読み取り可能なファイルを指す必要があり、`up` の前に検査されます（`-f` かつ `-r`。内容は読まず表示もしない）。ディレクトリは拒否します。source に失敗した場合（非ゼロの `return` を含む）は非ゼロのまま `cc` を起動しません。パスは**該当 pane のコマンド文字列**に現れます（パスは秘密情報ではありません）が、env ファイルの**内容**がコマンド / 状態 / プロンプト / ログに入ることはありません。
- **名前付き `ccenv` 環境**：`ccenv.<名前>/<model>` は `default_profile.cc_env_files.<名前>` の非公開 env ファイルを読み込みます。設定がない場合は pane 作成前にエラーになります。
- **`agy` ランチャー**：`agy/<model>`（Google Antigravity CLI）で起動します。`model` は必須です。nakama は `--effort` を渡さず、段階はモデル ID で選びます（`agy models` で確認）。`agy/<model>:<effort>` とウィンドウ接尾辞付きの `agy/<model>[1M]` 形式はいずれも拒否されます。cc、pi と同じく `pane run` で pane 内に起動し、初期化時に名前を付けて紐付けます（Worker が環境変数を持てるようにするため）。`--dangerously-skip-permissions` 付きで起動し、ステータスバーに `auto` と表示されるのは正常です。新しいディレクトリで初めて起動すると信頼ダイアログが出て、Herdr は `blocked` と報告します。起動時の確認は待機予算内で、pane 上でユーザーが確認するのを待ちます。
- 相対パスの `context_file` は対象の Git worktree のルートを基準にします。Git 管理外では編組ディレクトリが基準です。
- 未登録プロジェクトの編組では、初期化時とルールの再読込時に従来どおりプロトコルと出典ファイルのハッシュを確認します。

### プロジェクトコンテキストと関連リポジトリ

開始リポジトリで、単一の場合は `.` を、複数の場合は関連リポジトリのパスも渡します。通常のシェルでは先に Herdr と同じ設定ディレクトリを指定します。 PATH に `nakama` がない場合は、初回に表示された実行ファイルの絶対パスを使ってください。

```sh
export HERDR_PLUGIN_CONFIG_DIR="$(herdr plugin config-dir forsakesoul.nakama)"
nakama project init . ../portal
```

各リポジトリの編集可能な `projects/<id>/context.md` の絶対パスと、双方向の関連を保存する `projects/relations.json` が表示されます。ID はローカル Git の共通ディレクトリから生成されます。複数の worktree は設定を共有し、別のクローンは個別に登録できます。再登録時には追記内容と既存の関連を保持し、指定した worktree のパスを更新します。既存の `projects.<repo>.context_file` も読み込みます。

未登録の Git リポジトリでは選択画面と `up` に登録コマンドが表示されます。先に終了して登録するか、そのまま編組できます。既定では開始リポジトリだけを読み込みます。複数リポジトリで作業する場合は選択画面で関連先を確認するか、`nakama up --related` で直接関連付けたリポジトリを読み込みます。開始側では現在の worktree、関連先では登録済みの worktree を使います。

ロールの pane で `nakama rules --team <id>` を実行すると、worktree、出典と本文を確認できます。登録済みのプロジェクトでは、編組時に対象の本文を状態ディレクトリの `project-contexts/` にチーム専用ファイル（0600）として保存し、編組記録とともに保持します。グローバル設定の編集・削除や再登録は今後の新規チームに反映されます。別途参照される各 worktree の `AGENTS.md` はリポジトリのルールに従って読みます。

既存の `projects` にあるリポジトリは `nakama project init . ../portal` で一度関連付けると、それぞれの `context_file` も読み込まれます。関連を解除するには `nakama project unlink . ../portal` を実行します。相手側が削除済みでも登録時に表示された worktree のパスを指定できます。この一組の双方向リンクだけが解除され、追記したコンテキストと他のリンクは保持されます。

`--related` は新規編組時の範囲指定です。既存チームは元のスナップショットを使います。索引が破損した場合、単一リポジトリでは原因を表示してローカルのコンテキストを読み込み、複数リポジトリでは不正な関連の読み込みを拒否します。`relations.json` 全体が JSON として読めない場合は元ファイルを退避し、バックアップを復元するか必要な関連を再登録してください。関連付けによって書き込み、コミット、プッシュ、デプロイの権限は付与されません。

### Claude の日常編組

[Claude モデル選択ガイド](https://claude.dev/blog/which-claude-model-should-you-build-with/)（2026-11-09）を参考に、Owner と Advisor は設計判断と審査を担う Opus / medium、日常の Worker は本プロジェクトの方針で Haiku / medium とします。ガイドは範囲が明確な実装に Sonnet を推奨しています。ここでは Haiku から始めても検証を省略せず、複雑な作業では編組前に Sonnet / Opus を評価します。

`config.example.json` の `default_profile.engine_map.claude` を上記の Herdr プラグイン設定に追加します。対象 pane で `prefix+u` を押し、Owner / Worker / Advisor にそれぞれ `claude` を入力して、概要を確認して編組します。起動確認後に `prefix+i` で初期化します。プラグインの選択画面を使い、設定と状態のディレクトリを一致させます。

ロールに `claude` を入力するとこのプリセットが選ばれます。起動後に実際のモデルと effort を確認します。独立審査が不要なら Advisor 欄に `none`、より強い実行モデルが必要なら Worker 欄に `cc/sonnet:medium` または `cc/opus:medium` を入力します。ゲートウェイや Pi のモデルの可用性は実際の provider で確認します。

失敗時の検証、モデル昇格と調整の承認は[共有プロトコルの Claude ルール](../prompts/ja/protocol.md)に従います。在籍インスタンスのエンジンは固定したままとし、調整が必要なら安全な停止点で引き継いでそのロールのインスタンスを交代させるか（「途中でのロールの追加・削除・交代」参照）、プロトコルに従って新しい pane に編組を作成します。

### アップグレードとルールの復元

新しいチームは `protocol.md`、`owner.md`、`worker.md`、`advisor.md` を状態ディレクトリの `rule-snapshots/<team-id>.json` に保存します。初期化、`rules`、`rules --section`、メンバー変更はそのチームの検証済みスナップショットを使用します。更新後に作成するチームは新しいテンプレートを使用します。

旧チームを復元するには、編組時の信頼できるチェックアウトまたはバックアップから 4 ファイルがそろった元の言語ディレクトリを指定してください。元のチームと同じ状態ディレクトリで以下のコマンドを実行します（エラーに接頭辞が表示されます）。元のプロトコルの SHA-256 を検証し、指定チームにだけ保存します。旧記録にはロール別のハッシュがないため、4 ファイルすべての出所を確認してください。既存の完全なスナップショットでは全体のハッシュも照合します。再実行でき、復元後に各メンバーの pane で元の `rules` を再読できます。

```sh
nakama restore-rules --team <id> --from /path/to/trusted-old-copy/prompts/ja
```

## 使い方

```sh
nakama project init [REPO ...]
nakama project unlink REPO PEER
nakama up [--related] [--owner E] [--worker E] [--workers N] [--advisor E|none] [--advisors N] [--pane P] [--cwd C]
nakama init --team <id>
nakama status [--team <id>]
nakama rebind --team <id> [--preflight | --discard-pending] [--confirm-session <メンバーキー|anchor>=<session>]... [--confirm-anchor <terminal>] [--retire <メンバーキー>]...
nakama add --team <id> [--role worker|advisor] [--engine E]
nakama drop --team <id> [--role worker|advisor] [--instance N]
nakama swap --team <id> --role worker|advisor [--instance N] [--engine E]
nakama clean [--team <id>] [--task <task_id>]... [--all] [--yes] [--force]
nakama send --team <id> --task <task_id> --to <メンバーキー> --title <タイトル> --file <本文ファイル> [--status DONE|BLOCKED|CONTEXT_READY] [--responds-to <req>] [--reply sync|async] [--set key=value]... [--no-deliver] [--from <メンバーキー>]
nakama send --team <id> --resend <req> [--to <メンバーキー>] [--from <メンバーキー>]
nakama rules --team <id> [--from <メンバーキー>] [--section <章>[,<章>]]
nakama restore-rules --team <id> --from <old-prompts-language-dir>
nakama down --team <id> [--yes]
nakama resolve --team <id> --delivered | --not-delivered
nakama version [--check]
nakama update [--check] [--yes]
```

- **`version` / `update`**：`version` はプラグインルートの `herdr-plugin.toml` にある `version` を表示し、ネットワークには接続しません。`--check` を付けると最新リリースも確認します。`update` はまず Herdr にインストール方法を問い合わせます。GitHub からのインストールは `herdr plugin update` を実行します。ソースのチェックアウト（プラグインルートに `.git` がある）は拒否し、実行すべきコマンドを示します。link したリリースパッケージは、このマシンのアーキテクチャ向けのパッケージをダウンロードし、そのリリースの `SHA256SUMS` で検証し（完全性の確認であり署名ではありません）、プラグインルートの隣に展開してから項目ごとに入れ替えます。パッケージに含まれないファイルは残ります。非対話環境では `--yes` が必要です。共有プロトコルが変わった場合は通知し、アップグレードのみでダウングレードはしません。バイナリに VCS 情報が入っている場合、`version` は 2 行目に `binary <ビルドしたコミットの先頭 12 桁>` を出力します（ビルド時に未コミットの変更があれば注記します）。また、どのサブコマンドでもそのコミットがソースツリーの `HEAD` と一致しない場合は stderr に警告を出し（`pick` の overlay 内ではほかの出力と一緒に表示します）、2 つの短縮 rev、プラグインディレクトリ、再ビルドのコマンド `go build -trimpath -o bin/nakama ./cmd/nakama` を示し、Agent には自分で再ビルドせずユーザーに伝えるよう促します。互換性のない変更ではマイナーバージョンを上げます（1.0 以降はメジャー）。`update`、`version --check`、古いバイナリの警告がこうしたバージョンをまたぐこと（例：`0.0.x → 0.1.0`）を検出すると、対象バージョンのリリースノートへのリンクを付けた警告を stderr に追加で出します。`update` では確認を求める前、またはソースのチェックアウトを拒否する前に表示します。古いバイナリの警告で使うバイナリ自身のバージョンは、ビルドしたコミットのマニフェストから取ります。警告は終了コードを変えず、コマンドを止めません。どちらもプラグインアクション（`version`、`update`）としても使えます。
- 新しいチーム名：`<プロジェクト短縮名 ≤8>_<12hex>`、一致するプロジェクトがなければ `task_`。サフィックスはナノ秒タイムスタンプと 6 バイトの暗号学的乱数を混ぜ、SHA-256 の先頭 6 バイトから生成し、外部ツールが認識できる固定形式を保ちます。ロール名は `<prefix>_design/_execute/_advisor`、全長 ≤32。既存チームは元の名前を使い続けます。
- アンカーの pane/cwd は注入されたコンテキスト（`HERDR_PLUGIN_CONTEXT_JSON` / `HERDR_PANE_ID`）から取得し、`herdr pane get/current` で読み取り専用に検証します。**プラグインルートの `$PWD` をプロジェクトディレクトリとして使うことはなく**、特定できなければ拒否します。
- すべての Herdr 呼び出しは `HERDR_BIN_PATH`（既定 `herdr`）を経由し、argv は引数ごとに渡します。eval やシェル文字列の連結はしません。
- `split` は常に `--pane/--cwd/--no-focus` を明示します。
- 起動後にロールが認可 / 信頼ダイアログで止まった場合、`up` はその pane で認可されるのを待ちます。各ロールの 1 回の取得には待機上限 `NAKAMA_START_WAIT_SECONDS`（既定 600 秒）が 1 つだけあり、待機中は入力を送りません。
- `init` のアンカーはチームの任意のロール pane で構いません。ロール pane にフォーカスがある場合は pane から所属チームを探し、呼び出し元がまだそのチームの該当ロールインスタンスであることを先に検証します（読み取り専用。prompt/rename の前に拒否）。複数のチームに一致した場合はエラーとなり `--team` の指定が必要です。`up` は引き続きアンカー pane のみで既存チームを判定します。`pick` はアンカーでもロール pane でもそのチームの管理メニューを開きます。 既存メンバーの pane を新しい編組のアンカーにはできません。

## 途中でのロールの追加・削除・交代

チームの初期化後に、Worker / Advisor を追加・削除・交代させられます（止まってしまったものも含みます）。Owner は交代できません。チームは Owner 1 つ、Worker 1〜4 つ、Advisor 0〜4 つで構成されます（既定は Worker 1。Advisor エンジンが `none` でなければ Advisor 1、`none` なら 0）。人数の上限は同時に在籍するメンバーに適用され、インスタンス番号には適用されません。同じロールに複数のメンバーがいる場合、`swap` と `drop` には `--instance N` が必要です。新しい pane は常にアンカーと同じ tab 内で split します。確認できない場合は操作を止め、tab やウィンドウは作りません。

- **入口**：アンカーまたは任意のロール pane で `prefix+u` を押すと、既存チームでは管理メニューが開きます（`a` Advisor を追加、`n` Worker を追加、`x` Advisor を外す、`r` Worker を外す（最後の 1 つは不可）、`v` Advisor を交代、`w` Worker を交代、`c` タスクディレクトリを削除。同じロールに複数のメンバーがいる場合はメンバーキー（例：`W2`）を入力し、CLI の `--instance` は番号（例：`2`）を使います）。エンジンを選んで確認すると実行されます。管理メニューには独自のタイトル（`nakama：チーム <id> の管理`）と操作のヒントがあり、新規作成に見えることはありません。overlay 内のエラーは Herdr 自身のものも含めてほかの出力と一緒に表示され、Enter を押すまで理由が画面に残ります。CLI では `nakama add / drop / swap --team <id>` です。
- **再バインドと解散**：同じメニューで、`b`（再バインド）はアンカーまたはいずれかのメンバーが再バインドの候補に見えるとき（再起動後、または実行中の session 変化後）、あるいは未完了の再バインド計画があるときだけ表示され、`d`（解散）は常に表示されます。「コンピューターまたは Herdr の再起動後にチームを復元する」と「チームの解散」を参照してください。
- **アンカー pane が閉じられた場合**：チーム作成後のアンカーは、チーム検索の入口と split の起点にすぎません。アンカー pane が閉じられても（`pane get` が `pane_not_found` を返す）、初期化済みメンバーが少なくとも 1 名おり、その全員の ID が記録と一致していれば、`add` / `swap` / `drop` / `init` はアンカーが閉じられた旨を一度表示したうえでそのまま実行されます。同種の先行メンバーがいない Worker は Owner から下方向に split します。`status` ではアンカーが `binding=closed` と表示され、管理メニューも開いた時点でその旨を表示します。メンバーの ID が変化している場合（Herdr の再起動後など）は拒否し、先に `rebind --preflight` を実行するよう案内します。アンカー pane が存在するのに terminal や ID が異なる場合は従来どおり拒否します。
- **2 段階**：`add` / `swap` は pane を作成して新しいインスタンスを起動するだけです。モデルと権限を確認したら `prefix+i` を押します。`init` が新しいロールを初期化し、ほかの在籍ロールに `[TEAM_UPDATE]`（最新のマッピングとそのロールの新しい分担規則）を 1 回ずつ配信します。`drop` は新しいインスタンスがないため、すぐに配信します。
- **アイドルのロールにだけ通知**：`[TEAM_UPDATE]` は識別の検証に通り、idle/done のロールにだけ送ります。作業中やダイアログで止まっているロールには未通知の印が残り（`status` に `team_update=pending` と表示）、アイドルになってからもう一度 `prefix+i` を押します。未配信の `[TEAM_UPDATE]` は phase を止めません。全メンバーが初期化済みなら `initialized` になり、`init` は引き続き非ゼロで終了して再実行を促します。
- **旧インスタンス**：交代または削除されたインスタンスは状態の `retired` に記録されます。その pane は閉じず、名前も変えず、プラグインからの入力も送りません。Worker を交代させる前に旧 Worker が書き込みを止めたことを確認し、その pane はご自身で処理してください。
- **インスタンス番号は再利用しません**：新しいインスタンスは `W2`、`A2`…、名前は `<prefix>_execute2`、`<prefix>_advisor2`… です。最初のインスタンスは元の名前のままです。
- **前提条件**：チームが `initialized`（または全メンバーが初期化済み・識別固定済み・stale でない `launched`。`drop` は、初期化に失敗した新メンバーを外せるよう、メンバーが不安定な `launched` も受け付けます）で、未確認の副作用や未完了の rebind がなく、`protocol.md` とコンテキストファイルの hash が変わっていないこと。
- **中断からの復旧**：変更が途中で失敗するとチームは `phase=changing` のままになり、`init` は拒否します。確認のうえ、同じコマンドまたは `up` を再実行して完了させます。

## タスクディレクトリと削除

新しく作成したチームにはタスクディレクトリ `<プロジェクトディレクトリ>/.nakama/<チーム ID>/` があり、そのパスは状態に記録され、各ロールの初期化プロンプトに書き込まれます。`.nakama/.gitignore` の内容は `*` で、ディレクトリ全体が `git status` や diff に現れません。

- **用途**：メンバー間のメッセージは、ここに 1 件 1 ファイルで保存されます。`nakama send` は初回に `<task_id>/` サブディレクトリを作り、各メッセージを `<メンバーキー>-<連番>.md`（例：`O1-000.md`、`W1-003.md`）として書き込みます。先頭にメッセージヘッダーと関連フィールド、その後に本文全体が入ります。配信の試行はすべて `ledger.jsonl` に記録されます。この版で書き込まれた配信行には `wait_ms`（配信前に受信者の状態を待ったミリ秒数、prompt 自体は含まない）が入ります。アップグレード前の履歴行にはこのフィールドはありません。メッセージファイルは書き込み後に変更されません。途中で参加または交代したロールは、ここから最新の引き継ぎを読みます。「メンバー間のメッセージ」と[共有プロトコル](../prompts/ja/protocol.md)を参照してください。
- **ディレクトリの消失**：記録されたタスクディレクトリが削除されると、`status` は `task_dir=<パス> missing`（パスはあるが実ディレクトリでない場合は `not_dir`）と WARN を表示し、`send` は台帳と本文を復元できないと報告して失敗します。パスが無ければ `init` が空のディレクトリ（`.gitignore` を含む）を再作成し、以後は新しい `task_id` で続けます。旧 req は読み直せません。シンボリックリンクやファイルに置き換えられている場合は報告のみで触りません。有効なチームのタスクディレクトリは直接 `rm` せず、`clean` だけを使ってください。
- **自動では削除しません**：タスクの完了は削除の許可ではありません。Owner は納品時にディレクトリのパスを 1 回報告し、削除してよいと明示された後にのみ、プロンプトにある削除コマンドを実行します。
- **自分で削除する**：管理メニューの `c`、または `nakama clean`。選択を指定しないとすべてのタスクディレクトリ（ファイル数、サイズ、最終更新）を一覧し、端末では番号で選んで確認できます。`--team <id> --task <task_id>` または `--all` で直接選択でき、非対話環境では `--yes` が必要です。
- **誤削除の防止**：状態に記録されたタスクディレクトリ直下のサブディレクトリだけを削除し、シンボリックリンクはたどりません。そのチームの Worker または Advisor（停止済みインスタンスを含む）が working/blocked の間、または状態を確認できないときは既定で拒否し、`--force` を付けたときだけ削除します。リクエストが決着しているかどうかは Owner がプロトコルに従って判断し、プラグインにはわかりません。
- **以前のチーム**：このバージョンより前に作成したチームにはタスクディレクトリがなく、従来どおり本文をインラインで送ります。

## メンバー間のメッセージ

各ロールは業務メッセージを手書きの `herdr agent prompt` ではなく `nakama send` で配信します。状態ディレクトリとチーム ID を埋めた完全なコマンドラインは、各ロールの初期化 prompt に含まれます。

- **1 回の送信で行うこと**：タスクディレクトリにある既存のファイルからリクエスト番号 `<task_id>/<メンバーキー>-<連番>` を割り当て、メッセージファイルを書き込み、受信者の固定済みの識別を検証してから、ヘッダー、関連フィールド、`file=<パス>` だけを含む prompt を配信します。`--reply sync` は最大 120 秒待ち、受信者の直近の出力を表示します。
- **サイズ制限**：本文が 16KB を超えるとパスで渡すよう案内します。64KB を超える本文は送信を拒否し、メッセージヘッダー（タイトルとすべての `--set` の合計）が 2KB を超える場合も拒否します。どちらもリクエスト番号の割り当て前に確認するため、メッセージファイルや台帳行は残りません。`--reply sync` の読み戻しは最後の 16KB だけを残し、全文を読むコマンドを表示します。
- **再開ガード**：再開コントロール（`resumes` あり・`status` なし）が指す一時停止・ブロックのイベントがまだ `NOT_SENT` の間は拒否します。リクエスト番号の割り当て前に確認するため、ファイルや台帳行は残りません。このターンを終え、そのイベントの通知を受けてから再開を送ってください。`UNKNOWN` の場合は警告のみで、`herdr agent read` で届いたか確認したうえで続行されます。
- **受信者が利用できない場合**：入力を受け取るのは idle/done の受信者だけです。working の場合は最大 60 秒を 1 回だけ待ちます。それでも working、blocked、unknown のまま、または識別がずれている場合は何も送らず、`delivery=NOT_SENT` を出力して非ゼロで終了します。メッセージと番号はディスクに残り、後から `--resend <req>` で同じメッセージを配信できます。または `--resend <req> --wait-idle <時間>`（1s–60m。受信者がユーザーの回答待ち `awaiting_user` の間は時間を消費せず、累計の上限は 24 時間）をバックグラウンドで実行します。ロックの外で受信者が idle になるのを待ち（受信者が long-task の圧縮ウィンドウ内なら圧縮ロックをポーリングします）、最後の結果がまだ `NOT_SENT` のメッセージだけを再送し、配信済みとわかれば終了し、結果不明なら止まります。バックグラウンド再送は初回送信時に台帳へ固定した受信者と送信者の識別だけを信頼し、送信前にそのリクエストと関連する実行リクエストが取り消し、置き換え、無効化されていないことを確認します。idle 状態が信頼できないエンジン（Pi、Qoder、agy）では拒否されます。同じリクエスト番号の初回送信、明示的な再送、バックグラウンド再送はリクエスト試行ロック（プラグインの状態ディレクトリに置きます）で直列化されるため、初回送信がまだ待機中に始めたバックグラウンド再送が二重に配信することはありません。送信者自身のセッション ID だけが変わった場合（pane、terminal、タスク名は同じ）、新規メッセージは `NOT_SENT`（`note=sender_identity_drift`、`sender` に観測した識別）として登録され、配信せずに非ゼロで終了します。`rebind --team <id> --preflight` を実行して再バインドしたあと、その pane で `send --resend <req>` を実行してください。再バインド前は、他のメンバーによる転送も含め、このメッセージへの `--resend` と `--wait-idle` は拒否されます。
- **配信ゲート**：ロールに入力を送る前（業務メッセージ、初期化、`[TEAM_UPDATE]`）に、そのロールの識別の入力ロック `${XDG_STATE_HOME:-~/.local/state}/long-task/compactions/input/<ダイジェスト>.lock`（flock）を取り、その中で識別、状態、long-task の圧縮ロックを再確認してから送ります。long-task は同じロックの中で圧縮ロックを作るため、「圧縮の開始」と「入力の送信」が交錯しません。受信者が圧縮ウィンドウ内なら `NOT_SENT`（理由 `compacting`）、圧縮状態が読めなければ `compaction_state_unreadable`、ロックが長く占有されていれば `input_busy` になります。受信者のコンテキストの読み値が 90% 以上で、有効なネイティブ自動圧縮がない場合、新しいリクエストは `context_full` で配信しません。報告や再開、取り消しなどの制御メッセージは通常どおり配信します。 Claude Code の受信者がユーザーの回答待ちのダイアログ（質問、権限確認、フォルダー信頼）にいる場合は `awaiting_user` になり、何も送らず、代わりに答えることもありません。下書き、スクロール中、または入力欄を識別できない場合は `input_draft_or_unknown` になります。編集を終えて最下部に戻ってから再試行してください。呼び出し元自身の pane が送達先の場合（例：Worker 自身の pane で `init` をフォアグラウンド実行）、nakama の実行中その pane は idle にならず送達は拒否されます。このとき、エラーは別の pane で `nakama init --team <id>` を実行するか、バックグラウンドで実行する方法も案内します：`herdr agent wait <ロール> --until idle --until done && nakama init --team <id>`。Herdr 0.9.5 では画面の読み取りと送信は別操作なので、送信中のキー入力と競合する可能性があります。
- **配信状態**：`SENT`、`NOT_SENT`、`UNKNOWN`（prompt コマンドが失敗し、入力が届いたかどうかを証明できない状態。再送の前に `herdr agent read` で確認します）、`SYNC`（`--no-deliver`：記録するだけで逆向きには配信しない同期の回答）。prompt を送る前に `UNKNOWN` として記録するため、プロセスが強制終了されても、届いた可能性のあるメッセージが未送信として残ることはありません。
- **一般的な転送**：作成者以外のメンバーが `--resend <req> --to <メンバー>` を実行すると、メッセージはそのまま転送され、ヘッダーに `relayed_by` が加わります。Worker → Advisor → Owner の代理受信は策略として使いません。
- **送信者**：pane が `HERDR_PANE_ID` と一致するメンバーです。`--from` はその変数が得られない場合にだけ必要で、両方ある場合は一致していなければなりません。
- **`status`**：台帳のあるタスクごとに、メッセージ数と未決着の項目を表示します。`DONE` の回答がまだないリクエスト（`WAITING`、`BLOCKED`、`PAUSED`）と、最後の配信が `NOT_SENT` または `UNKNOWN` のメッセージです。この表示は台帳から導いたもので、リクエストが決着したかどうかは引き続き各ロールがプロトコルに従って判断します。未配信のメッセージの後ろには、再送できるメンバーと `--resend` コマンドを示す行が付きます。`NOT_SENT` と `UNKNOWN` のどちらの案内も、まず元の `send` が終了したことを確認して `status` を再実行するよう求めます。`UNKNOWN` のままなら `herdr agent read` で確認してください。受信者が未初期化の場合は、`init` を完了してから `status` を再実行するよう案内します。識別の確認が必要（stale または欠落）な場合は Owner が対応します。再送者または受信者がもうロスターにない場合はコマンドを示しません。受信者のバインドが `candidate`（`status` の `binding=`）の `WAITING` リクエストには、その行の下にヒントも付きます。受信者の報告は送信側で拒否されるためです。このヒントは `open` に数えず、`rebind --team <id> --preflight` を案内します。報告の `handoff` がリクエストの `handoff` と等しいときに応答とみなし、`handoff` のないリクエストはバージョンで絞り込みません。提示はあくまで案内で、自動では再送しません。
- **ロックなし**：`send` はチーム状態を読むだけで、team ロックを取りません。リクエスト番号は排他的なハードリンクで割り当てるため、中断された `send` がチーム全体を止める残留ロックを残すことはありません。
- **タスクディレクトリがない場合**（`.nakama` のパスがシンボリックリンク）：`send` は実行を拒否し、各ロールはプロトコルの記述どおり本文のインラインに戻ります。
- **focus（試行）**：`send --set focus=<値>` でリクエストにドメインの関心点（例：`security`、`ui-a11y`）を付けられます。設定できるのは Owner だけで、ロール・書き込み範囲・権限は変わりません。本文には「関心点」節を置き、具体的な用語を合計 3〜5 個、それぞれ検証可能な振る舞い・閾値（あれば）・受け入れ方法とともに書きます。「使いやすい」などの感覚的な語は使いません。進め方は [product-words](https://github.com/sorrycc/product-words)（CC-BY-4.0）に倣ったもので、ここでは謝辞のみ記し、語彙表は複製していません。試行期間中は、実際のタスクでのフィードバックに基づき表現や仕組みを調整します。

## コードのスナップショット

`nakama snapshot --repo <パス> --base <rev> (--paths p1,p2 | --all)` は JSON を 1 行出力します。読み取り専用で、ファイルは書きません。`git diff` は実際の index を更新して書き戻すことがあるため、`git` は index の一時コピー（更新時刻を保持）に対して実行し、コピーは後で削除します。`--repo` は Git ワークツリーのルートである必要があり、`--paths`（カンマ区切り、ルートからの相対パス）と `--all` はどちらか一方が必須です。

- `repo`：realpath の絶対パス。`base` と `head`：`<rev>` と `HEAD` の完全な SHA。`paths`：指定したリスト（`--all` のときは `"*"`）。
- `patch_sha256`：`git diff --binary --full-index <base> -- <paths>`（`--all` では pathspec なし）の標準出力の sha256 で、ストリームで計算します。`base` に対する staged と unstaged の変更を含みます。既定の Git 設定では `git diff --binary --full-index <base> -- <paths>` とバイト単位で一致し、color・外部 diff・textconv の設定に左右されないよう `--no-color --no-ext-diff --no-textconv` を追加で固定します。LFS などの clean filter は引き続き実行されます。
- `untracked`：未追跡ファイルすべて（パス順）とその sha256。通常ファイルは内容、シンボリックリンクは `readlink` の対象文字列（辿りません）で、それ以外の種別はエラーです。
- `.gitignore` で無視されるファイル（`.nakama/` タスクディレクトリを含む）は対象外です。`git` の呼び出しが失敗した場合、`base` を解決できない場合、`--repo` がワークツリーでない場合は非ゼロで終了します。

これは 2 つの時点で「コードが変わっていない」ことを示す指紋にすぎず、受け入れの結論ではありません。

## 受け入れビュー

`nakama accept --team <id> --task <task_id>` は読み取り専用です。交接パケット本文の `nakama-acceptance` 索引ブロックと、配信済みの各回報の `nakama-evidence` 証拠ブロックを突き合わせ、各項目について結果（`pass`、`fail`、`not_run`、`blocked`、または証拠なし）と有効性（`match`、`stale`、`unknown`、`external`）を報告します。出力に ACCEPTED は含まれず、末行は常に「最終判定は Owner が行います」です。索引がない場合は「このタスクでは受け入れ索引が有効になっていません。」の 1 行だけを出力します。ビューが生成できた場合は、失敗・ブロック・unknown・索引不完全を含めて終了コードは 0 です。

- 索引行（交接パケット内の JSON Lines）：`{"id":"gate","required":true,"via":"local|ci|browser|manual|review","scope":{"repo":"<ワークツリーの絶対ルート>","base":"<rev>","paths":["cmd/nakama"]|"*"},"ref":"<条項>"}`。形式不正・`id` の重複・未閉鎖のブロックは `file:line` で報告され、索引は不完全となります。読める項目は通常どおり判定されます。
- 証拠行（回報内の JSON Lines）：`{"id":"gate","result":"pass","check":"go test ./...","env":"local","artifact":"<パス>","artifact_sha256":"<hex>","snapshot":<nakama snapshot の出力をそのまま>}`。`env` は `local`、`ci:<run>`、`browser[:x]`、`manual[:x]`、`review[:x]` のいずれかで、`via` はコロンより前の部分です。ローカルの証拠で browser 項目は埋められません。
- Owner から Worker への適格な引き継ぎ（非同期、`handoff` 付き、配信済み）に対する回報だけが数えられます。Advisor 宛ての引き継ぎに含まれる索引ブロックは効力を持ちません。予熱の依頼や `handoff` のない依頼は索引を提供せず、埋めることもできません。チームに Advisor がいない場合、review 項目は証拠なしのままで Owner が判断します。Advisor の証拠は `via=review` の項目だけを埋め、レビュー依頼では `--set reviews=<req>` で対象の実行を指定します。索引ブロックが差し替えられると、旧いブロックの下の証拠は履歴に移ります。
- `local` と `review` の項目は、記録されたスナップショットが現在のコードと一致する（同じリポジトリ、base、範囲、`patch_sha256`、untracked のハッシュ）場合にのみ `match` です。`ci`、`browser`、`manual` の項目は `external` で、スナップショットが一致する場合は「コードは変わっていません」と注記されます。ビューの計算中にコードが変わると、スナップショットに依存する項目はすべて `unknown` になります。
- 本文が 64 KiB のメッセージ上限を超える回報は送信できないため、その証拠は欠落（証拠なしとして表示）になります。スナップショットは切り詰められません。

このコマンドは台帳もタスクディレクトリも書き込まず、`check` コマンドを実行せず、メッセージも配信しません。同じタスクディレクトリで繰り返し実行すると結果は同じです。規則は `spec/v1/08-acceptance.md` を参照してください。

## チームの解散

`nakama down --team <id>`（または管理メニューの `d`）は、チームの状態ファイルを `$HERDR_PLUGIN_STATE_DIR/archive/<id>.json` に移します。以後、アンカー pane で新しいチームを作成でき、`init` / `send` / `rebind` / `status` から古いチームは見えなくなります。

- pane を閉じたり名前を変えたりせず、どのメンバーにも入力を送りません。コマンドがメンバーの pane を一覧するので、自分で処理してください。
- 空のタスクディレクトリは削除されます。メッセージが残っているものは保持され、そのパスが表示されます。
- 実行前に確認を求めます。非対話環境では `--yes` が必要です。`--team` は必須で、pane から推測しません。
- 状態ファイルが検証を通らなくなった場合にも使えます。そうでなければ、その状態がアンカーを占有し続けます。

## 結果不明の配信を決着させる

`init` や `[TEAM_UPDATE]` が結果不明で終わった場合（例：`agent_prompt_stalled`）、チームは停止し、再送は行われません。pane を確認してから、見た結果をプラグインに伝えます。`nakama resolve --team <id> --delivered` は、識別を再検証したうえでそのロールを初期化済みとして（または更新を配信済みとして）記録します。`--not-delivered` はマークを消し、次の `init` で再送されます。該当する場合は `status` がこの案内を表示します。

- 対象は `prompt`、`team_update`、`rename` のステップだけです。`split` や起動の結果不明は pane とプロセスの帰属に関わるため推測せず、`down` で解散して作り直します。
- session が空で記録されたロールが現在 session を報告している場合、`--not-delivered` は拒否されます。Codex と agy は最初の入力で session を作るため、それが prompt の届いた証拠になります。
- 起動後の識別取得の失敗には `resolve` は不要です。取得は読み取り専用なので、次の `up` / `init` がそのまま再試行し、`up` はまだ起動していないメンバーを続けて起動します。

## 状態と安全性

- 状態：`$HERDR_PLUGIN_STATE_DIR/teams/<safe-id>.json`（既定：`${XDG_STATE_HOME:-$HOME/.local/state}/herdr/plugins/forsakesoul.nakama` ディレクトリが存在すればそれを、なければ `${XDG_STATE_HOME:-$HOME/.local/state}/nakama`）。ディレクトリ 0700、ファイル 0600、同一ディレクトリの一時ファイル + `os.Rename` によるアトミック置換。JSON は解析するだけで実行はしません。必須フィールドの欠落 / null は常に不正とし、Go のゼロ値を有効値とみなしません。
- ロック：`mkdir` ロック（flock は使わない。プロセス終了時の自動解放は「残留ロックを自動で引き継がない」原則を壊すため）。ロック順は anchor → team に固定。新規チームは発見可能な状態を公開する前に team ロックを取得してトランザクション終了まで保持し、既存チームへのすべての書き込みは同じ team ロックを使います。**残留ロックは自動で引き継がず**、エラーで手動確認を促します。ロック内で状態と pending を読み直してから判断し、このプロセスが取得した完全なパスのみを解放します。
- インスタンス識別：各ロールの起動 / 検証が成功すると `terminal|pane|kind|session` を永続化します。`init` / 再入 / `rename` / `prompt` の前に `agent get` で再検証し、pane / 識別フィールドの欠落やずれがあれば拒否します。識別の比較は単一の実装で terminal/pane/kind/session を完全に比較します（session の空 ↔ 非空の変化もずれとみなす）。手動ランチャー（`cc`/`ccenv`/`pi`）は `rename` の前に pane の現在のインスタンスが起動時の観測と一致することを確認し、後から入った別のインスタンスを `rename` しません。`rename` 後は同じ基準（起動時の観測または固定済み identity）で完全なフィンガープリントを再確認し、通過して初めて固定して prompt を許可します（`rename` 自体は取り消せないため、ずれた場合も実行済みの 1 回の `rename` は残ります）。
- 副作用の順序：各 `split`/`pane run`/`rename`/`prompt` の前に `pending` を書き込み、戻った後に更新します。`split` が成功したら即座に pane を永続化します。再入時はまず検証し、`UNKNOWN` なら再送せず停止します。「起動前の `agent_pane_busy`」のみ有限回リトライします。
- `agent_prompt_stalled` となった初期化のみ「送信済み・未確認」として記録され、`status` が手動での `get/read` を案内します。`timeout` は送達済み（相手は処理中）として扱い、残りのロールの初期化を続けます。
- 起動時の取得では、各観測（初回を含む）が `blocked`（認可 / 信頼ダイアログ）または `unknown` の場合、同じ待機予算内で再観測し、その状態を抜けてから固定します。`start` が `agent_not_ready`（名前は確保済み）を返した場合も同じ待機に入ります。予算は 1 回の取得あたり `NAKAMA_START_WAIT_SECONDS`（既定 600 秒）で、途中で `unknown`/`blocked` が切り替わってもリセットされません。タイムアウトは起動失敗として扱い、認可待ちのタイムアウトであることを示します。待機中は観測のみで入力は送らず、各ロールにつき 1 回だけ通知します。cc/ccenv/pi の待機時間は `NAKAMA_START_POLL_TRIES` の session ポーリング枠に含めません。
- `init` の `prompt` が `agent_blocked` を返した場合、入力は送信されていません。pending をクリアして非ゼロで終了するので、ダイアログを処理してから `prefix+i`（または `init`）を再実行してください。これは UNKNOWN ではありません。
- 手動ランチャー（cc/ccenv/pi）の session は、プロセスが認識された後に SessionStart フックによって報告されます。起動時の観測は同じ有限ポーリング（`NAKAMA_START_POLL_TRIES`）内で session が現れるのを待ってから永続化し、初回の固定で空 → 非空をずれと判定しないようにします。最後まで報告されなければ空として記録します。
- 固定時に session が空だったロール（codex と agy は最初の prompt 後に session を報告）：`init` の再入時の再検証で、観測された非空の session を identity に一方向で補完できます（terminal/pane/kind は完全一致が必要）。補完後の変化はずれとみなします。この例外は inited 済みで stale でない再入ロールにのみ適用されます。stale になったロールは自動でクリアされず、手動対応（新しいチームを up）が必要です。既知の限界：補完前に同じターミナル・同じ kind の新しいインスタンスに置き換えられた場合は区別できません。
- SIGHUP/SIGINT/SIGTERM を受けると、ディスパッチのチェックポイントを通過済みの Herdr 操作 1 件は完了して永続化され、その後は新しい副作用を開始しません。コマンドは非ゼロで終了し、ロックは通常の終了経路で解放されます。SIGKILL は処理できず、残留ロックは「自動で引き継がない」原則に従いフェイルクローズするため、手動確認の上で削除が必要です。
- `up` の再入は `starting`（新たな書き込みが発生する）経路でのみ protocol/context のハッシュを確認します。launched/initialized 経路は Herdr への書き込みを追加せず、ハッシュは `init` が確認します。
- ユーザーの既存 pane を閉じたり改名したりせず、実行中の古いチームを引き継ぐこともありません。

## コンピューターまたは Herdr の再起動後にチームを復元する

**何が起きるか。** Herdr（またはコンピューター）の再起動後、各ロール pane の `pane_id` と kind は通常維持されますが、`terminal_id` はすべて変わります（アンカーも同様）。
タスク名はクリアされるか、外部ツール（Bridge）によって `<プロジェクト slug>-<terminal ダイジェスト>` に自動改名されることがあります。claude の会話は通常同じものが続き、codex と agy の session は最初の prompt 後にのみ現れます。
この時 `status` ではロールが見えますが、`init` / `prompt` の terminal と名前のチェックが拒否するため、チームはランタイムから使えなくなります。

**手順。**
1. まず読み取り専用のプリフライト（書き込みゼロ）を実行：`nakama rebind --team <id> --preflight`。ロールとアンカーごとに `terminal 旧 → 新`、session とタスク名の差分を出力します。
2. 出力に従って確認引数を加えて実行：`nakama rebind --team <id> [--confirm-session <メンバーキー|anchor>=<session>]...`。`--confirm-anchor <新しい terminal>` は、プリフライトが示した場合（identity のない shell アンカー）にのみ追加します。メンバーキーは O1、W1、W2、A1… の形です（例：`--confirm-session W2=<session>` は 2 番目の Worker の session を確認します）。
   - `--confirm-session` は次の 2 つの場合のみ使います：記録された session が空の補完（例：最初の prompt 前に固定された codex や agy。terminal とタスク名も同時に変わった再起動後を含む）、または元の terminal が変わらずタスク名も元のロール名のままの session の変化（エンジンの前面セッション ID と候補を照合してください）。identity を持つアンカーで、記録済みの非空の session を別の非空の値に置き換える場合は、元の terminal が変わっていないことが必要です。値は今回観測された非空の session と一致する必要があります。
   - Codex のネイティブ圧縮ではセッション ID が維持されます。同じ terminal で ID が変わると、プリフライトは候補と固定 ID の記録を検索し、観測中に固定ファイルが増加するかを確認します。増加が確認できない場合は表示された最終更新時刻と最初に ID の変化を確認した時刻を照合してください。Codex と Claude では固定記録が存在し、候補に対応する一意の記録を確認できない場合、記録の増加にかかわらず承認と中断後の再試行を拒否します。該当するエンジンの記録ディレクトリで前面の ID を確認してください。前面の ID と固定 ID の一致を確認した後、表示された手順で同じ Herdr インスタンスの報告を訂正し、`herdr pane get <pane>` の `agent_session.value` を確認してプリフライトを再実行してください。Herdr 0.9.5 は `--session-start-source resume` に対応します。訂正コマンドはフックの報告順に合わせて新しいナノ秒のシーケンス番号も渡します。ソースまたは番号を省くと成功が返っても記録が更新されない場合があります。
   - `--confirm-anchor` は identity を持たないシェルアンカー専用で、値は今回観測された新しい terminal と一致する必要があります。
   - アンカー pane が閉じられている場合、事前確認はアンカーを照合せず記録もそのまま保持し、メンバーだけを再バインドします。このとき `--confirm-anchor` や `--confirm-session anchor=…` を指定すると未使用として拒否されます。
   - 記録された非空の session が別の非空の値に置き換わる場合、terminal またはタスク名も変化していれば、確認値があっても根拠不足として拒否します。`swap` / `up` でそのメンバーを再作成してください。記録が空の補完はこの限りではありません。
   - `--retire <メンバーキー>`（繰り返し可）は取り戻せない Worker / Advisor（pane が閉じられた、またはセッションが替わった）用です。同じ再バインドの中でそのメンバーを `retired` に移し（`drop` と同じく pane は残し、閉じない）、観測は行わず、他のメンバーは通常どおり再バインドします。Owner は外せず、Worker は少なくとも 1 人残す必要があります。コミット時に `team_rev` は 1 だけ増え、在籍メンバーに `[TEAM_UPDATE]` が保留されるので `init` で配信します。再起動後はアンカーの terminal が変わっているため `drop` はアンカー検査で拒否されます。そのため外す操作を `rebind` に含めています。
3. 再バインド不要（識別と名前がすでに一致）の場合は `再バインド不要` を出力し、状態を書き込みません。繰り返し実行しても完全な no-op で、`team_rev` も監査記録も増えません。

**管理メニューから。** チームが再バインドの候補に見えるとき（再起動後、または実行中にメンバーの session が変わった後）、メニューに `b` が表示されます。同じプリフライトを出力し、明示的な確認が必要な値を一覧し、確認後はまさにその値で `rebind` を実行します。`rebind` は改めて観測し、値が一致しなくなっていれば拒否します。

**拒否条件（いずれも rename ゼロ、状態書き込みゼロ）。** チームが `initialized` でも `launched` でもない（例：`changing`）、pending がある、いずれかのロールが stale または未初期化。pane が読めない。
pane の workspace/tab/cwd が記録と異なる。kind が変わった。観測された session が空、または記録された非空 session が別の非空の値に置き換わり terminal またはタスク名も変化している。タスク名が空でも Bridge の正確な自動名でもない（他者が使用中の可能性）。
対象のタスク名が他の pane に使われている。確認値が観測と異なる、または確認不要なフィールドを指している。拒否時は候補の差分を出力するだけで、新しい identity として書き込むことはありません。失敗したのが Worker / Advisor の場合は `--retire <メンバーキー>` の追加も提案します（提案のみで、自動では外しません）。未完了の rebind 計画がある場合は `init` も拒否します：`rebind` を再実行して照合するか、`rebind --discard-pending` で破棄してください。

**意味は「受け入れ」であり「証明」ではない。** 同じ pane + 同じ kind + 非空の session は、ユーザーが「同じ会話が新しい terminal で再開した」ことを明示的に受け入れたことを示すだけで、同一プロセスや同一の認証情報を証明するものではありません。
CLI では Herdr サーバーの名前空間を証明できません。アンカーの根拠は `pane get` の workspace/tab/cwd の連続性と pane id です。

**実行と中断。** プリフライト通過後、まず完全な計画（旧 / 新の識別、改名ステップ）を `rebind_pending` として永続化し、ロールごとに：改名前に再読込 → `agent rename` → pane とタスク名の両方向で再検証、
各ステップの結果を永続化します。すべての再検証が通過して初めて、現在の identity とアンカーの terminal（および `pane_terminal`）を一括でコミットし、`team_rev` を 1 増やし、pending をクリアして監査記録を追加します。監査（`rebinds`）には操作 id、時刻、結果（`committed` または `discarded`）、確認方法、各ステップの旧 / 新の完全な identity（session の確認前後の値を含む）、アンカーの旧 / 新の terminal を記録し、アンカーが identity を持つ場合はその旧 / 新の完全な identity も記録します。出力の抜粋は記録しません。
`launch_identity` は起動履歴として残し、現在の検証には使いません。途中で失敗・シグナル・不明な結果が発生した場合は pending と完了済みステップを残して非ゼロで終了し、**盲目的なロールバックは行いません**。
実行前とコミット前にはチーム全体を再検証します：安定したチームの条件、計画された各ロールの pane コンテキスト（workspace/tab/cwd）と完全な識別、アンカーのコンテキストと識別（アンカーが変化していない場合も同様）。完了済みのステップも再検証し、改名を再送しないだけです。実行または再開を始める前に、現在の観測が計画上の新しい識別と一致している必要があり、まだ旧識別のままなら停止し（再プリフライトまたは待機）、新たな rename はゼロで、部分的に改名された結果を成功とはみなしません。ずれを検出したら新たな rename の前に停止し、計画と現在の identity を保持します。永続化された計画がチームの記録とフィールド間で矛盾する場合（ステップの欠落や重複、存在しないロール、旧識別の相違、未確認の session 変化など）は破損とみなし、実行もコミットも拒否し、既定値で補完しません。

**部分的な失敗後の手動確認。**
1. `herdr agent get <pane>` と `herdr agent get <name>` で各ロールの pane、terminal、kind、session、タスク名を確認します。
2. 照合を継続できる場合は、元の確認引数を付けて `rebind --team <id>` を再実行します（計画で確認済みの値のみ指定でき、異なれば拒否）。
3. 識別がもはや計画と一致しない場合（例：再度再起動した）は、`rebind --team <id> --discard-pending` で計画を破棄します。識別の記録は変わらず、完了済みの改名は Herdr に残ります。その後もう一度 `--preflight` してから実行してください。
   計画はコミット前に現在の identity を一切変更しないため、破棄は安全です。次のプリフライトは現在の観測に基づいて改めて判断します。

**Bridge との競合。** Herdr の rename には compare-and-swap の意味論がないため、読み取りと改名の間に Bridge が自動命名する可能性を数学的に排除できません。
ずれを検出したら停止して計画を保持します。プラグインは Bridge を追いかけたり変更したりしません。成功しても名前が永久に変わらないとは限らず、その後の `init` / `prompt` は引き続き厳格なルールで検査します。

**状態の互換性。** 登録済みプロジェクトの新しい編組は schema 5 の `context.file` で専用スナップショットを参照します。schema 5 対応 CLI も同じ状態ディレクトリを読み込めます。プロジェクト登録や新規編組で既存チームの状態が移行されることはありません。schema 1〜4 は従来どおり保存時に 5 へ更新されます。プレビュー版で作成した schema 6 のチームは既存の形式と出典ハッシュの確認を維持します。

**自動では行われないこと。** `init` と `up` は再バインドを行いません。`init` は「terminal、名前または session だけが変わった候補」を検出すると `明示的な rebind --team <id> が必要な可能性` を案内するだけで、
stale にせず状態も書き込みません。`status` は読み取り専用で、記録された pane に基づいて観測し、`binding=bound|candidate|unverified`（アンカーにはさらに pane が閉じられたことを示す `closed`）を出力して、ライフサイクルの `status` とバインドの有効性を区別します。`bound` は現在のタスク名が記録されたロール名と一致することも要求し、他者の名前や空の場合は最大でも `unverified` です。`candidate` は候補（同じ pane と kind で terminal、名前または session が変化。実行中の session 漂移も候補です）にすぎず、`rebind` がプリフライトを通過する保証はないため、まず `--preflight` で確認してください。

## Orca 上での実行（初版）

Nakama はチームを Herdr の pane ではなく Orca のターミナルで動かせます。ホストはコマンドごとに選ばれます。

- **`NAKAMA_RUNTIME=herdr|orca`** で明示します。`--team <id>` を取るコマンドは選んだランタイムの中だけでチームを探します。未設定ならそのチームを持つ状態ディレクトリを使い、同じ id が両方にある場合は拒否してこの変数の設定を求めます。チームの新規作成（`up`）でも、ホストをコンテキストから推定できないときはこの変数で選びます。
- **二重コンテキストは拒否します。** Herdr のコンテキスト（`HERDR_PLUGIN_CONTEXT_JSON` / `HERDR_PANE_ID`）と Orca のコンテキスト（`ORCA_TERMINAL_HANDLE`）が両方あると、pane でチームを特定するコマンドは停止して `NAKAMA_RUNTIME` を求めます。コンテキストがあっても読み戻し検証に失敗した場合も拒否し、もう一方のホストへはフォールバックしません。コンテキストがまったくなければ従来どおり Herdr です。
- **初版の対応範囲：** `codex` と `cc`/`ccenv`（claude）のメンバーのみ。他のエンジンは pane を分割する前に拒否します。自動コンパクションはありません（`status` は `auto_compact=disabled(orca_unsupported)` と `ctx=unknown(orca_unsupported)` を表示）。`rebind` もありません（Orca の再起動で handle もターミナル実体も変わるため、`down` して作り直してください）。自動中断もなく、ルールは Owner にユーザーへ手動での中断を依頼させます。Orca では pane が idle であることを証明できないため、作りかけチームの再開は拒否します。
- **init の準備完了と状態：** `up` は Orca 専用の NEXT を表示します。各ロールの agent が `orca agent list` に現れてから `init` を実行します。`agentStatus` は Orca の `working` と `done`（claude と codex で観測されたのはこの 2 つだけ、PR #69 O-4）だけを `working` / `done` に対応付け、他の値と orphaned・未接続の端末は `unknown` のままです。
- **保存場所：** 状態は `<状態ルート>/runtimes/orca/`（schema 7）、タスクディレクトリは `<cwd>/.nakama-orca/<team_id>/` です。Herdr の状態と `<cwd>/.nakama/` には触れないため、同じ id の Herdr チームと Orca チームが互いを上書きすることはありません。`status` と `clean --all` は両方を一覧し、Orca の行には `runtime=orca` が付きます。
- **宛先指定：** メンバーは名前ではなく、検証済みの Orca ターミナル handle で指定します。メンバーは新しいターミナルにエンジンのコマンドを入力して起動し、`init` で改名せずにバインドします。Orca 用のルールは同じテンプレートから生成し、`protocol.md` の Herdr コマンド 4 か所を対応する `orca terminal send` に置き換えます。スナップショットとそのハッシュは置換後のテキストが対象です。

## プロトコルの出典

`prompts/<lang>/{protocol,owner,worker,advisor}.md` は共有プロトコルとロール本文の唯一の正本で、編組時にチームのスナップショットに保存されます。`protocol_version` は選択した言語の `protocol.md` の sha256 です。中国語が原文で、英語と日本語は翻訳です。同じ `<!-- … -->` マーカーを保つ必要があります（テストで検査）。下流でこれらのテンプレートを再利用する場合は、このディレクトリから同期し、出典バージョンを各自で検証してください。手動 Skill の許可はプロジェクトのコンテキストファイルまたは依頼内容に記述し、プロトコル自体は Skill の許可リストを持ちません。

`protocol.md` では、`<!-- role:owner,worker -->` と `<!-- /role -->` の間の行は列挙されたロールにだけ送られ、それ以外はすべてのロールに送られます。`protocol_version` はこれまでどおりファイル全体の sha256 です。`<!-- section:<key> -->` と `<!-- /section -->` の間はオンデマンドの章です。既定の `rules` では出力されず、`rules --section <key>` で指定した章だけを出力します。初期化プロンプトはこのロールのコア規則と章の索引だけを含み、Worker または Advisor が複数いるチームでは `multi` 章も含みます。それ以外の章は初期化の後に必要に応じて読みます。章の標記行は出力されません。

アーキテクチャタスクでは、`architecture` Skill（ユーザー定義、プラグインには含まれません）がインストールされていればロールごとに読み込み、なければ元の引き継ぎ契約で続行してギャップを明記します。プラグインは Skill のインストール、ロール分担の変更、チームの派生を行いません。テンプレートの変更は既存ロールのコンテキストを更新しません。初期化が完了していない古いチームは元のプロトコルハッシュのずれ検査で保護されたままで、状態をクリアして回避することはできません。

ユーザーがいずれかのロールにコンテキスト圧縮を求めた場合は、インストール済みの [`long-task`](https://github.com/forsakesoul/awesome-skills/tree/main/long-task) Skill（ユーザー定義の圧縮 Skill、プラグインには同梱されません）の自動圧縮分岐を使います。本プラグインは既存の責務、一時停止 / 再開の許可、リクエスト状態との接続ルールのみを保持します。バックグラウンド制御は呼び出し元自身のセッションのみを対象とし、未インストールまたは制御プレーンが未対応の場合は復旧情報を保持してギャップを報告します。 Owner と Advisor が閾値で自ら圧縮するのは、プロジェクトのコンテキストファイルまたは依頼で自動圧縮が明示的に許可されている場合に限ります。そうでなければ「閾値に到達、未圧縮」と手動の /compact の入口を報告します。

`status` は各ロール行の末尾にコンテキストの読み値（例：`ctx=412k/1M(41%)`）を出力します。読み値はそのロールの固定 session に対応するネイティブ記録（Claude Code の transcript、Codex の rollout、Pi のセッションファイル、agy の transcript）だけから取り、最新ファイルを推測で選びません。使用量にはそのターンの出力を含みます（Codex は `total_tokens`、Pi はネイティブの計算と同じ、agy は `input_tokens + cache_read_tokens + output_tokens`）。ウィンドウはセッションが報告する値（Codex）、エンジン記法の `[1M]` 接尾辞、`default_profile.model_windows`（最長一致）、本機で実測した表（記録中の実際のモデル、なければ設定のモデル）の順に取り、どれもなければ使用量だけを表示します（`/?`）。圧縮境界の後にまだ新しい使用量がない場合や、記録を一意に特定できない場合は `ctx=unknown(<理由>)` を出力します。観測した識別が固定済みの識別と一致しない場合（セッション、端末、名前が変わった場合）は、古いセッションの読み値を出さず `ctx=unknown(identity_drift)` を出力します。そのロールの閾値に達すると `OVER` を付けます（閾値は設定項目 `compact_pct` を参照）。Owner または Advisor 自身の pane で実行した場合、自ロールが閾値に達していれば stderr にも `WARN` 行を 1 行出力するため、stdout を grep で絞り込んでも見落としません。Worker の起動時にはネイティブ自動圧縮の閾値（Worker の閾値）を設定します：Claude Code は `CLAUDE_AUTOCOMPACT_PCT_OVERRIDE`、Codex はウィンドウから換算した `model_auto_compact_token_limit`（ウィンドウ不明または換算値が 6 万未満なら設定しません）。agy は `AGY_CLI_AUTO_COMPACT_OVERRIDE=40%` を使い、Pi と Qoder は設定しません。Owner と Advisor には、対応エンジンで同じ方法（同じスキップ条件）でフォールバック割合 `compact_pct.fallback`（既定 50%）を設定し、通常はプロトコルに従い `OVER` かつ安全な停止点で long-task により自動圧縮します。実際に設定した割合はそのインスタンスの `native_compact_pct` に記録し、配信時はこの記録があるインスタンスだけ 90% の `context_full` 保護を免除します。古い記録、設定せずに起動したインスタンス、再バインド後のインスタンスは引き続き保護されます。Owner、Advisor 行末の `auto_compact=enabled` は条件がそろっていることを示します（エンジンの使用量が読める、long-task がそのエンジンに対応している、idle 状態が信頼できる、インストール済みの long-task の `compact.py contract` が `input_lock≥1` を報告し `agents` にそのエンジンを含む）。そうでなければ `auto_compact=disabled(<理由>)` を出力します。long-task は任意で、未インストールなら理由は `long_task_missing`、入力ロックに対応していない古い版なら `long_task_outdated`、`agents` にそのエンジンが含まれていなければ `long_task_no_engine`（`agents` のない旧契約は `claude/codex/pi` のみ対応とみなします）になり、ほかの機能には影響しません。圧縮ウィンドウ内のロールには `compacting`、10 分を過ぎても終わらなければ `compaction-stuck` を付けます（ロックは自動で削除しないため、手動で確認してください）。判定はメンバーのエンジンが実際に Skill を読み込む場所（ユーザー、プロジェクト、プラグイン、エンジン設定で宣言されたディレクトリ）から候補を再帰的に展開し（シンボリックリンクをたどり、`long-task` という名前のディレクトリか `SKILL.md` で `name: long-task` を宣言するものを対象とします）、その行の下に `long_task=` として列挙します。信頼できるインストールはすべて上記の条件を満たす必要があり（積集合）、ディレクトリはあるがスクリプトを読めない場合は `long_task_unreadable`、`contract` が終了コード 2 で終わった場合はそのサブコマンドを持たない旧版として扱い（`long_task_outdated`）、タイムアウト・その他の失敗や JSON 以外を出力した場合は `long_task_contract_failed`、`agents` が `null` など配列でない場合は `long_task_no_engine` です。プロジェクト（起動ディレクトリとその親。Git リポジトリ内ではリポジトリのルートまで。Claude Code では起動ディレクトリ配下の各サブディレクトリの `.claude/skills`、Codex ではプロジェクト設定層の `.codex/skills` も含む）、プラグイン、エンジン設定で宣言されたディレクトリに long-task のコピーがある場合や、ユーザー側の入口が実際にはプロジェクトやプラグイン内のファイルを指している場合は、ユーザー側のインストールとバイト単位で同じでも `long_task_untrusted_copy`（一覧では `(untrusted)`）とし、そのコピーは実行しません。ソースはあるが照会できない場合や、Nakama が解析しない Skill ソースがエンジン設定にある場合（agy の `skills.json`、Codex 設定の `project_root_markers` や long-task を無効にし得る `[[skills.config]]` など）、`SKILL.md` の `name` を確定できない場合は `long_task_coverage_unproven`（`(unproven)`）です。判定はロール自身の pane で実行し、その行が `binding=bound` のときだけ行います。他の端末から見た行は表示専用で `other_terminal` となり、閲覧側のインストールも探査しません。ロール自身の端末に Orca のコンテキストもある場合は `dual_context` です。信頼できるインストールは明示指定の `NAKAMA_LONG_TASK_DIR` と、エンジンごとのユーザーディレクトリ（Claude Code は `~/.claude/skills`（`CLAUDE_CONFIG_DIR` に従い、`synced/` と企業管理ディレクトリを含む）、Codex は `~/.codex/skills`（`CODEX_HOME` に従い、`.system/` を含む）、`~/.agents/skills` と `/etc/codex/skills`、agy は `~/.gemini/config/skills` と `~/.agents/skills`）の `long-task` です。Git ルートが HOME の場合（dotfiles リポジトリなど）や、ユーザー側のインストールが現在のリポジトリへのリンクである場合（long-task 自身のリポジトリで編成を開くなど）は、ユーザー側のインストールもプロジェクト内のコピーとみなされ、そのようなリポジトリでは自動圧縮を使えません。セッション中の手動 `/add-dir` や、`--add-dir`、`--plugin-dir` などの起動引数で加わるソースは保証の対象外です（Nakama はメンバー起動時にこれらを渡しません）。詳細は `spec/v1/profiles/herdr.md` を参照してください。

`status` はコンテキストの読み値の後に `idle=<N>m` も付けます。凍結したネイティブ記録（読み値に使う同じファイル）が最後に更新されてからの分数で、ファイルのメタデータだけを読みます（何も書き込みません）。ロールの状態が `idle` または `done` のときだけ表示し、その記録がない場合（Qoder、Orca、記録が読めない・一意でない）、`identity_drift` のとき、ロールが圧縮ウィンドウ内にあるときは表示しません。N がエンジンのプロンプトキャッシュ TTL（Claude、Codex、agy、Pi はいずれも 60 分。Claude と Codex は #73 でローカル実測、agy と Pi は実測なし。コードに固定）を超え、コンテキストが 10% 以上なら `cold` が続きます。mtime はあくまで近似で、`cold` はキャッシュが切れている可能性を示すだけです。今すぐ圧縮が必要という意味ではなく、何の動作も起こしません。

各エンジンの機能（本機で 2026-12-05 に確認。機能はこの表に従ってのみ有効になります）：

| エンジン | 使用量の読み取り | ネイティブ閾値 | long-task | idle の信頼性 | Owner が `/compact` を送れる |
|---|---|---|---|---|---|
| cc / ccenv | ✅ | ✅（発動を確認） | ✅ | ✅ | ✅ |
| codex | ✅ | ✅（0.172.0 で発動を確認） | ✅ | ✅ | ✅ |
| pi | ✅ | ❌（全体またはプロジェクト設定のみ） | ✅ | 未確認 | ✅ |
| agy | ✅ | ✅（`AGY_CLI_AUTO_COMPACT_OVERRIDE`、発動を確認） | ✅ | ✅ | ✅ |
| qoder | ❌ | ❌ | ❌ | ❌ | ❌ |

## テスト

```sh
gofmt -l .
go vet ./...
go test ./...
go build -trimpath -o bin/nakama ./cmd/nakama
```

フィクスチャ `tests/fixtures/agent_get.json` / `pane_get_shell.json` は実際の Herdr 0.9.3 の出力（匿名化済み）です。通常のシェル pane にも `terminal_id` があり、`agent get` の `agent` フィールドが kind、`agent_session.value` が session です。

`plugin_context_invoke.json` は実際の `plugin.action.invoke` 応答の `context` です（注入される `HERDR_PLUGIN_CONTEXT_JSON` と同値であることをソースで確認済み。サンプルは invoke 応答由来で、子プロセスの環境ではありません）。その `tab_label` / `focused_pane_agent` は UI のアクティブタブによるフィールド単位の上書きで、明示的に渡した tab/pane とは一致しないため、プログラムは `focused_pane_id` のみを使います。`agent_start.json` は実際の `up` のアクションログにある native `agent start` の stdout（匿名化済み）で、サンプルとして残しているだけで解析はしません。

## 既知の制限

- バイナリの識別情報は、Git のチェックアウト内で `go build` したバイナリにだけ入ります。`-buildvcs=false`、`go run`、Git の外でのビルドには VCS 情報がないため、`version` は 2 行目を出力しません。リリースパッケージは Git のチェックアウト内でビルドされるため 2 行目を出力しますが、古いバイナリの警告はプラグインルート自体が Git のチェックアウト（`.git` がある）の場合だけ比較するため、リリースのインストールでは警告しません。この確認はコミット済みのリビジョンだけを比較します。ビルド後のコミットしていない変更は検出しません（未コミットの変更を含むツリーからビルドしたバイナリは `version` の 2 行目に注記されます）。
- Herdr サーバーの名前空間は CLI から直接証明できません。アンカーの根拠は `pane get` の `terminal_id` の連続性（init 時 / 既存チームで比較）で代替しており、本ドキュメントはその境界を記載しています。
- `rebind` の改名と Bridge の自動命名の間には解消できない競合ウィンドウがあります（「コンピューターまたは Herdr の再起動後にチームを復元する」を参照）。ずれを検出したら停止して計画を保持します。
- `rebind` の Herdr 呼び出しは偽 herdr ハーネスでのみ検証しています。実際の Herdr 0.9.3 での `agent rename` の戻り値と `plugin action invoke` の引数渡しは、このバージョンではサンプリングしていません。
- `send` と `down` は、Claude Code、Codex、Pi、Qoder のメンバーを使って実際の Herdr 0.9.5 上でエンドツーエンドに実行しました。どのエンジンも引き継ぎを受け取り、作業を行い、自分で `send` を実行して報告しました。ほかに、working の受信者に対する有限の待機とその後の `NOT_SENT`、`--resend`、`--no-deliver` で回答する同期リクエスト、30 件の並行送信も確認しています。実際の Herdr で採取していないもの：メニューからの再バインドと、起動直後の `auto_init` のタイミング。
- プラグインがメンバーの状態について知っていることは、すべて Herdr の状態検出に基づきます。Qoder CLI 1.1.89 は Herdr の検出マニフェストのどのルールにも一致せず、常に `idle` と報告されます。そのため作業中の Qoder にも prompt が届き、`--reply sync` や `init` は prompt が届いていても `agent_prompt_stalled` で終わることがあります（`resolve` で処理します）。Codex はターンの途中で一時的に idle と報告されたことがあるため、`send` は idle を 2 回続けて観測してから配信します。これは窓を狭めるだけで、なくすことはできません。
- Herdr が idle と報告する起動時のダイアログは入力を飲み込みます。pane の画面に `enter … · esc …` 形式のダイアログのフッターがあると `init` は拒否します（Codex でフォルダー信頼、フック確認など 3 種類を確認）。これは画面の文字との照合なので、ほかのダイアログは検出できません。Qoder のフォルダー信頼ダイアログには区別できるフッターがありません。また、起動途中の Codex が初期化 prompt を受け取ったのに返信しなかった例もあります。
- agy 1.5.25 は Herdr 0.9.5 上で transcript 読み取り（`gemini-4-*` ウィンドウ `1,048,576`、`/context` との誤差 ±2% 以内）、Worker のネイティブ閾値発動（`AGY_CLI_AUTO_COMPACT_OVERRIDE=40%` で `CHECKPOINT` 発動を確認、圧縮後ベースライン約 1.9%–2.5% のため `worker` 閾値を継続）、Owner `/compact` + `worker-recovery` 再開、idle 信頼性 4 シナリオ、`--resend --wait-idle` のバックグラウンド再送、および `long-task` による Owner `OVER` 自動圧縮と復旧（圧縮ウィンドウ中の `compacting` 拒否と解除後のバックグラウンド再送を含む）を検証済みです。2 つの送信者が競合した場合、agy は後着メッセージを破棄せず現在ターンの後にキュー投入するため cc より安全ですが、nakama の配信規則自体は変更しません。rebind と `cc/haiku` を使う `tests/live-recovery` 一式はこの回では未実行です。
- `send` は受信者の状態を確認してから配信します。2 つの送信者が同じ受信者を同時に idle と観測すると両方が配信し、2 つ目の prompt は受信者がすでに working のときに届きます。Herdr には「比較してから送信」の仕組みがないため、受信側は引き続き「同じ req は一度だけ進める」というプロトコルの規則に依存します。
- 手動ランチャー（pi/cc/ccenv）の初回固定には「split 時に記録した terminal_id == 最初の agent get の terminal_id」+「kind が期待する種類と一致」+「インスタンスが他者に命名されていない」が必要で、いずれかを満たさなければ UNKNOWN で停止します。唯一の名前互換は外部 Bridge の正確な自動名（プロジェクトディレクトリの slug + terminal_id の SHA-256 先頭 4 桁）で、完全な起動フィンガープリントが一致している間はロール名に置き換えられます。それ以外の名前、起動フィンガープリントの欠落、フィンガープリントのずれは引き続き拒否します。タイムスタンプは作成バッチの区別に使い、この互換は自動命名が init を妨げないためのものです。
- 作りかけのチームの補完は、pane の占有状態が `idle`（`agent_not_found` を確認済み）の場合にのみ起動します。`occupied` と `unknown`（get 失敗 / オブジェクト不完全）はいずれも起動前に非ゼロで終了します。
- `agent start` の応答構造はサンプリングしておらず、取得の根拠にしません。native の識別には常に有限回の `agent get` を使います。

## 未対応

popup / TUI、`startup` / `events`、Owner の交代、`sync`、古いチームの引き継ぎ、CI。
