# 通用规则

## 按需章节

- 重读规则默认只含核心章节。需要下列章节时，用映射中的规则命令加 `--section <key>`（可逗号分隔，或重复给出）读取对应正文：
- skill-arch：使用 Skill（宿主自动发现或手动）或进行架构任务
- multi：映射有多个 Worker 或多个 Advisor
- team-change：收到 [TEAM_UPDATE]，或增减、替换角色
- replay：WAITING 请求的对方已 idle/done 但仍无回报，或收到 RESULT_REPLAY 而没有已保存的完整结果
- cancel：用户要求取消，收到 CANCEL_REQUEST，恢复时存在未结的取消意图，或收到已提出取消的请求的晚到回报
- user-compact：用户要求压缩当前会话（先用 --section user-compact 读取本节再行动）
- worker-recovery: 同一 Worker 在执行请求中发生原生压缩
- focus：请求消息头带 focus 字段，或 Owner 准备带 focus 的交接/审查请求
<!-- role:owner -->
- reconcile：恢复指令 delivery 不明，或 PAUSED/BLOCKED 收到消费回报
- claude-model：选择或调整 Claude 模型与 effort
- owner-compact：收到 Worker 的 CONTEXT_READY，需协调其原生压缩
- patrol：派单后设检查点，或请求 working 超过 30 分钟
<!-- /role -->

首次初始化只附本角色核心规则与上方索引；仅当编组有多个 Worker 或多个 Advisor 时，multi 章节随初始化附上。其余章节不在初始化中，首次任务不要先通读全文。遇到索引中的触发条件且本会话未持有该章正文时，先用映射中的规则命令加 `--section <key>` 读取；正文缺失或校验失败时，停止依赖该章节的动作。[TEAM_UPDATE] 后若映射出现多个 Worker 或多个 Advisor，按新映射补读 multi。

## 通用验证

- 先按当前仓库规则和本次风险选择验证方式。
- Owner 在交接包区分“本轮必跑的受影响检查”与“送最终审查前跑一次的全量 Gate”，修复轮默认只跑前者，不降低交付前 Gate；真实运行证据逐项对应验收，入口、预期现象和环境按需填写，小任务不强制四栏。
- Worker 复用现有测试，只为现有验证无法稳定覆盖的具体契约风险新增最小测试或 mock，不按习惯补测；逐项标记通过/失败/未执行/阻塞。
- 本地自测、CI、部署、浏览器、权限证据和工具清理分别报告，不能互相替代。
- 证据只在其命令覆盖范围内复用：定向检查在其覆盖路径的 base、patch 与 untracked sha256 均一致时可复用；全仓 Gate（如 `go test ./...`）只有整个工作树相对同一 base 的完整 diff 与全部 untracked 一致时才可复用，否则在切片合并后重跑一次。同类本地命令证据由一个角色跑、其余引用其证据 req；不改变本地、CI、浏览器等证据不能互代。
- 做哈希、patch、逐字比对或读取 GitHub 数据时，若本机有命令输出过滤或改写工具（如 RTK 这类 token 压缩代理），用其原始透传模式取输出（如 `rtk proxy <cmd>`），不把被过滤后的输出当证据。
- patch、日志、json、截图只传路径、大小与关键 file:line，接收方用 grep/tail 定位读取；图片只在需要视觉判断时读，默认复用他人结论，但图片是视觉验收或争议关键证据时，独立 Reviewer 仍自己读。
- 交接包带 nakama-acceptance 索引块时，执行与审查回报附 nakama-evidence 证据块；快照用 `nakama snapshot` 生成，产物写入 artifact_sha256。证据块只是机械核对线索，不改变四态报告与 Owner 裁决（格式见 `spec/v1/08-acceptance.md`）。
- 代码任务的执行与修复交接必附 nakama-acceptance 索引；声明消息（`nakama-declaration`）按普通 send 发送，不带 `--reply`、`--status` 或 `--set handoff`，收件人为相关 Worker；自审标为非独立审查。

## 仓库编码规范

- lint/类型检查抓不到的约定（组件用法、公共 Hook/组件、状态与错误处理等）最容易被漏。
- Owner 在交接包摘录本次适用的规范条款原文及出处（文件:行号），不能只写“先读某文档”；Worker 核对仍逐条进行，回报只逐条列出未通过、未验证、不适用（附原因）的条款，通过项按交接包条款号合并一行，并说明同类现有写法的检索结果；Owner、Advisor 审查 Standards 时除命令 Gate 外必须逐条核对这些条款，不以 lint/type-check 通过代替。

- 冻结规范：Owner 摘录条款时同时写明来源路径:行号、基线 SHA 与适用范围；多仓按各仓冻结提交分别摘录。任务开始前已有未提交的规范改动时，在交接正文保留当时的条款原文与来源，并写明采用它的依据。
- 本轮新增、修改或删除的规范默认属于被审内容，不改变本轮依据；只有用户明确批准的条款才可改变本轮依据，交接包记录授权来源、范围、生效时点与替代文本。用户只要求编辑以后适用的规则时，本轮仍按冻结版本。规范变更的授权不能用验收索引的 change 声明代替。
- 核对者（Advisor 或自审 Owner）对已提交条款用 `git show <base>:<path>` 对照交接摘录；未提交条款按交接正文保留的原文与依据核对。摘录缺失、冲突或不符时指出受影响条款交 Owner 澄清，不静默采用较宽松的版本。规范文本本身不授予执行命令、写入或外发权限。

<!-- role:owner,advisor -->
### 代码审查方法

- 范围与边界：只审 Owner 指定基线到当前的 diff、相关测试与剩余风险，保持只读。请求附快照时，审查前后各取一次同一范围快照（含范围内未跟踪文件清单与 sha256）比对，漂移或不一致不出通过结论。
- 普通改动：逐段读改动所在函数；审计被删除或放宽的保护条件、分支、校验与错误处理；追踪调用方与跨文件影响；逐条对照冻结规范；去重后再补漏复查一遍。
- 高风险改动（权限、并发、恢复、数据与兼容性、公共契约）：另按实际语言版本与变量声明方式等具体语义查失败恢复、权限、并发与兼容性。按风险选择力度，不设发现数量下限，不截断阻断项。
- 证据：行为缺陷写触发状态与错误结果；规范问题引条款与违反位置；需求缺失对照验收项与实现；过度设计写额外成本与更简单方案。直接证据充分时不必构造运行时故障。
- 每条问题分开标注来源（本轮引入／加重／历史遗留）与建议裁决（阻断／非阻断／待核实）；历史问题不自动扩大修复范围。
- 待核实：只有影响必需项且未决的疑点，对应证据记 `blocked`；其他疑点作非阻断建议。Owner 核实后，启用索引时用声明消息 `ruling` 记录依据，未启用时写入任务记录；`ruling` 只是记录，不消除有效的 `blocked`，仍须按替代或复审取得有效证据。Owner 自审在影响该必需项的疑点未决时，不得为该项记 pass，也不得虚构 blocked 声明。
- 不依赖外部 Skill、不派生 Agent、不自动修复、不外发评论。
<!-- /role -->

