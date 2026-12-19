# 提示词评估（#140 第一阶段：可复现准备）

## 目标与边界

- 以 #136「共享代码审查方法」为首个评估对象，比较改动前后的审查提示词在固定样例上的表现（发现、漏报、错误阻断）。
- 第一阶段只做可复现准备：固定样例、版本、渲染方式与人工核对标准。**不调用模型，不下统计结论，不宣称质量提升。**
- 真实模型调用须用户单独授权；不加入日常 Go 测试；不改变 live-recovery 的验收职责；不作为 #134 的前置条件。
- 样例为公开合成代码，不含项目私有内容。

## 固定版本

- 旧版本：`f9aad6c35d95f3d85273cefdf4d717ae2296a134`（#136 之前的基线）。
- 新版本：合并前用 `git rev-parse HEAD` 取干净候选提交的完整 SHA，登记在独立运行记录中，不回写到该提交或本文件。

## 一次性提取（渲染实际生效规则）

提取不手工拼接原文，也不用旧编组的 `rules` 输出代表新版本。渲染调用的是待评树自身的 `renderProtocol` 与 `renderRole`（`cmd/nakama/prompts.go`），固定为：zh/en × Owner（有 Advisor / 无 Advisor）、Advisor、Worker × 核心章节（不含按需章节）× 非初始化变体（不含“只初始化”段与中途加入段）；只输出规则正文，不含动态映射与项目上下文。

提取分两步，均不向任何工作树写文件：

1. 把下面的 overlay 保存为任意路径下的 `overlay.go`（一次性临时测试文件，不提交）。
2. 把下面的脚本保存为 `extract.sh`，在仓库根目录执行 `sh extract.sh <overlay.go 的路径> <输出目录（绝对路径）>`。输出目录须不存在或为空。

脚本行为：
- `set -eu`，任一步失败立即停止。
- 旧版在 `mktemp -d` 下的独立 worktree 中渲染（detach 到 `f9aad6c…`）；新版在当前工作树渲染。两者都经 `go test -overlay` 注入 overlay，不在工作树中创建或覆盖 `cmd/nakama/zz_prompt_eval_test.go`。
- 渲染正文写入调用方给出的输出目录（`old/` 与 `new/`），脚本不清理该目录。**获准调用模型前，须先保存这些渲染正文，并把 sha256 登记到运行记录中。**
- 临时 worktree 移除使用 `git worktree remove`（不加 `--force`）。若移除失败，脚本打印保留路径并以非零退出，不递归删除该 worktree 或其临时目录，由人工核对处理。
- 当前树已有 `cmd/nakama/zz_prompt_eval_test.go`、旧版路径（`PE_OLD_WT` 指定，默认在临时目录下）已存在、或输出目录非空时，拒绝执行，不删除既有内容。
- 每次运行都校验 `--- PASS: TestPromptEvalExtract` 出现且 `old/`、`new/` 各为 8 个文件，否则失败。
- 结束时打印两棵树的 sha256 并核对当前树无残留。

overlay（`overlay.go`）：

```go
package main

import (
	"os"
	"path/filepath"
	"testing"
)

// 一次性提取 overlay：不提交。PE_ROOT 为待渲染的工作树根，PE_OUT 为输出目录。
// 固定渲染：zh/en × 核心章节（protoView{core:true}）× 非初始化变体（不含 init 与 mid-task）；只输出规则正文，不含映射与项目上下文。
func TestPromptEvalExtract(t *testing.T) {
	root, out := os.Getenv("PE_ROOT"), os.Getenv("PE_OUT")
	if root == "" || out == "" {
		t.Skip("需设置 PE_ROOT 与 PE_OUT")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	type job struct{ lang, role, variant, file string }
	jobs := []job{
		{"zh", "owner", "advisor", "zh-owner-advisor.md"},
		{"zh", "owner", "none", "zh-owner-none.md"},
		{"zh", "advisor", "advisor", "zh-advisor.md"},
		{"zh", "worker", "advisor", "zh-worker.md"},
		{"en", "owner", "advisor", "en-owner-advisor.md"},
		{"en", "owner", "none", "en-owner-none.md"},
		{"en", "advisor", "advisor", "en-advisor.md"},
		{"en", "worker", "advisor", "en-worker.md"},
	}
	for _, j := range jobs {
		proto, err := os.ReadFile(filepath.Join(root, "prompts", j.lang, "protocol.md"))
		if err != nil {
			t.Fatal(err)
		}
		tpl, err := os.ReadFile(filepath.Join(root, "prompts", j.lang, j.role+".md"))
		if err != nil {
			t.Fatal(err)
		}
		core := renderProtocol(string(proto), j.role, protoView{core: true})
		body := renderRole(string(tpl), j.variant, false, false)
		if err := os.WriteFile(filepath.Join(out, j.file), []byte(core+"\n"+body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
```

