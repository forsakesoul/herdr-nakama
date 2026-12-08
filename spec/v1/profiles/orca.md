# Orca 运行时档案

Orca 版 Nakama 的运行时档案（首版只支持 codex 与 claude，不宣告自动压缩）。依据 Orca 1.4.292 的实测；本档案不改变 Herdr 档案的任何字节。

## 身份

- 身份字段沿用 `{terminal_id, pane_id, kind, session}`，映射为：`pane_id` = Orca 终端 handle（`term_<uuid>`），`terminal_id` = 终端 `incarnationId`，`kind` = agent 种类，`session` = `orcaSessionId`（首轮之前为空串）。
- ref 为 `{terminal_handle, incarnation_id}`。handle 以 runtime 为作用域，Orca 重启后须重新核对。
- 调用者证据：读 `ORCA_TERMINAL_HANDLE`、`ORCA_PANE_KEY`、`ORCA_WORKTREE_ID`、`ORCA_RUNTIME_SOURCE_INCARNATION`，再用 `terminal show` 与 `status` 读回。全部满足才成立：show 成功，终端 connected 且 writable，非 orphaned，paneKey（`tabId:leafId`）与 worktree 一致，且环境里的 incarnation 等于当前 runtimeId。`ORCA_AGENT_HOOK_TOKEN` 等敏感变量从不读取、不记录。
- 已关闭的终端仍能被 `show` 读到且带 `orphaned`，所以先判关闭，再判孤儿。

## 锁键

```
lock_key_orca = sha256_hex(JCS({"incarnation_id": terminal_id, "runtime": "orca", "terminal_handle": pane_id}))
```

- 字段集固定为这三个，全部是非空字符串；**session 不参与**，所以首轮后补全 session 不会换键，GATE 的门内换键在 Orca 下不会触发。“尚未观测”无需编码。
- 只为这个固定对象编码：键已按 UTF-16 码元序排好；字符串按 JCS（RFC 8785）转义——只转义 `"`、`\` 与 U+0000–U+001F，其中 `\b \f \n \r \t` 用短形式，其余用小写 `\u00xx`，非 ASCII 原样输出 UTF-8；无空白。
- 输入为空串或不是有效 UTF-8 时是错误，调用方按“状态不可读”处理。
- 黄金值：`conformance/v1/orca/lock_key.json`。

## 存储

- 状态根为 Herdr 状态目录下的 `runtimes/orca/`（`teams/`、`locks/`、`archive/` 沿用同名子目录），Herdr 与 Orca 互不读取对方的状态。
- 任务目录根为 `<cwd>/.nakama-orca/<team_id>/`，其父目录写 `.gitignore`；同一 cwd 下两种运行时 team_id 相同也不会共用目录。
- Orca 编组固定为 schema 7、`runtime = "orca"`、`spec_version = "1"`，三者互为充要条件；schema 6 及以下出现 `runtime` 或 `spec_version` 字段视为损坏。Herdr 状态目录不读写 schema 7。
- `--team` 定位编组：`NAKAMA_RUNTIME=herdr|orca` 显式指定时只查该运行时；未设置时只在 Orca 存在则用 Orca，两边同名则拒绝并要求设置该变量。

## 运行时选择

先显式选择（`NAKAMA_RUNTIME`），再看注入上下文：两方上下文同时存在拒绝（dual_context）；只有一方存在时它必须通过读回核对，不通过则拒绝而不改用另一方；都不存在时只有一方可达才选它，两方可达或都不可达则拒绝。

## 其他

- 首版不宣告自动压缩：Orca 不通过 CLI 暴露引擎原生 session id 与 transcript 路径。
- 屏幕为纯文本，composer 判定见 `internal/runtime/orca`：codex 看输入行是否恰为占位文字，claude 看 draft 字段与输入行；仅空格与真空不可区分，首版接受。