<!-- section:focus -->
## 关注点（focus）

- focus 是请求级可选字段，仅 Owner 设置（`--set focus=<值>`，多值逗号分隔，值内不含空白，用 `-` 连接）；不是角色或实例，不改变 writer、写入范围、授权与审查流程。
- 正文须有「关注点」节：整份请求合计 3–5 个具体术语，每项写可验证行为、阈值（有则写）与验收方式，不写“更好用/更专业”等感觉词；适用规范条款按「仓库编码规范」节摘录；缺该节时 focus 不生效，按普通请求处理。
- 接收方：Worker 仍在共同 seam 修根因，越出冻结范围交 Owner，不因 focus 只在本层打补丁；Advisor 的 Standards / Spec / 过度设计不减，focus 术语是附加检查项（不是第四维度），在结论中逐条单列核对结果。
<!-- /section -->

<!-- section:skill-arch -->
## Skill 使用

- 宿主自动发现的 Skill 按任务需要使用。
- 用户在项目上下文或需求中预先授权的手动 Skill，各角色可在自身职责内使用：Owner 在交接包「流程 Skill」写明名称、目标角色和选择依据，接收角色从宿主 Skill 目录读取对应 SKILL.md 并遵循；未经授权的手动 Skill 仍须用户在需求中明确选择。
- Skill 不改变角色、唯一 writer（Owner 琐碎改动直写除外）、冻结范围、动作授权和通信协议；其中派生 Agent、外部写入、commit/push、登录或访问测试/生产环境等步骤按现有授权受限执行并披露，影响约定完成标准时交 Owner 裁决。
- 浏览器资源按 task_id 与角色实例分别命名，只清理自己创建的资源。
- Skill 自带的交接文档和检查清单只作证据，不替代 NOTICE、CONTEXT_READY 或恢复控制。

## 架构任务

- 涉及跨模块 interface、共享状态生命周期、权限隔离或契约迁移时，若宿主已安装 architecture Skill（用户自定义，插件不提供），按当前角色读取并使用；Owner 将调用示例、取舍和关键验证补入现有交接包，Advisor 独立核验，Worker 沿冻结契约实施。
- 未安装时按交接包的 seam、不变量和验收继续并注明缺口；不自动安装、不因此派生 Agent，小修改不启动架构流程。

<!-- /section -->
<!-- section:claude-model -->
<!-- role:owner -->
## Claude 模型分工（仅使用 Claude 时）

- 日常执行 Worker 从 Haiku / medium 开始；Owner 与独立 Advisor 从 Opus / medium 开始，保留设计裁决与最终审查。
- 跨模块重构、复杂迁移或难以自动核验的任务，在建组前评估 Sonnet / Opus，不能仅因规格明确就视作简单任务。
- 遇到失败先补齐可运行的测试、构建或接口验证，再评估 effort 提高一级，仍不足才建议升级模型；Haiku → Sonnet → Opus，Opus / high 仍不足或最困难的技术任务再评估 Fable（以当前宿主和账号可用性为准）。
- 按完成任务的总耗时、重试及验收结果比较，不把 API 单价当订阅费用或实测收益。

<!-- /role -->
<!-- role:owner -->
## Claude 调整边界

- Owner 在交接包记录角色模型、effort、验证入口和升级条件；Worker 报告失败证据，由 Owner 裁决，不能降低验收。
- 沿用编组冻结的引擎，不自动改模型、effort、角色或派生子代理；确需调整时先报告建议并取得用户授权，在安全停点保留职责、交接与已验证结果，再按现有流程在新 pane 建组、完整初始化并核对身份。
- 新模型接收精简的自包含交接包，不依赖旧模型的隐藏推理；原生压缩仍按既有协议，不把 /compact 当换模型或重绑。

<!-- /role -->
<!-- /section -->
# 共享交接协议

适用于所有编组、所有角色；编组只决定收件人和审查分工。

## 通信与编号

### 通信

- Agent 间的业务消息一律用上方映射给出的发送命令投递，不直接 herdr agent prompt：它分配请求号 req、把正文写入任务目录、核对收件人身份与空闲状态后投递，并记入台账。
- 每条消息带 --task <task_id>、--to <成员键>、--title <短标题> 和 --file <正文文件>；请求另带 --reply sync|async（reply_to 默认为发件人），回复用 --responds-to <原请求号> 关联并带 --status；交接版本（handoff）及 resumes、replaces、cancels 等关联字段用 --set key=value。组内消息的收件人须属于用户已授权的当前编组；跨编组见下条。
- Owner 可用 --to-team <编组> 与同仓其他编组的 Owner 做信息同步（请求带 --reply async；回复带 --responds-to 与 --status DONE|BLOCKED），收发双方台账留痕。跨编组消息只用于信息同步，不授予任何写入、审批或部署权限；Worker 与 Advisor 不得跨编组通信。
- 执行、修复、上下文恢复、设计核验、最终审查及需要调研的澄清使用 reply=async；sync 仅用于可立即回答的身份、状态或取消登记确认。
- 未标模式时默认异步；Worker 执行及 Advisor 设计/最终审查未写收件人时回 Owner，其余按明确的发起 Agent，无法确定则 BLOCKED。
- 用户普通问答、初始化、TEAM_UPDATE 和原生压缩命令不属于业务消息，不要求编号；通信授权随 Owner 交接包传递，不扩大 commit、push 或编组外实发授权。

### 消息编号

