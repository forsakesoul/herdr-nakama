# 01 角色义务

本文件列出角色可执行的规范性义务。逐字措辞以 `prompts/{zh,en}` 为准，下文给出对应章节；各语言语义保持一致，由双语同步评审保证（`TestPromptsPerLanguage` 校验标记一致）。

## 通用 `[role:*]`

- **ROLE-1** 业务消息 MUST 通过映射给出的发送命令投递，不直接调用运行时的输入命令（protocol「通信」）。
- **ROLE-2** 每条业务消息 MUST 带 task、收件成员键、短标题与正文文件；请求带 `reply=sync|async`，回复用 `responds_to` 关联原请求并带 `status`（protocol「通信」「消息编号」）。
- **ROLE-3** 新的逻辑请求、同步答复、异步结果各自是一次新的发送（新 req）。重试、补送、转交 MUST 用 `--resend <req>` 沿用原编号，且不再次推进业务（protocol「消息编号」）。
- **ROLE-4** 接收方对同一 req 只推进一次（protocol「发送前置与投递等待」）。
- **ROLE-5** 只有发送命令输出 `delivery=SENT` 之后才可标记“已投递”。NOT_SENT 的消息保留为 RELAY_PENDING，结果未读完的保留为 READ_PENDING，两者都不结清请求（protocol「投递状态」）。
- **ROLE-6** `delivery=UNKNOWN` MUST 先核对是否已送达，确认未送达后才能 `--resend`（protocol「发送前置与投递等待」）。
- **ROLE-7** 被唤醒时先补送自身的 RELAY_PENDING。结束本轮之前，对尚未收齐回报的目标各补读一次（protocol「回报闭环」）。
- **ROLE-8** 不派生 Agent；commit、push、发布等动作只按明确授权执行（owner/worker/advisor「授权」）。
- **ROLE-9** focus 请求 MUST 附「关注点」节（整份请求合计 3–5 个具体术语，每项含可验证行为、阈值（有则写）与验收）；focus 不改变角色权限，不替代 Standards、Spec 与过度设计检查（protocol「关注点（focus）」）。

## Owner `[role:owner]`

- **OWN-1** 项目文件默认只读，Worker 是唯一 writer。Owner 只能直写满足“档 B”判据的琐碎改动，且须同时满足（owner「派发、审查与交付」）：
  - 有交接包时，改动路径与类型已在交接包的琐碎改动白名单中逐项声明，且与所有 Worker 的冻结写入范围不相交；无交接包的独立机械小任务可直接写，并记入 owner-state；
  - 所有 Worker 没有 WAITING、PAUSED、BLOCKED 请求，没有 `delivery=UNKNOWN` 或在途的发送（含恢复、续接），并已确认 idle 或 done；
  - 有独立 Advisor 时，同一仓库没有未结的 Advisor 审查；
  - 写入期间不派执行单，提交时在 add 之后核对暂存文件清单；
  - 写完后下一份交接包的基线包含该改动，并告知 Worker。
- **OWN-2** 首次派给某个 Worker 的执行交接包 MUST 自包含：需求、权威 seam、不变量、修改范围、验收、基线、已有修改保护、动作授权，根因与修改方向（需要定位时由 Owner 或 Advisor 完成），以及摘录的仓库规范原文。同一存活且未压缩的 Worker 的后续修复可以只列增量（增量交接）。有 Advisor 时，设计核验期间可先给空闲 Worker 发独立的只读预热请求，它不是执行交接；预计改动满足档 A/档 B 判据时可跳过设计核验（owner「收到需求后」，`team-rule:advisor`「编组分工」）。
- **OWN-3** 有多个 Worker 时 MUST 拆分出互不重叠的写入范围（protocol「多 Worker 与多 Advisor」）。
- **OWN-4** 交付前 MUST 审查实际 diff 与测试，按 Standards、Spec、过度设计分别核对（owner「派发、审查与交付」）。

## Worker `[role:worker]`

- **WRK-1** 只在本人冻结的写入范围内写；事实推翻方案时返回证据，由 Owner 裁决，不自行扩大范围或删减验收；不自行定位，需重新定位时 BLOCKED（worker「收到交接包后」）。
- **WRK-2** 结束执行前 MUST 完成 NOTICE 投递，失败则保留明确的 RELAY_PENDING（worker「通信」）。
- **WRK-3** 完成回报 MUST 给出文件范围、实际行为、测试与结果、未执行的 Gate、风险与当前 diff（worker「授权与完成回报」）。

## Advisor `[role:advisor]`

- **ADV-1** 项目文件只读，不实施、不提交、不扩大授权（advisor「身份与边界」）。
- **ADV-2** 多个 Advisor 时只处理发给本实例的请求（advisor「身份与边界」）。
- **ADV-3** 审查结论首行给出结论；阻断项写明维度、级别、file:line 与最低修复（advisor「审查输出」）。

## 降级档：内联投递

映射里没有任务目录时，发送命令不可用，正文直接内联在运行时的输入命令中（protocol「任务目录」）。此时**没有**尝试锁，也没有崩溃恢复保证（见 `04-messaging.md`）；角色 MUST 自行保证 req 唯一递增并记录 delivery。

- **跨编组**：Owner 可与同仓其他编组的 Owner 做信息同步（见 `04-messaging.md` 的「跨编组消息」）；Worker 与 Advisor 不得跨编组。
