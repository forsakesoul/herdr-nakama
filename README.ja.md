# Nakama

[English](README.md) | [简体中文](README.zh-CN.md) | 日本語

Nakama は AI コーディングチームのための、役割ベースのマルチエージェント編成です。Owner 1 名が設計と受け入れを担い、Worker 1〜4 名が実装し、任意の Advisor 0〜4 名が独立してレビューします。Nakama はターミナルでもランタイムでもなく、対応するランタイムの中でこれらのチームを動かします。[Herdr](https://herdr.dev) は対応済みのネイティブランタイムで、Nakama はその中でチームの作成、初期化、タスク途中のメンバー追加・削除を行い、コンピューターや Herdr の再起動後には同じチームを復元します。[Orca](https://orca.dev) への対応はプレビューで、Codex と Claude Code のメンバーのみです。[Orca での実行（プレビュー）](#orca-での実行プレビュー) を参照してください。

https://github.com/user-attachments/assets/861b71da-e0f5-4123-bc7f-5a1b3bc27bec

▶ 109 秒の使い方紹介（英語音声）· [中文版](https://github.com/user-attachments/assets/f2b21f2f-da61-4832-9113-158efeb8f4ec) · [プロジェクトページ](https://forsakesoul.github.io/nakama/)

## 図でわかる Nakama（英語版）

![Nakama の概要（英語）：Owner 1 名、Worker 1〜4 名、任意の Advisor 0〜4 名が役割に沿って協働します。Nakama は人数を選んでのチーム作成、初期化、状態確認、再起動後の再バインド、タスク途中のメンバー追加・削除・交代を担います。](docs/media/nakama-overview-en.png)

各メンバーは同じ Herdr タブ内の独立した pane で動作し、役割分担はプロンプトと共有の協働プロトコルで定められます。複数の Worker はそれぞれ重ならない範囲だけを変更します。具体的な操作と復元条件は以下を参照してください。

## なぜ「Nakama」なのか

*Nakama*（仲間）は『ONE PIECE』でルフィが船員を呼ぶ言葉です。部下でも道具でもなく、それぞれが航海の一部を担い、互いに背中を預け合う仲間。それがこのプラグインの作るチームの形です：

- **Owner：船長。** 航路を決めます。調査し、引き継ぎパッケージを確定し、結果を受け入れます。進行中の作業がないときに限り、バージョン番号や純粋なドキュメントの文言といった些細な変更だけを直接書きます。
- **Worker：手を動かす船員。** それ以外のコードを変更します。完了・ブロック・コンテキスト不足のときに自分から報告します。
- **Advisor：航海士。** 任意。方針を検証し、diff を独立にレビューします。

仲間はそれぞれ自分の pane と自分のエンジンで航海し、共有プロトコルがその会話の仕方です。確定した引き継ぎ、NOTICE、誰も他人の代わりに答えないこと。嵐（コンピューターや Herdr の再起動）で船員が散り散りになっても、`nakama rebind` がビブルカードのように一人ひとりを見つけ出します。新しいチームではなく、元の一味のままで。

この名前はオマージュであり、提携を示すものではありません。本プロジェクトは『ONE PIECE』、尾田栄一郎氏、集英社、東映アニメーションとは一切関係がありません。

## herdr-nakama からの移行

リポジトリは [forsakesoul/nakama](https://github.com/forsakesoul/nakama) に移動しました。古い GitHub の URL はリダイレクトされ、古いプロジェクトページも新しいページに転送されます。プラグイン ID `forsakesoul.nakama`、`nakama` CLI、`NAKAMA_*` 変数、設定、状態とタスクディレクトリ、チーム ID、キーバインドは変わらないため、実行中のチームの移行は不要で、ロールバックする内容もありません。

0.0.44 以前のインストールは一度だけアップグレードが必要です。`nakama update` と `version --check` は改名のリダイレクトをたどれないためです。

- GitHub からのインストール：`herdr plugin update forsakesoul.nakama`
- リリースパッケージ：インストールの節のリリースダウンロードコマンドを再実行するか、`NAKAMA_RELEASE_BASE_URL=https://github.com/forsakesoul/nakama nakama update --yes` を実行
- ソースのチェックアウト：任意で `git remote set-url origin https://github.com/forsakesoul/nakama.git` を実行し、`git pull` して再ビルド

## インストール

macOS と Herdr 0.9.3 以降が必要です。下のインストールコマンドは手元でプラグインをビルドするため、Go 1.24 以降が必要です。Go がない場合は、その後のリリースパッケージを使ってください。

```sh
# 1. インストール（manifest のビルドが実行されます）。ローカル開発時は：go build … && herdr plugin link "$PWD" --enabled。git pull のたびに再ビルドしてください
herdr plugin install forsakesoul/nakama
# 2. 非公開設定：両方の設定ファイルがなければ、例から config.local.json を作成（0600）。モデルの別名、pi_provider、cc_env_file はここで設定します。
cfg="$(herdr plugin config-dir forsakesoul.nakama)/config.local.json"
[ -e "$cfg" ] || [ -e "${cfg%/*}/config.json" ] || (umask 077 && mkdir -p "${cfg%/*}" && curl -fsSL https://raw.githubusercontent.com/forsakesoul/nakama/main/config.example.json -o "$cfg.tmp" && mv "$cfg.tmp" "$cfg")
# 3. キーバインドを ~/.config/herdr/config.toml に追記して設定を再読み込み
herdr server reload-config
```

### Go なしで：リリースパッケージを使う

リリースパッケージにはビルド済みのバイナリが含まれるため、Go も clone も不要です：

```sh
arch="$(uname -m | sed 's/x86_64/amd64/')"
dir="$HOME/.local/share/herdr-nakama"
mkdir -p "$dir" && curl -fsSL "https://github.com/forsakesoul/nakama/releases/latest/download/nakama-darwin-$arch.tar.gz" | tar -xz -C "$dir" --strip-components=1
herdr plugin link "$dir" --enabled
```

バージョンを固定するには `latest/download` を `download/v0.0.3` に置き換えます。アップグレードは同じブロックを再実行します。v0.0.3 から提供されます。

キーバインド例（`config.toml`）：

```toml
[[keys.command]]
key = "prefix+u"
type = "plugin_action"
command = "forsakesoul.nakama.pick"
description = "nakama: エンジンを選んで現在の pane をアンカーにチームを作成"

[[keys.command]]
key = "prefix+i"
type = "plugin_action"
command = "forsakesoul.nakama.init"
description = "nakama: init（現在のアンカーのチームを初期化）"
```

## クイックスタート

1. **チームを作る**：プロジェクトディレクトリの pane で `prefix+u` を押し、Owner・Worker・Advisor のエンジンと、Worker / Advisor の人数を順に選びます（Enter で既定値、Advisor は `none` も可）。確認すると、プラグインが現在のタブ内にメンバーごとの pane を分割してエージェントを起動します。
2. **初期化する**：各 pane のエージェントが起動したら（承認ダイアログがあれば先に処理して）、`prefix+i` を押します。各メンバーに役割の説明と協働ルールが届きます。
3. **作業を始める**：Owner の pane で要件を伝えます。Owner がタスクを分けて Worker に渡し、Worker は完了したら報告し、Advisor は依頼に応じてレビューします。

チームの状態を確認：`herdr plugin action invoke status --plugin forsakesoul.nakama`。

## タスク途中でのメンバー変更

チームのいずれかの pane でもう一度 `prefix+u` を押すと、そのチームの管理メニューが開きます：

| キー | 動作 |
|---|---|
| `n` / `a` | Worker / Advisor を追加 |
| `r` / `x` | Worker / Advisor を削除 |
| `w` / `v` | Worker / Advisor を交代（エンジンの変更や、進まないメンバーの入れ替え） |
| `c` | タスク記録を削除 |
| `b` | 再起動後にチームを再バインド（必要なときだけ表示） |
| `d` | チームを解散：状態をアーカイブし、pane は残す |

- 追加または交代のあとは、新しいメンバーの起動を待ってからもう一度 `prefix+i` を押します。新しいメンバーが初期化され、ほかのメンバーには最新のメンバー一覧が届きます。
- 新しいメンバーは現在のタブ内にのみ開きます。Worker は最低 1 名を残し、Worker と Advisor はそれぞれ最大 4 名、Owner は交代できません。
- 削除または交代されたメンバーの pane は残るので、自分で閉じてください。Worker を交代させる前に、旧 Worker が書き込みを止めたことを確認してください。新旧の Worker が同じ範囲を同時に編集するのを防ぐためです。
- 同じロールのメンバーが複数いる場合、削除や交代の前にメンバーキー（例：`W2`）の入力を求められます。

## 再起動後の復元

コンピューターまたは Herdr を再起動すると各 pane の terminal ID が変わるため、チームを使い続けるには再バインドが必要です：

```sh
nakama rebind --team <id> --preflight      # 読み取り専用：変化した点を表示
nakama rebind --team <id> --confirm-anchor <新しいアンカーの terminal>
```

プリフライトの出力に従って確認引数を追加します。元のチームがそのまま戻り、各メンバーの会話も保たれます。拒否条件と部分的に失敗した場合の対処は[リファレンス](docs/reference.ja.md)を参照してください。

Worker または Advisor を取り戻せない場合（pane が閉じられた、またはセッションが別のものに替わった）、プリフライトは拒否し `--retire <メンバーキー>` の追加を提案します。同じ再バインドの中でそのメンバーを外し（pane は残す）、他のメンバーは通常どおり再バインドします。人数は後で `add` で補えます。

チームの任意の pane で `prefix+u` を押して `b` を選ぶこともできます。同じプリフライトを表示し、確認後に観測した値で再バインドします。

## Orca での実行（プレビュー）

Nakama は Orca のターミナルでもチームを作成して動かせます。初版が対応するのは Codex と Claude Code のメンバーのみです。

https://github.com/user-attachments/assets/f6404f73-84cd-421e-a3b9-58ffbfe51fd3

Orca での実行デモ · 55 秒、中国語音声・中国語字幕

- **`nakama` の入手。** Orca には Herdr のプラグインやキー割り当てがないため、コマンドラインから使います。入手方法は[インストール](#インストール)と同じで、[リリースパッケージ](#go-なしでリリースパッケージを使う)か `go build ./cmd/nakama` です。
- **作成と初期化。** プロジェクトのディレクトリで開いた Orca のターミナルで、実際に使えるエンジンを指定して `nakama up --owner <cc/モデル> --worker <codex/モデル:effort>` を実行し、Orca に agent が現れたら `nakama init --team <id>` を実行します。Orca の既定の Codex モデルは一部のアカウントで使えないため、Codex のモデルは必ず明示してください。
- **初版の制限。** 対応は `codex` と `cc`/`ccenv`（Claude Code）のみです。自動圧縮は行いません（`status` は `auto_compact=disabled(orca_unsupported)` と表示します）。`rebind` は使えず、Orca の再起動後は `nakama down` してからチームを作り直します。メンバーの中断は手動です。
- **データの場所。** チームの状態は状態ディレクトリの `runtimes/orca/`、タスク記録はプロジェクト内の `.nakama-orca/<team id>/` にあります。どちらも Herdr のチームとは分離されており、同名の Herdr チームと Orca チームが互いを上書きすることはありません。
- **Herdr と Orca の併用。** Orca のターミナル内で Herdr も起動した場合や、Herdr と Orca に同名のチームがある場合は、`NAKAMA_RUNTIME=herdr` または `NAKAMA_RUNTIME=orca` でホストを指定します。

詳細と拒否条件はリファレンスの [Orca 上での実行（初版）](docs/reference.ja.md#orca-上での実行初版) を参照してください。

## タスク記録

各チームはプロジェクト内に `.nakama/<チームID>/` ディレクトリを持ち、引き継ぎ、報告、レビュー結論を保存します。既定で Git の対象外です。タスクが終わっても自動では削除されません。あなたが許可したときだけ Owner が削除し、管理メニューの `c` や `nakama clean` で自分で削除することもできます。 メンバー同士は `nakama send` でメッセージをやり取りします。このコマンドが各メッセージに番号を付け、本文をここに保存し、届いたかどうかを台帳に記録します。`nakama status` は、まだ回答のないリクエストと届いていないメッセージを一覧します。

## 設定

設定ディレクトリ：`$HERDR_PLUGIN_CONFIG_DIR`（Herdr が注入）、なければ `${XDG_CONFIG_HOME:-$HOME/.config}/nakama`。
[config.example.json](config.example.json) をこのディレクトリの `config.local.json` にコピーし、ロールの既定値、モデルの別名、provider、ローカルパスを設定します。`config.local.json` がなければ、同じディレクトリの既存の `config.json` を読み込みます。

- エンジンは `<launcher>/<model>[:effort]` の形式か、`engine_map` に定義した短縮名で指定します。
- `projects` では、リポジトリごとにチーム名の接頭辞と、初期化時に全メンバーへ渡すプロジェクト背景ファイルを設定します。 Owner/Advisor が閾値に達したときに自分でネイティブ圧縮するには、プロジェクトのコンテキストファイルまたは依頼でその許可を明示してください。明示がない場合は、閾値に達したことと手動の /compact の入口を報告するだけです。
- 初回の編組時に、コンテキストを生成して関連リポジトリを登録する `nakama project init` コマンドが表示されます。関連を解除するには `nakama project unlink` を使います。 [プロジェクトコンテキストと関連リポジトリ](docs/reference.ja.md#プロジェクトコンテキストと関連リポジトリ)
- `default_profile.auto_init: true` にすると、チームの作成やメンバーの追加・交代の直後に続けて初期化します。既定ではオフで、先に各 pane のモデルと権限を確認できます。
- 画面とプロンプトの言語は `NAKAMA_LANG=en|zh|ja` で決まり、未設定の場合はシステムのロケールに従います。Herdr を起動する環境で設定してください。
- ランチャーごとの詳細（`pi` の provider、`ccenv`、Claude モデルのプリセット）は[リファレンス](docs/reference.ja.md)にあります。

プロジェクトコンテキストとリポジトリをまたぐ編組 · 49 秒、中国語音声・字幕

https://github.com/user-attachments/assets/17e57c2f-5797-4bd9-993b-0c3ef1a781c2

## コマンド

```sh
nakama up [--owner E] [--worker E] [--workers N] [--advisor E|none] [--advisors N] [--pane P] [--cwd C]
nakama init --team <id>
nakama status [--team <id>]
nakama rebind --team <id> [--preflight | --discard-pending] [--confirm-session <メンバーキー|anchor>=<session>]... [--confirm-anchor <terminal>] [--retire <メンバーキー>]...
nakama add --team <id> [--role worker|advisor] [--engine E]
nakama drop --team <id> [--role worker|advisor] [--instance N]
nakama swap --team <id> --role worker|advisor [--instance N] [--engine E]
nakama clean [--team <id>] [--task <task_id>]... [--all] [--yes] [--force]
nakama send --team <id> --task <task_id> --to <メンバーキー> --title <タイトル> --file <本文ファイル> [...]
nakama rules --team <id> [--from <メンバーキー>] [--section <章>]   # 本ロールのルールを読み直す（読み取りのみ）。--section で指定したオンデマンドの章だけ取得
nakama down --team <id> [--yes]
nakama resolve --team <id> --delivered | --not-delivered
nakama version [--check]
nakama update [--check] [--yes]
```

## アップグレード

現在のバージョンと最新リリースは `herdr plugin action invoke version --plugin forsakesoul.nakama` で確認でき、`update` アクション（またはプラグインディレクトリで `bin/nakama update`）でアップグレードします。方法はインストール方法によって変わります。GitHub からインストールした場合は `herdr plugin update` に任せます。link したリリースパッケージは、新しいパッケージをダウンロードし、`SHA256SUMS` で検証してからその場で置き換えます。ソースのチェックアウトは変更せず、`git pull` して再ビルドするよう案内します。link したソースのチェックアウトは `git pull` のたびに再ビルドが必要です。再ビルドするまで、すべての `nakama` コマンドがバイナリがチェックアウトより古いことを stderr で警告します。互換性のない変更ではマイナーバージョンを上げます（`0.0.x → 0.1.0`）。アップグレードや上記の警告はそのときリリースノートを案内するので、読んでから既存のチームを使い続けてください。アップグレード後は `herdr server reload-config` を実行してください。

0.0.16 で作成したチームは共有プロトコルとロールテンプレートを保持します。旧チームで差異が出たら、編組時の信頼できる版から `nakama restore-rules --team <id> --from /path/to/trusted-old-copy/prompts/ja` で復元し、元の `rules` を対象メンバーの pane で再実行してください。

## その他

- [リファレンス](docs/reference.ja.md)：設定の全項目、コマンドの詳細、状態と安全性、再起動後の復元に関する全ルール、プロトコルの出典、テスト、既知の制限。
- [共有プロトコルとロール用プロンプト](prompts/ja/)：各ロールが実際に受け取る内容。
- [プロジェクトページ](https://forsakesoul.github.io/nakama/)
- コミュニティリンク：[LINUX DO](https://linux.do/)

## 謝辞

- [Herdr](https://herdr.dev)（[herdrdev/herdr](https://github.com/herdrdev/herdr)、Apache-2.0）：Nakama が動作するコーディングエージェント向けターミナルマルチプレクサ。pane、エージェント、改名の操作はすべてその CLI を経由します。
- [Orca](https://orca.dev)（[stablyai/orca](https://github.com/stablyai/orca)、MIT）：Nakama がプレビューとして動作できるエージェント向けターミナルワークスペース。メンバーはその CLI 経由で操作します。
- [motion-use](https://github.com/leeguooooo/motion-use)（MIT）：使い方動画の構成とレンダリングに使用。字幕・画面テキスト・ナレーションの検査も含みます。
- [Azure AI Speech](https://azure.microsoft.com/products/ai-services/ai-speech)：動画ナレーションのニューラル音声合成。

## ライセンス

[MIT](LICENSE)