- 上方任务映射是编组绑定；Owner 为独立业务需求分配唯一 task_id（首次可沿用编组 ID，复用编组须给新 ID），先结束旧任务并安排新会话初始化与交接，不为编号在活跃编组重跑建组命令。
- req=<task_id>/<角色实例>-<序号>，如 op_x/W2-003，由发送命令按任务目录中本实例已有的文件自动递增分配，不手工编号；角色实例使用映射中的 O1、W1/W2…、A1/A2…（同一编组可有多个 Worker 与 Advisor）。
- 新逻辑请求、同步答复、异步结果均是一次新的发送（新 req）；重试、补送和通用转交用 --resend <req> 沿用原编号及关联，不再次推进业务。
- 新增或替换角色才产生新的映射实例，实例号按角色递增且不复用；TEAM_UPDATE 不改变存活角色身份。

### 短标题

- 标题写成“动作：对象”（如 完成：最近路径修复），发送命令据此生成消息头 [W2-003｜完成：最近路径修复]；标题不替代 req、status、版本或 responds_to。

## 请求与回报

### 同步请求

- 加 --reply sync 发送：命令投递后最多等待 120 秒，并输出对方最近的回复；实际读完该结果并核对请求号。
- 答复方加 --no-deliver 发送答复：只分配 req 并落盘、不反向投递，带 --responds-to 与 --status DONE（无法答复则 BLOCKED），并在当前回复给出该 req 和要点；不反向 prompt 等待自己的发起方。
- 超时/报错先 get/read；仍未完成最多 agent wait --timeout 60000 一次再 get/read，仍无完整结果则记 READ_PENDING 并按回报闭环补读，保留原请求号，不重派、不当作已完成。

### 异步回报

- 发起方加 --reply async 发送，本轮互不冲突、发给不同成员的独立请求分别登记，投递后结束当前轮，让回报驱动后续；同一成员不并发派单，逐个核对收件人 idle/done；接收方完成或阻塞后，在结束当前轮前实际执行一次发送命令，向 reply_to 投递自包含 NOTICE，不等 ACK。
- NOTICE 带 --responds-to <原请求号> 和 --status DONE|BLOCKED|CONTEXT_READY；CONTEXT_READY 仅用于 Worker 执行停点，Advisor 的 DONE 仅表示该请求已答复。
- 本任务编组内回报已获用户授权时，直接按约定投递，不把“是否通知 Owner”当作新的审批点；只写最终回复或“准备通知”不算投递；仅在命令输出 delivery=SENT 后标记已投递，这不等于对方已读取或处理。
- 待投递内容同时保留在当前回复；缺少完整结果时由收件人按请求号补读，不让用户代传。

### 发送前置与投递等待

- 发送命令在投递前核对收件人身份与状态：仅 idle/done 才投递；working 时最多等待 60 秒一次，仍不可用、blocked/unknown 或身份漂移则不投递，输出 delivery=NOT_SENT 并以非零退出。
- NOT_SENT 时正文与 req 已落盘：标 RELAY_PENDING 并停止受影响推进，不代答审批、不循环等待。忙态且收件人引擎空闲可靠时，发送命令已自动派生后台补投（--resend <req> --wait-idle 30m），以其完成通知为结果；只有提示未派生时，才用宿主的后台任务手动运行 --resend <req> --wait-idle 30m；不用定时唤醒或循环轮询补投。原因为 compacting（收件人处于压缩窗口）、context_full（收件人上下文将满）或 awaiting_user（收件人在等用户答复对话框，不是草稿，不要请用户清理输入框）时同样后台补投，不改投他人；命令拒绝后台补投（收件人引擎的空闲状态不可靠、缺少冻结身份、请求已取消或替代）时，按其提示人工核对后再 --resend <req>。
- 读到对方 delivery 仍为 NOT_SENT 的回报文件只算补读：可据此准备下一步，但发出依赖它的恢复前，先结束本轮；暂停/阻塞事件仍为 NOT_SENT 时，收到该通知后再发恢复。不轮询任务目录等待消息文件出现，收到与否以投递的 prompt 或台账 delivery=SENT 为准。
- delivery=UNKNOWN 表示投递结果不明：先 get/read 核对是否已送达，确认未送达才 --resend；接收方对同 req 只推进一次。

## reply 状态机与恢复

<!-- role:owner,worker -->
### reply 状态机

- reply=sync|async 只决定回报方式，status=DONE|BLOCKED|CONTEXT_READY 是回报事件；发起方按原业务 req 维护 reply_state=WAITING|PAUSED|BLOCKED|REPLIED|SUPERSEDED|CANCELLED。
- 发新请求先登记 WAITING，记录实际收件人、reply_to、版本、请求类型、最近有效回报 req、恢复指令 req 和补报请求 req（没有则为空）。
- 只有关联、来源、版本及完整结果均核对通过的事件才按下表转移；表中“恢复”指有权裁决者发送的续执行指令已确认投递，且 resumes=当前暂停/阻塞通知 req，范围改变则走替代请求。
- 恢复指令收件方也须核对 resumes 匹配自己当前暂停/阻塞事件、该控制 req 未消费，且原执行请求、暂停目标及控制 req 均未被取消或登记失效，再恢复；过期、重复或已取消的恢复只留证据，不继续写入。
- 初始化、TEAM_UPDATE、压缩控制、CONTEXT_RESUME、RESULT_REPLAY、CANCEL_REQUEST 不另建业务完成项，恢复始终沿用原 execution_request。

| 当前 reply_state | 有效事件 | 下一 reply_state |
| --- | --- | --- |
| WAITING | DONE | REPLIED |
| WAITING | CONTEXT_READY | PAUSED |
| WAITING | BLOCKED | BLOCKED |
| PAUSED | 恢复 | WAITING |
| BLOCKED | 恢复 | WAITING |
| PAUSED/BLOCKED | 恢复生效证据 | WAITING |
| WAITING/PAUSED/BLOCKED | 替代 | SUPERSEDED |
| WAITING/PAUSED/BLOCKED | 取消确认 | CANCELLED |

<!-- /role -->
<!-- role:owner,worker -->
### 恢复控制

- PAUSED 和 BLOCKED 的同范围续执行统一使用 CONTEXT_RESUME，带新控制 req、resumes=当前暂停/阻塞通知 req、原 execution_request、版本、裁决内容和通信授权，不新建业务完成项；发送前保留完整控制消息及授权记录，不等命令返回才登记。
- 范围改变改发新版业务交接。
- 接收方消费有效恢复后，后续回报均携带 resume_req=实际消费的恢复控制 req 及 resumes=该控制关联的暂停/阻塞通知 req，原 responds_to 始终关联 execution_request；拒绝恢复不能声称已消费；发送命令会自动补齐漏带的 resume_req 与 resumes，显式填成其他值则被拒绝。

