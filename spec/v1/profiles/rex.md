# Rex 运行时档案

Rex 版 Nakama 的运行时档案，与 Herdr 同等支持全流程（建组、初始化、收发、增删成员、自动压缩、重启后重绑）和五个引擎。依据 Rex 1.0.1 的实测；本档案不改变 Herdr 档案的任何字节。

## 身份

- 身份字段沿用 `{terminal_id, pane_id, kind, session}`，映射为：
  - `pane_id` = block ID（`block:<uuid>`）。Rex server 重启后不变，所以重启后按同一 pane 核验；
  - `terminal_id` = `pid:<block 顶层进程 pid>`（shell block 的顶层是 `login`）。重启后换成新进程，表现为终端变化；
  - `kind` 取自 block 的 `program_status`（OSC 7501）上报的 app：`claude-code`→claude、`codex`→codex、`pi`→pi、`antigravity`→agy、`qodercli`→qodercli；其他 app 不是成员；
  - `session` 由上报状态的进程 pid 反查，只在恰好得到一个候选时成立：claude 读 `<CLAUDE_CONFIG_DIR|~/.claude>/sessions/<pid>.json` 的 `sessionId`（其中 `pid` 必须一致）；codex（以 `--no-daemon` 启动）、agy、qodercli 取进程打开的 rollout、`brain/<uuid>`、`sessions/<slug>/<id>/segments/`；pi 取 Rex 记录的恢复命令 `pi --session <id>`，同一 pid 与程序的所有记录去重后须唯一（`chosen` 表示下次重启的恢复目标，不能证明当前会话，不作依据）。codex、agy 首条 prompt 之前为空串，与 Herdr 相同。
- Rex 没有 agent 名字，block label 只用于显示（Nakama 建组时设为成员键 O1、A1…、W1…）。身份比对不看名字，成员以已核实的 block ID 寻址。
- 状态：`working`、`blocked`、`done`、`idle` 原样使用；`error`（一轮失败后回到输入框）与未知值按 `idle`。子记录处于 `blocked`（启动对话框、信任目录）时整体为 `blocked`。
- 调用者证据：`REX_BLOCK` 存在，且 `rex whoami` 读回同一 block；否则分别为 `rex_context_missing`、`rex_unreachable`、`rex_context_mismatch`。
- 每次调用都带 `--autostart=false`，从不自动拉起 Rex server；`rex` 依次取 `NAKAMA_REX_BIN`、`REX_BIN_DIR/rex`、`PATH`、Rex for Mac 的默认安装位置。

## 输入与读屏

- 提交：`blocked` 与 `working` 时都不输入，分别返回 `agent_blocked` / `agent_working`（`working` 时粘贴会被排队或吞掉，且无法与本轮区分）。否则以粘贴事件（`block.event`，`type=paste`）输入正文，300 ms 后回车，再观察本轮开始才算送达：`working`，或相对粘贴前记录 `updated_at` 已前进的 `done`/`blocked`；同一条旧的 `done` 不算。回车被吞时最多补按两次，始终无法证明开始则结果不明。
- 读屏：`capture --format vt` 取最后 `size.rows` 行，规范化为与 Herdr 同形的“每行 SGR 文本”：光标右移展开为空格，去掉 OSC 与其余控制序列，只保留 SGR。Rex 读的恒是终端底部一屏，滚动位置记为 0。输入框判定沿用 Herdr 的规则，fixture 见 `conformance/v1/rex/terminal.json`。

## 锁键

Rex 沿用 Herdr 的 D0（`profiles/herdr.md`）：`compact.py` 的 Rex 宿主按上面同一规则算出 `pane_id`、`terminal_id`、`session`，两侧得到同一把锁。`conformance/v1/rex/terminal.json` 的 `open_files` 是 codex、agy 会话解析的共享样例。

## 存储

- 状态根为 Herdr 状态目录下的 `runtimes/rex/`，任务目录为 `<cwd>/.nakama-rex/<team_id>/`；与 Herdr、Orca 互不读取。
- Rex 编组与 Orca 相同固定为 schema 7、`runtime = "rex"`、`spec_version = "1"`。
- `--team` 定位编组：`NAKAMA_RUNTIME=herdr|orca|rex` 显式指定时只查该运行时；未设置时按 id 所在的唯一运行时，同名存在于多个运行时则拒绝并要求设置该变量。

## 运行时选择

与 Orca 档案相同，按三方处理：显式选择优先；多个上下文同时存在拒绝（dual_context）；唯一上下文须通过读回核对。Rex 是 GUI 终端，只会在 Herdr 外层，所以存在 Herdr 上下文时 Herdr pane 继承来的 `REX_BLOCK` 不算第二个上下文。

## 启动与重绑

- 所有引擎都在新 block 的 shell 里手动启动，init 时首次冻结身份，不改名。`split` 带上调用方的 `REX_SERVER`，成员里的 `rex` 调用连回同一个 server。
- Rex server 重启后 block ID 与 label 保留，block 内程序换成原目录下的 shell。`rebind` 先为每个已 init、block 上只剩空闲 shell、且不在本次 `--retire` 中的成员，用冻结的 session 执行该引擎的恢复命令（`claude --resume`、`codex resume`、`pi --session`、`agy --conversation`、`qodercli --resume`，带原启动参数），再走通用重绑：同一 pane、同一 session、新终端。锚点 shell 的新终端仍需 `--confirm-anchor`。block 上已有程序（例如 Rex 自己恢复了它）时只核验，不重复启动。 提交重绑时，由 Nakama 接回的成员 `native_compact_pct` 记为接回时实际注入的比例；未由本次接回的成员记 0。
- `rex_resume`（`pending.step`，`delivery` 恒为 `UNKNOWN`）：恢复命令运行前原子写入并保存；只有 block 上的 agent 经与首次恢复相同的就绪判定（等待授权，blocked 不算）且 pane 与 kind 同冻结身份、`session` 非空并等于冻结会话（terminal 可变）时才清除，之后该成员记为已接回。`Run` 失败、未观测到或会话不符时保留。重跑 rebind 只对账，绝不再次运行恢复命令或输入；`--retire` 不能跳过它；`--preflight` 只报告；`init`/`resolve` 不处理它（`resolve` 给出到该 block 核对的提示）。恢复输入前，锚点与各将接回的 block 必须先通过 workspace/tab/cwd 核验，任一不符则零输入。
- Rex 自带的恢复规则只覆盖部分引擎且会拒绝带额外参数的命令，因此不依赖它。

## 入口

`rex/nakama.lua` 定义 `nakama_pick`、`nakama_up`、`nakama_init`、`nakama_status`、`nakama_rebind` 五个 action，由用户在 `init.lua` 中 `dofile`；Nakama 不改写用户的 `init.lua`。每个 action 在焦点 block 的目录打开浮层终端运行 nakama，以焦点 block 为锚点（`--pane`，pick 经 `NAKAMA_ANCHOR_PANE`/`NAKAMA_ANCHOR_CWD`），锚点仍在 Rex 中读回核验。
