package main

import (
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"os"
	"strings"
	"testing"
)

// rules 的表驱动测试：复用 harness（fake herdr），按两语、三角色断言规则重读的内容边界。

type rulesLang struct {
	lang        string
	init        string            // 初始化段标题（三角色相同）
	mid         map[string]string // 中途加入段标题（owner 无）
	title       map[string]string
	shared      string
	ownerOnly   string
	workerOnly  string
	advisorOnly string
}

var rulesLangs = []rulesLang{
	{lang: "zh", init: "## 现在：只初始化", mid: map[string]string{"worker": "## 中途加入", "advisor": "## 中途加入"},
		title:  map[string]string{"owner": "你的角色：Owner", "worker": "你的角色：Worker", "advisor": "你的角色：Advisor"},
		shared: "### 通信", ownerOnly: "### Owner 接收", workerOnly: "### Worker 投递", advisorOnly: "### 独立 Advisor 输出"},
	{lang: "en", init: "## Now: initialize only", mid: map[string]string{"worker": "## Joining mid-task", "advisor": "## Joining mid-task"},
		title:  map[string]string{"owner": "Your role: Owner", "worker": "Your role: Worker", "advisor": "Your role: Advisor"},
		shared: "### Communication", ownerOnly: "### Owner receiving", workerOnly: "### Worker delivery", advisorOnly: "### Independent Advisor output"},
}

var rulesKeys = map[string]string{"owner": "O1", "worker": "W1", "advisor": "A1"}
var rulesSuffix = map[string]string{"owner": "_design", "worker": "_execute", "advisor": "_advisor"}

// runSplit 分离 stdout 与 stderr，便于断言拒绝路径的 stdout 为空。
func runSplit(e *tenv, args ...string) (stdout, stderr string, ok bool) {
	var out, errb syncBuf
	a := &app{stdout: &out, stderr: &errb, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	err := a.dispatch(args)
	return out.String(), errb.String(), err == nil
}

func TestRulesMatrixAcrossLanguages(t *testing.T) {
	for _, lc := range rulesLangs {
		t.Run(lc.lang, func(t *testing.T) {
			t.Setenv("NAKAMA_LANG", lc.lang)
			e, id, _ := sendSetup(t, true)
			// 初次 init prompt 含 init 段（owner 在 worker/advisor 之后初始化，故不含 mid-task）。
			for kind, key := range rulesKeys {
				has(t, e.prompts(id + rulesSuffix[kind])[0], lc.init, "初次 init 含 init 段: "+kind)
				_ = key
			}
			for kind, key := range rulesKeys {
				out := e.mustRun("rules", "--team", id, "--from", key)
				has(t, out, lc.title[kind], "标题: "+kind)
				has(t, out, lc.shared, "共享协议: "+kind)
				has(t, out, " rules --team "+id, "规则命令行: "+kind)
				hasNot(t, out, lc.init, "rules 不含 init 段: "+kind)
				for _, m := range lc.mid {
					hasNot(t, out, m, "rules 不含 mid-task 段: "+kind)
				}
				hasNot(t, out, "<!--", "标记行不输出: "+kind)
				for k2, sec := range map[string]string{"owner": lc.ownerOnly, "worker": lc.workerOnly, "advisor": lc.advisorOnly} {
					if k2 == kind {
						has(t, out, sec, "裁剪后保留本角色协议: "+kind)
					} else {
						hasNot(t, out, sec, "裁剪后不含他角色协议: "+kind+" 不含 "+k2)
					}
				}
			}
		})
	}
}

// 同一组内：TEAM_UPDATE 不含 init 段；mid-task 段按 owner 是否已初始化的条件出现，rules 永不出现。
func TestMidTaskAndTeamUpdateBoundaries(t *testing.T) {
	for _, lc := range rulesLangs {
		t.Run(lc.lang, func(t *testing.T) {
			t.Setenv("NAKAMA_LANG", lc.lang)
			e, id, _ := sendSetup(t, true)
			a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: e.repoRoot, st: newStore()}
			a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
			tm, err := a.st.load(id)
			if err != nil {
				t.Fatal(err)
			}
			tm.owner().Inited = false
			for _, kind := range []string{"worker", "advisor"} {
				p, err := a.assemblePrompt(tm, rulesKeys[kind])
				if err != nil {
					t.Fatal(err)
				}
				hasNot(t, p, lc.mid[kind], "owner 未 inited 时无 mid-task: "+kind)
			}
			tm.owner().Inited = true
			for _, kind := range []string{"worker", "advisor"} {
				p, _ := a.assemblePrompt(tm, rulesKeys[kind])
				has(t, p, lc.mid[kind], "owner inited 时 init prompt 带 mid-task: "+kind)
				r, _ := a.rulesPrompt(tm, rulesKeys[kind])
				hasNot(t, r, lc.mid[kind], "rules 不带 mid-task: "+kind)
				hasNot(t, r, lc.init, "rules 不带 init: "+kind)
			}
			for _, kind := range []string{"owner", "worker", "advisor"} {
				u, err := a.teamUpdatePrompt(tm, rulesKeys[kind])
				if err != nil {
					t.Fatal(err)
				}
				hasNot(t, u, lc.init, "TEAM_UPDATE 不含 init 段: "+kind)
				has(t, u, "[TEAM_UPDATE]", "TEAM_UPDATE 头: "+kind)
			}
		})
	}
}

