# Herdr 运行时档案

本档案冻结 Herdr 版 Nakama 现有的全部持久化字节。改动其中任何字节都属于协议破坏性变更。

## 身份

- 身份字段为 `{terminal_id, pane_id, kind, session}`（`state.go` `Ident`）。ref 为 `{terminal_id, pane_id}`；“尚未观测”的 session 用空串表示。
- 各操作使用的证据：

| 操作 | 证据 |
|---|---|
| 普通 send / init / TEAM_UPDATE | terminal、pane、kind、session（`verifyIdentity`） |
| split | split 前读 base pane、split 后读新 pane，两者的 workspace/tab 都须等于锚点记录；新 pane 的 terminal_id 记为首次冻结的连续性证据（`runSplit`） |
| launch（本次 split 出的 pane） | 沿用 split 的证据，不再核 tab |
| launch（半组恢复中已有但未启动的 pane） | pane 占用状态为 idle、引擎前置满足；不再核 tab（`ensureRole`） |
| 首次冻结 | 启动取证的身份；pane-run 引擎另核 pane 的 terminal 等于 split 时记录的值（`verifyFirstFreeze`） |
| rebind | 另核 workspace、tab、cwd，名字归属，原生会话 transcript 元数据 |

- 调用者证据（见 `03-identity.md` ID-5）：
  - 建组锚点：`--pane`，否则插件上下文 `HERDR_PLUGIN_CONTEXT_JSON.focused_pane_id`，否则 `HERDR_PANE_ID`，再用 `pane get` 读回；三者都没有时用 `pane current --current`（`identity.go` `normalizeAnchor`）。
  - 业务发件人：`HERDR_PANE_ID` 对应的在册成员；没有该变量时须 `--from`。
  - Herdr CLI 无法直接证明 server namespace，只能证明 workspace、tab、cwd、pane、terminal 的连续性。

## 锁键 D0

```
D0 = sha256_hex(json.dumps({"pane_id": P, "session": S, "terminal_id": T}, sort_keys=True))
```

- 使用 Python `json.dumps` 的默认设置：`ensure_ascii=True`，分隔符为 `", "` 与 `": "`。空 session 按空串参与计算。
- Go 实现为 `compactgate.go` 的 `ltDigest` / `pyJSONString`，Python 实现为 `compact.py` 的 `identity_digest`。
- 黄金值：`conformance/v1/herdr/lock_key.json`。

## 运行时操作映射

| 能力 | Herdr 命令 |
|---|---|
| anchor / verify | `pane get`、`pane current --current` |
| split | `pane split --pane <base> --direction … --cwd … --no-focus` |
| launch | `agent start`（agent-start 类引擎）或 `pane run`（cc/ccenv/pi/agy） |
| observe | `agent get` |
| screen | `pane read --source visible --format ansi` |
| submit | `agent prompt <name> <text>`；sync 时加 `--wait --timeout 120000` |
| 读回 | `agent read … --source recent-unwrapped --lines 120`（取末尾 16 KB） |
| 首次绑定 | agent-start：启动时即绑定名字；pane-run：核对启动时的身份 → 必要时 `agent rename` → 复核 |
| interrupt | `pane send-keys <pane> esc` |
| enumerate | `agent list` |

## 存储

- 状态目录按优先级取第一个（`state.go` `newStore`）：
  1. `HERDR_PLUGIN_STATE_DIR`；
  2. `<base>/herdr/plugins/forsakesoul.nakama/`，仅当该目录已存在；
  3. `<base>/nakama/`。

  其中 `<base>` 为 `$XDG_STATE_HOME`，未设置时为 `$HOME/.local/state`。编组状态在状态目录的 `teams/` 中，规则快照在 `rule-snapshots/` 中。
- 任务目录根为 `<cwd>/.nakama/<team_id>/`。
- 编组状态当前为 schema 5，读取上限为 6。

## 输入框判定

`emptyComposer(kind, screen)` 读取带 ANSI 的可见屏幕。fixture 为 `conformance/v1/herdr/composer.json`，键为引擎，值为“样本标签 → 屏幕”；标签是 `empty` 或以 `empty_` 开头时，预期结果为 true。

`compact.py` 尚未支持 qoder，也尚未覆盖 codex 默认主题；它在 awesome-skills 中的副本目前是本 fixture 的子集，P1b 统一。

## Skill 加载路径（GATE-8 的覆盖依据）

P0 只记录证据，不改变探测代码。参考实现当前探测：显式覆盖目录 `NAKAMA_LONG_TASK_DIR`（不限位置），以及四个默认用户级目录 `~/.claude/skills/long-task`、`~/.codex/skills/long-task`、`~/.agents/skills/long-task`、`~/.pi/agent/skills/long-task`。不自动扫描项目目录。

下表来自本机安装包的文档与二进制中的字符串（2026-12 核查；Claude Code、agy、Qoder 来自二进制或 `app.asar` 中的字符串，没有可引用的文档段落），只作为 P1 的起点。标“未证实”的来源在 P1 中一律按“覆盖未证实 → disabled”处理，直到补齐证据。

| 引擎 | 已有证据的路径 | 未证实 |
|---|---|---|
| Claude Code | 项目级 `<cwd>/.claude/skills`（内置帮助文本） | 用户级 `~/.claude/skills`（推断）；`.agents/skills` 是否扫描；插件目录；环境变量 |
| Codex | 无 | 全部（本机为包装器启动，未定位到原生二进制） |
| Pi（`@earendil-works/pi-coding-agent` 1.7.0） | 用户级 `<agent-dir>/skills` 与 `~/.agents/skills`；项目级 `.pi/skills`，以及从 cwd 逐级向上的每个 `.agents/skills`：在 Git 仓库内止于仓库根，不在仓库内时一直到文件系统根；只有项目被信任时才扫描这些项目级 `.agents/skills`（`docs/skills.md`「Add it to Pi」，`dist/core/package-manager.js` `collectAncestorAgentsSkillDirs`）。`<agent-dir>` 默认 `~/.pi/agent`，`--agent-dir` 优先于 `PI_CODING_AGENT_DIR`（`docs/cli.md` `--agent-dir`）。额外来源：`--skill <path>`（可重复）、settings 的资源配置、Pi 包、扩展的 `skillPaths`；`--no-skills` 关闭发现与配置来源，但显式 `--skill` 仍加载（`docs/cli.md`、`docs/settings.md#resources`、`docs/packages.md`） | settings 与 Pi 包引入的具体路径需按成员的配置解析；无法解析时按未证实处理 |
| agy | 项目级 `<workspace>/.agents/skills`，以及仓库内 `.agents/skills.json` 指向的共享目录（二进制字符串） | 用户级目录 |
| Qoder | 用户级 `~/<配置目录>/skills`、`~/.agents/skills`（后者有设置开关），以及项目级目录（`Qoder.app` 的 `app.asar`） | 配置目录名（推断为 `.qoder`）；项目级的确切路径；`.agents/skills` 开关的默认值 |