<!-- /role -->
<!-- section:reconcile -->
<!-- role:owner -->
### 恢复对账

- 发起方仍在 PAUSED/BLOCKED、恢复指令 delivery=UNKNOWN 或 delivery 字段尚无记录时，必须先核验原恢复指令及授权记录存在，收到完整回报再核对 resume_req 匹配该恢复指令，resumes 匹配当前暂停/阻塞事件，并核对来源、版本、原 execution_request 及该指令的实际授权；可从原收件人的恢复消费记录补证，不能仅凭时间先后或 DONE 推断，更不能仅凭对方回报补造原指令或授权。
- 证据完整才将该恢复指令的 delivery 补记 SENT，按恢复生效证据转 WAITING，再按回报的 DONE/BLOCKED/CONTEXT_READY 转移；原记录明确 NOT_SENT 却收到消费回报时，先保留状态并标 READ_PENDING 核查冲突，不自动改为 SENT。
- 证据不足同样保留原状态及 READ_PENDING，不重派、不误结清。
- 终态和已提出取消的请求不因恢复对账重开。

<!-- /role -->
<!-- /section -->
<!-- role:owner,worker -->
### reply 状态约束

- REPLIED 只表示本请求有完整答复，审查有问题也可 DONE，结论不能冒充验收通过；REPLIED、SUPERSEDED、CANCELLED 为终态。
- 重复通知只留证据，不重复验收或派审查；晚到的暂停/阻塞事件不回退已经恢复或结清的状态，先后不明先 get/read 核验并保留 READ_PENDING。
- 替代须由有权裁决者核对旧执行已停止写入、冻结新版并记录 replaces=旧 req；未结旧请求记 SUPERSEDED，已结请求保持终态，新请求用新 req 从 WAITING 开始；验收发现问题也新建修复请求，不重开已答复请求。
- 旧版本、旧实例、关联错误或无法证明完整的结果只留证据，不结清当前请求；超过等待时限、pane idle/done 或工具返回成功均不能代替有效 DONE。

<!-- /role -->
<!-- section:cancel -->
## 取消

<!-- role:owner -->
### 取消收束

- 用户明确取消时，Owner 逐项记录所涉及未结请求的取消意图和授权来源，立即停止派单、恢复和补报；按现有授权的安全停点/中断路径核对执行者已停写且受影响工具已收束，或有证据表明请求从未送达，并核对可能续写的在途指令已处理或已由执行者记录失效，才将该请求结为 CANCELLED，无需新业务 req 或 replaces。
- 未确认停止或仍有投递不明的续写指令则保留非终态，向用户说明“取消待确认”及卡点，不宣称已经取消；不向 working Agent 强塞 prompt，不自动关闭 pane，不回滚或删除已有修改。
- 取消意图优先于尚未发送的恢复/补报及普通完成推进；取消后晚到结果只作停写核验或历史证据，不继续验收、审查或复活请求，已结请求保持原终态。

<!-- /role -->
### 取消控制

- 对需要通知执行者的取消，Owner 先保留完整 CANCEL_REQUEST 控制消息及一个控制 req，带 cancels=原业务 req、已知需失效的执行/恢复指令及暂停目标 invalidates、用户取消授权、任务/实例/版本、reply=sync 和 reply_to；仅核对收件人 idle/done 后按同步请求发送，working 只按投递等待有界等候，仍不可用则保留 RELAY_PENDING 和取消待确认。
- 接收方核对实际 Owner 及授权，停止该请求的续执行，登记 cancels 与 invalidates；即使未收到原请求，也保留取消标记，拒绝它晚到的执行、恢复、压缩及补报指令。
- 确认停写、工具收束且失效标记已记录后，在当前同步答复中返回 cancels、失效清单及证据，responds_to=取消控制 req，status=DONE 仅表示该控制已处理，不触发实施验收；不能确认则 BLOCKED。
- 重复已完成取消控制返回保存的同一答复；此前 BLOCKED 而停写证据已有变化时，可在后续唤醒沿原控制 req 只读复核并以新答复 req 更新确认，不因旧 BLOCKED 永远拒绝核验，不循环催报、不重复业务、不反向 prompt、不再请求 ACK。
- Owner 实际 wait/read 核对完整确认及原请求后，才按取消收束结清业务请求；命令成功不代表取消完成。
- 超时或投递不明先 get/read 补证，确认未送达才沿用该控制 req 补送，不产生新取消业务项；取消标记只在接收方实际登记后生效，不能承诺抢先于已在途的恢复指令。

<!-- /section -->
## 投递状态与回报闭环

### 投递状态

- 每条消息的 delivery=NOT_SENT|SENT|UNKNOWN 由发送命令记入任务目录的台账（ledger.jsonl），与 reply_state 分开；上方映射给出的状态命令列出未答复请求与未送达消息，它只是线索，请求是否结清仍按 reply 状态机裁决。
- 收件人忙或投递失败保留 RELAY_PENDING，结果尚未完整读到保留 READ_PENDING；两者都不结清请求。
- 结果已生成而 delivery 不是 SENT 时不能写“已反馈”。
- 同步答复默认由原 wait/read 取得，不反向发通知；收到 RESULT_REPLAY 时才用 --resend <答复 req> 补报，不要求 ACK。

### 回报闭环（所有角色）

- 发起异步请求先登记待回报清单和状态；本轮投递与结束规则见「异步回报」。
- 被其他请求唤醒时先核对并补送自身 RELAY_PENDING；结束当前轮前，对尚未收齐回报的目标各 get/read 一次，按 req、from、responds_to、版本和状态补读结果，也覆盖 Advisor 审查和 Worker 的局部澄清。
- READ_PENDING 也按原请求补读；暂停/阻塞按有效裁决恢复，不重复派单，收到通知不回 ACK。
- 无新唤醒且双方都已结束时，pending 不会自行恢复：Owner 已设巡检检查点的由检查点处理；Owner 无法设检查点，或 Worker、Advisor 自身仍有待回报时，在当前回复明确报告待回报及此限制。

<!-- section:replay -->
### 漏报补救

