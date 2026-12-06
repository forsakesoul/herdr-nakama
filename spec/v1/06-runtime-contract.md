# 06 运行时能力契约

每个运行时操作返回以下三种结果之一，实现 MUST NOT 把 `unknown` 报成 `ok` 或 `refused`：

- `ok`：成功，附证据或收据；
- `refused(code)`：确证没有发生；
- `unknown(code)`：无法证明是否发生。

## 意图先行 `[impl]` `[runtime]`

- **RT-1** 有副作用的操作 MUST 先持久化意图，再调用运行时，再记录可见结果；需要复核的操作在复核通过后才把结果记为完成。各操作的意图载体、结果落盘点与核销方式见 `02-team.md` TEAM-9；压缩的意图载体是控制器的 request 状态。
- **RT-2** 中途崩溃后的重入规则：

| 崩溃点 | 恢复方看到 | 结果 |
|---|---|---|
| split 已发生，ref 未返回 | split pending，没有 ref | 不再 split；保留 UNKNOWN，不接管、不改名、不启动；同 tab 内的候选只用于人工诊断 |
| run/launch 已发生，回复丢失 | launch pending | 不再 run；保留 UNKNOWN |
| 只剩身份取证 | launched + identity pending | 允许自动重读 |

只有具备**与本次操作绑定的可靠收据**（例如带 operation id 的幂等回执）的运行时，才可以自动核销前两行。

## 按操作的必要能力 `[runtime]`

能力名：`caller` 证明调用者身份（03 ID-5）；`observe` 读取 agent 状态与身份；`screen` 读取可见屏幕供输入框判定；`submit` 提交输入；`gate` 指 05 的输入锁与窗口检查。

| 操作 | 必要能力 | 缺失时 |
|---|---|---|
| 建组 | 锚点（含本机核对）、split、verify、launch、observe | 建组前拒绝 |
| 首次绑定 | 按启动方式建立“已核实、之后可再次寻址”的成员地址 | 在建组前拒绝该“运行时 × 引擎”组合 |
| init / TEAM_UPDATE | 已绑定的地址、observe、screen、submit、gate | 无法证明输入框为空时拒绝 |
| 异步 send | caller（发件人核验）、已绑定的收件人地址、observe、screen、submit、gate | 拒绝；无法证明输入框为空时记 NOT_SENT |
| 同步 send | 异步 send 的全部能力，外加可证明 `submitted`，并能对本次提交做有界等待与读回 | 只开放异步 |
| 原生压缩（控制器） | 控制器自己的 caller 与身份核验、observe、screen、submit、gate 的控制器例外（GATE-4）、能定位原生会话 transcript 并区分各类事件。**不需要**业务 sync 的等待与读回 | 拒绝 |
| 重绑 | 按冻结的 ref 定点核验 + 名字归属或档案定义的连续性证据；`enumerate` 只用于找回位置已变的成员 | 只能人工停用或重建 |
| 中断 | interrupt | prompts 改为请用户手动中断 |

- **RT-3** 引擎按操作声明各自的能力（参考实现：`engine.go`）。例如 Qoder 的输入框判定可用，但 idle 状态不可靠，也不支持原生压缩。
- **RT-4** 输入框判定只给出布尔结论“可证明为空”。草稿、对话框、无法识别的画面一律判为否（`composer.go` `emptyComposer`，fixture `conformance/v1/herdr/composer.json`）。
