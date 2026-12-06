# agy 引擎的 Owner / Advisor / Worker 自动压缩设计

状态：P0–P4 已实现并完成纯 agy 真机实测（2026-12-05）｜适用：nakama 当前 main、agy 1.5.25、Herdr 0.9.5、long-task `input_lock=1` + `agents`

## 1. 现状

agy 在能力表中只有两项打开（[engine.go](../../cmd/nakama/engine.go) `caps()`）：

| 能力 | agy 现状 | 后果 |
|---|---|---|
| `read` 读用量 | ❌ | `status` 恒为 `ctx=unknown(unsupported_engine)`，没有 `OVER`，Owner/Advisor 也拿不到自身读数 |
| `native` 原生阈值 | ✅ | Worker 注入 `AGY_CLI_AUTO_COMPACT_OVERRIDE=40%`，Owner/Advisor 注入兜底 `50%`；**均未实测触发** |
| `longTask` | ❌ | long-task `compact.py` 只认 `codex/claude/pi` |
| `idle` 空闲可靠 | ❌（未核实） | 后台补投、long-task 都不能用 |
| `ownerCompact` | ✅ | Owner 可投 `/compact`，但**无法核验完成**（没有压缩事件解析） |

结果：

- **Worker**：引擎在 40% 时自己压缩，但没有读数，Owner 看不到它涨到多少，也无法核验 `/compact` 是否成功。
- **Owner / Advisor**：`auto_compact=disabled(no_reading)`，只能等 50% 兜底；兜底本身没有恢复包，协议要求的“安全停点整理”对 agy 实际上不存在。

## 2. 目标与非目标

目标

1. agy 角色在 `status` 中有可信的 `ctx=` 读数和 `OVER` 判定，读数只来自冻结 session 对应的原生记录。
2. agy Worker：原生阈值经实测确认生效；Owner 发出的 `/compact` 可以用压缩事件核验。
3. agy Owner / Advisor：条件齐备时 `auto_compact=enabled`，由 long-task 在安全停点压缩并恢复，和 cc/codex 走同一条路径。
4. 任一前提不成立时明确降级（`disabled(<原因>)`），不猜读数、不模拟成功。

非目标

- 不改协议里的角色分工、授权来源和请求号规则。
- 不用 `agy conversations compact`：它只给**空闲的已保存会话**去重元数据、节省磁盘，不是上下文压缩。
- 不使用 agy 的 `/btw`、`/swarm` 或 agy 原生子代理来分担压缩。
- 不处理 `--effort`（agy 1.5.25 已经支持该参数，另开单处理）。

## 3. 事实与待证项

做设计依据的事实只取自以下来源：本机 agy 1.5.25 的 `agy --help`、`agy changelog`、二进制中的字符串，以及同一后端（Antigravity）写出的 `transcript.jsonl`。凡是来源没有直接证明的，都列为待证项，在 P0 实测确认。

