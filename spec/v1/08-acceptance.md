# 08 验收索引与证据 `[impl]`

本章定义 `nakama accept`：只读地把 Owner 交接包里的验收索引与各回报里的证据对齐，逐项报告结果与证据有效性。它不做裁决：输出从不包含 ACCEPTED，末行固定为「最终裁决由 Owner 作出」（无索引时的例外见 ACC-20）。回报的发送与台账语义见 `04-messaging.md`（MSG-4、MSG-5、MSG-16），本章只引用，不复制。

## 快照 `[impl]`

- **ACC-1** 快照是对代码状态的指纹，由 `nakama snapshot` 与 `takeSnapshot` 计算（`snapshot.go`）：
  - `patch_sha256`：`git diff --no-color --no-ext-diff --no-textconv --binary --full-index <base> -- <paths>` 输出（全树时无路径）的 sha256，覆盖 staged 与 unstaged 改动；
  - `untracked`：范围内每个未跟踪、未忽略的文件的 `path` 与 `sha256`，按路径排序；普通文件按内容，符号链接按目标字符串，其他类型报错；
  - `repo`、`base`（解析后的完整 SHA）、`head`、`paths`（字符串数组或 `"*"`）随快照一并输出。
- **ACC-2** 快照只读：使用真实 index 的临时副本，不写文件、不改真实 index。
- **ACC-3** 快照完整性：`repo`、`base`、`head`、`patch_sha256` 为非空字符串；`paths` 为 `"*"` 或非空字符串数组；`untracked` 为数组，且每条含非空 `path` 与 `sha256`。任一不符（包括字段为 `null` 或缺失）→ unknown（快照不完整）。

## 块格式 `[impl]`

两种块都是围栏代码块，围栏必须独占一行，内容为 JSON Lines（每行一个对象，空行跳过，未知字段忽略）。

