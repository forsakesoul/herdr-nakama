package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 三角色协作场景：Owner（cc）派单给 Worker（cc/haiku）、请 Advisor（codex）审查，期间 Worker 原生自动压缩。
// 覆盖：Worker 带自身原生阈值、Owner/Advisor 带兜底比例启动；status 读数随原生记录变化（压缩边界后 unknown、新用量后恢复）；
// 压缩不改 session，投递身份核验照常通过且回报关联正确；session 换了（如 /clear）则拒投；超限正文不进台账。
func TestScenarioThreeRolesWithWorkerCompaction(t *testing.T) {
	e := newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "codex/gpt-6.2-sol:high" }, "projects": {} }`)
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)

	// 启动参数：Worker 注入自身阈值，Owner/Advisor 注入兜底比例。
	for _, a := range e.argvs() {
		if len(a) > 3 && a[0] == "pane" && a[1] == "run" {
			if a[2] == e.str("roles", "W1", "pane") {
				has(t, a[3], "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=40", "Worker 带阈值启动")
			} else {
				has(t, a[3], "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=50", "Owner 带兜底启动")
			}
		}
		if len(a) > 2 && a[0] == "agent" && a[1] == "start" {
			has(t, strings.Join(a, " "), "model_auto_compact_token_limit=237500", "Advisor 带兜底启动")
		}
	}

	// 给三个角色各冻结一个 session，并让假 herdr 上报相同观测。
	sess := map[string]string{"O1": "s-owner", "W1": "s-worker", "A1": "s-advisor"}
	kind := map[string]string{"O1": "claude", "W1": "claude", "A1": "codex"}
	for rn, s := range sess {
		name, pane, term := e.str("roles", rn, "name"), e.str("roles", rn, "pane"), e.str("roles", rn, "identity", "terminal_id")
		e.rowDel("@" + pane) // 假 herdr 按 pane 查询时先命中无名占位行；真实 Herdr 返回当前占用者
		e.rowSet(name, pane, term, kind[rn], s)
		e.stateSet(func(m map[string]any) {
			m["roles"].(map[string]any)[rn].(map[string]any)["identity"].(map[string]any)["session"] = s
		})
	}
	claude := func(s string) string { return filepath.Join(e.root, ".claude/projects/-proj", s+".jsonl") }
	rollout := filepath.Join(e.root, ".codex/sessions/2026/11/29/rollout-2026-11-29T00-00-00-"+sess["A1"]+".jsonl")
	appendLines := func(path string, ls ...string) {
		os.MkdirAll(filepath.Dir(path), 0o755)
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		f.Write(lines(ls...))
		f.Close()
	}
	usage := func(model string, n string) string {
		return `{"type":"assistant","message":{"model":"` + model + `","usage":{"input_tokens":0,"cache_read_input_tokens":` + n + `,"cache_creation_input_tokens":0}}}`
	}
	roleLine := func(st, rn string) string {
		for _, l := range strings.Split(st, "\n") {
			if strings.Contains(l, " "+rn+" ") {
				return l
			}
		}
		t.Fatalf("status 没有 %s 行：\n%s", rn, st)
		return ""
	}

	appendLines(claude(sess["O1"]), usage("claude-opus-5-5", "150000"))
	appendLines(claude(sess["W1"]), usage("claude-haiku-5-5", "420000"))
	appendLines(rollout, `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":130000,"total_tokens":136000},"model_context_window":475000}}}`)
	st := e.mustRun("status", "--team", id)
	has(t, roleLine(st, "O1"), "ctx=150k/1M(15%)", "Owner 读数")
	hasNot(t, roleLine(st, "O1"), "OVER", "Owner 未到缺省 35%")
	has(t, roleLine(st, "W1"), "ctx=420k/1M(42%) OVER", "Worker 超过 40%")
	has(t, roleLine(st, "A1"), "ctx=136k/475k(28%)", "Advisor 读数取 codex 自报窗口")

	body := filepath.Join(e.root, "body.md")
	os.WriteFile(body, []byte("正文：按交接包执行。\n"), 0o644)
	send := func(from, to, title string, extra ...string) (bool, string) {
		return e.run(append([]string{"send", "--team", id, "--from", from, "--task", "op_s", "--to", to, "--title", title, "--file", body}, extra...)...)
	}

	// 1. Owner 派单。
	ok, out := send("O1", "W1", "派单：实现", "--reply", "async")
	eq(t, ok, true, "派单成功："+out)
	has(t, out, "req=op_s/O1-000 delivery=SENT", "派单送达")

	// 2. Worker 执行中触发原生自动压缩：同一会话出现压缩边界，session 不变。
	appendLines(claude(sess["W1"]), `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"auto","preTokens":392000}}`)
	has(t, roleLine(e.mustRun("status", "--team", id), "W1"), "ctx=unknown(after_compaction)", "压缩后尚无新用量时不沿用旧读数")

	// 3. 压缩后 Worker 回报：发件人身份核验通过，回报关联原请求。
	ok, out = send("W1", "O1", "完成：实现", "--status", "DONE", "--responds-to", "op_s/O1-000")
	eq(t, ok, true, "压缩后回报成功："+out)
	has(t, out, "req=op_s/W1-000 delivery=SENT", "回报送达")
	p := e.prompts(id + "_design")
	has(t, p[len(p)-1], "from=W1 to=O1 status=DONE responds_to=op_s/O1-000", "回报带有效身份与关联")
	appendLines(claude(sess["W1"]), usage("claude-haiku-5-5", "80000"))
	has(t, roleLine(e.mustRun("status", "--team", id), "W1"), "ctx=80k/1M(8%)", "新用量出现后恢复读数")

	// 4. Owner 请 Advisor 同步审查；回读超过 16KB 时只保留最新部分。
	t.Setenv("FAKE_AGENT_READ_TEXT", "OLDEST"+strings.Repeat("r", maxReadback)+"NEWEST")
	ok, out = send("O1", "A1", "审查：实现", "--reply", "sync")
	eq(t, ok, true, "同步审查成功："+out)
	has(t, out, "NEWEST", "回读保留最新")
	hasNot(t, out, "OLDEST", "回读截掉最早部分")
	t.Setenv("FAKE_AGENT_READ_TEXT", "")

	// 5. Worker 换了会话（如 /clear）：不是压缩，身份漂移，拒投；status 不再展示旧会话读数，也不读新会话。
	e.rowSet(id+"_execute", e.str("roles", "W1", "pane"), e.str("roles", "W1", "identity", "terminal_id"), "claude", "s-worker-new")
	appendLines(claude("s-worker-new"), usage("claude-haiku-5-5", "5000"))
	ok, out = send("O1", "W1", "修复：补测试")
	eq(t, ok, false, "会话换了时不投递")
	has(t, out, "delivery=NOT_SENT", "身份漂移记为未送达")
	has(t, out, "会话绑定失配", "拒投原因是会话失配")
	has(t, roleLine(e.mustRun("status", "--team", id), "W1"), "ctx=unknown(identity_drift)", "漂移后不展示旧读数")

	// 6. 超限正文：拒绝且不进台账。
	led := func() string {
		b, _ := os.ReadFile(filepath.Join(realPath(e.proj), ".nakama", id, "op_s", ledgerName))
		return string(b)
	}
	before := led()
	os.WriteFile(body, []byte(strings.Repeat("证", maxBody/3+1)), 0o644)
	ok, out = send("A1", "O1", "答复：审查")
	eq(t, ok, false, "超限正文拒绝")
	has(t, out, "超过 64KB 上限", "提示原因")
	eq(t, led(), before, "超限时台账不变")
}