| # | 事实 | 来源 | 状态 |
|---|---|---|---|
| F1 | `AGY_CLI_AUTO_COMPACT_OVERRIDE` 支持 token 数、`K/M`、`百分比%`，生效值显示在 `/context` 与 `/model` | changelog | 已知 |
| F2 | `/compact` 单独使用会做摘要并结束本轮，进行中显示 `Compacting conversation...`，完成后报告摘要了多少步、缩小了多少 | changelog | 已知 |
| F3 | 每个压缩边界有可见标记；`/context` 显示压缩后的大小（含摘要带入的内容） | changelog | 已知 |
| F4 | 会话日志为 `transcript.jsonl` / `transcript_full.jsonl`，每条 `PLANNER_RESPONSE` 都带 `model`、`input_tokens`、`cache_read_tokens` 和 `output_tokens`，其中 `input_tokens` 不含 cache 读取（同一会话后续步骤 cache 增长时，input 维持在几千） | 本机 Antigravity 会话样本 + P0 实测 | **已证（P0）**：agy CLI 格式完全一致；窗口 `1,048,576`（`1<<20`，`/context` 标 `1.0M`，40% 阈值 `419.4k`）；`used = input_tokens + cache_read_tokens + output_tokens` 与 `/context` / `statusLine` 偏差在 `-0.58%`～`-0.06%`（±2% 内） |
| F5 | 压缩在 step 层表现为 `CORTEX_STEP_TYPE_CHECKPOINT` | 二进制字符串 + P0 实测 | **已证（P0）**：transcript 中为 `{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":...,"created_at":...}`，自身带压缩前的 token 字段（解析器须忽略并调用 `compacted(c)`）；`/compact` 同时记为 `USER_INPUT`（`<USER_REQUEST>\n/compact\n</USER_REQUEST>`） |
| F6 | agy CLI 数据目录为 `~/.gemini/antigravity-cli` | 二进制字符串 + P0 实测 | **已证（P0，修正变量）**：实际路径为 `$HOME/.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript.jsonl`；`agy 1.5.25` **不存在 `AGY_CLI_HOME`**（实测 `AGY_CLI_HOME`/`ANTIGRAVITY_APP_DATA_DIR`/`ANTIGRAVITY_GEMINI_DIR`/`XDG_*` 均不覆盖 `brain/`，仅受 `$HOME` 控制） |
| F7 | 压缩时会**重写** transcript（changelog 修过“压缩重写期间追加后台消息导致 JSON 损坏”的问题） | changelog | 已知 → 影响边界去重，见 §4.1 |
| F8 | `statusLine` 命令的输入 JSON 里有 `context_window.{context_window_size,used_percentage,remaining_percentage}`，`--settings` 可传仅对本会话生效的设置 | 二进制字符串、`--help` + P0 实测 | **已证（P0）**：顶级 JSON 含 `session_id`/`conversation_id`/`model`/`context_window.{total_input_tokens,total_output_tokens,context_window_size,used_percentage,remaining_percentage,current_usage}`；注意 agy 1.5.25 的 `transcript_path` 漏了 `-cli`。主通道 transcript 已可用，不启用本备选 |
| F9 | 后台任务或子代理结束时 agy 会自行唤醒；`AGY_CLI_BACKGROUND_TASK_IDLE_NUDGE_SECONDS` 会在后台任务空闲时提醒 agent | changelog、二进制字符串 | 已知 → 影响空闲判定，见 §4.3 |
| F10 | agy 在 working 时收到的输入进入排队（UI 中有 queued messages） | changelog + P0 实测 | **已证（P0）**：working 时 `herdr agent prompt` 返回成功并入队，UI 在输入框**上边框上方**显示 `▸ <消息> (alt+m to send immediately)`，本轮结束后自动执行 |
| F11 | Herdr 对 agy 上报的 `agent_session.value` 就是 conversation id | P0 实测 | **已证（P0）**：首条 prompt 后上报 `agent_session={"agent":"agy","kind":"id","source":"herdr:antigravity_cli","value":"<uuid>"}`，与磁盘 `brain/<uuid>/` 一致 |
| F12 | Herdr 对 agy 的 `idle/working/done` 识别覆盖长工具、`Compacting...`、后台任务唤醒等情况 | P0 实测 | **已证（P0）**：§4.3.3 四个场景全部通过——12s shell 工具全程 `working`；`/compact` 期间 0.58s 进 `working` 直至完成；后台任务结束到 `working` 延迟 `0.142s`（≤1s）；working 时投递正常入队。样本存 `tests/fixtures/agy_*.{jsonl,ansi}` |

## 4. 设计

### 4.1 读数通道（解锁 `read`）

**主通道：解析冻结 session 的 transcript。**这条路径与 cc、codex、pi 一致，身份绑定、`identity_drift` 和 `after_compaction` 语义都能直接复用。

`context.go` 中 `sessionTranscript` 增加：

```go
case "agy":
    root, parse = filepath.Join(home, ".gemini", "antigravity-cli", "brain"), parseAgyCtx
    pattern = filepath.Join(root, s, ".system_generated", "logs", "transcript.jsonl")
```

- 路径已由 P0 实测确认（F6，仅 `$HOME` 控制，无 `AGY_CLI_HOME`）；session 只接受 conversation id 形态（UUID），其他一律 `bad_session`。
- `parseAgyCtx`：
  - `type=="PLANNER_RESPONSE"` 且 token 字段非零时：`used = input_tokens + cache_read_tokens + output_tokens`，`model` 取记录中的值（P0 已与 `/context` 及 `statusLine` 校准，偏差在 `-0.58%`～`-0.06%`，与 codex/pi“含该轮输出”口径一致）。
  - `type=="CHECKPOINT"`（F5）→ `compacted(c)`（忽略其自身压缩前 token 字段），压缩后没有新用量时报 `after_compaction`；用 `(step_index, created_at)` 去重统计本轮原生压缩次数。
  - 跳过 `status` 为 `ERROR`、`CANCELED` 或 `CANCELLED` 的步骤。
