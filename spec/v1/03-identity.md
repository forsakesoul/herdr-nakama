# 03 身份

## 抽象

身份 = (runtime, ref, kind, session)。

- `runtime` 是档案名，`ref` 是档案定义的结构化定位字段，`kind` 是引擎种类，`session` 是引擎的原生会话 ID，可以“尚未观测”。
- 每个操作需要哪些附加证据（例如重绑时的 workspace、tab、cwd）由档案按操作列出，不合成为一个统一的 scope 字段。

## 三个阶段 `[impl]`

- **ID-1 绑定**：成员首次启动后冻结身份。冻结前 MUST 核对启动时观测到的身份；需要改名的引擎，改名后再次核对，前后必须完全相同（`team.go` init 路径，`identity.go` `verifyIdentity`）。
- **ID-2 单向补全**：若冻结身份的 session 尚未观测、观测值非空，且其余字段完全相同，可以把冻结值补全为观测值。补全后 session 再变化即视为漂移（`identity.go` `fillSession`）。补全只在下列复核点进行，去向各不相同：

| 复核点 | 补全值的去向 |
|---|---|
| 首次 init 的 prompt 提交成功后（codex/agy 收到首条输入才上报 session） | 持编组锁写入编组状态（`team.go`） |
| 手动启动（如 Rex）的首次冻结：启动观测 `launch_identity` 的 session 为空，核对时观测已非空（codex/agy，`identity.go` `launchSessionFill`） | 首次冻结的 identity 取观测值写入编组状态（`team.go`）；启动取证重试时 `launch_identity` 同样更新为观测值。其他引擎或启动 session 已非空时仍严格比较 |
| 已 init 成员重跑 init 时的身份复核 | 写入编组状态（`team.go`） |
| 人工核销 init prompt：`resolve --delivered` | 补全后写入编组状态并记为已 init（`manage.go` `cmdResolve`） |
| 人工核销 init prompt：`resolve --not-delivered` | 不补全；若观测到“冻结为空、观测非空”的补全证据，说明输入已送达，拒绝该核销 |
| TEAM_UPDATE 投递前的身份复核 | 写入编组状态（`manage.go` `deliverTeamUpdates`） |
| 业务 send 的收件人复核 | 写入本次台账行的冻结目标，不写编组状态（`send.go`） |
| send / rules 的发件人复核 | 仅本次判定为通过，不回写任何状态（`send.go` `verifiedSender`） |

- **ID-3 比对**：其余情况下，对该操作档案所列的字段逐字段严格相等。任一字段变化（包括空 ↔ 非空）都是漂移，不自动视为同一成员（`state.go` `sameIdent`）。未采集的字段不得视为已验证。漂移的后果取决于发现的位置：
  - 发件人准入（`verifiedSender`）在分配 req 之前进行，漂移时直接拒绝，不生成消息文件，也不写台账；
  - 收件人投递检查在登记之后、提交之前进行，漂移时追加 `NOT_SENT` 并给出原因（未发生提交）；
  - 编组操作中拒绝或保留 pending，见 `02-team.md` TEAM-9。
- **ID-4 补全导致锁键变化**：如果在输入门内发生补全，导致锁键（见 `05-compaction-gate.md`）变化，实现 MUST 退出旧门，以补全后的固定身份进入新门，并重新检查窗口、身份、状态与输入框；否则就在本次提交前拒绝。实现 MUST NOT 在旧锁键下提交。
  参考实现：`send.go` `deliver` 在门内补全后检测锁键变化，退出旧门并以补全后的身份重进一次（`identity_rekey` 为不应出现的兜底原因）。两次进门各自按输入门的等待上限计时，名义最坏等待为单次的两倍；每次取锁另有轮询间隔（参考实现 50 ms）与调度带来的少量超出。首次 init 与 TEAM_UPDATE 的门内都不补全：首次 init 在 prompt 提交成功、离开输入门之后才固定 session（见 ID-2），TEAM_UPDATE 在进门前完成身份复核与补全。fixture：`conformance/v1/herdr/gate_rekey.json`。

## 调用者 `[impl]`

- **ID-5** “我是谁”必须由档案定义的证据链给出，不能只依赖可被继承的环境变量或 UI 焦点。两类调用者分开处理：
  - **建组锚点**：档案可以在缺少注入上下文时回退到“当前 pane”查询，但只用于确定建组位置，并须读回核对（Herdr：`pane current --current`）。
  - **业务发件人**：只认调用者所在 pane 对应的在册成员；该 pane 不是在册成员时拒绝，不能用 `--from` 借用他人名义。拿不到 pane 时 MUST 显式给出 `--from`，并核验该成员在册、已 init、冻结身份仍匹配（允许 ID-2 补全）；不采用 UI 焦点。此时的 `--from` 是操作者路径，不是调用者认证（`send.go` `senderKey` / `verifiedSender`）。

- **跨编组收件人**：`<编组>:<成员键>` 只是台账中的限定键，身份核验与冻结仍按本节对收件编组的在册成员执行。
