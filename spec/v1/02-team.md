# 02 编组语义

编组状态 JSON 是实现私有格式，只有 Nakama 一个写者。本文件只定义语义。

## 成员 `[impl]`

- **TEAM-1** 成员键语法为 `[OWA][1-9][0-9]*`：O 表示 Owner，W 表示 Worker，A 表示 Advisor，数字是实例号。同一角色的实例号按顺序递增，不复用（`state.go` `memberKey` / `nextInstance`）。
- **TEAM-2** 编组恰好有一名 Owner。同时在册的 Worker 为 1–4 名，Advisor 为 0–4 名；上限只限制同时在册的人数，不限制实例号（`state.go` `maxPerRole`）。
- **TEAM-3** 成员状态依次为：已规划 → launched（已启动）→ inited（已初始化并冻结身份）。之后可能变为 stale（身份不可再证实，需要人工处理）或被停用（retired）。只有 `inited` 且非 stale、并持有冻结身份的成员才可接收投递（`state.go` `deliverable`）。
- **TEAM-4** Owner 与最后一名 Worker 不可停用（`rebind.go` `checkRetire`）。已停用的成员不再收发消息。
- **TEAM-5** `team_rev` 单调递增，只在以下事件变化：建组时初值为 1；成员变更（add、swap、drop）加一；成功提交的 rebind 加一。init、pending 的写入与清除等其他状态保存不改变 rev。成员变更与带 `--retire` 的 rebind 通过 `markUpdate` 为**在册且已 init** 的成员设置“待投递 TEAM_UPDATE”标记；不带停用的 rebind 只加 rev，不设标记（`team.go` 建组，`manage.go` `markUpdate`，`rebind.go` `commitRebind`）。

## 规则冻结 `[impl]`

- **TEAM-6** 建组时记录 `protocol_version`（建组时 protocol.md 的 SHA-256）与 `rules_sha256`（四份规则文件的摘要），并保存规则快照。之后的 init、rules、add、swap 读取快照原文，不读取安装目录中可能已变化的模板（`rule_snapshot.go`）。
- **TEAM-7** 读取规则分两种情况（`rule_snapshot.go` `readRules` / `rulesFor`）：
  - 快照文件不存在**且**编组没有记录 `rules_sha256`（快照机制之前的旧编组）：回退读取安装目录中的模板，并校验其 protocol.md 的 SHA-256 等于 `protocol_version`；
  - 其他情况都读快照：快照缺失、不是普通文件、内部摘要不符、与 `rules_sha256` 不符或缺少任一规则文件，MUST 拒绝；快照的 protocol.md 也须等于 `protocol_version`。即使安装目录的模板与记录完全相同，也不回退。

  拒绝时提示从可信旧版本执行 `restore-rules`。

## 状态版本 `[impl]`

- **TEAM-8** 实现读到不认识的更高 schema 时 MUST 拒绝写入。Herdr 档案当前为 schema 5，读取上限为 6（`state.go`）。

## 待确认副作用 `[impl]`

- **TEAM-9** 有副作用的运行时调用之前 MUST 先持久化意图，结果不明时保留 `UNKNOWN`，不自动重试。各操作的意图载体与核销方式：

| 操作 | 意图载体 | 结果落盘 | 结果不明时 |
|---|---|---|---|
| split | 编组 `pending`（step=split） | 拿到 pane 后先记 UNKNOWN，同 tab 复核通过才清除 | 不能用 `resolve` 核销；人工核对后 `down` 重建 |
| run/launch | 编组 `pending`（step=run） | 成功后转为 step=identity（只读取证，可自动重读），取证成功才清除 | 同 split |
| 首次 init 的 rename | 编组 `pending`（step=rename，先记 NOT_SENT） | 成功清除；失败改为 UNKNOWN | `resolve` |
| init prompt、TEAM_UPDATE | 编组 `pending`（step=prompt/team_update） | 成功清除 | `resolve` |
| 重绑的 rename | 重绑计划 step（`result=started`） | 按名字与 pane 双向复核通过后才记 `done` | 重新执行 rebind 对账 |
| 首个任务交接（`up --handoff`，可选扩展） | 状态目录 `handoffs/` 中的快照与待投标记（按 teamID 隔离，不进 Team 结构），READY 后投递 Owner，pending step=handoff | 投递 Sent 后原子改名标记为已投凭据，再清 pending；崩溃只会留下 UNKNOWN pending，不重投 | `resolve --delivered` 把标记改名为凭据（已无标记即幂等成功），`--not-delivered` 保留标记待下次 init 重投 |
| 业务投递 | 台账 in-flight 行（`04-messaging.md`） | 追加结果行 | 人工核对后 `send --resend` |

  `resolve` 只接受 step 为 prompt、team_update、rename、handoff 的编组 pending（handoff 为可选扩展：快照与标记不进 Team 结构，Team schema 不变），不处理业务 req（`state.go` `setPending`，`manage.go` `resolvable`）。