// 拒绝路径：stdout 为空、状态文件字节不变、任何成员都未收到 prompt。
func TestRulesRejectionsLeaveNoTrace(t *testing.T) {
	type tc struct {
		name  string
		setup func(e *tenv, id string) (args []string, env map[string]string)
		msg   string
	}
	cases := []tc{
		{"protocol 漂移", func(e *tenv, id string) ([]string, map[string]string) {
			e.stateSet(func(m map[string]any) { m["protocol_version"] = "sha256:stale" })
			return []string{"rules", "--team", id, "--from", "W1"}, nil
		}, "编组的规则与已安装插件或上下文文件不一致或不可读"},
		{"context hash 漂移", func(e *tenv, id string) ([]string, map[string]string) {
			e.stateSet(func(m map[string]any) {
				ctx, ok := m["context"].(map[string]any)
				if !ok {
					panic("测试前提：编组应声明上下文文件")
				}
				ctx["sha256"] = "stale"
			})
			return []string{"rules", "--team", id, "--from", "W1"}, nil
		}, "编组的规则与已安装插件或上下文文件不一致或不可读"},
		{"上下文文件缺失", func(e *tenv, id string) ([]string, map[string]string) {
			os.Remove(e.ctx)
			return []string{"rules", "--team", id, "--from", "W1"}, nil
		}, "编组的规则与已安装插件或上下文文件不一致或不可读"},
		{"--from 与 pane 不一致", func(e *tenv, id string) ([]string, map[string]string) {
			return []string{"rules", "--team", id, "--from", "W1"}, map[string]string{"HERDR_PANE_ID": e.str("roles", "O1", "pane")}
		}, "与当前 pane 的成员"},
		{"已停用实例", func(e *tenv, id string) ([]string, map[string]string) {
			old := e.str("roles", "W1", "pane")
			e.mustRun("swap", "--team", id, "--role", "worker")
			return []string{"rules", "--team", id}, map[string]string{"HERDR_PANE_ID": old}
		}, "在册成员"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("NAKAMA_LANG", "zh")
			e, id, _ := sendSetup(t, true)
			args, env := c.setup(e, id)
			for k, v := range env {
				t.Setenv(k, v)
			}
			before, _ := os.ReadFile(e.stateFile())
			n := 0
			for _, s := range []string{"_design", "_execute", "_advisor"} {
				n += len(e.prompts(id + s))
			}
			out, errOut, ok := runSplit(e, args...)
			if ok {
				t.Fatalf("应拒绝：\n%s", out)
			}
			eq(t, out, "", "stdout 为空")
			has(t, errOut, c.msg, "拒绝原因")
			after, _ := os.ReadFile(e.stateFile())
			eq(t, string(after), string(before), "状态文件字节不变")
			m := 0
			for _, s := range []string{"_design", "_execute", "_advisor"} {
				m += len(e.prompts(id + s))
			}
			eq(t, m, n, "未投递 prompt")
		})
	}
}

// 无任务目录的旧组：rules 实际成功，输出含规则命令行，且不输出清理命令。
func TestRulesOnLegacyTeamWithoutTaskDir(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	e.stateSet(func(m map[string]any) { delete(m, "task_dir") })
	out := e.mustRun("rules", "--team", id, "--from", "W1")
	has(t, out, " rules --team "+id, "旧组输出规则命令行")
	has(t, out, "你的角色：Worker", "旧组输出本角色规则")
	hasNot(t, out, "clean --team "+id, "无任务目录时不输出清理命令行")
}

