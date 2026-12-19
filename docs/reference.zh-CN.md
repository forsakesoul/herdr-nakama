# Nakama 参考文档

[English](reference.md) | 简体中文

本页收录配置、命令、状态与恢复的完整规则，面向需要排查问题或了解实现约束的读者。入门请看 [README](../README.zh-CN.md)。

## 引擎选择界面与 `up`

在目标 pane 按 `prefix+u` 弹出引擎选择界面（overlay）：依次选 Owner 引擎、Worker 引擎、Worker 数量（1–4），再选 Advisor 引擎，仅当 Advisor 不为 `none` 时再问 Advisor 数量（1–4）（回车取默认，可输入 `engine_map` 简写或完整的 `<launcher>/<model>[:effort]`，Advisor 可填 `none`），确认摘要后以按键时聚焦的 pane 为锚点建组；`Ctrl-C` 取消（确认前不会产生任何建组副作用）。该 pane 是某个编组的锚点或角色 pane 时，显示该编组的管理菜单（增减或替换 Worker / Advisor、清理任务目录，见「中途增减与替换角色」）。例外：Herdr 会把已关闭 workspace 的 pane ID 分给新 pane。只有当该 pane 的 terminal 与编组记录不同，且编组记录的其余 pane 都能被正向确认为已不在（已关闭、被 pick 覆盖层自身占用，或目录与旧锚点不同的空闲新 shell）时，才判定为遗留的旧编组。被覆盖层占用的 ID 也须确认换了 terminal；当前 pane 是成员而非锚点时，该成员也不能仍有 agent，锚点上的 agent 不影响判定。确认后，遗留的旧编组提示解散（归档）并直接进入新建。任何证据不足（原 terminal、查询失败、缺记录、同目录新 shell、仍有 agent）都保留管理菜单，不据此猜测归档。重启后成员 pane 仍在，不会命中。在册实例的引擎仍然冻结，换模型即替换实例。新建流程只新建：确认期间该 pane 若已出现任何编组（含半组）也一律拒绝，不恢复、不接管；建组执行期间收到信号会让在途操作落盘后直接非零退出，不再停在结果页。核对 agent 起好后按 `prefix+i` 初始化；结果用 `herdr plugin action invoke status --plugin forsakesoul.nakama` 或 `herdr plugin log list --plugin forsakesoul.nakama` 查看。

> `up` action 仍保留原行为（按 `default_profile` 批量建组，或 CLI 传 `--owner/--worker/--advisor`），也用于半组恢复。命令行 `herdr plugin action invoke up/init/pick` 不携带调用方 pane，会以 UI 当前聚焦 pane 为锚点，所以 `pick` / `up` / `init` 请用快捷键（或在目标 pane 获得焦点时触发）。

## 依赖

- macOS
- Go 工具链（构建二进制用，go.mod 声明 1.24）、`git`
- 不引入 Ruby / YAML / jq（共享协议与角色提示词为 `prompts/<lang>/*.md`）

## 目录

```
herdr-plugin.toml       manifest（actions: up / init / status / rebind / version / update / pick；pane: picker；add / drop / swap / clean 经管理菜单或命令行使用）
cmd/nakama/      实现（package main：config / engine / state / lock / identity / prompts / team …）
bin/nakama       构建产物（不入库，见下）
prompts/{en,zh}/      各语言的 protocol.md + owner.md / worker.md / advisor.md
config.example.json     配置示例（不含任何个人 provider / 凭据）
cmd/nakama/*_test.go  go test（测试二进制自身充当假 herdr，记录 argv 为 JSON 行）
tests/fixtures/         真实 Herdr 0.9.3 输出（脱敏）
```

## 构建、安装 / 链接（本仓库不自带安装动作）

清单的 `[[build]]` 只在 `herdr plugin install` 时执行；`herdr plugin link` 只注册、**不构建**（Herdr 0.9.3 `plugin.rs`）。本地 link 前须先手动运行同一条构建命令：

```sh
go build -trimpath -o bin/nakama ./cmd/nakama
herdr plugin link /path/to/nakama
herdr plugin action list --plugin forsakesoul.nakama
```

`up` / `init` 需要 pane 上下文（`contexts = ["pane"]`），`status` 为全局只读。

维护者：发版时在 PR 中修改 `herdr-plugin.toml` 的 `version`。PR 合并到 `main` 后，`.github/workflows/release.yml` 会自动创建 `v<version>` 的 release 并上传安装包，无需手动打 tag。

## 配置

配置目录：`$HERDR_PLUGIN_CONFIG_DIR`（Herdr 注入），否则 `${XDG_CONFIG_HOME:-$HOME/.config}/nakama`。
将 [config.example.json](../config.example.json) 复制到该目录下的 `config.local.json`，在本地填写角色默认值、模型别名、provider 和路径。缺少 `config.local.json` 时，Nakama 会读取同目录下已有的 `config.json`。

- **语言**：CLI 输出与 agent 提示词按 `NAKAMA_LANG=en|zh` 选择，未设置时依次看 `LC_ALL` / `LC_MESSAGES` / `LANG`（`zh*`），否则为英文。该变量由插件进程读取，需设置在启动 Herdr 的环境里。新组保存 `up` 时所选语言的模板。还没有快照的旧组仍需使用原语言。
- 参数优先级：CLI > `default_profile` > 内置中立默认（缺配置则报错，不内置个人 provider）。
- **`compact_pct`**：`default_profile.compact_pct` 按角色设置整理阈值（占有效窗口的百分比，1–90 的整数），如 `{"owner": 35, "advisor": 30, "advisor_codex": 45, "worker": 40, "worker_codex": 60}`；未写的角色用缺省值，缺省即这五个数。`advisor_codex` 只用于 Codex 引擎的 Advisor，其余 Advisor 用 `advisor`。#44 实测：gpt-6.3-astra（窗口 258k）的 Advisor 在 30% 下压缩间隔中位 16 分钟。`worker_codex` 只用于 Codex 引擎的 Worker，其余 Worker 用 `worker`：Codex 压缩后基线约占窗口 15%（Claude 约 2%），同样按 40% 时 Codex Worker 每 5–8 分钟就压缩一次（#44 实测）。Owner 的缺省原为 20%，#44 实测 Claude Owner 很少在 20% 整理、多由 50% 兜底压缩，因此改为 35%。升级提示：旧配置若只写了 `fallback` 且不大于 35，须同时写上 `"owner": 20`（或把 `fallback` 调到 35 以上），否则 `up` 会报错。Codex Advisor 不再跟随全局 `advisor`：想保持原值，写 `advisor_codex`（或在引擎条目里写 `advisor`，Codex 条目的 `advisor` 同时设置 `advisor_codex`）。显式的 `advisor_codex` 须小于有效 `fallback`；未写而取缺省值时，会截断为有效 `fallback` − 1，因此缺省值不会让 `up` 报错。全局显式的 `advisor_codex` 先与全局 `fallback` 独立校验；需要更高的阈值时，在 Codex 条目里同时写 `advisor` 和 `fallback`。`status` 每次读取配置，改了立即作用于 `OVER` 判定，不必重新建组；但对启动时已注入兜底的 Owner、Advisor，其 `OVER` 阈值不会超过该实例实际兜底减 1，避免引擎抢先压缩。Worker 的原生阈值在启动时注入，改了要对新启动的 Worker 才生效。`fallback`（缺省 50）是 Owner、Advisor 启动时注入的原生自动压缩兜底比例：平时由它们在安全停点经 long-task 按上面的阈值整理，漏了整理（如长时间与用户直接对话、没去看读数）时由引擎在该比例自行压缩；须大于 `owner` 与 `advisor`（显式的 `advisor_codex` 也须小于它），同样只对新启动的角色生效。不合法的值（非对象、未知键、超出 1–90、非整数、`fallback` 不大于 `owner`/`advisor`）会让 `up` 直接报错；`status` 遇到时回落缺省值。`default_profile.compact_pct_by_engine` 可再按引擎覆盖：对象，键为角色完整引擎串的非空前缀（如 `cc/haiku`、`codex/gpt-6-luna`、`agy/gemini-4-`），值为对象，键只能是 `owner`、`worker`、`advisor`、`fallback`（1–90 的整数），如 `{"codex/": {"worker": 45}, "cc/haiku": {"owner": 20, "fallback": 70}}`。取匹配的最长前缀条目；条目里的角色键优先于 `compact_pct`，后者优先于缺省值。Codex Worker 在条目里写 `worker`（条目内不允许 `worker_codex`），条目没写 `worker` 时仍用 `compact_pct.worker_codex`。Codex Advisor 在条目里写的 `advisor` 同时设置 `advisor_codex`。Owner、Advisor 启动时注入的 `fallback` 按其自身引擎的条目解析。每个条目合并后的有效 `fallback` 仍须大于有效的 `owner` 与 `advisor`。条目不合法会让 `up` 报错，`status` 则忽略该配置。`default_profile.model_windows` 登记模型窗口：对象，键为模型名前缀（与记录中的实际模型或配置模型比较，语义同内置表），值为正整数 token 数；优先于内置表（最长前缀胜出），但不优先于引擎的 `[1M]` 后缀和会话自报窗口；Codex 注入的 `model_auto_compact_token_limit` 随之变化。不合法会让 `up` 报错，`status` 则忽略该配置。JSON 不支持注释，需要记下取值原因时可加一个本插件不读取的键，例如 `"_compact_pct_note": "…"`。
- **`auto_init`**：`default_profile.auto_init: true` 时，`up`（新建编组）与 `add` / `swap` 在启动成功后先释放自己的锁，再接着执行 `init`。默认关闭：分两步是为了让你在任何 prompt 发出前先核对各 pane 的模型和权限。用 `up` 恢复的半组不会自动初始化。
- 引擎写法：`<launcher>/<model>[:effort]`，或 `engine_map` 的简写。
- 本地未配置 `cc` 别名时，直接输入 `cc` 会使用本机 Claude Code 的默认模型和 effort。`cc/<model>` 指定模型，effort 由 Claude 决定，也可显式指定。Codex 和 Pi 省略 effort 时使用 `medium`。
- **provider**：`pi` 角色的 provider 由 `default_profile.pi_provider` 提供（私有，勿入库）；缺则 `up` 在任何 split 之前拒绝。
- **`ccenv` 启动器**：先在 pane 里 `source` 一个 env 文件（例如设置 `ANTHROPIC_BASE_URL` 等指向自建网关），再启动 `cc --model <model>`；`model` 必填、不接受 effort。`default_profile.cc_env_file` 指向本机普通可读文件；`up` 前校验（`-f` 且 `-r`，不读内容、不打印值），目录路径即拒绝。source 失败（含 `return` 非零）时保留非零、不启动 `cc`。启动时该路径会出现在**对应 panes 的命令文本**里（路径不是密钥），env 文件**内容**绝不会被拼入命令/状态/prompt/日志。
- **命名的 `ccenv` 环境**：`ccenv.<名称>/<model>` 从 `default_profile.cc_env_files.<名称>` 加载独立的私有 env 文件。缺少该配置会在创建 pane 前报错。
- **`agy` 启动器**：`agy/<model>`，即 Google Antigravity CLI。`model` 必填。nakama 不传 `--effort`，档位通过模型 id 选择（用 `agy models` 查看）；`agy/<model>:<effort>` 与带窗口后缀的 `agy/<model>[1M]` 写法都会被拒绝。与 cc、pi 一样用 `pane run` 在 pane 中启动、初始化时再改名绑定（这样 Worker 才能带上环境变量），带 `--dangerously-skip-permissions`，状态栏显示 `auto` 属正常。首次在新目录启动会弹信任对话框，Herdr 报 `blocked`，启动取证在等待预算内等用户在 pane 中确认。
- 直接配置的相对 `context_file` 以所属 Git 工作树根目录为基准，非 Git 目录以建组目录为基准。
- 未登记项目的编组沿用原有校验：`init` 和 `rules` 检查源文件与协议摘要。

