# 07 重绑

电脑或宿主重启后，用显式的 `nakama rebind` 找回同一编组。本文转写参考实现（`rebind.go`），不另行发明规则。

## 适用范围 `[impl]`

- **RB-1** 只适用于 phase 为 `initialized` 或 `launched` 的稳定编组。以下情况拒绝：phase 为 `changing` 或其他值、存在编组 pending、缺少锚点、有成员未 init 或缺少冻结身份、有成员为 stale（stale 不会因为身份再次匹配而自动恢复）。被 `--retire` 停用的成员不参与上述检查（`rebindApplicable`）。

## 逐成员证据 `[impl]`

- **RB-2** 对每个成员按冻结的 pane **定点**核验：
  - pane 读回完整，且 workspace、tab、cwd 与编组记录一致；
  - agent 观测完整、pane 一致、agent 与 pane 报告的 terminal 一致；
  - kind 未变。
  任何一项不满足即拒绝（`rebindPaneCtx` / `observeRebindRole`）。
- **RB-3** session 判定（`checkRebindSession`），其中“稳定”的计算：成员为“原 terminal 未变且当前名字是原角色名”；agent 锚点（RB-5a）只比较 terminal 未变，没有名字约束：

| 记录 | 观测 | 稳定 | 结果 |
|---|---|---|---|
| 任意 | 空 | — | 拒绝 |
| 非空 | 与记录相同 | — | 通过；若给了 `--confirm-session` 却与观测不同，拒绝 |
| 非空 | 与记录不同 | 否 | 拒绝（terminal 与 session 同时变化，无法区分重启还是换人，应改用 swap/up） |
| 非空 | 与记录不同 | 是 | 先过 RB-5 的 transcript 检查，再需要 `--confirm-session <键>=<观测值>` |
| 空 | 非空 | — | 需要 `--confirm-session <键>=<观测值>` |

  fixture：`conformance/v1/common/rebind_session.json`（含 RB-5）。

- **RB-4** 名字归属：
  - 当前名字等于原角色名：通过；
  - 当前名字为空，或是运行时为该 terminal 生成的自动名：计划中加入改名一步，且目标名字不能被其他 pane 占用；无法确认是否被占用时拒绝；
  - 其他名字：拒绝，可能被他人占用。
- **RB-5** transcript 检查（`rebind.go` `sessionEvidence`）只在“稳定、记录与观测的 session 都非空且不同”时进行，读取原生会话 transcript 的元数据（不是压缩记录）。只有当引擎为 claude 或 codex、**冻结 session 的 transcript 可读**、**而候选 session 的 transcript 不可核实**（未找到或无法判定）时，才暂停并要求先核对前台会话；冻结 transcript 不可得时仍按显式确认路径处理。session 相同时不读 transcript。
- **RB-5a 锚点**（`observeRebindAnchor`）与成员分开判定，锚点 pane 的 workspace、tab、cwd 也须与记录一致：
  - 锚点有冻结的 agent 身份：agent 观测完整、pane 一致、agent 与 pane 报告的 terminal 一致、kind 未变，session 再按 RB-3 / RB-5 判定（键为 `anchor`）；
  - shell 锚点（无 agent 身份）：没有记录的 terminal 时拒绝；terminal 未变时通过（若给了 `--confirm-anchor` 却与观测不同，拒绝）；terminal 变化时需要 `--confirm-anchor <观测值>`，值不同则拒绝。
  - 锚点已关闭（运行时确证 pane 不存在，Herdr 为 `pane_not_found`；须有冻结身份或记录的 terminal）：不核对锚点，计划的锚点快照新值等于旧值，提交时锚点记录不变，只重绑成员；此时 `--confirm-anchor` 与 `--confirm-session anchor=…` 视为未使用而拒绝。执行与提交前的复核同样只在锚点仍确证不存在且快照未变时跳过锚点。其他读取失败照旧拒绝。锚点只读分类（`rebindAnchorBinding`，`status` 的 `binding`）相应为 `closed`。
- **RB-5b 绑定分类**（只读，`status` 与 init 共用，`rebindRoleBinding`）：

按顺序取第一个命中的分类：

| 顺序 | 分类 | 条件 |
|---|---|---|
| 1 | unverified | 没有冻结身份、观测失败、观测不完整或 pane 不是原 pane |
| 2 | bound | 观测身份与冻结身份完全相同，且当前名字等于角色名 |
| 3 | unverified | 观测身份与冻结身份完全相同，但名字不是角色名（含无名字） |
| 4 | candidate | 身份不同（terminal 或 session 变化），kind 相同，且观测 session 非空或冻结 session 本就为空 |
| 5 | unverified | 其余，包括 kind 变化、观测 session 为空而冻结非空 |

  init 复核已 init 成员时：candidate 只提示可能需要 rebind，不写状态；其余漂移标记 stale（stale 不自动清除）。candidate 不保证能通过重绑预检。fixture：`conformance/v1/common/rebind_binding.json`。

## 流程 `[impl]`

- **RB-6** 流程依次为：
  1. 整组计划先落盘（`rebind_pending`）；
  2. 逐步改名并核对：每步先记 `result=started`，改名后按名字与 pane 双向复核通过才记 `done`；
  3. 提交前全量复核；
  4. **一次原子状态提交**，一并写入身份、启动压缩阈值清零、anchor、审计记录、清除计划、rev 与停用；
  5. 之后只剩输出提示，以及通过 init 投递 TEAM_UPDATE。

  计划与逐步改名阶段存在可恢复的中间状态：崩溃后重新执行 rebind 会按计划对账，或用 `--discard-pending` 丢弃计划（已完成的改名保留在运行时中）。“只能看到完整的旧身份或完整的新身份”只针对第 4 步的提交。第 4 步中，不带 `--retire` 的提交只把 `team_rev` 加一，不设置 TEAM_UPDATE 标记；带 `--retire` 的提交停用对应成员后调用 `markUpdate`，只为在册且已 init 的成员设置标记（见 `02-team.md` TEAM-5）。
  fixture：`conformance/v1/common/rebind_flow.json`（含 RB-7 与 TEAM-5 的 rev/标记）。
- **RB-7** `--retire` 只能停用 Worker 或 Advisor，Owner 与最后一名 Worker 不可停用。被停用者的 pane 保留。