// init 的协议漂移文案保持原样；rules 的文案只在 rules 路径出现。
func TestInitDriftMessageUnchanged(t *testing.T) {
	t.Setenv("NAKAMA_LANG", "zh")
	e, id, _ := sendSetup(t, false)
	e.stateSet(func(m map[string]any) { m["protocol_version"] = "sha256:stale" })
	has(t, e.mustFail("init", "--team", id), "protocol.md 已变化", "init 漂移文案不变")
	hasNot(t, e.mustFail("init", "--team", id), "编组的规则与已安装插件或上下文文件不一致或不可读", "init 不用 rules 文案")
}

// init 遇到上下文文件缺失：文案保持原样，不用 rules 专用文案。
func TestInitMissingContextMessageUnchanged(t *testing.T) {
	t.Setenv("NAKAMA_LANG", "zh")
	e, id, _ := sendSetup(t, false)
	os.Remove(e.ctx)
	out := e.mustFail("init", "--team", id)
	has(t, out, "声明的上下文文件不可读", "init 上下文缺失文案不变")
	hasNot(t, out, "编组的规则与已安装插件或上下文文件不一致或不可读", "init 不用 rules 文案")
}

// 初始化完成前试跑 rules：不输出规则、不改状态，但以 0 退出并说明无需运行（真实建组时成员会照映射行试跑）。
func TestRulesBeforeInitIsNotAnError(t *testing.T) {
	t.Setenv("NAKAMA_LANG", "zh")
	e, id, _ := sendSetup(t, true)
	e.mustRun("add", "--team", id, "--role", "worker", "--engine", "cc")
	before, _ := os.ReadFile(e.stateFile())
	out, errOut, ok := runSplit(e, "rules", "--team", id, "--from", "W2")
	if !ok {
		t.Fatalf("未初始化不应算失败：%s", errOut)
	}
	eq(t, out, "", "stdout 为空")
	has(t, errOut, "初始化提示已含本角色核心规则", "说明无需运行")
	has(t, errOut, "待初始化完成后再用 --section 读取", "说明章节待初始化后再取")
	hasNot(t, errOut, "ERROR", "不是错误")
	after, _ := os.ReadFile(e.stateFile())
	eq(t, string(after), string(before), "状态文件字节不变")

	// --section 在未初始化时同样 stdout 为空、exit 0，并提示依赖该章节的动作先停。
	secOut, secErr, secOK := runSplit(e, "rules", "--team", id, "--from", "W2", "--section", "cancel")
	if !secOK {
		t.Fatalf("未初始化的 --section 不应算失败：%s", secErr)
	}
	eq(t, secOut, "", "--section stdout 为空")
	has(t, secErr, "依赖该章节的动作先停", "--section 停依赖动作提示")
}

// 按需章节：rules 默认输出只含核心章节；init 只含核心与索引；--section 只输出所列章节。
var sectionHeads = map[string][]string{
	"zh": {"## Skill 使用", "## 架构任务", "## Claude 模型分工（仅使用 Claude 时）", "## Claude 调整边界", "### 恢复对账", "## 取消", "### 漏报补救", "### 多 Worker 与多 Advisor", "### 用户主动压缩（所有角色）", "### Owner 压缩", "### 执行巡检（Owner）", "### 编组变更", "## 关注点（focus）"},
	"en": {"## Skill use", "## Architecture tasks", "## Claude model allocation (only when using Claude)", "## Claude adjustment boundary", "### Resume reconciliation", "## Cancellation", "### Missed-report remedy", "### Multiple Workers and multiple Advisors", "### User-requested compaction (all roles)", "### Owner compaction", "### Execution patrol (Owner)", "### Team changes", "## Focus points (focus)"},
}
var sectionIndexHead = map[string]string{"zh": "## 按需章节", "en": "## On-demand sections"}
var sectionCancelBody = map[string]string{"zh": "取消控制", "en": "Cancellation control"}
var sectionPatrolHead = map[string]string{"zh": "### 执行巡检（Owner）", "en": "### Execution patrol (Owner)"}

