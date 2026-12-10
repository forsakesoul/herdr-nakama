# 08 验收索引与证据 `[impl]`

本章定义 `nakama accept`：只读地把 Owner 交接包里的验收索引与各回报里的证据对齐，逐项报告结果与证据有效性。它不做裁决：输出从不包含 ACCEPTED，末行固定为最终裁决由 Owner 作出。回报的发送与台账语义见 `04-messaging.md`（MSG-4、MSG-5、MSG-16），本章只引用，不复制。

## 快照 `[impl]`

- **ACC-1** 快照是对代码状态的指纹，由 `nakama snapshot` 与 `takeSnapshot` 计算（`snapshot.go`）：
  - `patch_sha256`：`git diff --no-color --no-ext-diff --no-textconv --binary --full-index <base> -- <paths>` 输出（全树时无路径）的 sha256，覆盖 staged 与 unstaged 改动；
  - `untracked`：范围内每个未跟踪、未忽略的文件的 `path` 与 `sha256`，按路径排序；普通文件按内容，符号链接按目标字符串，其他类型报错；
  - `repo`、`base`（完整 SHA）、`head`、`paths`（字符串数组或 `"*"`）随快照一并输出。
- **ACC-2** 快照只读：使用真实 index 的临时副本，不写文件、不改真实 index。
- **ACC-3** 快照键缺失、类型不符时，证据按 unknown 处理，不能推断为一致。

## 块格式 `[impl]`

两种块都是围栏代码块，围栏必须独占一行，内容为 JSON Lines（每行一个对象，空行跳过，未知字段忽略）。

