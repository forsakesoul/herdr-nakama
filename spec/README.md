# Nakama 协议规范

本目录定义 Owner / Worker / Advisor 协作协议，与具体运行时（Herdr、Orca、Rex）无关。`cmd/nakama` 是参考实现，也是 Herdr 版产品。

- `v1/`：协议 v1 的规范文本，其中 `profiles/` 存放各运行时的档案。
- `conformance/v1/`：一致性 fixture。规范与 fixture 冲突时以 fixture 为准，同时修正文本。

## 版本

- `spec_version` 与插件版本相互独立，**不写入** Herdr 编组状态。当前基线：本目录即 v1，发布物（`herdr-plugin.toml`、`tools/package_release.sh` 的打包清单）尚未声明 `spec_version`。后续要求：P3 之前，各产品的发布物 MUST 声明自己实现的 `spec_version`，并可在发布包内核验。
- 破坏性变更升主版本，例如改变既有字节、放宽或收紧 MUST。新增可选字段或新增运行时档案升次版本。
- Herdr 档案冻结现有的持久化字节（编组状态、台账、身份字段、锁键 D0、规则快照），不迁移。

## 条文与责任方

条文编号形如 `MSG-4`，并带一个责任方标签：

| 标签 | 含义 | 如何验证 |
|---|---|---|
| `[role:owner]` `[role:worker]` `[role:advisor]` `[role:*]` | 角色（agent）的义务 | 由中英双语 prompts 呈现（`prompts/{zh,en}`） |
| `[impl]` | 编组实现（Nakama 二进制） | 行为测试、fixture |
| `[runtime]` | 运行时档案 | 档案 fixture、实机验收 |
| `[client:compact]` | 压缩控制器（`awesome-skills/long-task/scripts/compact.py`） | 共享 fixture |

MUST、MUST NOT、SHOULD、MAY 按 RFC 2119 理解。

## 范围

规范只约束跨进程交换的字节与可观察行为：台账、任务目录、压缩锁与窗口、身份比对、角色义务。编组状态 JSON 只有 Nakama 一个写者，属于实现私有格式；规范只定义它的语义（见 `v1/02-team.md`）。引擎启动参数、UI 入口、配置格式、i18n 不在规范范围内。

## 文件

| 文件 | 内容 |
|---|---|
| `v1/01-roles.md` | 角色义务 |
| `v1/02-team.md` | 编组语义 |
| `v1/03-identity.md` | 身份：绑定、单向补全、比对 |
| `v1/04-messaging.md` | 消息、台账、投递、同步回报 |
| `v1/05-compaction-gate.md` | 压缩窗口与输入锁 |
| `v1/06-runtime-contract.md` | 运行时按操作的能力契约 |
| `v1/07-rebind.md` | 重启后的重绑 |
| `v1/08-acceptance.md` | 验收快照、验收索引与证据块、有效性判定（`nakama accept`） |
| `v1/profiles/herdr.md` | Herdr 档案 |
| `v1/profiles/orca.md` | Orca 档案 |
| `v1/profiles/rex.md` | Rex 档案 |
| `conformance/v1/common/` | 与运行时无关的 fixture：req 语法与上限、消息头、身份补全、台账状态视图与崩溃后补投、重绑判定与分步重放、验收块解析与判定反例 |
| `conformance/v1/herdr/` | Herdr 档案 fixture：锁键 D0、输入框判定、门内换键场景、sync 等待与回读 |
| `conformance/v1/orca/` | Orca 档案 fixture：锁键 |
| `conformance/v1/rex/` | Rex 档案 fixture：VT 读屏规范化与输入框判定、按打开文件解析会话 |
| `conformance/v1/MANIFEST.sha256` | 全部 fixture 的摘要，供外部副本核对 |