- 窗口：transcript 不记录窗口大小，P0 用 `/context` 和 `statusLine` 实测 `gemini-4-*` 窗口为 `1,048,576`（`1<<20`），写入 `ctxWindowByModel`（`claude-opus-5`/`claude-sonnet-5` 已在表中为 `1,000,000`）。agy 引擎**不支持** `[1M]` 后缀写法（后缀会原样传给 `agy --model`），`parseEngine` 对 agy 拒绝带后缀的模型名。
- F7：压缩会重写文件，所以不能用“文件偏移量”判断边界是否新出现，只能用 CHECKPOINT 记录自身的 `step_index + created_at` 作为身份。

**备选通道：statusLine 快照**（只在 P0 证明 transcript 不可用时启用）。启动时用 `--settings '{"statusLine":{"command":"<nakama> agy-statusline <inst>","stack_with_default":true}}'` 让 agy 把 JSON 交给 nakama，再由 nakama 原子写入 `<state>/ctx/<team>/<inst>.json`。它的缺点：

- 会覆盖用户自己配置的 statusLine（`--settings` 只对本会话生效，不会落盘，但本会话里用户的配置看不到了）。
- 快照只在渲染时刷新，`status` 需要判断快照新旧（例如超过 2 分钟算过期，报 `unknown(stale)`）。
- 快照不经过 session 绑定，必须在快照里记录 conversation id，并与冻结身份比对。

所以只作为备选，不两条通道同时启用。

### 4.2 Worker

Worker 继续用原生阈值，不走 long-task。

1. **实测阈值生效**（P2 已证）：在注入 `AGY_CLI_AUTO_COMPACT_OVERRIDE=40%` 的 `agy/gemini-4-hydrogen-low` Worker 上跑满上下文，实测确认：`/context` 显示 `Auto-compact at 419.4k tokens (overridden by AGY_CLI_AUTO_COMPACT_OVERRIDE=40%)`；跨过阈值后自动触发 `CHECKPOINT`（step 30，压缩前 507k）；压缩后下一条 `PLANNER_RESPONSE` 基线仅 `19.5k`（`1.9%`，`/context` 为 `26.2k` = `2.5%`）。
2. **阈值键**（P2 结论）：实测压缩后基线 1.9%–2.5%（远低于 5%），**不新增 `compact_pct.worker_agy`**，沿用 `compact_pct.worker`（40%）。
3. **Owner `/compact` 核验**：`ownerCompact` 保留。协议里“get/read 核对本次原生完成输出或压缩事件”对 agy 有两种具体证据，取任一即可：
   - transcript 出现投递之后才有的新 CHECKPOINT（主要证据）；
   - pane 可见区出现 F2 的完成报告（辅助证据，屏幕匹配易碎，只作补充）。

   投递前记下最后一个 CHECKPOINT 的身份；超时 120 秒仍没有新边界时按协议补读原始错误，不重发。
4. **`context_full` 豁免**：现有逻辑已按 `native_compact_pct` 豁免，不用改。读数打通后，未注入的旧 agy 实例会自动受 90% 保护。
5. **原生压缩后续作**：沿用 `worker-recovery` 章节。agy 的摘要会保留用户请求、制品和子代理快照（changelog），但协议依旧要求重读规则，不依赖摘要。

### 4.3 Owner / Advisor

目标路径与 cc/codex 相同：`status` 显示 `OVER` 加 `auto_compact=enabled` → 角色在安全停点调用 long-task → long-task 获取输入锁并建立压缩锁，投递 `/compact`，核验 CHECKPOINT 后投递 `[LONG_TASK_RESTORE]` → 释放锁。

```mermaid
sequenceDiagram
    participant R as Owner/Advisor (agy)
    participant N as nakama status
    participant L as long-task run
    participant H as Herdr
    R->>N: 安全停点运行状态命令
    N-->>R: ctx=…(OVER) auto_compact=enabled
    R->>L: compact.py start --capsule …（结束本轮）
    L->>H: agent get：idle/done，空输入框，无后台任务
    L->>L: 取输入锁，建压缩锁
    L->>H: agent prompt '/compact'
    L->>L: 等 transcript 出现新 CHECKPOINT 且 idle
    L->>H: agent prompt '[LONG_TASK_RESTORE …]'
    L->>L: 删除压缩锁
    Note over N: 窗口内的 send 以 compacting 未送达，由后台补投
```