- **ACC-4** 索引块（写在交接包正文中，围栏标记 `nakama-acceptance`）。每行：
  `{"id":"<项>","required":true|false,"via":"local|ci|browser|manual|review","scope":{"repo":"<工作树根绝对路径>","base":"<rev>","paths":["<路径>",…]|"*"},"ref":"<交接条款>"}`
  - `id`、`required`、`via`、`scope.repo`、`scope.base`、`scope.paths` 必填；`paths` 为非空字符串数组或字符串 `"*"`。
  - 任一行无法解析、缺必填、取值非法、`id` 重复，或块未闭合（到正文末尾没有结束 ```）：该行或该块记为错误，逐条输出 `<消息文件>:<行号> <原因>`，整个索引标为「不完整」。其余可读项照常判定。
- **ACC-5** 证据块（写在回报正文中，围栏标记 `nakama-evidence`）。每行：
  `{"id":"<项>","result":"pass|fail|not_run|blocked","check":"<命令或入口>","env":"local|ci:<run>|browser[:x]|manual[:x]|review[:x]","artifact":"<路径>","artifact_sha256":"<hex>","snapshot":<快照 JSON 原样>}`
  - `id`、`result`、`env` 必填且取值合法，否则该行记为错误且不计入；`via` 为 `env` 冒号前的部分；`local` 不带冒号。
  - 同一正文可有多个证据块，按出现顺序合并。
  - `artifact` 为相对路径时相对于所属索引项的 `scope.repo` 解析。
- **ACC-6** 体积：回报正文受 MSG-3a 的 64 KiB 上限约束。整树快照若因大量未跟踪文件塞不进回报，该回报不能发出，对应项显示为「缺证据」；实现不得截断快照，也不得把截断后的快照当作有效证据。

## 索引归属 `[impl]`

- **ACC-7** 合格的索引来源（交接）：同任务、`From` 为 Owner、带 `handoff` 字段、`reply=async`，且按台账生效送达（最终 `delivery=SENT`）。预热、审查请求与控制消息（无 `handoff`）不提供索引。
- **ACC-8** 按收件人分组。对每个收件人，按生效送达顺序取最后一条**带索引块**的合格交接作为当前索引来源，整块生效。不带块的合格交接继承此前最近的带块来源（可以没有）。
- **ACC-9** 每条合格交接 Q 的「生效索引来源」是 Q 自身（若带块）或此前最近的带块来源。证据属于当前索引，当且仅当其请求的生效索引来源等于当前索引来源。换块后，旧块下的证据只作历史（原因：旧索引），不凭同 `id` 复活。
- **ACC-10** 正文路径由任务目录与请求号派生（`<任务目录>/<task_id>/<实例>-<序号>.md`），不信任台账中的 `File` 字段。合格来源的正文无法读取时，该收件人输出 unknown 并引用请求号，不能显示为「未启用」。台账不可读或为空、且没有任何索引块时，只输出「本任务未启用验收索引」。

## 证据归属 `[impl]`

- **ACC-11** 一条证据所在回报 R 必须同时满足：已生效送达（delivered）、带 `status`、`responds_to=Q`、R 答复 Q（方向、版本、同步规则与 `send.go` `answers` 一致）、R 的生效行不早于 Q 的生效行。
- **ACC-12** 执行证据（worker）：Q 是 Owner 发给收件人 X 的合格交接，Q 属于 X 的当前索引，且 `R.From == X`。
- **ACC-13** 审查证据（advisor）：只能填 `via=review` 的项。Q 是 Owner 发给 advisor 的请求，且带 `reviews=<req>[,<req>…]`，其中至少一个 req 是 X 的当前索引中的合格交接。没有 `reviews` 或引用不到 → 不合格，原因「审查未引用执行请求」。
- **ACC-14** 同一请求的重发（resend / RESULT_REPLAY）不抬高旧结果：按请求的首次登记顺序去重。转交（`via`）不改变 `From`，不赋予转交者身份。
- **ACC-15** 同一 `id`：在合格证据中取首次登记顺序最后一条为当前证据；若存在未失效的合格证据，只在未失效者中选取，其余为历史。若所有合格证据都已失效（`requestLive` 为假，即已有替代或取消记录，可能尚未送达），取最后一条并判为 stale。
- **ACC-16** `id` 不在当前索引中的证据列为「未索引」，不计入。

## 有效性 `[impl]`

按顺序判定，先命中先定：

1. 无当前证据 → 结果「缺证据」，有效性留空。
2. 当前证据的 `via` 与索引项不同 → 转入历史（原因「via 不符」），该项视为缺证据。本地证据不能填补 browser、manual、ci、review 项。
3. `pass` 且 `check` 为空 → unknown（缺 check）。
4. `artifact` 非空：`artifact_sha256` 缺失 → unknown；路径不是普通文件（`os.Lstat` 判定，符号链接不算）或不可读 → unknown；内容 sha256 不符 → stale。
5. 快照检查（`local`、`review` 必做；`ci`、`browser`、`manual` 仅当带快照时进行）：
   - 快照缺失或缺任一键（`repo`、`base`、`head`、`paths`、`patch_sha256`、`untracked`；`untracked` 必须是数组）→ unknown；
   - `snapshot.repo` 与 `scope.repo` 不是同一目录（`os.SameFile`；任一 Stat 失败 → unknown）→ stale；
   - `snapshot.base` 与 `scope.base` 在该仓库解析出的完整 SHA 不同 → stale；
   - `snapshot.paths` 与 `scope.paths` 不等（集合比较，`"*"` 只等于 `"*"`）→ unknown；
   - 以 `scope` 重算快照，出错 → unknown；`patch_sha256` 与 `untracked` 全等 → 通过，否则 stale（代码已变）。
6. `ci`、`browser`、`manual` → external；若快照检查通过，附注「代码未变」，仍是 external。第 4、5 步的 stale 或 unknown 照常覆盖 external。
7. `local`、`review` 通过第 4、5 步 → match。

- **ACC-17** 核对期间：判定中每个不同的（repo、base、paths）快照以第一次结果参与判定；全部判定后对每个键重算一次，任一失败或不同，则所有快照相关项改为 unknown，首行输出「核对期间代码变化」，N 记 0。

## 输出 `[impl]`

- **ACC-18** 按收件人分组。每组先列索引来源请求号与是否「不完整」，然后每项一行：`id`、必需或可选、结果（pass、fail、not_run、blocked 或「缺证据」）、有效性、当前证据请求号、原因或附注；再列历史与未索引；索引错误行带 `file:line`。
- **ACC-19** 每组汇总：`必需 M；已记录且快照匹配 N/M；外部证据 K 项需人工核对；必需项缺证据 X`。N 为必需项中结果为 pass 且有效性为 match 的数量；索引不完整时附「（索引不完整）」。
- **ACC-20** 末行固定为「最终裁决由 Owner 作出」。任何情况下都不输出 ACCEPTED。
- **ACC-21** 退出码：成功生成视图（包括 fail、blocked、unknown、不完整）为 0；参数错误或编组、任务寻址失败为非零。
- **ACC-22** 只读：不写台账与任务目录，不执行索引中的 check，不投递，不改 index。同一任务目录重复运行结果一致。

## 不做的事

状态视图摘要、适用阶段字段、日志解析、`--request` 过滤、导出快照 patch 的开关，以及恢复控制链（`resume_req`）的核验。证据归属只看请求方向与版本，不重放状态机。

fixture：`conformance/v1/common/acceptance.json` 固定块解析（合法与非法的索引行、证据行）及 via、result 判定的反例，由 `conformance_test.go` 的 `TestConformanceAcceptance` 驱动。