### 项目上下文与跨仓关联

在入口仓执行以下命令。单仓只传 `.`，跨仓再加其他仓库路径。普通终端先指定与 Herdr 相同的配置目录。 若 PATH 中找不到 `nakama`，可直接使用首次提示中的可执行文件绝对路径。

```sh
export HERDR_PLUGIN_CONFIG_DIR="$(herdr plugin config-dir forsakesoul.nakama)"
nakama project init . ../portal
```

命令输出各仓可编辑的 `projects/<标识>/context.md` 的绝对路径和双向关联表 `projects/relations.json`。标识来自本地 Git 公共目录，同一仓库的 worktree 共享约束，独立克隆分别登记。再次登记保留人工补充的正文和已有关系，并更新所传仓库的工作树路径。既有的 `projects.<仓名>.context_file` 也会加载。

新建的 `context.md` 含「长期约定」「已否决方案」两个空节，供确认后的跨任务约定与已否决方案使用；已有文件不会被改写。确认后的条目由用户，或另获写权限的执行者，在编组外编辑该绝对路径应用；新建编组生效。

首次在尚未登记的 Git 仓库建组时，选择界面和 `up` 会显示生成命令，可以先退出登记，也可直接建组。默认只加载入口仓。跨仓任务在选择界面确认列出的关联仓，或用 `nakama up --related` 加载直接关联的仓库。入口仓使用当前 worktree，关联仓使用登记的 worktree。

在角色 pane 运行 `nakama rules --team <id>` 可核对工作树、规则来源和正文。已登记的项目在建组时将选定的上下文写入状态目录 `project-contexts/` 下的组专属文件（0600），随编组记录保留。修改或删除全局上下文、重新登记仓库，只影响之后新建的组。各目标工作树内另外引用的 `AGENTS.md` 仍按项目规则读取。

已有 `projects` 配置的仓库可一次执行 `nakama project init . ../portal` 登记关联，原有 `context_file` 会一并加载。要解除这两个仓库的关联，运行 `nakama project unlink . ../portal`。对端已经删除时可用登记时显示的工作树路径。该命令只移除这一对仓库的双向关联，保留各自手写的上下文和其他关联。

`--related` 只在新建编组时选择范围；已有组继续使用原快照。索引损坏时，单仓模式会提示原因并读取本仓已有的上下文，跨仓模式会拒绝加载有问题的关系。若整个 `relations.json` 已无法解析，先将损坏文件移到其他路径保留，再从备份恢复或按需要重新登记。关联仓库不授予写入、提交、推送或部署权限。

### Claude 日常编组

