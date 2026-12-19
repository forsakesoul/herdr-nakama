# 04 消息与投递

## 编号与任务目录 `[impl]`

- **MSG-1** req 的格式为 `<task_id>/<成员键>-<序号>`，例如 `op_x/W2-003`：
  - `task_id` 满足 `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`（首字符为字母或数字，最长 64 字符）；
  - 斜杠右侧满足 `^[OWA][1-9][0-9]*-[0-9]{3,}$`。序号在同一任务内按**发送实例**递增，至少 3 位，因此 O1-000 与 W1-000 可以共存。

  分配方式由实现决定，但 MUST 唯一且单调；参考实现借助硬链接的排他语义在任务目录内无锁分配（`send.go` `allocMessage`，`manage.go` `taskNameRe`）。fixture：`conformance/v1/common/req.json`。
- **MSG-2** 消息字段键满足 `^[a-z][a-z_]{0,31}$`，`--set` 的值非空，且不含 ASCII 空格、制表符（U+0009）、CR、LF 这四个字符；其他 Unicode 空白（如 U+00A0）不禁止，按原样写入消息头。保留字段 `task req from to file status responds_to reply relayed_by from_team to_team` 不能通过 `--set` 覆盖。**兼容性变化**：`from_team` 与 `to_team` 由跨编组消息引入，本次起 `--set` 拒绝这两个字段（此前它们可用）。
- **MSG-3** 消息头恰好两行（`send.go` `header`）：
  - 第 1 行：`[<成员键>-<序号>｜<标题>]`，分隔符是全角竖线 U+FF5C，标题不含换行；
  - 第 2 行：以单个空格分隔的 `key=value`，依次为 `task req from to`，然后是存在的 `status responds_to reply reply_to`，其余字段按键名排序，最后是 `relayed_by`（存在时）。

  消息文件 = 消息头 + 空行 + 正文。投递给收件人的 prompt = 消息头 + `\nfile=<消息文件路径>\n` + 一行规则提示（提示文字随语言变化，不属于冻结字节）。黄金样例：`conformance/v1/common/header.json`。
- **MSG-3a 大小上限**：正文按字节不超过 64 KiB（65536），去掉首尾空白后不能为空；消息头按字节不超过 2 KiB（2048），以实际分配的 req、收件人与 `relayed_by` 计算。超限或格式不合法时拒绝，且 MUST 不留下消息文件、不追加台账行（`send.go` `maxBody` / `maxHeader` / `checkHeader`）。fixture：`conformance/v1/common/req.json`。

## 台账 `[impl]`

- **MSG-4** 台账文件为 `<任务目录>/<task_id>/ledger.jsonl`，只追加写入。同一 req 的最终状态以**追加顺序**的最后一行为准，不按时间戳判断（`send.go` `indexLedger`）。
- **MSG-5** delivery 的取值：
  - `NOT_SENT`：确证未送达；
  - `SENT`：运行时确认已提交；
  - `UNKNOWN`：结果不明；
  - `SYNC`：同步答复，只落盘，不反向输入。
- **MSG-6** 投递记录可以携带首次发送时冻结的收件人身份 `target` 与发件人身份 `sender`。两者都是可选字段：登记时对方还没有冻结身份（例如尚未 init）就不写；旧台账也没有。
  - **自动补投资格**：最后一行为 `NOT_SENT`、有 `target`、请求仍有效（MSG-9）、收件人在册且在册身份与 `target` 兼容（允许任一方单向补全）、收件人引擎的 idle 状态可靠；若补投者就是原作者且有 `sender`，还要求发件人的在册身份与 `sender` 兼容。自动补投只认冻结身份，不认之后重绑得到的新身份（`send.go` `autoResend` / `rosterMatches`）。
  - 没有 `target` 的行 MUST NOT 自动补投，也 MUST NOT 按当前 roster 猜测身份；人工核对后仍可显式 `send --resend`（MSG-10）。

## 至多一次 `[impl]`

