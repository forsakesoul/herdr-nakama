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

## Skill 加载路径（GATE-7 的候选集）

参考实现按下表展开候选集（`compactgate.go` `engineSkillRoots` / `longTaskCandidates`）。

- 可信安装另含显式覆盖目录 `NAKAMA_LONG_TASK_DIR`（不限位置）。
- 项目级目录从 cwd 逐级向上，有 Git 根时止于根，否则到文件系统根；真实路径等于某个用户级目录的跳过。
- 宁可多列：多列可信目录只会让交集更严，多列项目或额外来源只会更多判为 disabled，都不会误判 enabled。
- 子树扫描不跟随目录符号链接，跳过 `.git` 与 `node_modules`；超过 100000 个条目即判覆盖未证实。

| 引擎 | 可信（用户级、托管） | 项目级（存在即 disabled） | 额外来源 | 证据 |
|---|---|---|---|---|
| Claude Code | `${CLAUDE_CONFIG_DIR:-~/.claude}/skills`、其下 `synced/`、托管目录 `/Library/Application Support/ClaudeCode/.claude/skills`（Linux 为 `/etc/claude-code/.claude/skills`） | `.claude/skills` | 插件：`${CLAUDE_CONFIG_DIR:-~/.claude}/plugins` 子树中任意 `skills/long-task`；子目录按需加载：cwd 子树中任意 `.claude/skills/long-task` | 官方文档 `code.claude.com/docs/en/skills.md`「Where skills live」列出 Enterprise、Personal、Project、Nested、Additional directory、Plugin、claude.ai 七类；`permissions.additionalDirectories` 不加载 Skill。`CLAUDE_CONFIG_DIR` 替换全部 `~/.claude` 路径（`claude-directory.md`） |
| Codex | `${CODEX_HOME:-~/.codex}/skills`、其下 `.system/`、`~/.agents/skills` | `.agents/skills` | 插件：`${CODEX_HOME}/plugins` 子树中任意 `skills/long-task`；`config.toml`（用户级与项目各级 `.codex/config.toml`）中 `[[skills.config]]` 的 `path` 指向 long-task 时按副本处理，其他 skills 表或键判覆盖未证实 | codex-cli 0.172 原生二进制中的来源名 `codex-home-skills`、`user-agent-skills`、`.agents/skills`、`system-skills`、`plugins/cache` |
| Pi | `${PI_CODING_AGENT_DIR:-~/.pi/agent}/skills`、`~/.agents/skills` | `.pi/skills`、`.agents/skills` | — | `@earendil-works/pi-coding-agent` 1.7.0 `docs/skills.md`「Add it to Pi」、`docs/cli.md`、`dist/core/package-manager.js` `collectAncestorAgentsSkillDirs`（仅受信任项目扫描 `.agents/skills`）。Pi 的 idle 不可靠，在第 1 步 disabled，不展开候选集 |
| agy | `~/.gemini/config/skills`、`~/.agents/skills` | `.agents/skills`、`_agents/skills`、`.gemini/skills`、`.claude/skills`、`.cursor/skills` | 插件：`~/.gemini/config/plugins` 子树中任意 `skills/long-task`；`~/.agents/skills.json`、`~/.gemini/config/skills.json`、各级 `.agents/skills.json` 与 `.agents/plugins.json` 存在即覆盖未证实（可指向共享目录，格式无公开文档） | agy 二进制中的字符串（`~/.gemini/config/skills/`、`~/.agents/skills`、工作区 `.agents/skills`、`.agents/skills.json`、`plugins/<name>/`），无可引用文档 |
| Qoder | — | — | — | 不支持原生压缩，第 1 步 disabled |

仍不可见的来源：运行期 `/add-dir`、`--add-dir`、`--plugin-dir` 等启动后或启动参数才引入的来源。Nakama 自己启动成员时不传这些参数（`engine.go` `paneCommand` / `startArgs`）；用户在会话中手动添加的目录不在判定范围内。Pi 的 `--skill`、settings 资源与包在 Pi 获得自动压缩资格（idle 可靠）之前不展开。
