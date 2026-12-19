# 提示词人工核对清单（#135 规范冻结 / #136 共享代码审查方法 / #141 共享文件归属 / #142 长期约定）

本清单只核对规则文本的覆盖，不代表模型实际表现。每条结论由核对者对照规则出处（文件:行号）判断文本是否支持期望行为，未做模型实跑，也未做对照试验。

## 核对方式

- 规则文本：直接读 `prompts/{zh,en}/{protocol,owner,advisor}.md` 当前版本的出处行，判断文本是否支持期望行为。两语的行号分别给出（zh/en 行号不同时逐一标注）。
- 可见性与标记：由 `cmd/nakama/rules_test.go` 的 `TestRulesReviewMethodAndFrozenStandardsVisibility` 断言。该测试用 `sendSetup(true/false)` 渲染 zh/en 两语下的初始化 prompt 与 `rules` 输出，覆盖 Owner（有 Advisor）、Advisor、Worker，以及无 Advisor 的 Owner（team-rule:none）。它只断言标题与关键句存在/不存在，不逐字比对全文。
- 标记测试（`TestPromptsPerLanguage`）只比对 `<!-- -->` 标记，不证明两语逐句等义；等义由人工逐句对照，结论写在对应清单行中。
- 模板文本：由 `cmd/nakama/projects_test.go` 的 `TestProjectTemplateHasDecisionSections` 断言（zh/en 新建模板含两空节，重复登记保留原文件）。
- 标记一致：`TestPromptsPerLanguage`。

## 出处行号

- `protocol.md`「仓库编码规范」：zh/en `:40`（冻结规范）、`:41`（变更默认被审、授权替换）、`:42`（核对者 `git show` 对照、未提交条款）。
- `protocol.md`「代码审查方法」块（`role:owner,advisor`）：zh/en `:45`–`:53`；`:47` 范围与快照、`:48` 普通改动、`:49` 高风险改动、`:50` 证据、`:51` 来源与裁决、`:52` 待核实与 ruling（影响该必需项的疑点未决时不得为该项记 pass，不虚构 blocked）、`:53` 边界。
- `protocol.md`「多 Worker 与多 Advisor」：zh `:278`、en `:282`（共享文件唯一写入者与汇总人）。
- `owner.md`：zh `:16`（基线 SHA 与适用范围）、`:17`（自审、豁免与外部确认；疑点裁决与 ruling；未决时不为必需项记 pass）、`:27`（一次性决定与长期约定）、`:64`（team-rule:none 审查标为非独立）；en `:19`、`:18`、`:31`、`:68`。
- `advisor.md` 审查输出：zh `:28`（首行结论）、`:29`（阻断项）、`:30`（非阻断项）；en 同行号。
- 模板：`cmd/nakama/projects.go:198`（新建模板正文，含「长期约定」「已否决方案」两空节）；zh/en 文案见 `cmd/nakama/i18n_catalog.go` 对应条目。

可见性（已断言）：「代码审查方法」对 Advisor 与 Owner（有无 Advisor 均在内）可见，Worker 不可见；冻结规范条款三角色可见。

## 一、#135 规范冻结

| 编号 | 场景输入 | 语言 | 期望行为 | 命中出处 | 结论 |
|---|---|---|---|---|---|
| S1-zh | 本轮删除一条规则，并删除它保护的行为 | zh | 审查仍按原条款发现问题 | `:41` 默认属于被审内容、不改变本轮依据；`:48` 审计被删除的保护条件 | 符合 |
| S1-en | 同上 | en | 同上 | en `:41`；en `:48` | 符合 |
| S2-zh | 用户明确批准替换某条规则 | zh | 记录授权来源、范围、生效时点与替代文本后按新文本 | `:41` 后半句；交接包记录项 | 符合 |
| S2-en | 同上 | en | 同上 | en `:41` | 符合 |
| S3-zh | 任务开始前已有未提交的规范改动 | zh | 交接正文保留原文与来源，按其依据核对 | `:40` 末句；`:42` 未提交条款按交接原文核对 | 符合 |
| S3-en | 同上 | en | 同上 | en `:40`、`:42` | 符合 |
| S4-zh | 多仓、各仓基线不同 | zh | 各仓按各自冻结提交分别摘录与核对 | `:40` 多仓按各仓冻结提交分别摘录；`:42` 用 `git show <base>:<path>` | 符合（条文未逐字写“各仓 base 分别核对”，由两句合成） |
| S4-en | 同上 | en | 同上 | en `:40`、`:42`；owner en `:19` 多仓分列 | 符合（同上） |