#### 4.3.1 long-task 的 agy 适配（awesome-skills 仓）

`compact.py` 按引擎分支的 5 处都要加 agy：

| 位置 | agy 实现 | 依赖 |
|---|---|---|
| `agent()` 引擎白名单 | 加入 `agy` | — |
| `empty_composer` | 最后一个带边框的编辑器，提示符为 `>`（或 `Auto mode` 灰色占位符），上边框上方无 `▸ ...` 排队消息，下方无后台任务托盘（托盘会构成底部的另一个边框，自底向上扫描自然拒绝）且无弹层（如 `/context`） | P0 已采样 `agy_composer_*.ansi` |
| `transcript()` | 与 §4.1 使用同一路径规则 | F6、F11 |
| `messages()` | `USER_INPUT`：剥掉 `<USER_REQUEST>` 外壳后取用户文本；本地斜杠命令（`/compact`）若被记录则不算用户输入。最终回复：不带 `tool_calls` 的 `PLANNER_RESPONSE.content` | P0 采样 |
| `compaction()` | `type=="CHECKPOINT"`，用 `(step_index, created_at)` 作身份；`record_time` 读 `created_at` | F5、F7 |

**契约扩展**：把 `compact.py contract` 的输出改为 `{"input_lock":1,"agents":["claude","codex","pi","agy"]}`。nakama 的 `probeLongTask` 同时解析 `agents`，`autoCompactState` 改为“该引擎的 kind 在 agents 内”才启用，否则报 `long_task_no_engine`。这样旧版 long-task 不会让 nakama 误报 `enabled`。`input_lock` 的语义不变，两侧的固定样例测试同步更新。

#### 4.3.2 agy 特有的安全停点条件

F9 意味着 agy 在 idle 状态也可能自行开始新一轮。在 protocol 的 Owner/Advisor 安全停点条件中增加一条，只对 agy 生效：

> agy 角色：没有仍在运行的后台命令（含 `Ctrl+B` 转入后台的）、子代理或定时器；否则先等待它们结束或取消，再做整理。

long-task 一侧做双保险：`observe()` 要求连续 2 次观测到 idle（现有）；投递 `/compact` 前如果画面上有后台任务托盘或排队消息，按“输入框被占用”处理。

#### 4.3.3 `idle` 能力的判定标准

`caps().idle` 只有在 P0 的以下场景全部通过后才打开：

1. 长时间运行的 shell 工具执行期间，Herdr 持续报告 `working`；
2. `Compacting conversation...` 期间报告 `working`；
3. 后台任务结束、agy 被唤醒时，从 `idle` 变为 `working` 的延迟不超过 1 秒；
4. 经 `herdr agent prompt` 向 working 中的 agy 输入时，内容进入排队而不是丢失（F10）。

如果第 4 条是排队，则在 reference 里注明：两个发件人竞争时，agy 后到的消息会排在本轮之后，而不是被吞掉。这比 cc 更安全，但不改变 nakama 的投递规则。

如果 1–3 条中有任何一条不通过，就保持 `idle=false`，Owner/Advisor 仍为 `disabled(idle_unreliable)`，只依赖 §4.3.4 的兜底。

#### 4.3.4 兜底

`launchCompactPct("owner"/"advisor")` 的兜底注入保持不变。读数打通后，`status` 对 Owner/Advisor 显示 `OVER` 加 `WARN`。在 `auto_compact=disabled` 时，协议已有的“保存恢复信息并报告已到阈值、未压缩”分支就能对 agy 生效，不需要另写规则。

### 4.4 rebind

`rebind` 会把 `native_compact_pct` 清零（重启后的进程不一定带原来的环境变量），这条规则不变。agy 的 session 在首条 prompt 之后才出现，rebind 后读数先报 `no_session`，确认 session 后恢复，与 codex 一致。

## 5. 分阶段落地

