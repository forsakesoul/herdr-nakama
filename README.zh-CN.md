# Nakama

[English](README.md) | 简体中文

Nakama 是面向 AI 编码团队的角色化多智能体编排：1 个 Owner 负责设计与验收，1–4 个 Worker 负责实现，0–4 个可选 Advisor 负责独立审查。Nakama 不是终端，也不是运行时，而是把这些团队运行在受支持的运行时里。[Herdr](https://herdr.dev) 是已支持的原生运行时：Nakama 在其中建组、初始化、中途增减成员，并在电脑或 Herdr 重启后把同一支队伍找回来。[Rex](https://www.superlogical.com/rex) 同样支持完整流程，见[在 Rex 中运行](#在-rex-中运行)。[Orca](https://orca.dev) 支持处于预览阶段，仅支持 Codex 与 Claude Code 成员，见[在 Orca 中运行（预览）](#在-orca-中运行预览)。

https://github.com/user-attachments/assets/544a21dd-4909-4f8d-86e6-9d06c26cc2ed

▶ 121 秒使用演示 · [English version](https://github.com/user-attachments/assets/bc844c03-a698-421f-832f-380a46a49d62) · [项目主页](https://forsakesoul.github.io/nakama/)

## 一张图看懂 Nakama

![Nakama 概览：1 个 Owner、1–4 个 Worker 与 0–4 个可选 Advisor 按角色协作；Nakama 负责选人数建组、初始化、查看状态、重启后重新绑定，以及中途添加、移除或替换成员。](docs/media/nakama-overview-zh.png)

每个成员在同一个 Herdr 标签页的独立 pane 中运行；角色分工由提示词和协作协议约定，多个 Worker 各自只修改互不重叠的范围。具体操作与恢复条件见下文。

## 为什么叫 Nakama

*Nakama*（仲間）是《海贼王》里路飞对船员的称呼：不是雇员，也不是工具，而是各自负责一段航程、又把后背交给彼此的伙伴。这正是本插件要组建的团队：

- **Owner：船长。** 定航向：调研、冻结交接包、验收结果。默认不写项目代码，仅在无在途工作时直写版本号、纯文档措辞等琐碎改动。
- **Worker：动手的船员。** 负责其余代码的修改；完成、受阻或上下文快用完时主动回报。
- **Advisor：航海士。** 可选；独立核验方案、审查 diff。

每位伙伴在自己的 pane 里、用自己的引擎航行，共享协议就是他们的沟通方式：冻结交接包、发 NOTICE、谁也不替别人作答。当一场风暴（电脑或 Herdr 重启）把船员吹散时，`nakama rebind` 会像“生命卡”指引方向一样把每个人找回来：还是原来那支船团，而不是重新拉一支。

这个名字是致敬，不代表任何关联：本项目与《海贼王》、尾田荣一郎、集英社及东映动画均无关系。

## 从 herdr-nakama 迁移

仓库已迁移到 [forsakesoul/nakama](https://github.com/forsakesoul/nakama)。旧的 GitHub 地址会跳转，旧项目主页也会跳转到新页面。插件 ID `forsakesoul.nakama`、`nakama` 命令、`NAKAMA_*` 变量、配置、状态与任务目录、编组 ID 和快捷键都没有变化，正在运行的编组无需迁移，也无需回滚。

0.0.44 及更早版本需要一次性升级，因为它们的 `nakama update` 与 `version --check` 无法跟随改名跳转：

- GitHub 安装：执行 `herdr plugin update forsakesoul.nakama`。
- 发布包安装：重新执行“安装”一节中的发布包下载命令，或执行 `NAKAMA_RELEASE_BASE_URL=https://github.com/forsakesoul/nakama nakama update --yes`。
- 源码检出：可选执行 `git remote set-url origin https://github.com/forsakesoul/nakama.git`，然后 `git pull` 并重新构建。

0.1.0 移除了日语。日语环境现在输出英文的 CLI 信息与提示词；如需其他语言，请显式设置 `NAKAMA_LANG=zh` 或 `en`。已有规则快照的编组保留其冻结规则。在规则快照出现之前、以日语提示词建立的编组，需运行 `nakama restore-rules --team <id> --from <v0.0.44 发布包中的 prompts/ja>`，或重新建组。

## 安装

需要 macOS 和 Herdr 0.9.3 及以上。下面的安装命令会在本机构建插件，需要 Go 1.24 及以上；没有 Go 就用后面的发布包。

```sh
# 1. 安装（会执行 manifest 中的构建）；本地开发改用：go build … && herdr plugin link "$PWD" --enabled，每次 git pull 后都要重新构建
herdr plugin install forsakesoul/nakama
# 2. 私有配置：两个配置文件都不存在时，从示例生成 config.local.json（0600）。模型别名、pi_provider 和 cc_env_file 在本地填写。
cfg="$(herdr plugin config-dir forsakesoul.nakama)/config.local.json"
[ -e "$cfg" ] || [ -e "${cfg%/*}/config.json" ] || (umask 077 && mkdir -p "${cfg%/*}" && curl -fsSL https://raw.githubusercontent.com/forsakesoul/nakama/main/config.example.json -o "$cfg.tmp" && mv "$cfg.tmp" "$cfg")
# 3. 绑定快捷键（追加到 ~/.config/herdr/config.toml）后重载配置
herdr server reload-config
```

### 不装 Go：用发布包

发布包内已含编译好的二进制，无需安装 Go，也无需 clone：

```sh
arch="$(uname -m | sed 's/x86_64/amd64/')"
dir="$HOME/.local/share/herdr-nakama"
mkdir -p "$dir" && curl -fsSL "https://github.com/forsakesoul/nakama/releases/latest/download/nakama-darwin-$arch.tar.gz" | tar -xz -C "$dir" --strip-components=1
herdr plugin link "$dir" --enabled
```

固定版本时把 `latest/download` 换成 `download/v0.0.3`；升级时重新执行同一段。从 v0.0.3 起提供。

快捷键示例（`config.toml`）：

```toml
[[keys.command]]
key = "prefix+u"
type = "plugin_action"
command = "forsakesoul.nakama.pick"
description = "nakama: 选择引擎并以当前 pane 为锚点建组"

[[keys.command]]
key = "prefix+i"
type = "plugin_action"
command = "forsakesoul.nakama.init"
description = "nakama: init（初始化当前 anchor 的编组）"
```

## 快速上手

1. **建组**：在项目目录的一个 pane 里按 `prefix+u`，依次选择 Owner、Worker、Advisor 的引擎，以及 Worker / Advisor 的数量（回车取默认，Advisor 可填 `none`）。确认后，插件在当前标签页里为每个成员分出一个 pane，把 pane 标签设为成员键（O1、A1…、W1…，只作显示），再启动 agent。
2. **初始化**：等各 pane 里的 agent 启动好（有授权对话框就先处理），按 `prefix+i`。每个成员会收到自己的角色说明和协作规则。
3. **开始工作**：在 Owner 的 pane 里说出需求。Owner 拆分任务并交给 Worker，Worker 完成后回报，Advisor 按需审查。
4. **在已有 Agent 会话里分工**：如果你已在某个 Agent pane 里工作，想拆分任务，可以让该 Agent 运行 `nakama up --roles ow --handoff ./task.md`（需要 Advisor 时用 `oaw`，并配置 Advisor 引擎）。它按组合建组、完成初始化，并把整理好的任务作为首个任务交给 Owner。规则见 [`up --roles` 与 `up --handoff`](docs/reference.zh-CN.md#用法)。

查看编组状态：`herdr plugin action invoke status --plugin forsakesoul.nakama`。

## 中途增减成员

在编组的任意一个 pane 里再按 `prefix+u`，打开的是该编组的管理菜单：

| 按键 | 作用 |
|---|---|
| `n` / `a` | 添加 Worker / Advisor |
| `r` / `x` | 移除 Worker / Advisor |
| `w` / `v` | 替换 Worker / Advisor（换引擎，或换掉没有进展的成员） |
| `c` | 清理任务记录 |
| `b` | 重启后重绑编组（仅在需要时显示） |
| `d` | 解散编组：状态归档，pane 保留 |

- 添加或替换后，等新成员启动好再按一次 `prefix+i`：新成员完成初始化，其他成员收到最新的成员名单。
- 新成员只在当前标签页内打开。Worker 至少保留 1 个，Worker 和 Advisor 各最多 4 个，Owner 不可替换。
- 被移除或替换的成员，其 pane 会保留，由你自行关闭。替换 Worker 前请先确认旧 Worker 已停止写入，避免新旧两个 Worker 同时改同一范围。
- 同类成员有多个时，移除或替换会先让你输入成员键（如 `W2`）。

## 重启后恢复

电脑或 Herdr 重启后，各 pane 的终端标识会变化，编组需要重新绑定才能继续使用：

```sh
nakama rebind --team <id> --preflight      # 只读预检，列出新旧差异
nakama rebind --team <id> --confirm-anchor <新锚点 terminal>
```

按预检输出的提示补充确认参数。恢复的是原来那支队伍，各成员保留原有对话。拒绝条件和部分失败后的处理见[参考文档](docs/reference.zh-CN.md)。

若某个 Worker 或 Advisor 已无法找回（pane 已关闭，或会话已换成另一个），预检会拒绝并提示加上 `--retire <成员键>`：它在同一次重绑中停用这些成员（pane 保留），其余成员照常重绑。之后可用 `add` 补人。

也可以在编组任一 pane 按 `prefix+u` 选 `b`：它显示同样的预检结果，确认后按观测到的值重绑。

## 在 Rex 中运行

Nakama 在 [Rex](https://www.superlogical.com/rex) 中支持同样的完整流程：建组、初始化、收发消息、增减成员、自动压缩、重启后重绑，五个引擎都可用。

- **获取 `nakama`。** 用[发布包](#不装-go用发布包)，或在源码目录运行 `go build -trimpath -o bin/nakama ./cmd/nakama`。Rex 没有插件管理器；Nakama 从不自行启动 Rex server。
- **动作与快捷键。** 在 `~/.config/rex/init.lua` 中加入 `dofile("/path/to/nakama/rex/nakama.lua")`，再运行 `rex config reload`。命令面板里会出现 *Nakama: pick engines and create a team*、*up*、*init*、*status*、*rebind*，每个都在焦点 block 的目录打开浮层终端，并以该 block 为锚点；可用 `rex.bind` 绑定快捷键，例如 `rex.bind("shift+cmd+t", "nakama_pick")`。
- **命令行。** 在项目目录的 Rex 终端里，`nakama up …` 与 `nakama init --team <id>` 的用法与 Herdr 相同。成员以分屏 block 打开，标签为 O1、A1…、W1…；各 agent 在 Rex 中上报状态后再 init。
- **自动压缩**需要支持 Rex 的 [long-task](https://github.com/forsakesoul/awesome-skills/tree/main/long-task)（其 `contract` 的 `hosts` 含 `rex`）；旧版时 `status` 显示 `auto_compact=disabled(long_task_no_host)`。Codex 成员以 `--no-daemon` 启动，以便 Nakama 找到其会话。
- **Rex 重启后。** block 与标签会保留，但里面换成了 shell。先运行 `nakama rebind --team <id> --preflight`：它只做只读预检，不启动任何成员，也不重绑。然后按预检要求带上确认参数，执行 `nakama rebind --team <id>`（同上文两步）。这一步会在各成员原会话中重新启动它（`claude --resume`、`codex resume`、`pi --session`、`agy --conversation`、`qodercli --resume`），再重绑编组。锚点 shell 与 Herdr 一样需要 `--confirm-anchor`。
- **数据位置。** 编组状态放在状态目录下的 `runtimes/rex/`，任务记录放在 `.nakama-rex/<team id>/`，与 Herdr、Orca 编组隔离。同一 id 存在于多个运行时时，用 `NAKAMA_RUNTIME=herdr|orca|rex` 指定。在 Rex 终端里运行的 Herdr 按 Herdr 处理。

用 iPhone 建组或接着操作已有团队，见 [Rex 手机端使用指南](docs/rex-ios.zh-CN.md)。运行时细节见[在 Rex 上运行](docs/reference.zh-CN.md#在-rex-上运行)。

## 在 Orca 中运行（预览）

Nakama 也可以在 Orca 终端里建组并运行。首版只支持 Codex 与 Claude Code 成员。

https://github.com/user-attachments/assets/f6404f73-84cd-421e-a3b9-58ffbfe51fd3

Orca 接入演示 · 55 秒，普通话旁白，中文字幕

- **获取 `nakama`。** Orca 没有 Herdr 的插件和快捷键，需要通过命令行使用。获取方式与[安装](#安装)一致：用[发布包](#不装-go用发布包)，或 `go build ./cmd/nakama`。
- **建组与初始化。** 在项目目录下打开的 Orca 终端里，用实际可用的引擎运行 `nakama up --owner <cc/模型> --worker <codex/模型:effort>`，等 agent 在 Orca 中出现后，再运行 `nakama init --team <id>`。Codex 必须显式写出模型，因为 Orca 默认的 Codex 模型在部分账号上不可用。
- **首版限制。** 只支持 `codex` 与 `cc`/`ccenv`（Claude Code）；不做自动压缩（`status` 显示 `auto_compact=disabled(orca_unsupported)`）；不支持 `rebind`，Orca 重启后需要 `nakama down` 再重新建组；中断成员需要手动操作。
- **数据位置。** 编组状态放在状态目录下的 `runtimes/orca/`，任务记录放在项目里的 `.nakama-orca/<team id>/`，两者都与 Herdr 编组隔离，同名的 Herdr 编组和 Orca 编组不会互相覆盖。
- **同时使用 Herdr 与 Orca。** 在 Orca 终端里又启动了 Herdr，或 Herdr 与 Orca 各有一个同名编组时，用 `NAKAMA_RUNTIME=herdr` 或 `NAKAMA_RUNTIME=orca` 指定宿主。

细节与拒绝条件见参考文档的[在 Orca 上运行（首版）](docs/reference.zh-CN.md#在-orca-上运行首版)。

## 任务记录

每个编组在项目目录下有一个 `.nakama/<编组ID>/` 目录，保存交接包、回报和审查结论，默认不进入 Git。任务完成后不会自动删除：你说可以删，Owner 才清理；也可以用管理菜单的 `c` 或 `nakama clean` 自己清理。交付前 Owner 须通过 `nakama accept --team <id> --task <task_id> --strict`，核对交接里的验收清单与各回报证据；证据只覆盖取证时的代码快照，证据覆盖范围内的代码变化或缺少必需的审查都会列为缺口并给出补救办法。`clean` 删除前会重跑同一核对，有缺口的任务保留；唯一例外是符合条件的旧编组无索引任务，会在警告后照常删除，无需 `--force`。`--force` 才会强删任何有缺口的任务，且不代表验收通过。详见[任务目录与清理](docs/reference.zh-CN.md#任务目录与清理)。成员之间通过 `nakama send` 互发消息：它为每条消息编号、把正文存到这里，并在台账里记录是否送达；`nakama status` 会列出还没等到答复的请求和没送达的消息。

## 配置

配置目录：`$HERDR_PLUGIN_CONFIG_DIR`（Herdr 注入），否则 `${XDG_CONFIG_HOME:-$HOME/.config}/nakama`。
将 [config.example.json](config.example.json) 复制到该目录下的 `config.local.json`，在本地填写角色默认值、模型别名、provider 和路径。缺少 `config.local.json` 时，Nakama 会读取同目录下已有的 `config.json`。

- 引擎写法是 `<launcher>/<model>[:effort]`，也可以在 `engine_map` 里定义简写。
- `projects` 为指定仓库设置编组名前缀和项目背景文件，初始化时一并带给各成员。 若希望 Owner/Advisor 到阈值时自行原生压缩，请在项目上下文文件或需求中明确授权；否则它们只报告阈值与手动 /compact 入口。
- 首次建组时，Nakama 会提示用 `nakama project init` 生成上下文、登记关联仓库。要解除一对仓库的关联，用 `nakama project unlink`。 [项目上下文与跨仓关联](docs/reference.zh-CN.md#项目上下文与跨仓关联)
- `default_profile.auto_init: true` 会在建组、加人或换人后接着初始化。默认关闭，方便你先核对各 pane 的模型和权限。带 `--handoff` 的 `up` 本次总会初始化，不受此设置影响。
- 界面和提示词语言由 `NAKAMA_LANG=en|zh` 决定，未设置时跟随系统语言；需设置在启动 Herdr 的环境里。
- 各启动器的细节（`pi` 的 provider、`ccenv`、Claude 模型预设）见[参考文档](docs/reference.zh-CN.md)。

项目上下文与跨仓编组 · 49 秒，中文配音与字幕

https://github.com/user-attachments/assets/17e57c2f-5797-4bd9-993b-0c3ef1a781c2

## 命令

```sh
nakama up [--related] [--owner E] [--worker E] [--workers N] [--advisor E|none] [--advisors N] [--roles ow|oaw|…] [--handoff FILE|-] [--pane P] [--cwd C]
nakama init --team <id> [--pane P] [--cwd C]
nakama status [--team <id>] [--repo]
nakama rebind --team <id> [--preflight | --discard-pending] [--confirm-session <成员键|anchor>=<session>]... [--confirm-anchor <terminal>] [--retire <成员键>]...
nakama add --team <id> [--role worker|advisor] [--engine E]
nakama drop --team <id> [--role worker|advisor] [--instance N]
nakama swap --team <id> --role worker|advisor [--instance N] [--engine E]
nakama accept --team <id> --task <task_id> [--strict]
nakama clean [--team <id>] [--task <task_id>]... [--all] [--yes] [--force]
nakama send --team <id> --task <task_id> --to <成员键> --title <标题> --file <正文文件> [...]
nakama rules --team <id> [--from <成员键>] [--section <章节>[,<章节>] | --initial]   # 只读重读本角色规则（压缩或会话恢复后）；--section 只取所列按需章节
nakama down --team <id> [--yes]
nakama resolve --team <id> --delivered | --not-delivered
nakama version [--check]
nakama update [--check] [--yes]
```

## 升级

用 `herdr plugin action invoke version --plugin forsakesoul.nakama` 查看当前版本和最新发布，用 `update` action（或在插件目录执行 `bin/nakama update`）升级。升级方式取决于安装方式：从 GitHub 安装的交给 `herdr plugin update`；link 的发布包会下载新包、按 `SHA256SUMS` 校验后原地替换；源码检出不会被改动，只提示你 `git pull` 后重新构建。link 的源码检出每次 `git pull` 后都要重新构建；重建之前，每条 `nakama` 命令都会在 stderr 提示二进制落后于源码树。不兼容变更会升 minor 版本（`0.0.x → 0.1.0`）；升级和上述提示遇到这种跨越时会指向发布说明，请读完再继续使用已有编组。升级后执行 `herdr server reload-config`。

用 0.0.16 新建的编组会保存共享协议和三个角色模板，升级后继续使用原规则。更早的编组遇到协议漂移时，可从建组时的可信版本恢复：`nakama restore-rules --team <id> --from /path/to/trusted-old-copy/prompts/zh`。恢复后，在受影响的成员 pane 重读原来的 `rules` 即可。

## 反馈问题

命令在终端或选择界面里报错时，Nakama 会给出一个新建 GitHub issue 的链接，已预填版本、环境和本次报错日志。不会自动发送：检查内容、删去不想公开的部分后再提交。

## 更多

- [参考文档](docs/reference.zh-CN.md)：完整配置、命令细则、状态与安全、重启恢复的全部规则、协议来源、测试与已知限制。
- [共享协议与角色提示词](prompts/zh/)：各角色实际收到的内容。
- [项目主页](https://forsakesoul.github.io/nakama/)
- 社区友链：[LINUX DO](https://linux.do/)

## 致谢

- [Herdr](https://herdr.dev)（[herdrdev/herdr](https://github.com/herdrdev/herdr)，Apache-2.0）：Nakama 所运行的编码 agent 终端复用器，所有 pane、agent 与改名操作都经由它的 CLI 完成。
- [Rex](https://www.superlogical.com/rex)：Nakama 也运行其上的终端复用器，block、程序状态与输入都经它的 CLI。
- [Orca](https://orca.dev)（[stablyai/orca](https://github.com/stablyai/orca)，MIT）：Nakama 也可运行其上的 agent 终端工作区（预览），成员通过它的 CLI 驱动。
- [motion-use](https://github.com/leeguooooo/motion-use)（MIT）：用于编排和渲染使用演示视频，包括字幕、画面文字和旁白的检查。
- [Azure AI 语音](https://azure.microsoft.com/products/ai-services/ai-speech)：视频旁白的神经网络语音合成。

## 许可证

[MIT](LICENSE)