// hasLine 判断输出中是否有整行等于 line（标题比子串匹配更精确，避免 "## 取消" 误中 "### 取消…"）。
func hasLine(out, line string) bool {
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) == line {
			return true
		}
	}
	return false
}

func TestRulesOnDemandSections(t *testing.T) {
	for _, lc := range rulesLangs {
		t.Run(lc.lang, func(t *testing.T) {
			t.Setenv("NAKAMA_LANG", lc.lang)
			e, id, _ := sendSetup(t, true)
			// 初始化只含核心规则与索引；1+1 组不内联任何按需章节（含 multi）。
			init := e.prompts(id + rulesSuffix["owner"])[0]
			if !hasLine(init, sectionIndexHead[lc.lang]) {
				t.Errorf("init 应含按需章节索引")
			}
			for _, h := range sectionHeads[lc.lang] {
				if hasLine(init, h) {
					t.Errorf("init 不应内联按需章节 %q（1+1 组）", h)
				}
			}
			hasNot(t, init, "<!-- section:", "init 不输出章节标记")
			hasNot(t, init, "<!-- /section -->", "init 不输出章节结束标记")

			for kind, key := range rulesKeys {
				out := e.mustRun("rules", "--team", id, "--from", key)
				hasNot(t, out, "<!-- section:", "默认 rules 不输出章节标记: "+kind)
				if !hasLine(out, sectionIndexHead[lc.lang]) {
					t.Errorf("默认 rules 应含按需章节索引: %s", kind)
				}
				for _, h := range sectionHeads[lc.lang] {
					if hasLine(out, h) {
						t.Errorf("默认 rules 不应含按需章节 %q: %s", h, kind)
					}
				}
			}

			recovery := e.mustRun("rules", "--team", id, "--from", "W1", "--section", "worker-recovery")
			for _, field := range []string{"BLOCKED", "execution_request", "responds_to", "resume_req", "resumes", "DONE"} {
				has(t, recovery, field, "原生压缩恢复")
			}
			hasNot(t, recovery, lc.title["worker"], "恢复只读一节")
			// --section：只输出所列章节，不含映射与角色模板；逗号与重复写法等价。
			for kind, key := range rulesKeys {
				out := e.mustRun("rules", "--team", id, "--from", key, "--section", "cancel")
				has(t, out, sectionCancelBody[lc.lang], "cancel 章节正文: "+kind)
				hasNot(t, out, lc.title[kind], "--section 不输出角色模板标题: "+kind)
				hasNot(t, out, sectionIndexHead[lc.lang], "--section 不输出索引: "+kind)
			}
			// replay 与 team-change 章节同样只输出自身正文，且能取到正文。
			for kind, head := range map[string]string{"replay": sectionReplayHead[lc.lang], "team-change": sectionTeamChangeHead[lc.lang]} {
				out := e.mustRun("rules", "--team", id, "--from", "W1", "--section", kind)
				if !hasLine(out, head) {
					t.Errorf("--section %s 应输出正文标题 %q", kind, head)
				}
				hasNot(t, out, lc.title["worker"], "--section "+kind+" 不输出角色模板")
			}
			a1 := e.mustRun("rules", "--team", id, "--from", "O1", "--section", "cancel,patrol")
			a2 := e.mustRun("rules", "--team", id, "--from", "O1", "--section", "cancel", "--section", "patrol")
			if a1 != a2 {
				t.Errorf("逗号与重复 --section 应等价")
			}
			has(t, a1, sectionCancelBody[lc.lang], "cancel,patrol 同时含 cancel 正文")
			if !hasLine(a1, sectionPatrolHead[lc.lang]) {
				t.Errorf("cancel,patrol 同时含 patrol 章节标题")
			}

			// 未知 key：非零退出，stdout 为空。
			stdout, stderr, ok := runSplit(e, "rules", "--team", id, "--from", "O1", "--section", "nope")
			if ok || stdout != "" {
				t.Errorf("未知章节应拒绝且 stdout 为空：ok=%v stdout=%q", ok, stdout)
			}
			has(t, stderr, "nope", "未知章节名出现在 stderr")

			// 合法 key 但本角色无内容：提示并以 0 退出。
			stdout, stderr, ok = runSplit(e, "rules", "--team", id, "--from", "W1", "--section", "patrol")
			if !ok {
				t.Errorf("本角色无内容应以 0 退出：stderr=%q", stderr)
			}
			has(t, stderr, "patrol", "本角色无内容的提示")
			if stdout != "" {
				t.Errorf("worker 请求 patrol 时 stdout 应为空：%q", stdout)
			}
		})
	}
}

