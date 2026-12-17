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
| rebind | 另核 workspace、tab、cwd，名字归属，原生会话 transcript 元数据；提交时按 `pane process-info` 中与引擎同名的进程及其环境变量记录 `native_compact_pct`（读不到记 0），模型或注入缺失只警告 |
| 已有编组的 add / swap / drop / init / up | 锚点 `pane get` 的 workspace、terminal 与身份须与记录一致；`pane get` 报 `pane_not_found` 时改为要求至少一名、且每名已冻结身份的成员仍为 bound（允许 ID-2 补全），此时 Worker 没有前序同类成员就从 Owner 向下 split（`checkAnchorServer`、`splitMember`） |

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
| label | `pane rename <pane> <成员键>`：split 后设一次，只作显示，不参与身份与投递；失败只警告 |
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
- 编组状态当前为 schema 5，读取上限为 6；schema 7 属于 Orca 编组，Herdr 状态目录不读写（见 `profiles/orca.md`）。

## 输入框判定

`emptyComposer(kind, screen)` 读取带 ANSI 的可见屏幕。Claude 的会话有名字时，名字画在输入框上边框里（`──── <名字> ─`），上边框可以与下边框不同，输入行仍按原规则判断。fixture 为 `conformance/v1/herdr/composer.json`，键为引擎，值为“样本标签 → 屏幕”；标签是 `empty` 或以 `empty_` 开头时，预期结果为 true。

`compact.py` 尚未支持 qoder；它在 awesome-skills 中的副本是本 fixture 去掉 qodercli 后的内容，P1b 统一。codex 0.174 在提示行上下各画一整行 `─` 边框，`_v0174*` 样本覆盖该布局。
agy 1.5.30 把提示符 `> ` 合进同一个着色段，旧版的分段写法仍然接受；两种写法后面都必须紧接暗色占位段才算空，接普通文字仍判为非空。`_v1530` 样本覆盖该布局。

## Skill 加载路径（GATE-7 的候选集）

参考实现按下表展开 Skill 根（`compactgate.go` `engineSkillRoots` / `longTaskCandidates`），裁决规则见 GATE-7。

- 可信安装另含显式覆盖目录 `NAKAMA_LONG_TASK_DIR`（不限位置）。
- 项目级目录从 cwd 逐级向上，有 Git 根时止于根，否则到文件系统根。项目级根与可信根是同一目录时的归属、副本裁决、`path` 选择器与威胁模型均以 GATE-7 为准。
- 每个根都递归发现，跟随目录符号链接（按真实路径防环），跳过 `.git` 与 `node_modules`；累计超过 20000 个目录即判覆盖未证实。Codex 自身对 User/Repo/Admin 根同样递归、跟随链接（codex-rs `ext/skills/src/loader/host.rs`）；对其他引擎递归只会多发现，不会少判。
- 宁可多列：多列可信根只会让交集更严，多列项目或额外来源只会更多判为 disabled，都不会误判 enabled。

| 引擎 | 可信根（用户级、管理员） | 项目级根 | 额外根与配置 | 证据 |
|---|---|---|---|---|
| Claude Code | `${CLAUDE_CONFIG_DIR:-~/.claude}/skills`（含 `synced/`）、企业托管 `/Library/Application Support/ClaudeCode/.claude/skills`（Linux 为 `/etc/claude-code/.claude/skills`） | `.claude/skills`；cwd 子树中的每个 `.claude/skills`（子目录按需加载） | 插件 `${CLAUDE_CONFIG_DIR:-~/.claude}/plugins` | 官方文档 `code.claude.com/docs/en/skills.md`「Where skills live」列出 Enterprise、Personal、Project、Nested、Additional directory、Plugin、claude.ai 七类；`permissions.additionalDirectories` 不加载 Skill。`CLAUDE_CONFIG_DIR` 替换全部 `~/.claude` 路径（`claude-directory.md`） |
| Codex | `${CODEX_HOME:-~/.codex}/skills`（含 `.system/`）、`~/.agents/skills`、系统配置层 `/etc/codex/skills` | `.agents/skills`、项目配置层 `.codex/skills` | 插件 `${CODEX_HOME}/plugins`；用户级、系统级与各级项目 `config.toml` 的非注释行提到 `project_root_markers` 或 `long-task`、含 `\u`/`\U` 转义，或 `path =` 选择器（相对路径按配置文件所在目录解析）指向某份可信安装的 `SKILL.md` 或目录时，覆盖未证实 | codex-rs `rust-v0.172.0`：`ext/skills/src/host_roots.rs`（配置层根：User 层 `skills`、`~/.agents/skills`、`.system`，Project 层 `.codex/skills`，System 层 `/etc/codex/skills`；cwd 至项目根的 `.agents/skills`，项目根由 `project_root_markers` 决定）、`config/src/skills_config.rs`（`[[skills.config]]` 只按 name/path 启停已发现的 Skill，可停用唯一安装）、`skills/src/parser.rs`（frontmatter 按 YAML 解析 `name`） |
| Pi | `${PI_CODING_AGENT_DIR:-~/.pi/agent}/skills`、`~/.agents/skills` | `.pi/skills`、`.agents/skills` | — | `@earendil-works/pi-coding-agent` 1.7.0 `docs/skills.md`「Add it to Pi」、`docs/cli.md`、`dist/core/package-manager.js` `collectAncestorAgentsSkillDirs`。Pi 的 idle 不可靠，判定在第 2 步 disabled，不展开候选集 |
| agy | `~/.gemini/config/skills`、`~/.agents/skills` | `.agents/skills`、`_agents/skills`、`.gemini/skills`、`.claude/skills`、`.cursor/skills` | 插件 `~/.gemini/config/plugins`；`~/.agents/skills.json`、`~/.gemini/config/skills.json`、各级 `.agents/skills.json` 与 `.agents/plugins.json` 存在即覆盖未证实（可指向共享目录，格式无公开文档） | agy 二进制中的字符串（`~/.gemini/config/skills/`、`~/.agents/skills`、工作区 `.agents/skills`、`.agents/skills.json`、`plugins/<name>/`），无可引用文档 |
| Qoder | — | — | — | 不支持原生压缩，第 2 步 disabled |

保证范围之外（用户决定，见 GATE-7「保证范围」）：会话中手动 `/add-dir`，`--add-dir`、`--plugin-dir` 等启动参数引入的来源，以及只有完整 YAML/TOML 解析才能识破的刻意编码。Nakama 启动成员时不传这类参数（`engine.go` `paneCommand` / `startArgs`）。Pi 的 `--skill`、settings 资源与包在 Pi 获得自动压缩资格（idle 可靠）之前不展开。

## 跨编组收件箱布局 `[impl]`

跨编组消息（见 `04-messaging.md`）在收件编组的任务目录下使用 `.inbox/`：`ledger.jsonl`（入站行，以 `From=<编组>:<成员键>` 与 `Req` 为键）与副本文件 `<发件编组>__<task>__<inst>.md`。这些字节不属于已冻结的持久化格式，但目录名与文件名按此布局固定。`clean --task` 只删除台账列出的任务目录，不触及 `.inbox`；`down` 对任务目录只做非递归删除，`.inbox` 存在时目录保留并提示用户自行处理。
