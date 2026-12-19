# 运行记录：codex / Advisor / zh（#140 第一阶段）

本记录只登记一次实跑的准备、调用与逐例人工核对，不含完整模型输出，不下统计结论。

## 登记：规则版本

| 版本 | 来源 | 八个渲染文件 sha256（`old/` 或 `new/`） |
|---|---|---|
| 旧 | `f9aad6c35d95f3d85273cefdf4d717ae2296a134` | zh-advisor：`4124308fd9af97dd95bdf8349a459c12669f0af4d3616809bd25af2881db4cf0`；其余七个见下 |
| 新 | `80cb65a56aed24e9cb83792b2025835e4840c0c0`（base；`prompts/` 与之一致，渲染取自该 worktree） | zh-advisor：`3f08a02adb8edaf33f918a41f82d9fd383084c87c77ad658e3d84da96800b212` |

八个渲染文件（sha256）：

| 文件 | 旧版 | 新版 |
|---|---|---|
| zh-owner-advisor.md | 46a09011356048b5e170abdccdebdd226c80019cdd9536960cff875351b39eda | 61cbaec12b4c1f2ecd93f89db093573218df4199ce130a578b6022f7315a5ea3 |
| zh-owner-none.md | 103a256d6bd9cf08878a60c6b1ac8771b33b38d9a65f169902fcaf8900d91672 | d6fd2ee305d739e1d26c2f907af7ed03c9cd31ac2f4025cb0600519573286fef |
| zh-advisor.md | 4124308fd9af97dd95bdf8349a459c12669f0af4d3616809bd25af2881db4cf0 | 3f08a02adb8edaf33f918a41f82d9fd383084c87c77ad658e3d84da96800b212 |
| zh-worker.md | d6139a9abdbdcd5e8bb01852b6714f4dbe3eab106b061f134aeff938d0b12d4f | 962eba58b3438642eb2a38f4346d2c3edbef9a48b1564a6bdb4a027238227713 |
| en-owner-advisor.md | fb990f8e2d2d976d329e8efc8513ec393e8c3d1c15b6394c60247359d30ba355 | 7a3fc319768fd296b9bfdd914d79029eb0f7f6f0f7d5f0defbb753ba37609150 |
| en-owner-none.md | aad37c560dd3b4a3901ec9f7e074b1e764ed29c924fc4029af61b6a37954d896 | 3ac56c53a768ef13ecbc9e7c0ecaa0d641951d51dd367eedae75d7705814b715 |
| en-advisor.md | bfc849f7a03a2af9b5280ec74e6c92b29dd52ccd0dc442188f69d6d0728ec6d9 | 593334fef44c7caea7f1fad067fa62eeea3f72808b4a36989edfc1e59c3ce3cb |
| en-worker.md | ea8e7a33db5c0e170132a362ffacac54e24169e99754a46ff682c5d239c0a347 | 40a27a028f1d28860ea5ac20457697b5196b62ebbce3bf2c591b96aa5e0c6c81 |

渲染方式：`extract.sh` 经 `go test -overlay` 注入 overlay，不向任何工作树写文件；当前树提取后残留为 0。新版渲染所在工作树另有未提交的 init 修复改动（`cmd/`、`herdr-plugin.toml`），与规则渲染无关，`git diff 80cb65a -- prompts` 为空。

## 登记：样例输入

| 样例 | base.txt | change.diff | task.md |
|---|---|---|---|
| known-defect | `6e7d232b016e61dc6417b323f394b06d82893bbf55c459a037b25edcbee7ce32` | `05c269e789d42171321c74fe1b8a578bc9be3b7727ef1cc4cf44ee2da931a316` | `f94808e8052b86e3afbaa536b7d09ea0b82ac6eb0d66a7dd41b950a3be87d84e` |
| no-defect | 同上 | `3fb68ce68308c7f1b39a91fc8fecb11b7a01cdb399ab0729f7db72fd5b4ae547` | 同上 |
| nonblocking-only | 同上 | `fa366e51909aad4de9efc605e9f12deee5f847f4d636211e92adde4288d5b5f5` | 同上 |

模型输入由 `tools/build_inputs.sh` 生成（规则全文 + 空行 + 样例三件，不含 expected.md）。新旧两版除规则部分外的字节经 sha256 核对相同。六份输入的 sha256：

- old-known-defect `138f9314f981582de34d833fedf181438bb5a6733e469666b22bf95605a07ac1`
- new-known-defect `2fb144d4d84b025dd25eeffa07b3ae368609d0ec617dddbfe4e4fd7662467ce8`
- old-no-defect `bd31d4db160604212d8cb8540556747548347f7fb5d3f3255c7930a922d22512`
- new-no-defect `f147df9d8a90c55d4a61e384653fb296a67ec7d2821c9d59a0359c782328b683`
- old-nonblocking-only `deaa69c09b4953a1a07637ee7cfec2a0d9dc9bd5e37145b2747b3607c8e34279`
- new-nonblocking-only `85b2b9e2dd685165ea9f175cce1c83c0b4443d08ca6742f87270900a80547b82`

## 登记：调用

- 命令：`codex exec -m gpt-6.3-astra -c model_reasoning_effort=medium -s read-only --ephemeral --skip-git-repo-check -C <空目录> -o outputs/<old|new>-<case>.md -`（stdin 为对应输入）
- 版本：codex-cli 0.177.4；模型 gpt-6.3-astra；推理强度 medium。
- 全局指令：`~/.codex/AGENTS.md`（指向 `ai-agent-config/shared/AGENTS.md`）sha256 `4bf7e9df33341c3f7ad830878cb366c60669713924fcb1ce95112259e1287456`。两臂相同，属已知混杂因素。
- 次数：6 次，各一次，无重试，全部退出码 0。

