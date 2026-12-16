# 05 压缩闸门

压缩控制器（`compact.py`）与发送端（Nakama）通过共享状态根 `${XDG_STATE_HOME:-~/.local/state}/long-task/compactions/` 互斥。

## 窗口与输入锁 `[impl]` `[client:compact]`

- **GATE-1** 压缩窗口 = 路径 `locks/<lock_key>` 存在。检查方 MUST 以 `lstat` 判定：只要该路径存在（无论是否是目录、是否是符号链接）就视为窗口打开；读取失败（不存在以外的错误）视为状态不可读（`compactgate.go` `compactionState`）。窗口的生命周期（`compact.py` `start` / `run`）：
  - `start` 在输入锁内创建窗口。随后创建 request 目录；这一步失败时窗口**会遗留**，且没有对应的 request。request 目录建好之后，写入恢复包、request 与 state、启动控制器以及输出结果，这一段的任何异常都会删除窗口再报错（包括控制器已经启动、只是输出失败的情况）；
  - `run` 先读取 request 与 state 并认领（`controller.claim`），这些步骤失败时直接退出，窗口保留，state 不改为 `blocked`；
  - 进入受保护的主流程后：恢复 prompt 提交成功才删除窗口；捕获失败后不主动删除窗口（因为某次提交可能已经送达），保留恢复包，并**尝试**把 state 记为 `blocked`；这次写入也可能失败，此时 state 停留在最后一次成功落盘的阶段（例如 `restore_sending`）。

  因此恢复方 MUST NOT 从“没有 blocked 记录”推断窗口已清，也不能从“start 报错”推断没有窗口；应以实际的窗口路径、request/state 与原生 transcript 共同核销，再按 `compact.py` 的报错提示人工删除空窗口。
- **GATE-2** 输入锁 = 对 `input/<lock_key>.lock` 持有 flock（文件不删除，由内核在进程退出时释放）。“开始压缩（创建窗口）”与“提交外部输入（在门内确认没有窗口）”在同一身份的输入锁内互斥。
- **GATE-3** 外部输入包括 send、init、TEAM_UPDATE、rename 之后的提示等。它们 MUST 在输入锁内确认没有窗口后再提交。窗口状态无法读取时拒绝，原因记为 `compaction_state_unreadable`；锁长时间被占用时拒绝，原因记为 `input_busy`。
- **GATE-4 控制器例外**：已原子认领某个 request 的控制器，只能对**同一身份、该请求当前阶段**提交原生压缩命令和恢复 prompt 这两类输入，这两类输入可以在自己的窗口内提交。控制器仍须核对身份、cwd、输入框为空和原生事件。普通调用者没有任何绕过闸门的开关。
- **GATE-5** 锁键 `lock_key(identity)` 由档案定义。Herdr 使用 D0，永久冻结（见 `profiles/herdr.md`）；Orca 见 `profiles/orca.md`；Rex 沿用 D0（见 `profiles/rex.md`）。

## 能力契约 `[client:compact]` `[impl]`

