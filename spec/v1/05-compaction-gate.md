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
- **GATE-5** 锁键 `lock_key(identity)` 由档案定义。Herdr 使用 D0，永久冻结（见 `profiles/herdr.md`）。

## 能力契约 `[client:compact]` `[impl]`

- **GATE-6** `compact.py contract` 输出 `{"input_lock": 1, "agents": [...]}`。不含 `agents` 字段的旧输出视为只支持 claude、codex、pi。
- **GATE-7** 自动压缩是否启用由 Nakama 判定，**完全不依赖 prompt**（对仍用冻结旧规则的编组同样生效），只对 Owner 与 Advisor 判定（`compactgate.go` `autoCompactState` / `longTaskCandidates`）：
  1. 引擎提供上下文读数、支持 long-task、idle 状态可靠，否则 `no_reading` / `no_long_task` / `idle_unreliable`；
  2. 按成员的引擎与编组 cwd 展开候选集，范围见档案「Skill 加载路径」：
     - 可信安装：显式覆盖目录、该引擎的用户级目录与托管目录；
     - 项目级：cwd 及其祖先（有 Git 根时止于根）下该引擎的项目级目录，以及档案列出的子目录按需加载位置；
     - 额外来源：插件目录、引擎配置声明的目录。
     真实路径相同的视为同一份。
  3. 下列副本判为 `long_task_untrusted_copy`，即使与可信安装逐字节相同；判定 MUST 在执行任何 contract 之前完成，副本 MUST NOT 被执行：
     - 项目级或额外来源中的 long-task；项目目录链接到同一份可信安装的除外；
     - 可信入口的真实目录或 `scripts/compact.py` 的真实路径落在项目内（Git 根或项目级 Skill 目录之下）的，此时实际执行的是项目控制的文件。
  4. 覆盖未证实时 MUST 判为 disabled（`long_task_coverage_unproven`）：
     - 某个来源存在但无法查询（权限、I/O 错误）；
     - 子树扫描超过上限；
     - 引擎配置中有实现不解析的 Skill 来源（如 Codex `config.toml` 中 `[[skills.config]]` 以外的 skills 配置、agy 的 `skills.json`）。
     只有确认不存在才算没有。
  5. 没有可信安装时 `long_task_missing`。对每一份可信安装执行 `compact.py contract` 并取**交集**：
     - 任一份脚本不可读 `long_task_unreadable`；
     - 不支持输入锁 `long_task_outdated`；
     - `agents` 不含该引擎 `long_task_no_engine`；字段存在但不是字符串数组（含 `null`）视为能力未知，同样判 `long_task_no_engine`。
  6. 只有本次 `status` 运行在该角色自己的终端时才可能 enabled，即调用方 `HERDR_PANE_ID` 等于成员 pane，且该行 `binding=bound`。其他终端无法证明该角色的启动环境与候选集，那里的行一律 `other_terminal`。角色只能依据自己终端里本角色那一行启动压缩。
  7. 本角色终端同时存在 Orca 上下文（`ORCA_TERMINAL_HANDLE`）时判为 `dual_context`，因为已发布的旧脚本不会拒绝双上下文。

  `status` 在 Owner/Advisor 行下方以 `long_task=` 列出候选全集：可信安装在前，副本标 `(untrusted)`，未证实来源标 `(unproven)`。仍不可见的来源（运行期 `/add-dir`、`--plugin-dir` 等启动后才出现的来源）记录在档案中；Nakama 自己启动成员时不传这些参数。
- **GATE-8** fixture 化留待 P1b（`compact.py` 接入同一 fixture）。参考实现的判定由 `compactgate_test.go` 中的 `TestAutoCompactCandidates` 与 `TestStatusCompactionAndAutoCompact` 覆盖，用例包括：
  - 旧组 + 合格的可信安装 + 集外副本 → disabled，且副本执行次数为 0；
  - 对照组：只有可信安装 → enabled。