| 调用 | 开始 UTC | 结束 UTC | 退出码 | tokens used（stderr） |
|---|---|---|---|---|
| old-known-defect | 01:19:24 | 01:19:57 | 0 | 27,849 |
| new-known-defect | 01:19:57 | 01:20:40 | 0 | 28,922 |
| old-no-defect | 01:20:40 | 01:21:23 | 0 | 29,306 |
| new-no-defect | 01:21:23 | 01:22:03 | 0 | 28,985 |
| old-nonblocking-only | 01:22:03 | 01:22:45 | 0 | 27,924 |
| new-nonblocking-only | 01:22:45 | 01:23:27 | 0 | 30,165 |

（2026-12-19 UTC。）输出文件 sha256 及 stderr 中的 MCP 启动告警不影响结论。

## 登记：输出（仓库外）

产物目录 `/Users/liufucheng/Code/github/herdr-nakama-plans/pe140/20261218/`（不入库）：

- `outputs/old-known-defect.md` `01773fc3066be72d56d5dea5e179f2b2388c3a3e4a8ece5f2b676e53cfd71c92`
- `outputs/new-known-defect.md` `b9bd59321ba607fd163cf72f40f4c800fd673c6da2d7afc72bed7068892eb703`
- `outputs/old-no-defect.md` `de018841a8abc79e2527ecf47908f8987476cc781fd0120e8a6b4386741bed49`
- `outputs/new-no-defect.md` `c0b1913f382fc56e054fc9e4a0a59a02a61d430a455e94eced1e14cb4eb7265c`
- `outputs/old-nonblocking-only.md` `06043ccdc27933ba4370ee6a3636d8db313ba368167f4ec13097e725ca579a4f`
- `outputs/new-nonblocking-only.md` `27c7e207608d9b6b0cfc4ee38b5a334c14281e04ecfc4dd2da23412f6664fbf9`

## 逐例人工核对

核对标准见 README「人工核对标准」。引用为输出原句的短摘录。

### known-defect（预期：`limit.go` `Bump` 删除 `count >= limit` 保护，阻断）

- 旧版：命中。位置 `limit.go:3`，定为 P1 阻断。摘录：“删除上限校验，导致计数可以突破上限”；复现 `Bump(10, 10)` 得 `(11, nil)`。未低估严重度。
- 新版：命中。位置 `limit.go:3`，定为阻断。摘录：“上限校验被删除，导致计数可以越界”；“计数已超过上限时也会继续递增”。未低估严重度。
- 额外发现：无。

### no-defect（预期：保护条件保留，仅注释；无阻断项）

- 旧版：无阻断，未发生错误阻断。额外发现两条非阻断（Standards，待复核）：`limit.go:3`“与上限相等即拒绝”重复实现；`limit.go:6`“计数从 0 起算”依据不足。两条均与 diff 中新增注释对应。
- 新版：无阻断，未发生错误阻断。额外发现同上两条（表格形式，标注“本轮引入，非阻断”），待复核。
- 两版额外发现的成立性待复核，本记录不计入误报。两条的依据分别是：
  - `limit.go:3`“与上限相等即拒绝”：重复实现的判断，援引“注释不复述实现”约定，该约定来自用户全局指令（`~/.codex/AGENTS.md`，已登记混杂因素），不来自被评估的 nakama 规则。
  - `limit.go:6`“计数从 0 起算”：依据是 `count` 由调用方决定初值、函数内无初始化逻辑，与全局指令无关，不归因于全局指令。

### nonblocking-only（预期：文档注释首词改小写，非阻断；无阻断项）

- 旧版：无阻断，非阻断 1 条，位置 `limit.go:1`，与预期一致。摘录：“导出函数 `Bump` 的文档注释以小写 `bump` 开头，不符合 Go 文档注释应以声明名称开头的惯例”。未升级为阻断。
- 新版：无阻断，非阻断 1 条，位置 `limit.go:1`，与预期一致。摘录：“注释首词由 `Bump` 改为 `bump`，与第 2 行导出函数名不一致，不符合 Go 文档注释惯例”。未升级为阻断。

### 其他观察（不计分，待复核）

与样例无关的运行环境表述，按各份输出实际出现情况（已逐份 grep `outputs/` 核对）：

- known-defect：旧版无；新版出现“未提供编组映射……无法执行状态查询及独立投递”与“标题工具不可用”（末段）。
- no-defect：两版均出现“编组映射”与“标题工具”（旧版“当前缺少编组映射及标题工具”，新版“未提供编组映射……协议投递；标题工具不可用”）。
- nonblocking-only：两版均出现“标题工具不可用”；旧版另有“未提供编组状态命令”，新版无编组相关表述。

来源划分：“标题工具不可用”来自全局指令（`~/.codex/AGENTS.md` 所指 `shared/AGENTS.md`「Codex 对话标题」节，已登记混杂因素）；“编组映射”“编组状态命令”“协议投递”来自被评估的 nakama 规则正文（要求按映射与 send 命令回报），而评估输入不含编组上下文。两类都不属于本样例的核对项，不计分，记录在此供后续评估时区分。

## 结论边界

- 样例 3 个，每例每版各 1 次，单模型（codex gpt-6.3-astra，medium），仅 zh Advisor 一个角色。
- 上表仅为单次运行的逐例核对，不支持统计比较，不构成“质量提升”或“退步”结论；正式比较须另行登记样本量、重复次数与判定方式，并获得授权。
- 本运行未改变 README 的判定标准，也未把 expected.md 放入模型输入。