var sectionMultiHead = map[string]string{"zh": "### 多 Worker 与多 Advisor", "en": "### Multiple Workers and multiple Advisors"}
var sectionReplayHead = map[string]string{"zh": "### 漏报补救", "en": "### Missed-report remedy"}
var sectionTeamChangeHead = map[string]string{"zh": "### 编组变更", "en": "### Team changes"}

// initialOf 取得某成员的初始化 prompt（与 Qoder --initial 同一 seam）；失败用传入的 t，子测试不会误用父 t。
func initialOf(t *testing.T, e *tenv, id, key string) string {
	t.Helper()
	a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	tm, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.assemblePrompt(tm, key)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// 首次初始化只在编组有多个 Worker 或多个 Advisor 时内联 multi；单人组保持核心+索引。
func TestInitialPromptInlinesMultiOnlyWithMultipleMembers(t *testing.T) {
	for _, lc := range rulesLangs {
		t.Run(lc.lang, func(t *testing.T) {
			t.Setenv("NAKAMA_LANG", lc.lang)
			t.Run("multiple-workers", func(t *testing.T) {
				e, id, _ := sendSetup(t, true)
				hasNot(t, initialOf(t, e, id, "W1"), sectionMultiHead[lc.lang], "1+1 组不内联 multi")
				e.mustRun("add", "--team", id, "--role", "worker", "--engine", "cc")
				for _, key := range []string{"O1", "W1", "W2", "A1"} {
					p := initialOf(t, e, id, key)
					has(t, p, sectionMultiHead[lc.lang], "多 Worker 时 "+key+" 初始化内联 multi")
					has(t, p, sectionIndexHead[lc.lang], "初始化仍含索引: "+key)
				}
			})
			t.Run("multiple-advisors", func(t *testing.T) {
				e, id, _ := sendSetup(t, true)
				e.mustRun("add", "--team", id, "--role", "advisor", "--engine", "cc")
				for _, key := range []string{"O1", "W1", "A1", "A2"} {
					has(t, initialOf(t, e, id, key), sectionMultiHead[lc.lang], "多 Advisor 时 "+key+" 初始化内联 multi")
				}
			})
		})
	}
}

// #135/#136：冻结规范条款三角色可见；「代码审查方法」仅 Owner 与 Advisor 可见（有无 Advisor 的 Owner 均可见，Worker 不可见）。
func TestRulesReviewMethodAndFrozenStandardsVisibility(t *testing.T) {
	cases := []struct{ lang, method, frozen string }{
		{"zh", "### 代码审查方法", "- 冻结规范："},
		{"en", "### Code review method", "- Frozen standards:"},
	}
	for _, c := range cases {
		t.Run(c.lang, func(t *testing.T) {
			t.Setenv("NAKAMA_LANG", c.lang)
			e, id, _ := sendSetup(t, true)
			for kind, key := range rulesKeys {
				init := e.prompts(id + rulesSuffix[kind])[0]
				out := e.mustRun("rules", "--team", id, "--from", key)
				has(t, out, c.frozen, "冻结规范对三角色可见（rules）: "+kind)
				has(t, init, c.frozen, "冻结规范对三角色可见（初始化）: "+kind)
				if kind == "worker" {
					hasNot(t, out, c.method, "Worker 不见代码审查方法（rules）")
					hasNot(t, init, c.method, "Worker 不见代码审查方法（初始化）")
					continue
				}
				has(t, out, c.method, "代码审查方法对 "+kind+" 可见（rules）")
				has(t, init, c.method, "代码审查方法对 "+kind+" 可见（初始化）")
			}
			// 无 Advisor 编组：Owner（team-rule:none）同样收到审查方法。
			e2, id2, _ := sendSetup(t, false)
			out := e2.mustRun("rules", "--team", id2, "--from", "O1")
			has(t, out, c.method, "无 Advisor 的 Owner 可见代码审查方法（rules）")
			has(t, e2.prompts(id2 + rulesSuffix["owner"])[0], c.method, "无 Advisor 的 Owner 可见代码审查方法（初始化）")
		})
	}
}