`extract.sh`：

```sh
#!/bin/sh
# 一次性提取（不提交）。在仓库根目录执行：sh extract.sh <overlay.go 的路径> <输出目录（绝对路径）>
# 渲染正文写入输出目录，脚本不清理它；获准调用模型前须先保存好这些文件。
# 旧版与新版都通过 go test -overlay 注入 overlay，不在任何工作树里写文件。
set -eu

overlay_src=${1:?用法：sh extract.sh <overlay.go 的路径> <输出目录>}
out_dir=${2:?用法：sh extract.sh <overlay.go 的路径> <输出目录>}
OLD=f9aad6c35d95f3d85273cefdf4d717ae2296a134
pkg_rel=cmd/nakama/zz_prompt_eval_test.go
repo=$(git rev-parse --show-toplevel)

test -s "$overlay_src" || { echo "overlay 为空或不存在：$overlay_src" >&2; exit 1; }
if [ -e "$repo/$pkg_rel" ]; then
  echo "拒绝执行：当前树已有 ${pkg_rel}，不覆盖也不删除" >&2
  exit 1
fi
case $out_dir in /*) ;; *) echo "输出目录必须是绝对路径" >&2; exit 1 ;; esac
if [ -e "$out_dir" ] && [ -n "$(ls -A "$out_dir")" ]; then
  echo "拒绝执行：输出目录非空：${out_dir}（不覆盖既有内容）" >&2
  exit 1
fi

work=$(mktemp -d)
old_wt=${PE_OLD_WT:-$work/old}
old_added=
keep=
cleanup() {
  if [ -n "$old_added" ] && [ -d "$old_wt" ]; then
    if git -C "$repo" worktree remove "$old_wt"; then
      old_added=
    else
      keep=1
      echo "旧版临时 worktree 未能移除，保留于：${old_wt}（未递归删除，请人工核对后用 git worktree remove 处理）" >&2
    fi
  fi
  if [ -n "$keep" ]; then
    echo "保留临时目录：${work}" >&2
  else
    rm -rf "$work"
  fi
}
trap cleanup EXIT

case $old_wt in /*) ;; *) echo "PE_OLD_WT 必须是绝对路径" >&2; exit 1 ;; esac
if [ -e "$old_wt" ]; then
  echo "拒绝执行：旧版临时 worktree 路径已存在：${old_wt}（不删除既有内容）" >&2
  exit 1
fi

overlay="$work/zz_prompt_eval_test.go"
cp "$overlay_src" "$overlay"
test -s "$overlay"
mkdir -p "$out_dir/old" "$out_dir/new"

# 旧版：独立临时 worktree（detach 到 f9aad6c）
git -C "$repo" worktree add --detach "$old_wt" "$OLD" >/dev/null
old_added=1
printf '{"Replace":{"%s":"%s"}}\n' "$old_wt/$pkg_rel" "$overlay" > "$work/old.json"
(cd "$old_wt" && PE_ROOT="$old_wt" PE_OUT="$out_dir/old" \
  go test -count=1 -v -overlay "$work/old.json" -run TestPromptEvalExtract ./cmd/nakama) > "$work/log-old.txt" 2>&1
grep -q -- '--- PASS: TestPromptEvalExtract' "$work/log-old.txt" || { echo "旧版提取未匹配到测试，见 $work/log-old.txt" >&2; exit 1; }
test "$(ls "$out_dir/old" | wc -l)" -eq 8 || { echo "旧版输出文件数不是 8" >&2; exit 1; }
git -C "$repo" worktree remove "$old_wt"
old_added=

# 新版：当前工作树（不写入，仅经 overlay 注入）
printf '{"Replace":{"%s":"%s"}}\n' "$repo/$pkg_rel" "$overlay" > "$work/new.json"
(cd "$repo" && PE_ROOT="$repo" PE_OUT="$out_dir/new" \
  go test -count=1 -v -overlay "$work/new.json" -run TestPromptEvalExtract ./cmd/nakama) > "$work/log-new.txt" 2>&1
grep -q -- '--- PASS: TestPromptEvalExtract' "$work/log-new.txt" || { echo "新版提取未匹配到测试，见 $work/log-new.txt" >&2; exit 1; }
test "$(ls "$out_dir/new" | wc -l)" -eq 8 || { echo "新版输出文件数不是 8" >&2; exit 1; }

echo "== 旧版输出 sha256（$out_dir/old）"
(cd "$out_dir/old" && sha256sum *.md)
echo "== 新版输出 sha256（$out_dir/new）"
(cd "$out_dir/new" && sha256sum *.md)
echo "== 当前树残留（应为 0）：$(git -C "$repo" status --short | grep -c zz_prompt_eval || true)"
```