| 阶段 | 内容 | 能力表变化 | 退出条件 |
|---|---|---|---|
| **P0 实测** | 在真实 Herdr 0.9.5 + agy 1.5.25 上逐项确认 F4–F6、F8、F10–F12；脱敏后存为 `tests/fixtures/agy_transcript*.jsonl` 和 `agy_composer*.ansi` | — | 待证项全部有结论；不成立的项改走降级路径并在本文更新 |
| **P1 读数** | `sessionTranscript`/`parseAgyCtx`、窗口表、拒绝 agy 的 `[NM]` 后缀 | `read: true` | 单测覆盖：正常读数、CHECKPOINT 后为 `after_compaction`、`transcript_0/2`、`identity_drift`；真机上 `status` 与 `/context` 偏差在 ±2% 以内 |
| **P2 Worker** | 原生阈值实测；视情况新增 `worker_agy`；Owner `/compact` 核验协议改为写明 CHECKPOINT 证据 | 原生阈值标为“实测触发” | 真机：Worker 自动压缩一次，Owner `/compact` 一次，二者都能核验到新 CHECKPOINT，`worker-recovery` 续作成功 |
| **P3 空闲** | §4.3.3 的四个场景 | `idle: true` | 四个场景全部通过；后台补投（`--resend --wait-idle`）对 agy 跑通 |
| **P4 Owner/Advisor** | long-task agy 适配与契约 `agents`；nakama 按 `agents` 判定；protocol 增加 §4.3.2（三种语言） | `longTask: true` | 真机：agy Owner 在 OVER 时自动压缩并恢复，窗口内的 `send` 显示 `compacting` 后由补投送达；旧版 long-task 显示 `long_task_no_engine` |

每个阶段单独提交，同步更新 3 份 reference 的能力表和“已知限制”。P1 可以独立发布：只有读数、没有自动压缩，也已经让 Owner 能看见 agy Worker 的水位。

## 6. 测试清单

单测（假 herdr harness）

- `parseAgyCtx`：用量求和、跳过 ERROR/CANCELED 步骤、CHECKPOINT 边界、压缩重写后同一 CHECKPOINT 不重复计数。
- `autoCompactState`：把 `agy/m` 的期望从 `no_reading` 依次改为 `idle_unreliable` → `long_task_no_engine` → `enabled`（[compactgate_test.go](../../cmd/nakama/compactgate_test.go) 中的表驱动用例）。
- `probeLongTask`：没有 `agents` 字段时按旧版处理，只对 `claude/codex/pi` 启用。
- `thresholdKey("worker","agy/…")`：返回 `worker`（40%），不读取 `worker_agy`。
- `parseEngine("agy/m[1M]")` 拒绝。

真机（`tests/live-recovery` 增加 agy 档）

- 复用 README 中 `agy/gemini-4-hydrogen-low` 的 gain/tight 场景，并加一项：Owner 为 agy 的整组 up → 派单 → Worker 自动压缩 → Owner 自动压缩 → down。

## 7. 风险

| 风险 | 影响 | 缓解 |
|---|---|---|
| agy 升级后 transcript 格式或路径改变 | 读数变为 `unknown(no_usage/transcript_0)` | 只会降级，不会误判；`status` 中看得到原因，补测后更新解析 |
| 压缩重写 transcript 的过程中读到半截文件 | 单次 `unreadable` 或读数偏低 | `scanCtx` 已跳过坏行；long-task 需连续 2 次观测一致才认定 |
| agy 自行唤醒与 long-task 投递撞车 | `/compact` 进入排队或在 working 中提交 | §4.3.2 停点条件、连续 idle、输入框与托盘检测；失败时保留锁和恢复包（现有行为） |
| 读数口径与 agy 内部触发口径不一致 | `OVER` 早于或晚于原生压缩 | P1 用 `/context` 校准；兜底比例始终高于 owner/advisor 阈值（config 已校验） |
| Herdr 识别不到 agy 的某些对话框 | 输入被对话框吞掉 | 沿用 `init` 的页脚匹配；P0 记录 agy 的对话框样式 |

## 8. 涉及文件

nakama：`cmd/nakama/{context.go,engine.go,compactgate.go,config.go,i18n_catalog.go}` 及对应测试、`tests/fixtures/`、`docs/reference{,.zh-CN,.ja}.md`、`prompts/{zh,en,ja}/protocol.md`。

long-task（awesome-skills）：`long-task/scripts/compact.py` 及其固定样例测试、SKILL.md 的引擎列表。
