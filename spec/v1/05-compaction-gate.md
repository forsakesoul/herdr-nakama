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
- **GATE-7 现状**（P1 之前的参考实现，`compactgate.go` `autoCompactState` / `probeLongTask`）：只对 Owner 与 Advisor 判定，依次要求引擎提供上下文读数、支持 long-task、idle 状态可靠；然后依次探测显式覆盖目录 `NAKAMA_LONG_TASK_DIR`（不限位置，可以指向项目内）与四个默认用户级目录（见 `profiles/herdr.md`），对找到的每一份执行 `compact.py contract`，取“能力最强”的一份，要求输入锁 ≥ 1 且 `agents` 含该引擎。不会自动扫描项目目录，也就不知道成员实际是否加载了项目级副本；也不检查双上下文。
- **GATE-8 目标**（P1 起生效，P3 补双上下文）：自动压缩是否启用由 Nakama 判定，**完全不依赖 prompt**：
  - 候选集必须覆盖成员实际会加载的 Skill 路径（档案按引擎列出）；覆盖未证实时判为 disabled；
  - 只执行可信安装（用户级安装目录与显式覆盖目录）中的 contract；
  - 项目目录或额外目录中存在副本时，即使与可信安装逐字节相同，也判为 disabled，且不执行该副本；
  - 对目标的运行时、引擎和输入锁取所有候选的交集；能力未知时判为 disabled；
  - 角色自己的终端同时存在两个宿主的上下文（如 `HERDR_PANE_ID` 与 `ORCA_TERMINAL_HANDLE` 并存）时判为 disabled（`dual_context`），因为已发布的旧脚本不会拒绝双上下文；
  - “显示为 enabled”与“角色据此启动压缩”分开：角色只能依据在**自己终端**中运行 `status` 得到的本角色那一行启动压缩；在其他终端看到的行只作展示，无论显示什么都不能作为该角色启动的依据；
  - 无法证明启动环境唯一（例如从其他终端查看）时，只有当全部可加载候选的 contract 都声明 `dual_context_refusal: 1`，该行才可显示为 enabled。