- **MSG-7** 请求尝试锁覆盖从“首次登记之前”到“结果落盘”的整个过程（flock，进程退出时由内核释放）。
- **MSG-8** 提交前 MUST 先追加 `delivery=UNKNOWN, note=in-flight` 行。追加失败即停止，不提交。
- **MSG-9** 接手的进程看到 in-flight 或 UNKNOWN 时 MUST NOT 自动重发。后台只补投可以证实为 `NOT_SENT` 的消息，并在锁内重新核对收件人有效性（在册、已 init、在册身份与冻结 `target` 兼容，见 MSG-6），以及请求本身仍然有效（未出现在任何 `cancels`、`replaces`、`invalidates` 中；关联的 `execution_request`、`resumes`、`responds_to` 也没有被这样作废）（`send.go` `autoResend` / `requestLive`）。fixture：`conformance/v1/common/ledger_recovery.json`。
- **MSG-10** 显式重投 `send --resend` 由角色在人工核对后发起，包括 RESULT_REPLAY 与转交；转交者记为 `relayed_by`。
- **MSG-11** 保证边界：进程崩溃后，**自动**提交仍至多一次；显式 `--resend`（含 RESULT_REPLAY）可以再次提交同一 req，由接收方按 ROLE-4 去重。**不**保证断电后台账完整：读取会忽略坏行，写入不 fsync。

## 收件人检查 `[impl]`

- **MSG-12** 只有在以下条件全部满足时才投递：
  - 收件人在册且已 init，身份与冻结身份相等（允许 ID-2 补全）；
  - 运行时连续两次观测到 idle 或 done；
  - 引擎特有的原生输入检查通过；
  - 输入框可证明为空（`05`、`06`）；
  - 不在压缩窗口内。

  收件人 working 时最多等待 60 秒；不满足条件则记 `NOT_SENT` 并给出原因，原因包括 `compacting`、`context_full`、`awaiting_user`、草稿未清等。收件人停在等待用户答复的对话框时记 `awaiting_user` 且不投递；后台补投在此期间不消耗等待额度，累计硬上限 24 小时。忙态 `NOT_SENT`（收件人在册、同编组、非同步、非 `--no-deliver`，且收件人引擎的空闲状态可靠）时，`send` 在释放尝试锁后派生 `send --resend <req> --wait-idle 30m`，由子进程沿用 `autoResend` 的全部校验；同一请求只留一个等待者（`waiters/` 非阻塞锁）。派生不满足条件时只保留 `NOT_SENT`，由人工补投。发件人仅会话漂移时，MUST 登记 NOT_SENT（`note=sender_identity_drift`）且不投递，sender 记录观测身份；作者重绑之前，MUST 拒绝任何成员对这条消息的转交与补投。

## 同步回报 `[impl]`

- **MSG-13** 提交结果与答复证据分开记录：
  - 提交结果：`unproven` 对应 UNKNOWN（可证未写入时为 NOT_SENT）；`submitted` 对应 SENT。异步发送到这一步为止。
  - sync 的答复证据：`none`（未取得可归属的答复）/ `unattributed`（读回了文本，但不能证明属于本 req）/ `attributed`（收件方以 `responds_to=<req>` 记录的 SYNC 行，或档案提供的同等关联收据）。
- **MSG-14** Herdr 台账映射（现状）：
  - 等待**超时**：追加 `SENT, note=read_pending`；
  - 等待**成功**：追加普通 `SENT`，回读成功、失败或为空都一样。

  答复证据状态不改写台账 note。任何答复证据状态都不触发原请求重发。Herdr 的回读（最近 120 行、末尾 16 KB）最多是 `unattributed`，读失败不影响退出码；只有关联的 SYNC 行是 `attributed`。fixture：`conformance/v1/herdr/sync_readback.json`。
- **MSG-15** 同步答复记为 `SYNC`，不反向输入。补报沿用原答复 req。

## 未结请求 `[impl]`