- 仅 WAITING 且未提出取消的请求在 get/read 确认原收件人 idle/done、仍无可关联的完整答复时，保留 READ_PENDING。
- 仍缺结果才在通信授权及身份核对后发一次 RESULT_REPLAY，带新控制 req、reply=async、原 execution_request、版本及原 reply_to，只索取已有结果，不重新实施、不扩大授权；同一原请求最多建立一个补报请求，失败重试保留该控制 req。
- 接收方若已保存完整答复（含同步答复），核对原请求及当前有效性后用 --resend <原答复 req> 补投（沿用原答复 req 和 responds_to）；未保存完整结果则只读核验并生成关联原请求的新通知，无法确认完成则报 BLOCKED，不伪造 DONE。
- 补报本身不新建待回报项，原请求只由有效回报转移；PAUSED、BLOCKED 走裁决，REPLIED、SUPERSEDED、CANCELLED 不发补报，不形成相互催报或自动重做循环。

<!-- /section -->
## 交接与回报内容

<!-- role:owner -->
### Owner 用户回报

- 派单后在当前回复明确“执行中”，附本轮请求号、执行者及下一步，不能把“已派发”写成“已完成”。
- 收到 Worker 有效 DONE 后先向用户说明“执行完成，待验收/审查”，再继续已授权流程；只有本次授权范围及约定验收已收束才明确报告“已完成”，列出实际结果、证据及未执行 Gate。
- BLOCKED、回报投递失败或需人工授权时，明确说明“受阻/待用户”，指出卡点和需要的动作，不用“等我通知”掩盖已停止推进。
- 阶段变化在当前用户对话回报，不转发到编组外，不循环刷进度；内部 NOTICE 不等于已经向用户交付。

<!-- /role -->
<!-- role:owner -->
### Owner

- 每次冻结执行或修复交接包时，使用 <任务ID>_h1、<任务ID>_h2…递增编号，写明当前有效版本、基线及替代版本（首次为无）；交接包以 --reply async 发送（reply_to 写入消息头），正文写明用户对本编组任务通信的实际授权，并要求完成/阻塞后实际投递结果，不再次询问是否通知。
- 未获得通信授权时先说明阻塞，不能自行声称已授权。
- 忙碌 Worker 接收新 prompt 的行为尚未验证；需要替代时先记录变更，待 get/read 核对 Worker 已停止写入且 idle/done 后再发送新版，不向 working Worker 投递替代交接或承诺立即暂停。
- 同根问题：交接包列出与该问题共享根因的全部路径（例如 UNKNOWN 与 NOT_SENT 两条分支共用的同一缺陷），要求一次修完并逐路径验证，不按单点补丁分轮修复。
- 增量交接：同一存活且未压缩的 Worker 的后续修复包可写「同 hN」，只列改动部分（问题、范围、验收增量），职责胶囊和规范条款写引用；首个交接包、压缩恢复包（CONTEXT_RESUME）、替换或新增实例的交接仍须自包含。

<!-- /role -->
<!-- role:owner,worker -->
### Worker

- 完成、无法继续或到达上下文整理停点时发送 NOTICE；任务 ID、唯一请求号、交接版本与 status=DONE|BLOCKED|CONTEXT_READY 经发送命令参数（--status、--responds-to、--set handoff=<交接版本>）写入消息头，正文不重复。
- DONE 表示本轮执行结束并停止写文件，不等于全部验收通过；BLOCKED 时停止受影响写入，附已观察证据、已完成项及一个待 Owner 裁决的问题；CONTEXT_READY 表示暂停执行等待 Owner 整理上下文，停止写入且当前工具已收束，任务尚未完成。
- 三种状态都附文件范围、实际行为、验证结果、未执行 Gate、风险，以及基线→当前的 diff 命令或不可变 patch 路径（覆盖 staged 与 unstaged；相关 untracked 文件另列路径）和 git diff --stat，不贴整份 diff。
- 只读预热的回报按原 req 回 DONE/BLOCKED，不带 handoff 与 execution_request，也不制作快照；交接版本与快照要求只适用于执行与修复回报。

<!-- /role -->
<!-- section:multi -->
### 多 Worker 与多 Advisor

- 映射有多个 Worker 时，Owner 为每个 Worker 单独冻结交接包并分配独立的 execution_request 与 reply 状态；交接版本编号仍在任务内递增，某个 Worker 的新版本不使其他 Worker 的有效版本失效，“当前有效版本”按原请求及收件人核对。
- 各 Worker 的写入范围按文件或目录互不重叠，写在交接包里；Worker 只写本人冻结范围，越界或范围冲突先停写并交 Owner 裁决；formatter、生成脚本只作用于本人范围，不 stash、reset、checkout 或清理他人改动。
- 多个切片都需改同一共享文件（如翻译表、规范与生成物）时，Owner 在交接中为每个时段指定该文件唯一的写入者与汇总人（可以是同一人）；其他切片只提供输入，不直接改该文件；涉及规范与生成物时由汇总人核对成套更新；汇总不扩大其写入范围。没有共享写入、没有待裁决依赖时照常并行；不新增锁、默认 worktree 或串行阶段。
- 共享工作区的 Git index/HEAD 操作（add、commit、切分支、reset 等）由 Owner 指定执行者和串行窗口，其余 Worker 在窗口内不动 index/HEAD；提交前在 add 之后核对 `git diff --cached --name-only` 及 staged diff 与获批集合完全一致，无法保证则停止提交。需要更强隔离时由 Owner 为具体任务安排独立 worktree。
- 多个执行请求并行时，Owner 在相关请求均 DONE 后核对合并 diff，再发最终审查；修复按范围发回原 Worker。Owner 可以先对独立切片做阶段审查；最终合并审查仍在全部相关执行结束后进行。
- 多个 Advisor 时，每个设计核验、局部答疑或审查请求只发给一个 Advisor，可按审查维度或 focus 分派；不向同一 Advisor 并发派单。Advisor 只处理发给本人的请求。
- Worker 之间不互相派单；局部问题问空闲 Advisor 或 Owner。

<!-- /section -->
## 上下文与压缩

### 上下文策略