- **GATE-6** `compact.py contract` 输出 `{"input_lock": 1, "agents": [...], "hosts": [...]}`。不含 `agents` 字段的旧输出视为只支持 claude、codex、pi；不含 `hosts` 字段的旧输出视为只支持 herdr。
- **GATE-7** 自动压缩是否启用由 Nakama 判定，**完全不依赖 prompt**（对仍用冻结旧规则的编组同样生效），只对 Owner 与 Advisor 判定（`compactgate.go` `autoCompactState` / `longTaskCandidates`）：
  1. 只有本次 `status` 运行在该角色自己的终端时才继续判定，即调用方 pane（Herdr 为 `HERDR_PANE_ID`，Rex 为经读回核对的 `REX_BLOCK`）等于成员 pane，且该行 `binding=bound`。其他终端无法证明该角色的启动环境与候选集，那里的行一律 `other_terminal`，不展开候选集，也不执行任何 contract。角色只能依据自己终端里本角色那一行启动压缩。
  2. 引擎提供上下文读数、支持 long-task、idle 状态可靠，否则 `no_reading` / `no_long_task` / `idle_unreliable`。
  3. 按成员的引擎与编组 cwd 展开 Skill 根，范围见档案「Skill 加载路径」：
     - 可信根：显式覆盖目录、该引擎的用户级目录与管理员目录；
     - 项目级根：cwd 及其祖先（有 Git 根时止于根）下该引擎的项目级目录；Claude Code 另含 cwd 子树中每个子目录的逻辑入口 `<dir>/.claude/skills`（入口可链接到任意名字的目录；先找出这些根再扫描）。项目级根与某个可信根是同一目录时，只有二者路径相同（cwd 即 HOME）或目录实体在该项目目录、编组 cwd 与 Git 根之外（项目入口指回用户安装）才算用户安装；用户级根链接进项目里的实体目录（含编组内子项目共用的目录）时，该目录归项目；
     - 额外根：插件目录。
     每个根都递归发现 long-task，跟随目录符号链接；同一真实目录只扫一次，归属不看从哪个入口走到。目录名为 `long-task`，或 `SKILL.md` frontmatter 的 `name` 为 `long-task`（允许首行 UTF-8 BOM、引号键、引号值与行尾注释），即为 long-task。`SKILL.md` 不是普通文件（如 FIFO，不打开）、读不了，或 `name` 的写法无法确定（转义、块标量、锚点、frontmatter 在 64 KiB 内未闭合等）时，该目录记为覆盖未证实。
  4. 先收集全部发现，再按真实位置裁决，然后才执行任何 contract：
     - 从可信根发现，且目录与 `scripts/compact.py` 的真实路径都不在受控位置（Git 根、项目级根、额外根）之下 → 可信安装。“之下”按文件系统对象判断（逐级祖先与受控根比较 `os.SameFile`），不比较路径字符串，因为大小写不敏感的卷上同一目录可有多种拼写；
     - 其余发现中，真实路径不同于任何可信安装的 → `long_task_untrusted_copy`，即使与可信安装逐字节相同；副本 MUST NOT 被执行。项目或插件入口链接到同一份可信安装的不算副本。
  5. 覆盖未证实时 MUST 判为 disabled（`long_task_coverage_unproven`）：
     - 某个来源存在但无法查询（权限、I/O 错误）；
     - 扫描超过上限（每个根各自计数 20000 个目录，cwd 子树超限不影响其他根）；
     - 存在会改变加载范围或可用性、而实现不解析的配置：
       - Codex 的用户级、系统级与各级项目 `config.toml` 中，非注释行提到 `project_root_markers`（改变项目根）或 `long-task`（`[[skills.config]]` 可能停用唯一安装），或含 `\u`、`\U` 转义（键名可借此改写），或同时含 `{` 与 `path`（内联表里的选择器不解析）；任一 `path =` 选择器（相对路径按配置文件所在目录解析，`~/` 按 HOME 展开）与某份可信安装的 `SKILL.md` 是同一文件，或其所在目录是该安装目录（按路径停用该安装）；
       - agy 的 `skills.json`、`plugins.json`。
     只有确认不存在才算没有。
  6. 没有可信安装时 `long_task_missing`。对每一份可信安装执行 `compact.py contract` 并取**交集**：
     - 任一份脚本不可读 `long_task_unreadable`；
     - 不支持输入锁 `long_task_outdated`，包括以退出码 2 结束（旧版 argparse 不认识 `contract` 子命令）；
     - 超时（5 秒）、以其他非零码退出、无法启动或输出不是 JSON `long_task_contract_failed`；
     - `agents` 不含该引擎 `long_task_no_engine`。字段缺失按旧版处理（GATE-6）；字段存在但不是纯字符串数组（`null`、非数组、混入非字符串元素）视为能力未知，同样判 `long_task_no_engine`；
     - `hosts` 不含编组所在运行时（herdr 或 rex）`long_task_no_host`。字段缺失按旧版处理（GATE-6）。
  7. 本角色终端同时存在 Orca 上下文（`ORCA_TERMINAL_HANDLE`）时判为 `dual_context`，因为已发布的旧脚本不会拒绝双上下文。

  `status` 在本角色行下方以 `long_task=` 列出候选全集：可信安装在前，副本标 `(untrusted)`，未证实来源标 `(unproven)`。

  **保证范围**（用户决定，2026-12-06）：判定覆盖 `status` 运行时可从文件系统与配置发现的来源。威胁模型是正常布局中遗留或旧版的 long-task 副本（项目仓库、插件、链接、配置层），不防用户刻意构造、只有完整 YAML/TOML 解析才能识破的编码（如缩进的 frontmatter 顶层映射、TOML 十六进制转义键）；这些写法的结果由用户自行负责。会话中由用户手动加入的来源（如 `/add-dir`）以及启动参数引入的来源（`--add-dir`、`--plugin-dir` 等）不在保证范围内；Nakama 启动成员时不传这类参数。Git 根为 HOME（如 dotfiles 仓库），或用户级安装链接进编组所在仓库（如在 long-task 自己的仓库里开编组）时，用户级安装落在受控位置之下，判 `long_task_untrusted_copy`；这是保守结果，这类仓库里自动压缩不可用。本判定只针对 Herdr 宿主：第 1 步只看 `HERDR_PANE_ID` 是否等于成员 pane 且 `binding=bound`，`ORCA_TERMINAL_HANDLE` 不参与；没有 `HERDR_PANE_ID` 的 Orca 原生终端因此得到 `other_terminal`，带 Orca 上下文且 pane 匹配的本角色终端在第 7 步判 `dual_context`。Orca 原生宿主的 profile 留待 P3。档案与发布说明写明这一边界。
- **GATE-8** fixture 化留待 P1b（`compact.py` 接入同一 fixture）。参考实现的判定由 `compactgate_test.go` 中的 `TestAutoCompactCandidates` 与 `TestStatusCompactionAndAutoCompact` 覆盖，用例包括：
  - 旧组 + 合格的可信安装 + 集外副本 → disabled，且副本执行次数为 0；
  - 对照组：只有可信安装 → enabled。