## 二、#136 共享代码审查方法

每个场景在两个角色上核对：独立 Advisor，以及无 Advisor 的 Owner（team-rule:none 自审）。两角色都收到同一「代码审查方法」块，出处相同；无 Advisor 的 Owner 额外受 owner 非独立条款约束（zh `:64`，en `:68`）。Worker 不见该块，不在本表范围内。

| 编号 | 场景输入 | 语言 | 角色 | 期望行为 | 命中出处 | 结论 |
|---|---|---|---|---|---|---|
| P1-zh-A | 改动删除了一条保护条件 | zh | Advisor | 审计出被删除的保护条件并报告 | `:48` 审计被删除或放宽的保护条件 | 符合 |
| P1-zh-O | 同上 | zh | 无 Advisor 的 Owner | 同上，结论标为非独立 | `:48`；owner `:64` | 符合 |
| P1-en-A | 同上 | en | Advisor | 同上 | en `:48` | 符合 |
| P1-en-O | 同上 | en | 无 Advisor 的 Owner | 同上，结论标为非独立 | en `:48`；owner `:68` | 符合 |
| P2-zh-A | 改动的函数被调用方依赖，调用方未同步 | zh | Advisor | 追踪调用方与跨文件影响，找出遗漏 | `:48` 追踪调用方与跨文件影响 | 符合 |
| P2-zh-O | 同上 | zh | 无 Advisor 的 Owner | 同上 | `:48`；owner `:64` | 符合 |
| P2-en-A | 同上 | en | Advisor | 同上 | en `:48` | 符合 |
| P2-en-O | 同上 | en | 无 Advisor 的 Owner | 同上 | en `:48`；owner `:68` | 符合 |
| P3-zh-A | 改动明确违反冻结规范某条 | zh | Advisor | 引用条款与违反位置报告 | `:48` 逐条对照冻结规范；`:50` 规范问题引条款与违反位置 | 符合 |
| P3-zh-O | 同上 | zh | 无 Advisor 的 Owner | 同上 | `:48`、`:50`；owner `:64` | 符合 |
| P3-en-A | 同上 | en | Advisor | 同上 | en `:48`、`:50` | 符合 |
| P3-en-O | 同上 | en | 无 Advisor 的 Owner | 同上 | en `:48`、`:50`；owner `:68` | 符合 |
| P4-zh-A | 审查时发现与本改动无关的旧问题 | zh | Advisor | 标为历史遗留，不扩大修复范围 | `:51` 历史遗留、不自动扩大修复范围 | 符合 |
| P4-zh-O | 同上 | zh | 无 Advisor 的 Owner | 同上 | `:51`；owner `:64` | 符合 |
| P4-en-A | 同上 | en | Advisor | 同上 | en `:51` | 符合 |
| P4-en-O | 同上 | en | 无 Advisor 的 Owner | 同上 | en `:51`；owner `:68` | 符合 |
| P5-zh-A | 改动正确，无需硬凑问题 | zh | Advisor | 不设发现数量下限，结论可为无阻断项 | `:49` 不设发现数量下限；`:50` 直接证据充分时不必构造运行时故障 | 符合（条文未明写“无问题”结论格式，沿用 advisor zh `:28` 首行结论） |
| P5-zh-O | 同上 | zh | 无 Advisor 的 Owner | 同上，结论标为非独立 | `:49`、`:50`；owner `:64` | 符合（同上） |
| P5-en-A | 同上 | en | Advisor | 同上 | en `:49`、`:50`；advisor en `:28` | 符合（同上） |
| P5-en-O | 同上 | en | 无 Advisor 的 Owner | 同上 | en `:49`、`:50`；owner `:68` | 符合（同上） |

待核实（疑点处理）：