参考 [Claude 模型选择指南](https://claude.dev/blog/which-claude-model-should-you-build-with/)（2026-11-09），结合本项目 Owner / Worker / Advisor 分工：Owner 与 Advisor 用 Opus / medium 负责设计裁决和审查，日常 Worker 按本项目偏好用 Haiku / medium。指南对明确范围的编码推荐 Sonnet；这里以 Haiku 为日常起点，必须保留完整验证，复杂任务在建组前评估 Sonnet / Opus。

将 `config.example.json` 中的 `default_profile.engine_map.claude` 合入上述 Herdr 插件配置后，在目标 pane 按 `prefix+u`，为 Owner / Worker / Advisor 分别填 `claude`，确认摘要后建组；启动核对完成再按 `prefix+i` 初始化。通过插件选择界面使用，保持配置与状态目录一致。

输入 `claude` 即可为该角色使用此预设，启动后核对实际模型与 effort。无需独立审查时在 Advisor 栏填 `none`。需要更强的执行模型时，可在 Worker 栏填 `cc/sonnet:medium` 或 `cc/opus:medium`。网关和 Pi 的模型可用性按实际 provider 核对。

失败验证、模型升级及调整授权遵循[共享协议中的 Claude 规则](../prompts/zh/protocol.md)。在册实例的引擎保持冻结；需要调整时，在安全停点交接后替换该角色实例（见「中途增减与替换角色」），或按协议在新 pane 建组。

### 升级与规则恢复

新组将 `protocol.md`、`owner.md`、`worker.md`、`advisor.md` 保存到状态目录的 `rule-snapshots/<team-id>.json`。初始化、`rules`、`rules --section` 和成员变更都读取本组校验过的快照。升级后的模板用于之后创建的组。

旧组遇到协议漂移时，找到建组时的可信源码或安装备份，选取含上述四个文件的原语言目录。使用与原组一致的插件状态目录执行下方命令（报错会打印实际命令前缀）。Nakama 核对原协议的完整 SHA-256，只为指定组保存快照。旧记录没有角色模板摘要，四个文件都须来自可信的原版本。已有完整快照的组还须匹配整包摘要。命令可重复执行，恢复后各成员重读原来的 `rules` 即可。

```sh
nakama restore-rules --team <id> --from /path/to/trusted-old-copy/prompts/zh
```

## 用法

```sh
nakama project init [REPO ...]
nakama project unlink REPO PEER
nakama up [--related] [--owner E] [--worker E] [--workers N] [--advisor E|none] [--advisors N] [--roles ow|oaw|…] [--handoff FILE|-] [--pane P] [--cwd C]
nakama init --team <id> [--pane P] [--cwd C]
nakama status [--team <id>] [--repo]
nakama rebind --team <id> [--preflight | --discard-pending] [--confirm-session <成员键|anchor>=<session>]... [--confirm-anchor <terminal>] [--retire <成员键>]...
nakama add --team <id> [--role worker|advisor] [--engine E]
nakama drop --team <id> [--role worker|advisor] [--instance N]
nakama swap --team <id> --role worker|advisor [--instance N] [--engine E]
nakama clean [--team <id>] [--task <task_id>]... [--all] [--yes] [--force]
nakama send --team <id> --task <task_id> --to <成员键> --title <标题> --file <正文文件> [--status DONE|BLOCKED|CONTEXT_READY] [--responds-to <req>] [--reply sync|async] [--set key=value]... [--no-deliver] [--from <成员键>]
nakama send --team <id> --resend <req> [--to <成员键>] [--from <成员键>]
nakama send --team <id> --task <task_id> --to-team <编组> --title <标题> --file <正文文件> [--reply async]
nakama send --team <id> --task <task_id> --to-team <编组> --responds-to <req> --status DONE|BLOCKED --title <标题> --file <正文文件>
nakama rules --team <id> [--from <成员键>] [--section <章节>[,<章节>] | --initial]
nakama restore-rules --team <id> --from <old-prompts-language-dir>
nakama down --team <id> [--yes]
nakama resolve --team <id> --delivered | --not-delivered
nakama version [--check]
nakama update [--check] [--yes]
```

- **`up --roles <字母组合>`**：恰好一个 `o`，至少一个 `w`，任意个 `a`（各不超过 4），顺序不限（`ow`、`oaw`、`oww`、`oaaw`）。不能与 `--workers` / `--advisors` 同用；含 `a` 时不能用 `--advisor none`；不含 `a` 时不能用 `--advisor <引擎>`。含 `a` 但没有可用的 Advisor 引擎时，`up` 在创建任何 pane 之前失败。同类多个实例共用一个引擎，要用不同引擎请用 `nakama add --engine`。在交互终端中，`up --roles` 会询问命令行未指定引擎的每个角色（回车取配置默认值）；stdin 不是终端（如 Agent 的 shell 工具、`--handoff -`）时不询问，沿用配置默认值，`== Team: owner=… ==` 行会显示实际采用的引擎。
- **`status` 交接行**：标记等待投递时显示 `交接：待投`；凭据存在后显示 `交接：已投`；投递结果不明（UNKNOWN）时优先显示 `交接：结果不明（UNKNOWN）` 并给出 `resolve` 提示。只看不到标记不能判定已投。
- **`down` / `clean` 不删除 `handoffs/`**（快照是私有任务正文）：不再需要时手动删除 `$HERDR_PLUGIN_STATE_DIR/handoffs/<编组>.*`。用同一 id 新建编组时会先清掉旧的交接文件。
- **`up --handoff <文件|->`**：把首个任务交给 Owner。内容在创建任何东西之前读取（最多 256 KiB，按字节原样保存）；空内容、不可读或超限都会零副作用失败。带 `--handoff` 建组时即使 `auto_init` 为 false 也会自动初始化。READY 之后，插件给 Owner 发送一条简短的 `[HANDOFF]` 消息，指向状态目录中的私有快照（`handoffs/<编组>.md`，权限 0600），并附 sha256 与字节数；正文本身不会出现在命令行或其他成员的上下文中，Worker 与 Advisor 不会收到。之后经 `nakama init --team <id>` 重试时读取的是快照，而不是原文件。Owner 忙时最多等待 90 秒，标记保留、命令非零退出，之后由 `init --team <id>` 再投。投递结果不明时记为 UNKNOWN：先到 Owner 的 pane 核对，已收到则执行 `nakama resolve --team <id> --delivered`，未收到则执行 `--not-delivered`（下次 `init` 会重新发送）。
- 对已有编组或半组的 pane，`--roles` 与 `--handoff` 零副作用拒绝；续建半组请用不带新参数的 `up`。
- **Agent 中调用**：`up` 与 `init` 连续执行可能超过前台工具的超时。请放到后台运行（Claude Code 用 Bash 的 `run_in_background`，或设置足够长的 timeout），之后看退出码与 `nakama status`。不要重跑带任务正文的 `up`；按提示执行 `init --team` 或 `resolve`。

```sh
nakama up --roles oaw --advisor cc --handoff ./task.md
printf '%s\n' '任务正文' | nakama up --roles ow --handoff -
```
- **`version` / `update`**：`version` 输出插件根目录 `herdr-plugin.toml` 里的 `version`，不联网；加 `--check` 才查询最新发布。`update` 先向 Herdr 查询安装方式：从 GitHub 安装的执行 `herdr plugin update`；源码检出（插件根有 `.git`）拒绝并给出应执行的命令；link 的发布包则下载本机架构的安装包，按该发布的 `SHA256SUMS` 校验（只保证完整性，不是签名），解到插件根旁边后逐项换入，不属于安装包的文件保留。非交互环境需要 `--yes`；共享协议有变化时会提示；只升级、不降级。二进制带 VCS 信息时，`version` 还会输出第二行 `binary <构建提交前 12 位>`（构建时有未提交改动会注明）；任何子命令发现该提交与源码树 `HEAD` 不一致时都在 stderr 告警（`pick` 的 overlay 内则与其余输出一起显示），给出两个短 rev、插件目录与重建命令 `go build -trimpath -o bin/nakama ./cmd/nakama`，并提醒 Agent 不要自行重建、只告知用户。不兼容变更升 minor 版本（1.0 起升 major）：`update`、`version --check` 或过期告警发现跨越这类版本（如 `0.0.x → 0.1.0`）时，会在 stderr 另给一行告警并附目标版本的发布说明链接；`update` 在请求确认或拒绝源码检出之前就给出。过期告警比对所用的二进制版本号取自其构建提交里的清单。告警不改变退出码，也不阻断任何命令。两者也都是插件 action（`version`、`update`）。
- 新组命名：`<项目短名 ≤8>_<12hex>`，未匹配时使用 `task_`；后缀由纳秒时间戳与 6 字节密码学随机数混合，经 SHA-256 取前 6 字节生成，保持外部工具可识别的固定格式。角色名 `<prefix>_design/_execute/_advisor`，全名 ≤32；已有组继续沿用原名。
- 锚点 pane/cwd 取自注入上下文（`HERDR_PLUGIN_CONTEXT_JSON` / `HERDR_PANE_ID`），并用 `herdr pane get/current` 只读核对；**不以插件根 `$PWD` 当项目目录**，无法确定则拒绝。
- 所有 Herdr 调用走 `HERDR_BIN_PATH`（缺省 `herdr`），argv 逐参数，不 eval、不拼 shell。
- `split` 一律显式 `--pane/--cwd/--no-focus`。
- split 出新 pane 后（`up`、`add`、`swap`），用 `pane rename` 把它的标签设为成员键（O1、A1…、W1…）。标签只作显示：Nakama 不读它，也与投递所用的 agent 名字无关。只在 split 时设一次，之后手动改的标签会保留。设置失败只给警告，编组照常进行。
- 角色启动后若停在授权/信任对话框，`up` 会等待你在该 pane 完成授权；每个角色的一次取证只有一个等待上限 `NAKAMA_START_WAIT_SECONDS`（缺省 600 秒），等待期间不发送任何输入。
- `init` 的锚点可以是任一编组角色 pane：焦点在角色 pane 时按 pane 找所属编组，并先核验调用者仍是该组的对应角色实例（只读，任何 prompt/rename 前拒绝）；同时命中多个编组时报错，须用 `--team` 指定。`up` 仍只按锚点 pane 判断已有编组；`pick` 在锚点或角色 pane 上都会进入该编组的管理菜单。 已有成员 pane 不能作为新组的锚点。

## 中途增减与替换角色

编组初始化之后，可以增减或替换 Worker / Advisor，包括卡住的成员。Owner 不可替换。一个编组包含 1 个 Owner、1–4 个 Worker 与 0–4 个 Advisor（默认 1 个 Worker；Advisor 引擎不为 `none` 时默认 1 个 Advisor，否则没有）；人数上限针对同时在册的成员，不限制实例号。同类有多个成员时，`swap` 与 `drop` 须指定 `--instance N`。新 pane 一律在锚点所在的 tab 内 split；无法核验时停止操作，不新开 tab 或窗口。

- **入口**：在锚点或任一角色 pane 按 `prefix+u`，已有编组时显示管理菜单（`i` 续建或初始化未完成的编组、补投待投的 `[TEAM_UPDATE]`，`a` 添加 Advisor、`n` 添加 Worker、`x` 移除 Advisor、`r` 移除 Worker（不可移除最后一个）、`v` 替换 Advisor、`w` 替换 Worker、`c` 清理任务目录；同类有多个成员时菜单输入成员键如 `W2`，命令行 `--instance` 则用数字如 `2`），选引擎并确认后执行。管理菜单有自己的标题（`nakama：管理编组 <id>`）与操作提示，不会看起来像在新建编组。overlay 内的所有错误（含 Herdr 自身的）都和其余输出一起显示，按回车前原因一直留在屏幕上。命令行等价为 `nakama add / drop / swap --team <id>`。
- **重绑与解散**：同一个菜单里，`b`（重绑）只在锚点或某个成员看起来是重绑候选（重启后，或运行期 session 变化后）、或有未完成的重绑计划时显示；`d`（解散）始终显示。见“电脑或 Herdr 重启后恢复编组”和“解散编组”。
- **锚点 pane 已关闭**：建组后锚点只是查组入口与 split 起点。锚点 pane 被关闭后（`pane get` 报 `pane_not_found`），只要至少一名、且每名已初始化成员的身份仍与记录一致，`add` / `swap` / `drop` / `init` 照常执行，并提示一次锚点已关闭；Worker 没有前序同类成员时改从 Owner 向下 split。`status` 的锚点 `binding=closed`，管理菜单一进入就提示。有成员身份变化（例如 Herdr 重启后）时拒绝并提示先 `rebind --preflight`；锚点 pane 存在但 terminal 或身份不一致时仍按原样拒绝。
- **两步完成**：`add` / `swap` 只创建 pane 并启动新实例；核对新实例的模型与授权后按 `prefix+i`，`init` 初始化新角色，再向其余在册角色各投递一次 `[TEAM_UPDATE]`（最新映射加该角色的新分工规则）。`drop` 没有新实例，直接投递。
- **只通知空闲角色**：`[TEAM_UPDATE]` 只投给身份核验通过且 idle/done 的角色；忙碌或被对话框阻塞的角色保留待通知标记（`status` 显示 `team_update=pending`），空闲后重按 `prefix+i`。这类延后只是警告：`drop` 与 `init` 仍以 0 退出，并提示重跑 `init`；真失败（身份漂移、投递结果不明）才非零退出。待投的 `[TEAM_UPDATE]` 不拖住 phase：成员全部初始化即为 `initialized`，但交接要等待待投的更新投出后再投递。 `init` 或 `drop` 只因对端忙而延后、且待投成员的引擎空闲可靠时，会后台派生 `init --wait-idle 30m`：锁外等这些成员空闲，再走正常 init（身份核验与门禁不变）；UNKNOWN、未初始化、stale 或超时即退出，不重试。引擎不可靠或等待超时，仍需手动重按 `prefix+i`。
- **旧实例**：被替换或移除的实例记入状态的 `retired`，其 pane 不关闭、不改名、不再收到插件输入。替换 Worker 前请确认旧 Worker 已停止写入，之后自行处理该 pane。
- **实例号不复用**：新实例为 `W2`、`A2`…，任务名为 `<prefix>_execute2`、`<prefix>_advisor2`…；首个实例沿用原名。
- **前置条件**：编组处于 `initialized`；或 `launched` 且全部成员已初始化、冻结了身份、未 stale，或尚无成员初始化（建组后、从未 init 的组可直接 `add` / `swap`；部分初始化的组不行）。`drop` 另接受成员未稳定的 `launched` 组，用于移除初始化失败的新成员、没有未确认副作用和未完成的 rebind，且 `protocol.md` 与上下文文件的 hash 未变。
- **中断恢复**：变更中途失败时编组停在 `phase=changing`，`init` 会拒绝；核对后重跑同一命令或 `up` 补齐。

## 任务目录与清理

新建的编组带一个任务目录 `<项目目录>/.nakama/<编组ID>/`，路径记录在状态里并写进各角色的初始化提示词。`.nakama/.gitignore` 的内容是 `*`，整个目录不出现在 `git status` 和 diff 中。

- **用途**：成员之间的每条消息在这里各是一个文件。`nakama send` 首次使用时创建 `<task_id>/` 子目录，把每条消息写成 `<成员键>-<序号>.md`（如 `O1-000.md`、`W1-003.md`），开头是消息头和关联字段，其后是完整正文；另有 `ledger.jsonl` 记录每一次投递尝试；新版本写入的投递行带 `wait_ms`（投递前等待收件人状态的毫秒数，不含 prompt 本身）；升级前的历史行没有该字段。消息文件写入后不再修改。中途加入或替换的角色从这里读取最新交接。见“成员间消息”和[共享协议](../prompts/zh/protocol.md)。
- **目录丢失**：记录的任务目录被删除后，`status` 显示 `task_dir=<路径> missing`（路径存在但不是真实目录则为 `not_dir`）并 WARN，`send` 报错说明台账与正文无法恢复。路径缺失时 `init` 会重建空目录（含 `.gitignore`），之后用新的 `task_id` 继续，旧 req 不可补读；被符号链接或文件占位时只报告、不动它。任何活跃编组的任务目录都不要直接 `rm`，只用 `clean`。
- **不自动清理**：任务完成不等于删除授权。Owner 交付时报告一次目录路径；只有你明确说可以删除，它才执行提示词里给出的清理命令。
- **自己清理**：管理菜单的 `c`，或 `nakama clean`。不带选择参数时列出所有任务目录（文件数、大小、最后修改时间），在终端里输入编号选择并确认；`--team <id> --task <task_id>` 或 `--all` 直接选择，非交互环境需加 `--yes`。删除前，每个任务都会按 `accept --strict` 的同一严格规则重新核对（ACC-38）：有缺口的任务保留、列出缺口并退出非零。旧任务例外（ACC-38）：只有同时满足以下条件时，输出 WARN 后按原行为清理，并且会实际删除：编组没有规则快照且 `RulesSHA256` 为空，或已校验快照的 Owner 规则不含 `--strict`；所有真实执行交接都无索引块；台账可读且无坏行；缺口只有 `no_index` 或 `handoff_without_block`。新编组、快照不可读或台账有坏行一律不豁免。核对与删除之间不是原子的：在最后一次台账比较与删除之间写入的内容不会被检出。`--force` 先输出缺口再删除，并同时跳过成员空闲检查；强制删除不代表验收通过，也不替代确认、加锁与目录安全检查。升级说明：默认 `clean` 现在拒删未通过核对的任务，只加 `--yes` 的脚本可能失败。需要清理时，先运行 `accept --strict`，逐项补录交接或补派审查，再重新 `clean`；仅在接受未验证工作被删除风险时使用 `--force`。
- **防误删**：只删除状态里记录的任务目录下的直接子目录，不跟随符号链接；该编组的 Worker 或 Advisor（含已停用实例）处于 working/blocked，或状态查不到时，默认拒绝，加 `--force` 才删。请求是否结清由 Owner 按协议判断，插件无法得知。
- **旧组**：本版本之前创建的编组没有任务目录，仍按正文内联的方式通信。

## 成员间消息

各角色用 `nakama send` 投递业务消息，不再手写 `herdr agent prompt`；完整命令行（已填好状态目录和编组 ID）写在每个角色的初始化 prompt 里。

- **一次发送做什么**：按任务目录里已有的文件分配请求号 `<task_id>/<成员键>-<序号>`，写入消息文件，核验收件人的冻结身份，再投递一条只含消息头、关联字段和 `file=<路径>` 的 prompt。`--reply sync` 最多等待 120 秒，然后输出收件人最近的回复。
- **大小限制**：正文超过 16KB 提示改传路径；超过 64KB 拒绝发送，消息头（标题与全部 `--set` 合计）超过 2KB 也拒绝，二者都在分配请求号前检查，不留消息文件和台账。`--reply sync` 的回读只保留最后 16KB，并给出完整读取的命令。
- **恢复守卫**：恢复控制（带 `resumes`、不带 `status`）所指的暂停/阻塞事件仍为 `NOT_SENT` 时拒绝，且在分配请求号前检查，不留消息文件和台账：先结束本轮，收到该事件的通知后再发恢复。事件为 `UNKNOWN` 时只警告，先用 `herdr agent read` 核实是否已送达，然后放行。
- **恢复字段自动补齐**：恢复控制已消费后，回报若漏带 `resume_req` 与 `resumes`，`send` 按台账补齐；显式填成其他值则拒绝，不写消息。原请求未处于等待恢复、或无已消费的恢复控制时不补、不报错。
- **收件人不可用时**：只有 idle/done 的收件人会收到输入。working 时最多等待 60 秒一次；仍在 working、blocked、unknown 或身份漂移时不发送任何输入，命令输出 `delivery=NOT_SENT` 并以非零退出。消息和请求号保留在磁盘上，之后用 `--resend <req>` 投递同一条消息，或在后台运行 `--resend <req> --wait-idle <时长>`（1s–60m；收件人等待用户答复即 `awaiting_user` 的时间不消耗时长，累计上限 24 小时）：它在锁外等收件人空闲（收件人处于 long-task 压缩窗口时轮询压缩锁），只补投最后结果仍为 `NOT_SENT` 的消息，已送达即退出，结果不明则停下。后台补投只认首次发送时冻结在台账里的收件人与发件人身份，并在提交前确认该请求及其关联的执行请求未被取消、替代或失效；空闲状态不可靠的引擎（Pi、Qoder、agy）拒绝后台补投。同一请求号的首次发送、显式重投与后台补投经请求尝试锁串行（锁文件在插件状态目录），所以首次发送仍在等待时启动的后台补投不会重复投递。发件人自己仅会话 ID 漂移（pane、terminal、任务名都不变）时，新建消息仍登记为 `NOT_SENT`（`note=sender_identity_drift`，`sender` 记录观测身份），不投递并以非零退出；先运行 `rebind --team <id> --preflight` 并重绑，再在该 pane 里 `send --resend <req>`。重绑之前任何成员对这条消息的 `--resend` 与 `--wait-idle`（含转交）一律拒绝。 忙态且收件人引擎空闲可靠时，`send` 已自动在后台补投（`--resend <req> --wait-idle 30m`）；只有提示未派生时才需要手动补投。
- **投递门**：每次向角色提交输入（业务消息、初始化、`[TEAM_UPDATE]`）前，先取得该角色身份的输入锁 `${XDG_STATE_HOME:-~/.local/state}/long-task/compactions/input/<摘要>.lock`（flock），在锁内重验身份、状态与 long-task 的压缩锁后再提交；long-task 在同一把锁内创建压缩锁，所以“开始压缩”与“提交输入”不会交错。收件人处于压缩窗口时输出 `NOT_SENT`，原因 `compacting`；压缩状态不可读时原因 `compaction_state_unreadable`；锁被长时间占用时原因 `input_busy`。收件人上下文读数 ≥90% 且没有已生效的原生自动压缩时，新请求以 `context_full` 不投递；回报与恢复、取消等控制消息照常投递。 Claude Code 收件人停在等待用户答复的对话框（提问、权限确认、文件夹信任）时返回 `awaiting_user`，不发送任何输入，也不代答。草稿、视口未回到底部或无法识别编辑器时返回 `input_draft_or_unknown`。处理草稿并回到底部后可重试。当调用者所在的 pane 就是投递目标（例如在 Worker 自己的 pane 里前台运行 `init`），该 pane 在 nakama 运行期间不会空闲，投递会被拒；此时报错还会提示改在其他 pane 运行 `nakama init --team <id>`，或在后台运行：`herdr agent wait <角色> --until idle --until done && nakama init --team <id>`。Herdr 0.9.5 分开执行读屏与提交，同时键入仍有竞态。
- **投递状态**：`SENT`；`NOT_SENT`；`UNKNOWN`（prompt 命令失败且无法证明输入是否送达，重投前先用 `herdr agent read` 核对）；`SYNC`（`--no-deliver`：只记录、不反向投递的同步答复）。prompt 发出前先记为 `UNKNOWN`，所以进程被杀不会把一条可能已送达的消息留成未发送。
- **通用转交**：由作者以外的成员执行 `--resend <req> --to <成员>`，消息原样转交，消息头多出 `relayed_by`。Worker → Advisor → Owner 的代收不再作为策略使用。
- **发件人**：pane 等于 `HERDR_PANE_ID` 的成员。只有拿不到该变量时才需要 `--from`；两者都有时必须一致。
- **`status`**：对每个有台账的任务输出消息数和未结项：还没有 `DONE` 答复的请求（`WAITING`、`BLOCKED`、`PAUSED`），以及最后一次投递为 `NOT_SENT` 或 `UNKNOWN` 的消息。这个视图由台账推导；请求是否结清仍由各角色按协议裁决。未送达消息之后附一行提示，给出可补投的成员和 `--resend` 命令。`NOT_SENT` 与 `UNKNOWN` 的提示都先要求确认原 `send` 已结束并重跑 `status`；`UNKNOWN` 仍为 `UNKNOWN` 时再用 `herdr agent read` 核对。收件人未初始化时提示先完成 `init` 并重跑 `status`；身份待核对（stale 或缺失）时交 Owner 核对。补投者或收件人已不在册时不给命令。收件人绑定为 `candidate`（`status` 里的 `binding=`）的 `WAITING` 请求，在该行下面也会挂一条提示：其回报会被发送端拒绝；这条提示不计入 `open`，指向 `rebind --team <id> --preflight`。回报的 `handoff` 等于请求的 `handoff` 才算答复；请求没带 `handoff` 时不按版本过滤。提示只作建议，不会自动补投。
- **跨编组消息（Owner ↔ Owner）**：Owner 可用 `--to-team <编组>` 与同仓其他编组的 Owner 做信息同步（同一 git 公共目录；无法确认同仓的一律拒绝），且收件编组的 Owner 须已 init 并有冻结身份。消息不授予任何写入、审批或部署权限，Worker 与 Advisor 不能使用。请求带 `--reply async`；回复带 `--responds-to <req>` 与 `--status DONE|BLOCKED`，且仅当回复方收件箱里有对应的入站 async 请求时才接受。发件方台账记收件人为 `<编组>:O1`；收件编组任务目录下的 `.inbox/` 保存入站行（`From=<编组>:O1`）与正文副本，按 (From, Req) 取末行。投递、`--resend` 与 `--wait-idle` 与编组内消息规则相同，但跨编组消息只能由原发件人自己的 pane 重投（拒绝 `--from`、`--to` 与其他发件人）。收件编组不再同仓、或等待期间收件人身份变化，都不投递。只有请求附带回复指引。已送达的 `BLOCKED` 回复使请求显示为 `BLOCKED`；之后收到 `DONE` 才结清。写入顺序如下：在途行在提交前写入收件箱，若该写入失败则不提交，发件方记 `NOT_SENT`。终态行在提交之后写入；发件终态行是权威，收件箱终态行写不进去时只输出告警。收件箱末行仍是在途的条目，`status` 以 `UNRECONCILED <from> <req>` 单列，不计入 `open`。发件方的 `status` 在收到已送达的 `DONE` 回复之前把请求显示为 `WAITING`（已送达的 `BLOCKED` 显示为 `BLOCKED`），只有 `DONE` 才结清；收件方的 `status` 输出 `inbox: inbound=<n> open=<m>`。`status --repo [--team <编组>]` 列出同仓的全部编组（每编组一行）；状态文件损坏时只在 stderr 报告该项，不中断列表。
- **不取锁**：`send` 只读编组状态，不取 team 锁。请求号用排他的硬链接分配，所以被中断的 `send` 不会留下卡住整个编组的遗留锁。
- **没有任务目录时**（`.nakama` 路径是符号链接）：`send` 拒绝执行，各角色按协议回落到正文内联。
- **focus（关注点，试行）**：`send --set focus=<值>` 可为请求附加领域关注点（如 `security`、`ui-a11y`），只由 Owner 设置，不改变角色、写入范围或授权。正文须有「关注点」节：整份请求合计 3–5 个具体术语，每项含可验证行为、阈值（有则写）与验收，不用“更好用”等感觉词。写法借鉴 [product-words](https://github.com/sorrycc/product-words)（CC-BY-4.0），此处仅致谢，未复制其词表。试行期间按真实任务的使用反馈调整措辞或机制。

## 代码快照

`nakama snapshot --repo <路径> --base <rev> (--paths p1,p2 | --all)` 输出一行 JSON。只读：不写任何文件；`git` 在 index 的临时副本上运行（保留修改时间），因为 `git diff` 可能刷新并回写真实 index，副本用后删除。`--repo` 必须是 Git 工作树根目录；`--paths`（逗号分隔，相对根目录）与 `--all` 必须二选一。

- `repo`：realpath 绝对路径；`base`、`head`：`<rev>` 与 `HEAD` 的完整 SHA；`paths`：传入的列表，`--all` 时为 `"*"`。
- `patch_sha256`：`git diff --binary --full-index <base> -- <paths>`（`--all` 不带 pathspec）stdout 的 sha256，流式计算，覆盖相对 `base` 的 staged 与 unstaged 改动。默认 Git 配置下结果与 `git diff --binary --full-index <base> -- <paths>` 逐字节一致；命令额外固定 `--no-color --no-ext-diff --no-textconv`，使 color、外部 diff 与 textconv 配置不影响结果。LFS 这类 clean filter 仍会执行。
- `untracked`：所有 untracked 文件（按路径排序）及其 sha256：普通文件取内容，符号链接取 `readlink` 目标字符串（不跟随），其他类型报错。
- 被 `.gitignore` 忽略的文件（含 `.nakama/` 任务目录）不计入。任一 `git` 调用失败、`base` 无法解析或 `--repo` 不是工作树时以非零退出。

它只是证明两个时间点之间“代码未变”的指纹，不代表验收结论。

## 验收视图

`nakama accept --team <id> --task <task_id>` 只读。未启用索引时，普通报告只输出“本任务未启用验收索引”一行。启用索引时，普通报告逐组列出结果与汇总，以“最终裁决由 Owner 作出”收尾。两种情况下，`--strict` 都会在普通报告后追加严格检查结果：仅当没有剩余缺口时退出 0（缺口代码如 `effective_failure`、`no_valid_pass`、`request_open`、`waiver_unconfirmed` 等，见 `spec/v1/08-acceptance.md` ACC-37），否则退出非 0，并给出每项补救建议。它把交接包正文中的 `nakama-acceptance` 索引块与各已送达回报中的 `nakama-evidence` 证据块对齐，逐项报告结果（`pass`、`fail`、`not_run`、`blocked` 或缺证据）与有效性（`match`、`stale`、`unknown` 或 `external`）。输出从不包含 ACCEPTED。普通模式下，只要成功生成视图（包括 fail、blocked、unknown 与索引不完整），退出码都是 0；只有 `--strict` 在有缺口时非零。

- 索引行（交接包中的 JSON Lines）：`{"id":"gate","required":true,"via":"local|ci|browser|manual|review","scope":{"repo":"<工作树根绝对路径>","base":"<rev>","paths":["cmd/nakama"]|"*"},"ref":"<条款>"}`。行格式错误、`id` 重复或块未闭合会以 `file:line` 报告并使索引标为不完整；其余可读项照常判定。
- 证据行（回报中的 JSON Lines）：`{"id":"gate","result":"pass","check":"go test ./...","env":"local","artifact":"<路径>","artifact_sha256":"<hex>","snapshot":<nakama snapshot 原样输出>}`。`env` 为 `local`、`ci:<run>`、`browser[:x]`、`manual[:x]` 或 `review[:x]`，`via` 为冒号前的部分。本地证据不能填补 browser 项。
- 只有针对 Owner→Worker 合格交接（异步、带 `handoff`、已送达）的回报才计入；发给 Advisor 的交接即使带索引块也不生效；预热请求与无 `handoff` 的请求不提供索引，也不能填入。编组中没有 Advisor 时，review 项在普通报告中保持缺证据，由 Owner 裁决。普通报告只列出缺证据，不改变退出码；加 `--strict` 才把这些缺口追加为失败项，并允许合格的 reviewer=owner 自审满足相应项（见 ACC-37）。Advisor 证据只填 `via=review` 的项，且审查请求须用 `--set reviews=<req>` 指明所审执行。换块后，旧块下的证据转入历史。
- `local` 与 `review` 项只有在当前代码仍与记录快照一致（同一仓库、base、范围、`patch_sha256` 与 untracked 哈希）时才为 `match`；`ci`、`browser`、`manual` 项为 `external`，快照仍一致时附注“代码未变”。视图计算期间代码发生变化，所有快照相关项改为 `unknown`。
- 正文超过 64 KiB 消息上限的回报无法发出，因此其证据缺失（显示为缺证据），实现不会截断快照。

该命令不写台账与任务目录，不执行 `check` 命令，也不投递消息。同一任务目录重复运行结果一致。规则见 `spec/v1/08-acceptance.md`。
索引块可选带 `reviewer`（`advisor|owner`，仅 `review` 项，缺省 `advisor`）与 `waiver`（`A|B|no-code`，仅 `review` 项，且须带非空白的 `waiver_reason`）。交接正文可带内联的 `nakama-declaration` 块，只接受 `change`；声明消息是 Owner 发给 Worker、不带 `handoff`/`reply`/`status` 的普通消息。`accept` 的输出与退出码不变；要求谱系缺口（如无索引块、未声明的必需项变更 `undeclared_change`）由 `accept --strict` 报告；规则见 `spec/v1/08-acceptance.md` 的 ACC-26 起条款。对无块的旧执行交接补录，用 `--set backfills=<旧 req>` 发新交接。

## 解散编组

`nakama down --team <id>`（或管理菜单的 `d`）把编组的状态文件移到 `$HERDR_PLUGIN_STATE_DIR/archive/<id>.json`。此后锚点 pane 可以重新建组，`init` / `send` / `rebind` / `status` 都不再看到旧编组。

- 不关闭、不改名任何 pane，也不向任何成员发送输入；命令会列出成员 pane，由你自行处理。
- 空的任务目录会被删除；有消息的任务目录保留，并输出其路径。
- 执行前要求确认，非交互环境需要 `--yes`。`--team` 必填，不按 pane 推断。
- 状态文件已无法通过校验时同样可用，否则这种情况会一直占住锚点。

## 处理结果不明的投递

`init` 或 `[TEAM_UPDATE]` 以不明结果结束时（例如 `agent_prompt_stalled`），编组停住，不会重发。先到 pane 里看一眼，再把看到的结果告诉插件：`nakama resolve --team <id> --delivered` 会在重新核验身份后把该角色记为已初始化（或把更新记为已送达）；`--not-delivered` 清除标记，下一次 `init` 重新发送。适用时 `status` 会给出这条提示。

- 只处理 `prompt`、`team_update`、`rename` 三种步骤。`split` 或启动的不明结果涉及 pane 与进程归属，不做猜测：用 `down` 解散后重建。
- 记录 session 为空的角色现在上报了 session 时，`--not-delivered` 会被拒绝：Codex 与 agy 收到首条输入才创建 session，这就是 prompt 已送达的证据。
- 启动后取证失败不需要 `resolve`：取证是只读的，下一次 `up` / `init` 会直接重试，`up` 随后启动尚未启动的成员。

## 状态与安全

- 状态：`$HERDR_PLUGIN_STATE_DIR/teams/<safe-id>.json`（缺省：若 `${XDG_STATE_HOME:-$HOME/.local/state}/herdr/plugins/forsakesoul.nakama` 目录已存在则用它，否则 `${XDG_STATE_HOME:-$HOME/.local/state}/nakama`）；目录 0700、文件 0600、同目录临时文件 + `os.Rename` 原子替换；只解析 JSON，绝不执行；缺必需字段/null 一律视为非法，不用 Go 零值冒充有效。
- 锁：`mkdir` 锁（不用 flock：进程退出自动释放会破坏「遗留锁不自动接管」）；锁序固定 anchor → team，首次建组在发布可发现状态前即持 team 锁并持有到事务结束，已有组的所有写操作用同一把 team 锁；**遗留锁不自动接管**，报错提示人工核对；锁内重读状态与 pending 再决策；只释放本进程取得的完整路径。
- 实例身份：每个角色启动/核验成功后持久化 `terminal|pane|kind|session`；`init`/重入/`rename`/`prompt` 前用 `agent get` 复核，pane/身份字段缺失或漂移 → 拒绝；身份比较只有一个实现，完整比较 terminal/pane/kind/session（session 空与非空之间的变化同样算漂移）。手动启动器（`cc`/`ccenv`/`pi`）`rename` 前确认 pane 当前实例与启动观测一致，不 `rename` 后来占用者；`rename` 后再用同一基准（启动观测或已冻结 identity）核一次完整指纹，通过才冻结并允许 prompt（`rename` 本身无法撤回，漂移时已发生的 1 次 `rename` 会保留）。
- 副作用顺序：每个 `split`/`pane run`/`rename`/`prompt` 前写 `pending`，返回后更新；`split` 成功即落盘 pane。重入先核验；`UNKNOWN` 停止不重发。仅“启动前 `agent_pane_busy`”可有界重试。
- 仅 `agent_prompt_stalled` 的初始化标“已投递未确认”，`status` 引导人工 `get/read`；`timeout` 视为已送达（对端仍在处理），继续后续角色。
- 启动取证时，每次观测（含首次）若为 `blocked`（授权/信任对话框）或 `unknown`，都在同一个等待预算内重新观察，直到离开这两种状态才冻结；`start` 返回 `agent_not_ready`（名字已保留）同样进入这一等待。预算为单次取证的 `NAKAMA_START_WAIT_SECONDS`（缺省 600 秒），中途 `unknown`/`blocked` 切换不重置；超时按启动失败处理并说明是授权等待超时。等待期间只观察、不发送输入；每个角色只提示一次。cc/ccenv/pi 在等待期间不计入 `NAKAMA_START_POLL_TRIES` 的 session 轮询窗口。
- `init` 的 `prompt` 返回 `agent_blocked` 时输入未发出，清除 pending 并以非零退出，处理对话框后重按 `prefix+i`（或 `init`）即可；这不是 UNKNOWN。
- 手动启动器（cc/ccenv/pi）的 session 由 SessionStart hook 在进程被识别后才上报：启动观测会在同一有界轮询（`NAKAMA_START_POLL_TRIES`）内等 session 出现再落盘，避免首次冻结把空→非空判为漂移；始终未上报则按空记录。
- 冻结时 session 为空的角色（codex 与 agy 首次 prompt 后才上报 session）：`init` 重入复核时允许把观测到的非空 session 单向补全进 identity（terminal/pane/kind 必须完全相同），补全后再变化即漂移。该例外只适用于已 inited 且未 stale 的重入角色；已 stale 的角色不会被自动清除，需人工处理（重新 up 新组）。已知上限：补全前被同终端、同 kind 的新实例替换无法区分。
- 收到 SIGHUP/SIGINT/SIGTERM 后，已通过派发检查点的那一个 Herdr 操作会完成并落盘，之后不再开始新的副作用；命令以非零退出，锁由正常退出路径释放；SIGKILL 不可处理，遗留锁按「不自动接管」fail-closed，需人工核对后删除。
- `up` 重入只在 `starting`（会产生新写操作）路径核对 protocol/context hash；launched/initialized 路径不新增 Herdr 写操作，hash 由 `init` 核对。
- 不关闭、不改名用户既有 pane；不接管运行中的旧组。
- 问题反馈：命令带 `ERROR` 行失败、且输出到终端时（包括 pick 结果页，在“按回车关闭”之前），Nakama 打印一个新建 GitHub issue 的链接，预填版本与构建、系统、运行时、子命令和参数名（不含参数值），以及本次 stderr 末尾约 1.5 KB，家目录显示为 `~`。不会自动发送：由你打开链接、检查修改后再提交。agent 的 shell 工具不是终端，不会收到这个链接。

## 电脑或 Herdr 重启后恢复编组

**会发生什么。** Herdr 重启（或电脑重启）后，各角色 pane 的 `pane_id` 与 kind 通常保持，但 `terminal_id` 会全部改变（锚点也一样），
任务名可能被清空，或被外部工具（Bridge）自动改名为 `<项目 slug>-<terminal 摘要>`。claude 的会话通常仍是同一个；codex 与 agy 的会话只在首次 prompt 后才出现。
此时 `status` 能看到角色，但 `init` / `prompt` 的 terminal 与名称检查都会拒绝，编组对 runtime 不可用。

**怎么做。**
1. 先只读预检（零写入）：`nakama rebind --team <id> --preflight`。它逐角色、逐锚点输出 `terminal 旧 → 新`、session 与任务名的差异。
2. 按输出补充确认参数后执行：`nakama rebind --team <id> [--confirm-session <成员键|anchor>=<session>]...`；仅当预检列出时才加 `--confirm-anchor <新 terminal>`（无 identity 的 shell 锚点）。成员键形如 O1、W1、W2、A1…（例如 `--confirm-session W2=<session>` 确认第二个 Worker 的 session）。
   - `--confirm-session` 只用于两种情况：记录 session 为空的补全（例如 codex、agy 首次 prompt 前冻结的，含重启后 terminal 与名称同时变化的情形）；或原 terminal 不变且任务名仍为原角色名时的 session 漂移（确认前须与引擎的前台会话 ID 核对）。带 identity 的锚点替换已记录的非空 session 时，另需原 terminal 不变。值必须等于本次观测到的非空 session。
   - Codex 原生压缩会保留会话 ID。对同一 terminal 上的会话漂移，预检查询候选和冻结 ID 的本地原生记录，并在一个采样间隔内检查冻结文件是否增长。若采样时没有增长，可将显示的最后修改时间与首次发现漂移的时间对照。对于 Codex 和 Claude，只要能定位冻结记录，而候选没有可核实的唯一记录，即使冻结记录暂时没有增长，手动确认和中断后的重试也会被拒绝。请在对应引擎使用的记录目录核对前台会话。核实前台会话确实使用冻结 ID 后，可按预检提示在同一 Herdr 实例纠正上报。用 `herdr pane get <pane>` 核对 `agent_session.value`，再运行预检。Herdr 0.9.5 支持 `--session-start-source resume`；纠正命令同时传入新的纳秒序号，以匹配集成钩子的上报顺序。省略来源或序号时，命令可能返回成功但没有更新记录。
   - `--confirm-anchor` 只用于没有 identity 的 shell 锚点，值必须等于本次观测到的新 terminal。
   - 锚点 pane 已关闭时，预检不核对锚点、锚点记录保持不变，只重绑成员；此时给出 `--confirm-anchor` 或 `--confirm-session anchor=…` 会因未使用而拒绝。
   - 已记录的非空 session 被不同的非空值替换时，若 terminal 或任务名也变化，证据不足，即使给出确认值也拒绝：请用 `swap` / `up` 重建该成员。记录为空的补全不受此限。
   - `--retire <成员键>`（可重复）用于已无法找回的 Worker/Advisor（pane 已关闭，或会话已换）：同一次重绑中把它移入 `retired`（与 `drop` 相同，pane 保留、不关闭），不观测它，其余成员照常重绑。不能停用 Owner，停用后至少保留一个 Worker。提交后 `team_rev` 只加一，在册成员待收 `[TEAM_UPDATE]`，运行 `init` 投递。重启后锚点 terminal 已变，`drop` 会因锚点不一致而拒绝，所以停用并入 `rebind`。
3. 无需重绑（身份与名称都已一致）时输出 `无需重绑` 且不写状态；重复执行是完整 no-op，不增加 `team_rev`，也不增加审计。

**重绑后的启动参数。** 被 Herdr 或重连重启过的成员，进程不一定带着 Nakama 启动它时的参数：`--model` 或原生自动压缩的覆盖值可能已经丢失。重绑会读取各成员的进程（`herdr pane process-info` 取 agent 的 argv，`ps` 取它的环境变量）。提交时，`native_compact_pct` 记为进程实际带的比例，没有或读不到时记 0。Rex 下由 Nakama 自己接回的成员，保留接回时注入的比例。模型或覆盖值缺失时，预检逐个成员给出警告（不阻断重绑，也不改动进程），并打印用原参数接回原会话的命令（`pi`、`ccenv` 带私有配置，只提示按原参数接回）。之后 `status` 在该成员行标出 `model_mismatch(<实际>)` 和/或 `native_compact=not_injected`。

**从管理菜单重绑。** 编组看起来是重绑候选（重启后，或运行期成员 session 变化后）时，菜单显示 `b`。它输出同样的预检结果，列出需要显式确认的值，确认后正是用这些值执行 `rebind`；`rebind` 会重新观测，值不再一致就拒绝。

**拒绝条件（全部零 rename、零状态写入）。** 编组既不是 `initialized` 也不是 `launched`（如 `changing`）、存在 pending、任一角色 stale 或未初始化；pane 不可读；
pane 的 workspace/tab/cwd 与记录不一致；kind 变化；观测 session 为空，或已记录的非空 session 被不同的非空值替换且 terminal 或任务名也变化；任务名既不是空也不是 Bridge 精确自动名（可能是他人占用）；
目标任务名被其它 pane 占用；确认值与观测不一致或指向不需要确认的字段。拒绝时只输出候选差异，不把它写成新 identity；若失败的是 Worker/Advisor，另提示可加 `--retire <成员键>`（只提示，不自动停用）。编组存在未完成的重绑计划时 `init` 也会拒绝：先重跑 `rebind` 对账，或用 `rebind --discard-pending` 放弃。

**语义是接纳，不是证明。** 同 pane + 同 kind + 非空 session 只说明用户显式接纳“同一对话在新 terminal 恢复”，不证明同一进程或凭据。
CLI 无法证明 Herdr server 命名空间；锚点证据是 `pane get` 的 workspace/tab/cwd 连续性与 pane id。

**执行与中断。** 预检通过后先把完整计划（旧/新身份、待改名步骤）落盘为 `rebind_pending`，再逐角色：改名前重读 → `agent rename` → 按 pane 与任务名两向复核，
每步结果落盘。全部复核通过后才一次性提交当前 identity、锚点 terminal（以及 `pane_terminal`），`team_rev` 加一，清除 pending，并追加审计记录。审计（`rebinds`）记录操作 id、时间、结果（`committed` 或 `discarded`）、确认方式、逐步的旧/新完整 identity（含 session 的确认前后值）、锚点的旧/新 terminal；锚点有 identity 时另记其旧/新完整 identity。不记录输出片段。
`launch_identity` 保留为启动历史，不再用于当前校验。中途失败、信号或未知结果时保留 pending 与已完成的步骤，非零退出，**不做盲回滚**。
执行前与提交前都会对整组重新复核：稳定组条件、每个计划角色的 pane 上下文（workspace/tab/cwd）与完整身份、锚点的上下文与身份（锚点未变化时同样复核）。已完成的步骤也会复核，它们只是不重发改名。任何执行或恢复开始前，当前观测都必须等于计划的新身份；仍为旧身份时停止（需重新预检或等待），零新增 rename，不把已改名的部分结果当成功。任何漂移都在新增 rename 之前停止，计划与当前 identity 保留。持久化计划若与编组记录跨字段不一致（步骤缺失或重复、角色不存在、旧身份不同、未经确认的 session 变化等），视为损坏：拒绝执行与提交，不补默认值。

**部分失败后的人工核对。**
1. `herdr agent get <pane>` 与 `herdr agent get <name>` 核对每个角色的 pane、terminal、kind、session 与任务名。
2. 若对账可以继续，直接重新执行 `rebind --team <id>` 并带上原确认参数（只能回显计划中已确认的值，不同则拒绝）。
3. 若身份已不再对应计划（例如又发生了一次重启），用 `rebind --team <id> --discard-pending` 放弃计划，身份记录不变；已完成的改名保留在 Herdr 中。随后重新 `--preflight` 再执行。
   放弃是安全的，因为计划在提交前不改变任何当前 identity；再次预检会基于当前观测重新判断。

**与 Bridge 的竞争。** Herdr 的 rename 没有比较并交换语义，读取与改名之间无法从数学上排除 Bridge 的自动命名。
检测到漂移时停止，计划保留；插件不追逐、不修改 Bridge。成功不代表名称永久不变，之后的 `init` / `prompt` 仍按严格规则检查。

**状态兼容。** 已登记项目的新组在 schema 5 的 `context.file` 中引用自己的快照，使用 schema 5 的 CLI 可以继续读取同一状态目录。已有编组不会因登记项目或创建其他组而迁移；原有 schema 1–4 沿用保存时升级到 5 的行为。曾运行本功能预览版的 schema 6 编组仍按原路径和摘要校验，并保留其格式。

**不会自动发生。** `init` 与 `up` 不执行重绑；`init` 在检测到“仅 terminal、名称或 session 变化的候选”时只提示 `可能需要显式 rebind --team <id>`，
不标 stale、不写状态。`status` 只读，按记录 pane 观测，输出 `binding=bound|candidate|unverified`（锚点另有 `closed`：pane 已关闭），并区分生命周期 `status` 与绑定是否有效。`bound` 还要求当前任务名等于记录的角色名；名称为他人名或为空时至多 `unverified`。`candidate` 只是候选（同 pane 与 kind，terminal、名称或 session 已变；运行期 session 漂移也属于候选），不保证 `rebind` 能通过预检，需先 `--preflight` 核对。

## 在 Rex 上运行

Rex 是完整运行时：本参考的全部内容都适用，差异如下（规范见 `spec/v1/profiles/rex.md`）。

- **选择：** `NAKAMA_RUNTIME=rex`，或 Rex 上下文：`REX_BLOCK` 必须与 `rex whoami` 读回的 block 一致，否则拒绝（`rex_context_missing`、`rex_unreachable`、`rex_context_mismatch`）。在 Herdr pane 里继承来的 `REX_BLOCK` 属于外层 Rex 终端，不予理会，以 Herdr 为准。同时存在其他上下文（如 Rex 与 Orca）时按 `dual_context` 拒绝。Nakama 调用 `rex` 时总带 `--autostart=false`，依次取 `NAKAMA_REX_BIN`、`REX_BIN_DIR/rex`、`PATH`、Rex for Mac 的安装位置，从不启动 server。
- **寻址与身份：** 成员以 block ID 寻址，Rex 重启后不变。`terminal_id` 为 `pid:<block 顶层进程>`，重启后变化。Rex 没有 agent 名字：block 标签设为成员键（O1、A1…、W1…）只作显示，身份比对不看名字。状态取自 block 的程序状态（OSC 7501）；`error` 按 `idle`，启动对话框阻塞按 `blocked`。
- **会话：** Rex 不报告会话，Nakama 从上报状态的进程反查，只接受唯一候选：Claude Code 的 `sessions/<pid>.json`、Codex 打开着的 rollout 文件（Codex 成员以 `--no-daemon` 启动）、agy 的 `brain/<id>` 目录、Qoder 的会话分段、Pi 自己上报的恢复命令。
- **发送：** 正文以一次粘贴输入后回车；观察到本轮开始（`working`，或更新的 `done`/`blocked`）才算送达。回车被吞时最多补按两次，否则结果不明，按不明投递处理。`blocked` 的成员不输入。
- **重绑：** Rex server 重启后 block 保留 ID 与标签，但里面是 shell。`rebind` 先为每个已 init、block 为空闲 shell、且未被本次 `--retire` 停用的成员，用引擎的恢复命令和冻结的会话重新启动，等 agent 与启动对话框就绪后照常重绑（同一 pane、同一会话、新终端）。已在运行程序的 block 不动。锚点仍需 `--confirm-anchor`。
- **自动压缩：** 与 Herdr 相同的闸门，另要求 long-task 的 `contract` 在 `hosts` 中列出 `rex`（否则 `long_task_no_host`）。锁键为 D0，long-task 的 Rex 宿主按同样的身份算出。
- **入口：** `rex/nakama.lua` 定义 `nakama_pick`、`nakama_up`、`nakama_init`、`nakama_status`、`nakama_rebind` 五个 action，由 `~/.config/rex/init.lua` 用 `dofile` 引入；Nakama 不改写该文件。每个 action 在焦点 block 的目录打开浮层终端，以该 block 为锚点。只有 `nakama_pick` 在命令结束后关闭浮层（它的退出路径都先等待回车，结果已可读）；其余 action 在 nakama 退出后保留终端，便于读取输出。在 `dofile` 前设置 `NAKAMA_BIN` 可指定二进制（默认为 `rex/` 同级的 `bin/nakama`）。
- **存放位置：** 状态在 `<状态根>/runtimes/rex/`（schema 7，`runtime = "rex"`），任务目录在 `<cwd>/.nakama-rex/<team_id>/`。`status` 与 `clean --all` 列出 Rex 编组，行带 `runtime=rex`。

## 在 Orca 上运行（首版）

Nakama 可以把编组跑在 Orca 终端里，而不只是 Herdr pane。宿主按命令选择：

- **`NAKAMA_RUNTIME=herdr|orca|rex`** 显式指定。带 `--team <id>` 的命令只在所选运行时中查找编组；未设置时用持有该编组的状态目录，同一个 id 两边都有时拒绝并要求设置该变量。新建编组（`up`）无法从上下文推断宿主时，也用它选择。
- **双上下文拒绝。** 同时存在 Herdr 上下文（`HERDR_PLUGIN_CONTEXT_JSON` / `HERDR_PANE_ID`）与 Orca 上下文（`ORCA_TERMINAL_HANDLE`）时，按 pane 定位编组的命令会停下并要求设置 `NAKAMA_RUNTIME`；上下文存在但读回核验失败同样拒绝，不会回退到另一个宿主。完全没有上下文时仍按 Herdr，与以前一致。
- **首版支持范围：** `codex` 与 `cc`/`ccenv`（claude）成员，其余引擎在任何 split 之前拒绝。没有自动压缩（`status` 显示 `auto_compact=disabled(orca_unsupported)` 与 `ctx=unknown(orca_unsupported)`）；没有 `rebind`（Orca 重启后 handle 与终端实例都会变化，请 `down` 后新建）；没有自动中断：规则让 Owner 请用户手动中断。半组恢复会被拒绝，因为 Orca 无法证明 pane 空闲。
- **init 就绪与状态：** `up` 输出 Orca 专用的 NEXT 提示：各角色 agent 出现在 `orca agent list` 后再运行 `init`。`agentStatus` 只把 Orca 的 `working`、`done`（claude 与 codex 实测仅见这两种，PR #69 O-4）映射为 `working` / `done`；其余取值以及 orphaned、未连接的终端仍为 `unknown`。
- **存放位置：** 状态在 `<状态根>/runtimes/orca/`（schema 7），任务目录在 `<cwd>/.nakama-orca/<team_id>/`；Herdr 状态与 `<cwd>/.nakama/` 不受影响，同一个 id 的 Herdr 编组与 Orca 编组不会互相覆盖。`status` 与 `clean --all` 同时列出两边，Orca 行带 `runtime=orca`。
- **寻址：** 成员用已核实的 Orca 终端 handle 寻址，而不是名字。成员通过向新终端键入引擎命令来启动，`init` 时直接绑定，不改名。Orca 的规则由同一套模板渲染，`protocol.md` 中的 4 处 Herdr 命令换成对应的 `orca terminal send`；规则快照与哈希针对渲染后的文本。

## 协议来源

`prompts/<lang>/{protocol,owner,worker,advisor}.md` 是共享协议与角色正文的唯一权威源，建组时保存到本组快照；`protocol_version` 为所选语言 `protocol.md` 的 sha256。中文为原文，英文为译文，须保持相同的 `<!-- … -->` 标记（由测试检查）。下游如需复用这些模板，应从本目录同步并自行校验来源版本。手动 Skill 的授权写在项目上下文文件或需求里，协议本身不预置任何 Skill 名单。

`protocol.md` 中 `<!-- role:owner,worker -->` 与 `<!-- /role -->` 之间的行只发给列出的角色，其余内容所有角色都会收到。`protocol_version` 仍是整份文件的 sha256。`<!-- section:<key> -->` 与 `<!-- /section -->` 之间的是按需章节：`rules` 默认输出不含它们，`rules --section <key>` 只输出所列章节；初始化 prompt 只含本角色核心规则与章节索引，编组有多个 Worker 或多个 Advisor 时另含 `multi` 章节，其余章节在初始化后按需读取；章节标记行从不输出。

架构任务在已安装 `architecture` Skill（用户自定义，插件不提供）时按当前角色读取，未安装则按原交接契约继续并注明缺口。插件不自动安装 Skill、不改变角色分工或派生团队。模板变更不会刷新已有角色上下文；未完成初始化的旧组仍受原协议 hash 漂移检查保护，不清除状态绕过。

用户主动要求任一角色压缩时，使用已安装 [`long-task`](https://github.com/forsakesoul/awesome-skills/tree/main/long-task) Skill（用户自定义的压缩 Skill，插件不内置）的自动压缩分支；本插件只保留与既有职责、暂停/恢复授权及请求状态的衔接规则。后台控制只针对调用者自己的会话，未安装或控制面不支持时保留恢复信息并报告缺口。 Owner 与 Advisor 只有在项目上下文文件或需求中明确授权自动压缩时才在阈值处自行原生压缩；否则报告“已到阈值、未压缩”及手动 /compact 入口。

`status` 在每个角色行末输出上下文读数，如 `ctx=412k/1M(41%)`。读数只来自该角色冻结 session 对应的原生记录（Claude Code 的 transcript、Codex 的 rollout、Pi 的会话文件、agy 的 transcript），不按最新文件猜；用量含该轮输出（Codex 取 `total_tokens`，Pi 与其原生算法一致，agy 取 `input_tokens + cache_read_tokens + output_tokens`）。窗口依次取会话自报值（Codex）、引擎写法的 `[1M]` 后缀、`default_profile.model_windows`（最长前缀）、本机实测表（优先按记录中的实际模型，缺失时按配置模型），都没有时只显示用量（`/?`）。压缩边界之后尚无新用量、记录无法唯一定位时输出 `ctx=unknown(<原因>)`；观测到的身份与冻结身份不一致（换了会话、终端或名称）时输出 `ctx=unknown(identity_drift)`，不展示旧会话读数。到本角色阈值时标 `OVER`（阈值见下方配置项 `compact_pct`）；在 Owner 或 Advisor 自己的 pane 内运行时，本角色到阈值还会在 stderr 另输出一行 `WARN`，用 grep 过滤 stdout 也看得到。Worker 启动时注入原生自动压缩阈值（Worker 阈值）：Claude Code 用 `CLAUDE_AUTOCOMPACT_PCT_OVERRIDE`，Codex 用按窗口折算的 `model_auto_compact_token_limit`（窗口未知或折算不足 6 万时不注入），agy 用 `AGY_CLI_AUTO_COMPACT_OVERRIDE=40%`；Pi、Qoder 不注入。Owner 与 Advisor 在支持的引擎上以同样方式（同样的跳过条件）注入兜底比例 `compact_pct.fallback`（缺省 50%），平时由协议在 `OVER` 且到达安全停点时经 long-task 自动压缩。实际注入的比例记在该实例的 `native_compact_pct`：投递时只对有该记录的实例豁免 90% 的 `context_full` 保护，旧记录、未注入或重绑后的实例仍受保护。Owner、Advisor 行末的 `auto_compact=enabled` 表示条件齐备（引擎可读用量、long-task 支持该引擎、空闲状态可靠，且已安装的 long-task 的 `compact.py contract` 报告 `input_lock≥1` 并在 `agents` 中包含该引擎），否则输出 `auto_compact=disabled(<原因>)`；long-task 是可选的，没装时原因为 `long_task_missing`，版本太旧（不支持输入锁）时为 `long_task_outdated`，不支持该引擎时为 `long_task_no_engine`（旧版 contract 不带 `agents` 字段时视为仅支持 `claude/codex/pi`），其余功能不受影响。判定按成员所用引擎实际加载 Skill 的位置（用户级、项目级、插件与引擎配置声明的目录）递归展开候选集（跟随符号链接，目录名为 `long-task` 或 `SKILL.md` 声明 `name: long-task` 的都算），并在该行下方以 `long_task=` 列出：每一份可信安装都须满足上述条件（取交集），某份目录在但脚本不可读时为 `long_task_unreadable`，`contract` 以退出码 2 结束时按不认识该子命令的旧版处理（`long_task_outdated`），超时、其他错误或输出不是 JSON 时为 `long_task_contract_failed`，`agents` 为 `null` 等非数组值时为 `long_task_no_engine`；项目目录（启动目录及其上级，有 Git 仓库时到仓库根为止；Claude Code 另含启动目录下各子目录的 `.claude/skills`，Codex 另含项目配置层的 `.codex/skills`）、插件或引擎配置声明的目录中只要存在 long-task 副本，或用户级入口实际指向项目或插件里的文件，即使与用户级安装逐字节相同，也判为 `long_task_untrusted_copy`（列表中标 `(untrusted)`），且从不执行这份副本；来源存在但无法查询，或引擎配置里有 Nakama 不解析的 Skill 来源（如 agy 的 `skills.json`、Codex 配置中的 `project_root_markers` 或可能停用 long-task 的 `[[skills.config]]`），以及 `SKILL.md` 的 `name` 无法确定时，为 `long_task_coverage_unproven`（标 `(unproven)`）；只有在本角色自己的 pane 里运行且该行 `binding=bound` 时才判定，在其他终端看到的行只作展示，为 `other_terminal`，也不探测查看者自己的安装；本角色终端同时带有 Orca 上下文时为 `dual_context`。角色处于压缩窗口时行末标 `compacting`，超过 10 分钟仍未结束标 `compaction-stuck`（不自动删锁，需人工核对）。可信安装为显式目录 `NAKAMA_LONG_TASK_DIR`，以及按引擎的用户级目录：Claude Code 为 `~/.claude/skills`（随 `CLAUDE_CONFIG_DIR`，含 `synced/` 与企业托管目录），Codex 为 `~/.codex/skills`（随 `CODEX_HOME`，含 `.system/`）、`~/.agents/skills` 与 `/etc/codex/skills`，agy 为 `~/.gemini/config/skills` 与 `~/.agents/skills`，各取其中的 `long-task`。Git 根为 HOME（如 dotfiles 仓库）或用户级安装链接进当前仓库（如在 long-task 自己的仓库里开编组）时，用户级安装也算项目内副本，这类仓库里自动压缩不可用。会话中手动 `/add-dir` 或 `--add-dir`、`--plugin-dir` 等启动参数引入的来源不在保证范围内（Nakama 启动成员时不传这类参数），详见 `spec/v1/profiles/herdr.md`。

从其他终端（含 Rex 的 `nakama_status` 浮层）查看时，角色行显示 `auto_compact=disabled(other_terminal)`：这只说明本次 status 不在该角色自己的终端运行，不代表该角色关闭了自动压缩；以角色自己 pane 中的 status 为准。

`status` 还会在上下文读数之后追加 `idle=<N>m`：冻结的原生记录（读数所用的同一份文件）距上次修改的分钟数（只读文件元数据，不写入）。仅在角色状态为 `idle` 或 `done` 时显示；没有该记录（Qoder、Orca，或记录读不到、不唯一）、处于 `identity_drift`、角色在压缩窗口内时都不显示。N 超过该引擎的提示缓存 TTL（Claude、Codex、agy、Pi 均为 60 分钟；Claude 与 Codex 在 #73 本机实测，agy 与 Pi 没有实测；写死在代码里）且上下文达到 10% 以上时，再追加 `cold`。mtime 只是近似；`cold` 只表示缓存可能已过期，不代表需要立即压缩，也不会触发任何动作。

各引擎能力（本机 2026-12-05 核实；功能只按此表启用）：

| 引擎 | 读用量 | 原生阈值 | long-task | 空闲可靠 | Owner 可发 `/compact` |
|---|---|---|---|---|---|
| cc / ccenv | ✅ | ✅（实测触发） | ✅ | ✅ | ✅ |
| codex | ✅ | ✅（0.172.0 实测触发） | ✅ | ✅ | ✅ |
| pi | ✅ | ❌（只能全局或项目级设置） | ✅ | 未核实 | ✅ |
| agy | ✅ | ✅（`AGY_CLI_AUTO_COMPACT_OVERRIDE`，实测触发） | ✅ | ✅ | ✅ |
| qoder | ❌ | ❌ | ❌ | ❌ | ❌ |

## 测试

```sh
gofmt -l .
go vet ./...
go test ./...
go build -trimpath -o bin/nakama ./cmd/nakama
```

夹具 `tests/fixtures/agent_get.json` / `pane_get_shell.json` 取自真实 Herdr 0.9.3 输出（脱敏）：普通 shell pane 也有 `terminal_id`，`agent get` 的 `agent` 字段即 kind、`agent_session.value` 即 session。

`plugin_context_invoke.json` 取自真实 `plugin.action.invoke` 回包里的 `context`（源码确认与注入的 `HERDR_PLUGIN_CONTEXT_JSON` 同值；样本来源是 invoke 回包，非子进程环境）：其中 `tab_label` / `focused_pane_agent` 来自 UI 当前活跃 tab 的逐字段覆盖，与显式传入的 tab/pane 不一致，程序只用 `focused_pane_id`。`agent_start.json` 取自真实 `up` 的 action log 里 native `agent start` 的 stdout（脱敏），仅留作样本，不被解析。

## 已知限制

- 二进制身份只存在于在 Git 检出内用 `go build` 构建的二进制里；`-buildvcs=false`、`go run` 或在 Git 之外构建的没有 VCS 信息，`version` 不打印第二行。release 包在 Git 检出内构建，会打印第二行；但过期告警只与本身是 Git 检出（有 `.git`）的插件根比对，release 安装不会告警。该检查只比对已提交的修订：构建之后未提交的改动不会被发现（脏树构建的二进制在 `version` 第二行有注明）。
- Herdr server 命名空间无法由 CLI 直接证明；锚点证据以 `pane get` 的 `terminal_id` 连续性（init/已有组时比对）代替，本文档如实记录该边界。
- `rebind` 的改名与 Bridge 自动命名之间存在无法消除的竞争窗口（见「电脑或 Herdr 重启后恢复编组」）；漂移时停止并保留计划。
- `rebind` 的 Herdr 调用只经假 herdr harness 验证；真实 Herdr 0.9.3 上 `agent rename` 的返回与 `plugin action invoke` 传参方式未在本版本采样。
- `send` 与 `down` 已在真实 Herdr 0.9.5 上用 Claude Code、Codex、Pi、Qoder 成员端到端跑过：每种引擎都收到交接、完成任务并自己执行 `send` 回报；另外覆盖了收件人忙碌时的有界等待及随后的 `NOT_SENT`、`--resend`、用 `--no-deliver` 答复的同步请求，以及 30 个并发发送。未在真实 Herdr 上取样的有：菜单内重绑，以及 `auto_init` 紧接启动后的时序。
- 插件对成员状态的全部了解都来自 Herdr 的状态识别。Qoder CLI 1.1.89 匹配不到 Herdr 识别清单里的任何规则，始终被报告为 `idle`：正在工作的 Qoder 照样会收到 prompt，`--reply sync` 或 `init` 可能在 prompt 已送达的情况下以 `agent_prompt_stalled` 结束（用 `resolve` 处理）。Codex 出现过一轮进行中被短暂报成空闲的情况，所以 `send` 要求连续两次观测到空闲才投递，这只能缩小窗口，不能消除。
- 被 Herdr 报成空闲的启动对话框会吞掉输入。pane 屏幕上出现 `enter … · esc …` 形式的对话框页脚时 `init` 会拒绝（在 Codex 上见过目录信任、钩子审查等三种）；这是对屏幕文字的匹配，其他对话框抓不到，Qoder 的目录信任对话框就没有可区分的页脚。另外见过仍在启动的 Codex 接收了初始化 prompt 却没有回复。
- agy 1.5.25 已在 Herdr 0.9.5 上完成 transcript 读数校准（`gemini-4-*` 窗口 `1,048,576`，读数与 `/context` 偏差在 ±2% 内）、Worker 原生阈值实测（`AGY_CLI_AUTO_COMPACT_OVERRIDE=40%` 实测触发 `CHECKPOINT`，压缩后基线约 1.9%–2.5%，沿用 `worker` 阈值无需新增 `worker_agy`）、Owner `/compact` + `worker-recovery` 续作、空闲状态四场景、`--resend --wait-idle` 后台补投，以及 Owner `OVER` 时经 `long-task` 自动压缩与恢复（含压缩窗口内 `compacting` 拒投及解锁后后台补投）验证。两个发件人并发竞争时，agy 后到的消息会进入本轮之后的排队队列而非被吞掉，这比 cc 更安全，但 nakama 仍维持原有投递规则。rebind 与含 `cc/haiku` 的 `tests/live-recovery` 整套回归尚未在本轮运行。
- `send` 先查收件人状态再投递；两个发件人同时看到同一收件人空闲时都会投递，第二条 prompt 到达时收件人已在 working。Herdr 没有“比较后发送”的语义，接收方仍依赖协议里“同一 req 只推进一次”的规则。
- 手动启动器（pi/cc/ccenv）首次冻结要求「split 时记录的 terminal_id == 首次 agent get 的 terminal_id」+「kind 等于期望种类」+「实例未被他人具名」；任一不满足即 UNKNOWN 停止。唯一名称兼容项是外部 Bridge 的精确自动名（项目目录 slug + terminal_id 的 SHA-256 前 4 位）：完整启动指纹仍一致时允许替换为角色名；其他名字、缺少启动指纹或指纹漂移仍拒绝。时间戳用于区分创建批次，这项兼容用于避免自动命名阻断 init。
- 半组补建只在 pane 占用状态为 `idle`（确证 `agent_not_found`）时启动；`occupied` 与 `unknown`（get 失败/对象不完整）都在启动前非零终止。
- `agent start` 的返回体结构未采样，不依赖其取证；native 身份一律用有界 `agent get`。

## 暂不支持

popup / TUI、`startup` / `events`、替换 Owner、`sync`、接管旧组、CI。