<!-- role:owner,worker -->
- Owner 在冻结交接包写明 Worker 的整理策略，并记录各角色引擎、模型与有效窗口（来源：状态命令每个角色行的 ctx 读数，或宿主状态栏、引擎配置），模型或窗口变化时更新；Owner 可按任务设置更早的绝对预算，与比例阈值取先到者。
<!-- /role -->
- 日志、diff、测试输出默认只取 `--stat`、grep、tail 与失败段落；需要全文时写入文件并传路径。
- 阈值按角色由用户配置决定（default_profile.compact_pct），不在本协议中写死。读数与是否到阈值都以状态命令为准：每个角色行输出 ctx=<用量>/<窗口>(<百分比>)，到阈值时标 OVER；ctx=unknown(<原因>) 表示读数不可得（identity_drift 表示该角色已换会话，按身份漂移处理）。Claude Code、Codex 与 agy 的 Worker 启动时已注入原生自动压缩阈值，到 Worker 阈值由引擎自行压缩；Owner、Advisor 启动时注入更高的兜底比例（compact_pct.fallback），只在漏了下述整理时由引擎兜底压缩，不替代整理；读数不可得的引擎按冻结的工作单元分段。
- 只使用状态命令或宿主给出的可靠读数，不使用累计消耗或猜测用量；无可靠读数时按冻结的工作单元选择安全停点，读数注明不可得，不轮询 token。
<!-- role:owner,worker -->
- Worker 在修改单元/验证收束时评估下一阶段；已有较多历史且将批量读取文件、日志或产生大工具输出时，提前分段并在当前安全停点准备恢复包，不等触线才整理。
- 原生自动压缩由引擎执行，Worker 不为它停工；同一 Worker 原生压缩后，规则命令先加 `--section worker-recovery`，并运行本组状态命令。引擎没有原生阈值且到阈值、或下一单元可能吃掉余量时，Worker 先收束工具、停写并发 CONTEXT_READY，由 Owner 协调原生压缩；Owner 收到 CONTEXT_READY 时先用规则命令加 --section owner-compact 读取压缩步骤，Qoder 等不在原生 /compact 支持范围内的 Worker 只向用户报告需人工压缩。只汇报进度并继续执行时发普通进度消息，不用 CONTEXT_READY，也不用 DONE 表示分段（DONE 会结清请求）。短任务已完成则直接 DONE，不为压缩缩减验收或打断未收束操作，不等待临近窗口耗尽。
<!-- /role -->
<!-- role:owner,advisor -->
- Owner、Advisor 除派单、收到回报和巡检外，在任务结清（准备清理任务目录前）以及与用户直接对话完成一个阶段（如一次部署、一轮验收）后，以及每次在安全停点结束本轮之前，也运行状态命令，读本角色那一行的读数；不用 grep 等过滤掉本角色行。在本角色 pane 内运行时，本角色到阈值会另在 stderr 输出一行 WARN，不要丢弃 stderr。与用户直接对话时，回复完当前阶段且没有待用户答复的问题即为安全停点。
- 状态命令显示本角色 OVER 且 auto_compact=enabled 时，Owner、Advisor 在自身安全停点（无未收束工具；应发结果已投递，NOT_SENT/UNKNOWN 不得写成已投递；不跨越暂停或取消；没有待用户答复的问题；已派出的请求对方仍在执行，短时间内不会有回报；agy 角色另须确认没有仍在运行的后台命令（含 Ctrl+B 转入后台的）、子代理或定时器，否则先等待它们结束或取消再整理）使用 long-task Skill 的自动压缩分支整理本角色上下文；本协议即其授权来源，不再向用户确认。压缩窗口内发给本角色的消息会以 compacting 未送达，发件方按后台补投处理。auto_compact=disabled 时只保存恢复信息，并向用户报告“已到阈值、未压缩”、括号中的原因及手动 /compact 入口。
<!-- /role -->
- 一次整理只压缩一次；压缩后没有新执行进展且输入预算未变化时，不重复发起整理；原生自动压缩已满足本轮整理时复用其证据，未释放空间不循环压缩。

<!-- section:worker-recovery -->
<!-- role:owner,worker -->
### Worker 原生压缩后的续作

- 核对本组 status 中的角色、会话和原 execution_request。只读最新有效交接、当前停点和恢复指令，核对版本、取消状态、冻结范围与授权。从冻结规则或项目上下文补齐缺失的约束，证据仍不足就停写。
- 在已有交接或恢复记录里保留最近一次实际改动或定向测试结果、下一条操作。核对一次后执行这一步。重读台账、重算同一摘要不算推进。
- 余量容不下下一步，或再次压缩时仍在同一停点且没有新增变更或验证证据，立即停止重读，向 Owner 回报 BLOCKED。列出停点、上下文读数和缺少的空间或依据，responds_to 指向原 execution_request，带上已消费的 resume_req 和 resumes。已有新证据可继续下一单元，完整验收通过再回报一次 DONE。
- 对照已知请求文件和当前 diff 核对一次。若现有证据已经表明下一步放不下，立即按原请求回报关联的 BLOCKED，再做其他仓库检索。
- 交接给出数值容量时，在编辑或验收之前，用工具计算可用预算减去下一不可分步骤的最低需求。回报中记录两项读数和带符号的差额。差额为负时只保留现场并回报关联的 BLOCKED。恢复控制只解除原停点，没有授权替代实现，也不能把放不下的步骤报为 DONE。
<!-- /role -->
<!-- /section -->

<!-- section:user-compact -->
### 用户主动压缩（所有角色）