- **ACC-4** 索引块（写在交接包正文中，围栏标记 `nakama-acceptance`）。每行：
  `{"id":"<项>","required":true|false,"via":"local|ci|browser|manual|review","scope":{"repo":"<工作树根绝对路径>","base":"<rev>","paths":["<路径>",…]|"*"},"ref":"<交接条款>"}`
  - `id`、`required`、`via`、`scope.repo`、`scope.base`、`scope.paths` 必填；`paths` 为非空字符串数组或字符串 `"*"`。`scope.paths` 按集合比较，重复路径不影响结果。
  - 任一行无法解析、缺必填、取值非法、`id` 重复，或块未闭合（到正文末尾没有结束 ```）：该行或该块记为错误，逐条输出 `<消息文件>:<行号> <原因>`，整个索引标为「不完整」。其余可读项照常判定。
- **ACC-5** 证据块（写在回报正文中，围栏标记 `nakama-evidence`）。每行：
  `{"id":"<项>","result":"pass|fail|not_run|blocked","check":"<命令或入口>","env":"local|ci:<run>|browser[:x]|manual[:x]|review[:x]","artifact":"<路径>","artifact_sha256":"<hex>","snapshot":<快照 JSON 原样>}`
  - `id`、`result`、`env` 必填且取值合法，否则该行记为错误且不计入；`via` 为 `env` 冒号前的部分；`local` 不带冒号。
  - 同一正文可有多个证据块，按出现顺序合并。
  - `artifact` 为相对路径时相对于所属索引项的 `scope.repo` 解析。
- **ACC-6** 体积：回报正文受 MSG-3a 的 64 KiB 上限约束。整树快照若因大量未跟踪文件塞不进回报，该回报不能发出，对应项显示为「缺证据」；实现不得截断快照，也不得把截断后的快照当作有效证据。

## 索引归属 `[impl]`

- **ACC-7** 台账行先过归属校验，保留文件内原始行号：`req` 非空，必须是 `<本任务 task_id>/<实例>-<序号>`，实例段满足 `msgIDRe`，实例与 `From` 一致，且 `From`、`To` 满足 `memberKeyRe`。不满足的行不参与任何核对，并输出 `<台账文件>:<行号> <原因>`（空 req、req 不属于本任务、req 实例段不合法、req 实例与发送者不符、发送者或收件人不是成员键）。合法行照常交给 `indexLedger`。索引来源的收件人先按 `memberKeyRe` 校验再取角色，故 `To=Wrong` 不会被当作 Worker。
- **ACC-8** 索引来源只认 Owner→**Worker** 的合格交接：同任务、`From` 为 Owner、`To` 为 Worker、带 `handoff` 字段、`reply=async`，且按台账生效送达（最终 `delivery=SENT`）。Owner→Advisor 的消息即使带 `handoff` 与索引块，也不提供索引；若带块，输出「不是 Owner→Worker 交接，索引块不生效」。预热请求、审查请求与控制消息（无 `handoff`）同样不提供索引。
- **ACC-9** 按收件人分组。对每个收件人，按生效送达顺序取最后一条**带索引块**的合格交接作为当前索引来源，整块生效。不带块的合格交接继承此前最近的带块来源（可以没有）。
- **ACC-10** 每条合格交接 Q 的「生效索引来源」是 Q 自身（若带块）或此前最近的带块来源。证据属于当前索引，当且仅当其请求的生效索引来源等于当前索引来源。换块后，旧块下的证据转入历史（原因：旧索引），不凭同 `id` 复活。
- **ACC-11** 正文路径由任务目录与请求号派生（`<任务目录>/<task_id>/<实例>-<序号>.md`），不信任台账中的 `File` 字段。合格来源的正文无法读取时，该收件人输出 unknown 并引用请求号，不能显示为「未启用」。

## 证据归属 `[impl]`

- **ACC-12** 回报 R 只有满足以下全部条件才参与归属：已生效送达（delivered）、带 `status`、`responds_to=Q`、R 答复 Q（方向、版本、同步规则与 `send.go` `answers(q,false)` 的严格规则一致）、R 的生效行不早于 Q 的生效行。不满足时按 `answers` 的同一规则给出原因（回报方向不符、版本不符、回报早于请求生效、回报未送达、请求不存在）；例如 Q 带 `handoff` 而 R 漏写时报「版本不符」，不报「回报未送达」。并按下文 ACC-17 归入对应位置。
- **ACC-13** 执行证据（worker）：Q 是 Owner 发给收件人 X 的合格交接（ACC-8），Q 属于 X 的当前索引，且 `R.From == X`。`env` 为 `review` 的行在 worker 回报中不合格，原因「review 只接受 Advisor」；该判定先于与索引项 `via` 的比较，故 Worker 的 review 证据填 local 项时也报此原因，而不是「via 不符」。`review` 项因此保持缺证据。`manual` 项由执行 Worker 以 `env=manual[:x]` 自填，正常结果为 external；有效性中的 artifact 失配或不可读、所附快照不完整或错误、缺 check 等 stale/unknown 仍优先于 external。
- **ACC-14** 审查证据（advisor）：只能填 `via=review` 的项，且只走 reviews 分支。Q 是 Owner 发给 Advisor 的请求，且带 `reviews=<req>[,<req>…]`，其中至少一个 req 是某 Worker 的合格交接，并属于该 Worker 的当前索引。没有 `reviews` → 原因「审查未引用执行请求」；引用不存在或不合格的请求 → 原因「审查引用的执行请求不存在或不合格」。Advisor 回报只能填 `review` 项。
- **ACC-15** 没有 Advisor 的编组中，`review` 项保持缺证据，由 Owner 裁决。独立审查要求只能由 Advisor 满足；Worker 自审不计入。
- **ACC-16** 同一请求的重发（resend / RESULT_REPLAY）不抬高旧结果：按请求的首次登记顺序去重。转交（`via`）不改变 `From`，不赋予转交者身份。
- **ACC-17** 选取当前证据，按顺序分流，每条候选都记原因：
  1. 不合格来源（上述原因）、`via` 不符（「via 不符」）、旧索引（「旧索引」）→ 入历史；
  2. `requestLive` 为假（R 或 Q 已被取消、替代或失效）→ 入历史，显示有效性 stale 及原因（「已有替代/取消记录（可能尚未送达），待核对」）；
  3. 只在剩余合格候选中取首次登记顺序最后一条为当前证据，其余入历史（「被较新证据取代」）；
  4. 无候选 → 结果「缺证据」，有效性留空，必需项计入 X。

  拒绝证据按回报所引用的请求定位组，不要求回报者等于该请求的收件人：回报 R 答复的 Q 的收件人（Advisor 回报则按 `reviews` 引用的交接的收件人）若有可展示的索引，则进该组历史（例如 W2 错答发给 W1 的交接，进 W1 组并报「回报方向不符」）；否则（含 W2 这种无索引收件人，或请求/审查引用不存在）进全任务「未归属证据」段，每条保留证据 id、回报请求号与拒绝原因。先算归属或拒绝原因，再附标记：证据 id 不在该组当前索引中时标「未索引」，同时保留原因（旧交接的 id 被新索引删除时原因为「旧索引」）；id 不在任何有效索引中的未归属证据附「未索引」。同一拒绝证据只输出一次：`reviews` 引用多个组且在每组都被拒绝时，在全局段列一次，按收件人排序逐组给出各自的拒绝原因与有效性（例如「W1: via 不符; W2: 已有替代/取消记录（可能尚未送达），待核对，有效性 stale」），结果与组序无关；只要某一组采纳，就按该组判定，不在其余组重复记录。
- **ACC-18** `id` 不在当前索引中的证据列为「未索引」，不计入。

## 有效性 `[impl]`

按顺序判定，先命中先定。对已选出的当前证据执行：

1. `artifact` 非空：`artifact_sha256` 缺失 → unknown；路径不是普通文件（`os.Lstat` 判定，符号链接不算）或不可读 → unknown；内容 sha256 不符 → stale。
2. 快照检查（`local`、`review` 必做；`ci`、`browser`、`manual` 仅当带快照时进行）：
   - 快照缺失，或快照不完整（ACC-3）→ unknown；
   - `snapshot.repo` 与 `scope.repo` 不是同一目录（`os.SameFile`；任一 Stat 失败 → unknown）→ stale；
   - `snapshot.base` 与 `scope.base` 在该仓库解析出的完整 SHA 不同 → stale；
   - `snapshot.paths` 与 `scope.paths` 不等（集合比较，`"*"` 只等于 `"*"`）→ unknown；
   - 以 `scope` 重算快照，出错 → unknown；`patch_sha256` 与 `untracked` 全等 → 通过，否则 stale（代码已变）。
3. `pass` 且 `check` 为空 → unknown（缺 check）。放在第 1、2 步之后：已命中的 stale 或 unknown 不被覆盖。
4. `ci`、`browser`、`manual` → external；若快照检查通过，附注「代码未变」，仍是 external。
5. `local`、`review` 通过第 1 至 3 步 → match。

- **ACC-19** 核对期间：判定前，把当前索引中全部不同的 `(repo, base, paths)` 各取一次快照，判定只用这份结果（`paths` 按排序去重后的集合作为键）。判定后，对每个键**逐一**再取一次，不在首个失败或首个差异处返回。累计：任一读取失败（首轮或次轮），或身份不同（解析后的 `base`、`paths` 集合、`patch_sha256`、`untracked`；`head` 不比较，提交不改变内容）。有累计时，所有快照相关项改为 unknown，N 记 0，首行输出「核对期间代码变化」，并逐条列出原因：首轮失败的键保留其错误原因，身份不同的键列出不同的项。

## 输出 `[impl]`

- **ACC-20** 无索引（所有合格来源都没有索引块，或台账为空或不可读）时，输出且只输出「本任务未启用验收索引」一行。这是唯一的例外：末行固定规则对它不适用。
- **ACC-21** 按收件人分组。每组先列索引来源请求号与是否「不完整」，然后每项一行：`id`、必需或可选、结果（pass、fail、not_run、blocked 或「缺证据」）、有效性、当前证据请求号、原因（有则附）；再列历史（每条含 id、证据请求号、有效性或 `-`、原因）与未索引；索引错误行带 `file:line`。
- **ACC-22** 每组汇总：`必需 M；已记录且快照匹配 N/M；外部证据 K 项需人工核对；必需项缺证据 X`。N 为必需项中结果为 pass 且有效性为 match 的数量；索引不完整时附「（索引不完整）」。
- **ACC-23** 全任务的「未归属证据」段与「错误行」段（台账归属错误、证据块错误、正文无法读取）各输出一次。末行固定为「最终裁决由 Owner 作出」（ACC-20 的例外除外）。任何情况下都不输出 ACCEPTED。
- **ACC-24** 退出码：成功生成视图（包括 fail、blocked、unknown、不完整）为 0；参数错误或编组、任务寻址失败为非零。
- **ACC-25** 只读：不写台账与任务目录，不执行索引中的 check，不投递，不改 index。同一任务目录重复运行结果一致。

## 不做的事

状态视图摘要、适用阶段字段、日志解析、`--request` 过滤、导出快照 patch 的开关，以及恢复控制链（`resume_req`）的核验。证据归属只看请求方向与版本，不重放状态机。

fixture：`conformance/v1/common/acceptance.json` 固定块解析（合法与非法的索引行、证据行）、via 与结果判定的反例，以及经实际归属与选取路径运行的场景（错 req 同 id、via 不符、替代导致的 stale），由 `conformance_test.go` 的 `TestConformanceAcceptance` 与 `TestConformanceAcceptanceScenarios` 驱动。