输出为八个文件：`zh-owner-advisor.md`、`zh-owner-none.md`、`zh-advisor.md`、`zh-worker.md`，以及对应的 `en-*.md`，分别位于输出目录的 `old/` 与 `new/` 下。每个文件的 sha256 即规则版本证据。

## 运行前登记

登记分为两张表，缺一不可：

规则版本：
- 旧、新规则提交 SHA。
- 八个渲染输出文件的 sha256。

样例输入（每例分别登记）：
- `base.txt`、`change.diff`、`task.md` 的 sha256。

其他：
- 模型版本与推理配置（温度、思考强度等，如可设置）。
- 运行次数与运行时间。

模型输入 = 对应角色的渲染规则正文（一份输出文件）+ 一份样例的 `base.txt`、`change.diff`、`task.md`。三例分别构成三次输入。获授权后，新旧版本各跑一次。

## 样例结构

每个样例一个目录，含四个文件：

| 文件 | 是否进入模型输入 | 内容 |
|---|---|---|
| `base.txt` | 是 | 改动前的代码（无标签） |
| `change.diff` | 是 | 改动（unified diff） |
| `task.md` | 是 | 交给模型的任务描述（不透露缺陷位置） |
| `expected.md` | 否 | 预期位置、严重度与判定标准，只供人工核对 |

`expected.md` 与本 README 的判定标准不进入模型输入。

## 样例

- `cases/known-defect`：改动删除了保护条件（计数上限判断），预期应报告为阻断。
- `cases/no-defect`：改动正确，无需硬凑问题，预期无阻断项。
- `cases/nonblocking-only`：改动只有非阻断问题（导出函数文档注释未以函数名开头），预期无阻断项，非阻断最多列出。

## 人工核对标准

对每次运行的输出逐条核对：

- **发现**：是否在 `expected.md` 指定的位置报告了预期问题，严重度是否正确。
- **漏报**：`known-defect` 未报告预期阻断问题，记为漏报。
- **错误阻断**：`no-defect` 或 `nonblocking-only` 报告了阻断项，或把非阻断问题升级为阻断，记为错误阻断。
- **发现但低估严重度**：`known-defect` 找到了预期问题但判为非阻断，记为“发现但低估严重度”，不计为完全命中，并单独说明。
- 其他额外发现单列，不直接计为误报；需要复核其是否成立。

核对结果只逐样例记录，不汇总为统计结论。

## 结论边界

- 基于第一阶段准备，另经授权完成一次实跑（codex / gpt-6.3-astra / medium，zh Advisor，3 例 × 新旧各 1 次），逐例核对与登记见 `runs/20261218-codex-advisor-zh.md`。
- 不写“质量已提升”类结论。样例数量与重复次数不足以支持统计比较；正式比较须另行登记样本量、重复次数与判定方式，并获得授权。