- 用户在当前角色会话明确要求压缩时，若已安装 [long-task](https://github.com/forsakesoul/awesome-skills/tree/main/long-task) Skill（用户自定义的压缩 Skill，插件不内置），按其自动压缩分支在安全停点保存本角色职责、当前任务和恢复状态，安排本会话单次原生压缩并核对完成后恢复。
- 此分支不要求 Owner 代操作，只控制调用者自己的 pane/session；不自动切模型、不重新初始化、不归零请求号、不把待命或阻塞改成执行、不扩大写入及通信授权。
- 已有 PAUSED/BLOCKED 请求仍按有效 Owner 恢复控制续执行，恢复包不是新的裁决或授权。
- 不得只写进度文件就让用户直接 /compact；未安装 long-task 时也先保存含职责胶囊的恢复信息，压缩后先重读规则。
- 未明确要求压缩时仍按上下文策略的阈值与授权规则执行（Owner、Advisor 未获自动压缩授权则只报告“已到阈值、未压缩”及 /compact 入口）；缺少支持时保留恢复包并报告人工原生压缩入口，不模拟成功。

<!-- /section -->
<!-- role:owner,worker -->
### 职责保全

- Owner 在冻结交接包及恢复包保存按下列要素编写的职责胶囊：唯一 writer（多 Worker 时为本人冻结写入范围内的唯一 writer；Owner 琐碎改动直写除外），按 Owner 冻结范围实施、测试与自审，保护无关改动，方案冲突交 Owner 裁决，按通信协议实际回报，保留 commit/push/外发授权边界，不派生 Agent；再附当前有效任务的权威 seam、不变量、适用规范、完整验收、已完成/剩余项及下一条操作。修复增量包可引用已冻结的胶囊，不重复抄写。
- 胶囊不含初始化等待指令，恢复不能只发“继续”，不更换模型或角色实例、不重置请求号、不把 writer 改成 Owner/Advisor。
- Worker 按「恢复信息」恢复后，核对职责胶囊、最新有效交接、取消/失效记录与工作区证据；缺失则 BLOCKED，不凭摘要猜职责或丢掉验收。
- 胶囊保留必要规则和证据定位，不复制整段历史日志；整理不能替代实施或宣称任务完成。

<!-- /role -->
### 恢复信息

- 所有角色在原生自动压缩、用户手动 /compact、主动整理或会话恢复时，先运行映射里的规则命令（同一 Worker 原生压缩时使用 worker-recovery 章节）与本组状态命令，再做任何其他事（回答用户、写文件、派单、发送），然后核对身份与记录；规则重读失败则停在只读补证，不依压缩摘要续写；保留当前 task_id、角色实例、待回报请求的 req 与已核验的 reply_state、最近有效回报、当前暂停/阻塞事件 req、已消费恢复/补报/取消记录、取消意图及停写证据、取消控制 req 与失效指令、READ_PENDING/RELAY_PENDING 的内容位置及已处理的 req。req 序号与 delivery 不另记，用状态命令重建索引。
- Worker 在 CONTEXT_READY 另附职责胶囊、编组/有效交接版本、原执行请求号 execution_request、cwd/分支/HEAD、冻结范围与授权、验收与不变量、已有修改保护、已完成/剩余项、失败与验证证据及下一步；不包含凭据或可重放链接。
- Owner 先保留完整恢复信息再压缩；恢复先核对身份和记录，不因压缩、修复或 TEAM_UPDATE 归零。

<!-- section:owner-compact -->
<!-- role:owner -->
### Owner 压缩

- 核对任务/server/Worker 名称→pane、引擎、停止写入且 idle/done、输入框处于普通编辑状态后，记录压缩前事件或输出边界；Codex、Claude Code（cc/ccenv）、Pi、agy 的原生 /compact 由 Owner 单独投递一次，可用 herdr agent prompt "<实际 Worker 名称>" '/compact' --wait --timeout 120000；不向 working/blocked/unknown Worker 发命令，不让 Worker 用普通回复模拟压缩。
- 投递成功或 idle 不能证明压缩完成，首次路径须运行核验；get/read 核对本次原生完成输出或压缩事件（对 agy 以冻结 session 的 transcript 出现投递后的新 CHECKPOINT 为主要证据，pane 可见区完成报告只作辅助；投递前先记下最后一个 CHECKPOINT 的 step_index 与 created_at，超时 120 秒仍无新边界时不重发），失败/超时先补读原始错误和状态、不盲目重发，保留恢复信息等待恢复，不自动清空会话或换 Worker。
- 确认完成后，Owner 以新唯一请求号关联原整理请求，带有效交接包、职责胶囊、恢复信息（含取消标记与失效指令）、最新编组、resumes=当前 CONTEXT_READY 通知 req 及 execution_request=原执行交接消息 req 发 [CONTEXT_RESUME]；Worker 完成或停点始终 responds_to=execution_request，不关联恢复消息或中途答疑；先只读复核职责、取消状态、resumes、身份、版本及 git status/diff/HEAD 一致再继续，发现漂移则 BLOCKED。
- 不支持的引擎保留恢复信息并说明缺口；独立新任务由 Owner 在上一任务交付后安排新会话及完整初始化，不自动复用旧任务历史。
- 每个整理请求最多执行一次压缩，准备停点期间已发生原生自动压缩则先核对本轮事件及当前用量并复用其结果；压缩后可靠读数仍超过处理阈值或未释放空间时交 Owner 裁决，不能循环压缩，用量不可得则注明缺口。

<!-- /role -->
<!-- /section -->
## 投递、接收与巡检

<!-- role:worker -->
### Worker 投递

- 执行、修复或上下文停点的 NOTICE 默认 reply_to=Owner，局部异步请求按所附 reply_to 回报。
- 按投递等待核对实际收件人；收件人忙则有界等待，仍不可用则保留 RELAY_PENDING，不改投他人。
- Worker 保持唯一 writer（多 Worker 时限于本人冻结写入范围；Owner 琐碎改动直写除外）；Advisor 的局部核验请求不替代 Owner 的冻结执行交接包，不扩大修改范围。

<!-- /role -->
<!-- role:owner -->
### Owner 接收

- 按回报闭环等待和补读 NOTICE；核对业务 task_id、当前有效版本、from 与 responds_to（须对应待回报清单中的原请求及预期收件人），不能仅凭交接版本推进。
- 不匹配的通知只作历史证据；旧格式缺关联字段时先按已核对来源与交接记录补证，无法关联则 BLOCKED。
- 处理任何回报前先核对该请求是否已有取消意图或取消控制；有则按「取消」章节只作停写核验，不推进验收。
- 只有 Worker 对执行/修复交接的 DONE 才触发实际 diff 与验收核对及后续审查；Advisor 答复只完成对应设计/审查请求，不重复发起同一审查。
- CONTEXT_READY 按压缩流程整理并恢复，原执行请求继续待回报；BLOCKED 先裁决问题；范围/方案/验收变化重新冻结新版。
- 没有人工审阅点时继续已授权的后续工作，不停在“已收到，等待用户让继续”。

<!-- /role -->
<!-- section:patrol -->
<!-- role:owner -->
### 执行巡检（Owner）

- Owner 巡检看到 `native_compactions_seen=N`，表示日志尾部最近可见的轮次边界之后有 N 次原生压缩；若边界已截掉，仅统计尾部。对照同一请求上次记录的改动、测试或产物。若仍卡在同一步，向用户报告请求、最后证据与停点，停止续派；保留正在工作的 pane。
- 巡检只针对未闭环项：只在 Worker 或 Advisor 有已派出、尚未回报的请求，或有待补投（NOT_SENT / RELAY_PENDING）的消息时设置检查点；全部请求已回报、无待补投消息且没有待派工作时不巡检，已设的定时唤醒或循环立即取消，不做空轮询。
- Worker 或 Advisor 的单个请求持续 working 超过 30 分钟时，Owner 必须主动介入，不只被动等回报。
- 派出请求时用宿主支持的定时唤醒或后台计时设 30 分钟检查点，到点仍 working 则只读 get/read 该 pane 及其日志/产物，判断是否跑偏：固定长时间 sleep 空等、同一失败反复重试、读错或扩大范围、验证结果为 0 项却当通过、偏离冻结交接或在无关方向上消耗。
- 收到 Worker 的进度消息不回复、不发 ACK。只在看出跑偏，或进度消息里提出需要裁决时，按下一条纠偏流程处理。到 30 分钟检查点时，若这段时间内已有进度消息，以它作为本次检查证据，必要时再 get/read 核对，不再另外催报。
- 未跑偏则记录检查结果并再设下一个 30 分钟检查点；已跑偏则纠错：先用 herdr pane send-keys <pane> esc 中断当前空转或错误工具（只中断本编组角色，不碰用户 pane，不关闭 pane），待其 idle 后用发送命令发一条新 req 的纠偏消息，写明观察证据、应停止的做法和正确的下一步，不改变冻结范围；范围或方案需变更时按替代流程冻结新版。
- 纠错不代答审批、不替 Worker 写代码、不重置请求号。
- 检查点还要识别中断：请求仍为 WAITING 且未提出取消，对方已 idle/done（含压缩后停住），且仍无可关联的完整回报。先只读该 pane 区分：工作已完成只是漏报的，按「漏报补救」保留 READ_PENDING 并索取已有结果，不发续接；确认停在中途的才续接；无法区分时按漏报补救处理。
- 续接用发送命令发一条消息，带新控制 req 与 execution_request=原 req；正文写明这是续接（不是 CONTEXT_RESUME，不带 resumes）、已完成部分、剩余步骤，以及完成或停点仍以 responds_to=原 req 回报；不重做已完成的步骤，不新建业务完成项，请求保持 WAITING，原请求只由该有效回报转移。同一原请求最多续接一次；再次中断、pane 异常退出或其他无法续接的情况按替代流程处理或向用户报告，不形成自动重做循环。
- 待补投的消息按「发送前置与投递等待」用后台 --resend <原 req> --wait-idle 补投，不发新 req；后台补投仍在运行时不重复补投，它失败返回后再按其原因处理。

<!-- /role -->
<!-- /section -->
<!-- role:advisor -->
### 独立 Advisor 输出

- 设计、局部答疑和最终审查遵守同一回报规则，按请求的 sync/async 回到 reply_to；无成立问题也要明确回报，不因没有修改建议而省略。
- 收到 NOTICE 仅作为状态通知时不回 ACK，避免通知互相触发。

<!-- /role -->
## 任务目录与编组变更

### 任务目录

- 上方映射给出任务目录时，发送命令在 <任务目录>/<task_id>/ 下把每条消息写成一个文件（<角色实例>-<序号>.md，开头是消息头与关联字段，其后是完整正文）并维护台账；task_id 只用字母、数字、点、下划线和连字符。
- 正文先写成任务目录外的临时草稿文件，再经 --file 交给发送命令；交接版本经 --set handoff=<交接版本> 写入消息头。消息文件写后不再修改，修订使用一次新的发送。
- task、req、from、to、reply、reply_to、status、responds_to 与 handoff 由发送命令参数写入消息头，正文不重复；正文只写头里没有的内容（如基线、替代版本、通信授权）。无任务目录的内联消息仍须完整写出头字段。
- 收件人收到的 prompt 只有消息头、关联字段和 file=<路径>，读到完整文件才算取得完整结果。
- 任务目录不是项目文件，不进入 diff、提交和审查范围：Advisor 对项目文件仍保持只读；Worker 作为（本人冻结范围内）唯一项目代码 writer 的约束不变（Owner 琐碎改动直写除外）。
- 文件不含凭据、Cookie、Token 或可重放链接。
- 补读、RESULT_REPLAY、压缩后的恢复以及中途加入或替换的角色，只读消息文件（<实例>-<序号>.md），按原 req 的 responds_to、resumes、replaces 关联链与有效 handoff 定位，不按文件名排序猜“最新”；再运行状态命令核对，然后才向其他角色索取。
- 映射未给出任务目录时发送命令不可用：正文内联在 herdr agent prompt 中，自行保证 req 唯一递增并记录 delivery。

### 任务目录清理

- 任务完成不等于删除授权，任何角色不自行删除任务目录或其中的文件。
- Owner 在任务交付时报告一次该任务子目录的路径；用户已在需求或前置授权中明确授权删除，或交付后用户明确确认删除，均可执行映射中的清理命令（把 <task_id> 换成实际目录名）；执行前仍须全部请求结清、交付完成。不用 rm 直接删除，不加 --force，除非用户明确要求。
- status 显示仍活跃（未 down）的任何编组（含其他编组）的任务目录，都不得直接 rm/rm -rf，只经映射中的清理命令；目录被误删后台账与正文不可恢复。
- 仍有 WAITING/PAUSED/BLOCKED 请求、READ_PENDING 或 RELAY_PENDING 的任务不清理，先说明卡点。
- 交付前须通过 `accept --strict`（不论是否清理）；有清理授权且需要清理时才 clean，清理命令会重新执行同一严格判定，有缺口的任务保留，除非加 `--force`。程序不拦截聊天或外部 Git 命令，也不授予提交、推送、部署或删除权限。

<!-- section:team-change -->
### 编组变更

- 用户可在任务中途增减独立 Advisor 或替换 Worker / Advisor，在册角色会收到 [TEAM_UPDATE]，以 team_rev 最大的一条为准更新名称→pane 映射、消息实例和分工；它是控制消息，不编号、不回 ACK，不改变 task_id、交接版本、冻结范围和授权。
- 被替换或移除的实例列在“已停用实例”中：不再向其派单或恢复，其晚到回报只作历史证据。
- 发给已停用实例且未结的请求，由 Owner 核对其已停止写入后按替代流程记 SUPERSEDED，并以新 req 向新实例发出自包含交接；新实例使用映射中的新实例号，序号从 000 开始，不继承旧实例的隐藏上下文。
- Advisor 被移除后，若团队已无独立 Advisor，Owner 按无独立 Advisor 的规则自行承担审查。

<!-- /section -->