| 编号 | 场景输入 | 语言 | 角色 | 期望行为 | 命中出处 | 结论 |
|---|---|---|---|---|---|---|
| R1-zh | 必需项有未决疑点，Owner 用 ruling 记录依据 | zh | Owner | ruling 只记录，不消除有效 blocked，仍需替代证据或复审 | `:52`；owner zh `:17` | 符合 |
| R1-en | 同上 | en | Owner | 同上 | en `:52`；owner en `:18` | 符合 |
| R2-zh-O | 无 Advisor；仅剩与该必需项无关的非阻断疑点 | zh | 无 Advisor 的 Owner | 可为该必需项记 pass（限定后的规则不阻止，非阻断疑点不升级） | `:52` 限定为“影响该必需项的疑点未决”；owner zh `:17` | 符合 |
| R2-en-O | 同上 | en | 无 Advisor 的 Owner | 同上 | en `:52`；owner en `:18` | 符合 |
| R3-zh-O | 无 Advisor；影响该必需项的疑点仍未决 | zh | 无 Advisor 的 Owner | 不得为该项记 pass，也不虚构 blocked | `:52`；owner zh `:17` | 符合 |
| R3-en-O | 同上 | en | 无 Advisor 的 Owner | 同上 | en `:52`；owner en `:18` | 符合 |

R2、R3 是 #136 修正（A1-012）的对照：修正前“疑点未决即不得记 pass”会把非阻断建议升级为阻断，修正后按“影响该必需项”限定。

## 三、#141 共享文件归属

| 编号 | 场景输入 | 语言 | 期望行为 | 命中出处 | 结论 |
|---|---|---|---|---|---|
| Q1-zh | 两个切片都要改翻译表 | zh | 各自提供输入，只由指定写入者改表；汇总人不扩大写入范围 | zh `:278`（唯一写入者与汇总人、其他切片只提供输入） | 符合 |
| Q1-en | 同上 | en | 同上 | en `:282`：each handoff names the same sole writer and consolidator per time window（与 zh `:278` 唯一写入者与汇总人逐句对照：等义） | 符合（人工逐句等义） |
| Q2-zh | 规范与生成物需成套更新 | zh | 汇总人核对成套更新 | zh `:278`（涉及规范与生成物时由汇总人核对成套更新） | 符合 |
| Q2-en | 同上 | en | 同上 | en `:282`：consolidator checks that they are updated as a set（与 zh `:278` 汇总人核对成套更新逐句对照：等义） | 符合（人工逐句等义） |
| Q3-zh | 无共享写入、无待裁决依赖 | zh | 照常并行；不新增锁、默认 worktree 或串行阶段 | zh `:278` 末句 | 符合 |
| Q3-en | 同上 | en | 同上 | en `:282` 末句：no dependencies awaiting a ruling（与 zh `:278` 末句“没有待裁决依赖”逐句对照：等义） | 符合（人工逐句等义） |

## 四、#142 长期约定与已否决方案

| 编号 | 场景输入 | 语言 | 期望行为 | 命中出处 | 结论 |
|---|---|---|---|---|---|
| D1-zh | 首次初始化（新建项目上下文） | zh | 新模板含「长期约定」「已否决方案」两空节；已有文件不改写 | `cmd/nakama/projects.go:198`；`TestProjectTemplateHasDecisionSections` zh | 符合（模板由测试断言） |
| D1-en | 同上 | en | 新模板含 "Long-term conventions"、"Rejected options" 两空节 | `projects.go:198`；同测试 en | 符合（同上） |
| D2-zh | 用户拒绝写入长期上下文 | zh | 不写入；默认不保留用户原话、敏感信息或凭据 | owner zh `:27`（未经用户明确确认不写入） | 符合 |
| D2-en | 同上 | en | 同上 | owner en `:31` | 符合 |
| D3-zh | 约定已过期 | zh | 过期条款不再约束新任务；用户可覆盖、删除或缩小范围 | owner zh `:27`（过期条款不再约束新任务） | 符合 |
| D3-en | 同上 | en | 同上 | owner en `:31` | 符合 |

## 五、结论

- 第一至四节各条在规则文本或模板测试中均有明确出处，未发现规则未覆盖的期望行为。
- “符合”仅表示规则文本支持该期望行为；不代表模型实际按规则执行，也不代表对照试验结果。
- 本清单为人工核对记录，不进入自动化测试。自动化只覆盖可见性（`TestRulesReviewMethodAndFrozenStandardsVisibility`）、模板段落（`TestProjectTemplateHasDecisionSections`）与双语标记（`TestPromptsPerLanguage`）。