- **MSG-16** 状态视图按台账推导（`send.go` `indexLedger` / `statusTasks`），计算 WAITING、BLOCKED、PAUSED、REPLIED、SUPERSEDED、CANCELLED。这个视图只是线索，请求是否结清由角色按协议裁决。每个 req 的**生效位置**按追加顺序确定：
  - “成功尝试”指 `SENT` 行，或**同步答复**行：`SYNC`、带 `status`、且 `responds_to` 指向的请求带 `reply=sync`。生效位置是（当前收件人下）**首次**成功尝试的起点：若该行在同一 req 中的上一行是同一收件人的 `UNKNOWN, note=in-flight`，起点是那条 in-flight 行；否则是该行本身。之后再次成功（如同步答复后来以同一 req 重放为 SENT，或 RESULT_REPLAY）不移动生效位置，因此答复不会被挪到新一轮恢复之后；
  - 同一 req 的某行收件人与上一行不同（转交给他人）时，生效位置清空，从该收件人的首次成功尝试重新确定；
  - 最终行为为 `SYNC` 的其他行（如只登记、不投递的控制行）：生效位置是它的登记行（首行），但它不是成功尝试，不会成为之后 SENT 的起点；
  - 其他最终状态：不生效。

  回报只有登记在原请求生效位置之后才计入，因此重试旧报告不能把它的效果提前；而在 in-flight 期间收件方已登记的回报照常计入。`status` 输出中的 `open` 计数包含 NOT_SENT/UNKNOWN 的消息与 WAITING/BLOCKED/PAUSED 的请求。回报的 `handoff` 须等于请求的 `handoff`；请求未带 `handoff` 时不按版本过滤。fixture：`conformance/v1/common/ledger_status.json`。发送带 `resumes` 的控制时，若所指事件的最后一行是 `NOT_SENT`，MUST 拒绝；发送带 `resume_req` 的消费回报时，若所指控制的最后一行是 `NOT_SENT` 或 `SYNC`，MUST 拒绝。两者都不留文件、不写台账；事件为 `UNKNOWN` 时只警告并放行。
- **MSG-17** 编组 pending（prompt/team_update/rename/handoff）与业务 req 分属两套状态；`handoff` 是 Owner 的首个任务交接（`up --handoff`），只发给 Owner，不作为业务 req。

## 跨编组消息 `[impl]`

本节是可选扩展，不改变已冻结的旧字节与任何既有 fixture。

- **适用范围**：仅 Owner 与 Owner 之间，且两编组须在同一仓库（`gitProject` 公共目录 key 相同；任一方取不到 key 即拒绝）。Worker 与 Advisor MUST NOT 跨编组发送或回复。
- **限定键**：发件方台账的收件人记为 `<收件编组>:<成员键>`（如 `B:O1`）；消息头带 `from_team` 与 `to_team`，且二者不能经 `--set` 伪造。
- **收件箱**：收件编组的任务目录下有 `.inbox/`（以点开头，不被任务列表识别）。其中的 `ledger.jsonl` 保存入站行，`From` 为 `<发件编组>:<成员键>`，`To` 为本地成员键，`Req` 保持发件方原请求号，`File` 指向副本 `<发件编组>__<task>__<inst>.md`。入站行 MUST 以 (From, Req) 为键去重并取末行，不得只用裸 `Req`。
- **投递时序**：在收件人输入门内、Submit 之前，先写发件台账的 `UNKNOWN/in-flight` 行，再写收件箱的同内容在途行（首次写入副本）。收件箱写失败 MUST NOT Submit，发件台账记 `NOT_SENT`。Submit 之后，发件台账的终态行是投递结果的唯一权威；收件箱追加同一终态行，失败只告警，MUST NOT 因此重发。
- **回复准入**：回复方 MUST 在自己的收件箱中找到 `From=<对方编组>:O1`、`Req=responds_to`、`reply=async` 的入站请求（已送达或在途均可），否则拒绝。
- **重投**：跨编组消息只能由原发件人重投，不能改投（`--to`）或转交。
- **状态**：发件方的出站请求以收件箱中已送达的 `DONE`（结清）或 `BLOCKED` 回复推导；收件方对入站请求，若其任一任务台账中有收件方发给该发件方、`responds_to` 指向该请求的已送达行，则视为已回复。
- **同仓发现**：`status --repo` 列出同仓、未 down 的编组；单个状态文件损坏只报告该项，不中断其余编组。
