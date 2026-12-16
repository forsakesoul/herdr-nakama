package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rexEditState 改写假 rex 的 block 状态（测试模拟 Rex 重启、cwd 偏移、会话变化）。
func (e *tenv) rexEditState(f func(st *fakeRexState)) {
	e.t.Helper()
	path := filepath.Join(e.root, "rex.json")
	var st fakeRexState
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &st); err != nil {
		e.t.Fatal(err)
	}
	f(&st)
	b, _ = json.Marshal(st)
	os.WriteFile(path, b, 0o644)
}

// rexRestart 模拟 Rex server 重启：block 保留 ID，内容换成空闲 shell。
func (e *tenv) rexRestart() {
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			b.Prog, b.Fg, b.Typed, b.Input = nil, "-zsh", "", ""
		}
	})
}

// rexSetAgent 让 block 上跑着引擎（cc），会话为 sess。
func (e *tenv) rexSetAgent(id, sess string) {
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == id {
				pid := b.Pid + 2
				b.Fg = "claude"
				b.Prog = &fakeRexProg{App: "claude-code", State: "idle", UpdatedAt: "u0", OwnerPID: pid}
				dir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions")
				os.MkdirAll(dir, 0o755)
				body, _ := json.Marshal(map[string]any{"pid": pid, "sessionId": sess})
				os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", pid)), body, 0o644)
			}
		}
	})
}

// rexCount 统计假 rex 收到的、包含 sub 的调用（sub 如 " send -s "）。
func (e *tenv) rexCount(sub string) int {
	n := 0
	for _, l := range e.rexCalls() {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

// rexTeamEdit 改写 Rex 状态文件中的编组（构造 pending、phase 等）。
func (e *tenv) rexTeamEdit(id string, f func(m map[string]any)) {
	e.t.Helper()
	path := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "rex", "teams", id+".json")
	b, _ := os.ReadFile(path)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		e.t.Fatal(err)
	}
	f(m)
	b, _ = json.Marshal(m)
	os.WriteFile(path, b, 0o600)
}

// rexUpInit 建组并初始化 O1、W1、A1（cc 引擎，经假 rex）。
func rexUpInit(t *testing.T) (*tenv, string) {
	t.Helper()
	e := newEnv(t)
	e.fakeRexFixture()
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "cc" }, "projects": {} }`)
	e.mustRun("up")
	id, _ := e.rexTeam(t)
	e.mustRun("init", "--team", id)
	return e, id
}

func rexPane(e *tenv, id, key string) string {
	e.t.Helper()
	return fmt.Sprint(e.rexTeamMap(e.t, id)["roles"].(map[string]any)[key].(map[string]any)["pane"])
}

// 适用性先于恢复：计划未决或阶段不符时，不运行任何恢复输入。
func TestRexRebindApplicabilityBeforeResume(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	before := e.rexCount(" send -s ") + e.rexCount("send-key -s ")
	e.rexTeamEdit(id, func(m map[string]any) {
		m["pending"] = map[string]any{"op_id": "1", "role": "W1", "step": "prompt", "delivery": "UNKNOWN"}
	})
	e.mustFail("rebind", "--team", id)
	e.rexTeamEdit(id, func(m map[string]any) { m["pending"] = nil; m["phase"] = "changing" })
	e.mustFail("rebind", "--team", id)
	eq(t, e.rexCount(" send -s ")+e.rexCount("send-key -s "), before, "拒绝时零输入")
}

// 恢复输入前核验 block 上下文：任一成员 cwd 不符即零输入，包括排在前面的成员。
func TestRexRebindChecksBlockContextBeforeInput(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	a1 := rexPane(e, id, "A1")
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == a1 {
				b.CWD = "/elsewhere"
			}
		}
	})
	before := e.rexCount(" send -s ") + e.rexCount("send-key -s ")
	e.mustFail("rebind", "--team", id)
	eq(t, e.rexCount(" send -s ")+e.rexCount("send-key -s "), before, "第二个成员 cwd 错：第一个也未输入")
}

// 运行前持久化 rex_resume；enter 失败后 pending 保留（盘上 role 正确），重跑只对账、不重发。
func TestRexRebindPendingNoResend(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	send0, key0 := e.rexCount(" send -s "), e.rexCount("send-key -s ")
	t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", "1")
	e.mustFail("rebind", "--team", id)
	eq(t, e.rexCount(" send -s ")-send0, 1, "首次 send 一次")
	eq(t, e.rexCount("send-key -s ")-key0, 1, "首次 enter 一次")
	p := e.rexTeamMap(t, id)["pending"].(map[string]any)
	eq(t, p["step"], "rex_resume", "持久化 rex_resume")
	eq(t, p["delivery"], "UNKNOWN", "delivery UNKNOWN")
	eq(t, p["role"], "O1", "盘上 pending.role 为首个候选")
	sends, keys := e.rexCount(" send -s "), e.rexCount("send-key -s ")
	has(t, e.mustFail("rebind", "--team", id), "rex_resume", "重跑仍报未决恢复")
	eq(t, e.rexCount(" send -s "), sends, "重跑不重发 send")
	eq(t, e.rexCount("send-key -s "), keys, "重跑不重发 enter")
	p = e.rexTeamMap(t, id)["pending"].(map[string]any)
	eq(t, p["role"], "O1", "重跑后盘上 pending 仍在")
}

// 首次 Run 成功：经观测与会话确认后清除 pending，rebind 完成。
func TestRexRebindFirstRunClearsPending(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	e.mustRun("rebind", "--team", id)
	m := e.rexTeamMap(t, id)
	eq(t, m["pending"] == nil, true, "确认后清除 pending")
}

// enter 失败但恢复已生效（会话与冻结一致）：重跑对账清除 pending，不重发。
func TestRexRebindReconcileMatchingSession(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	t.Setenv("NAKAMA_FAKE_REX_ENTER_LOST", "1")
	o1 := rexPane(e, id, "O1")
	e.mustFail("rebind", "--team", id)
	t.Setenv("NAKAMA_FAKE_REX_ENTER_LOST", "")
	sendsO1 := e.rexCount("send -s " + fakeRexSession + " -b " + o1 + " ")
	e.mustRun("rebind", "--team", id)
	eq(t, e.rexCount("send -s "+fakeRexSession+" -b "+o1+" "), sendsO1, "对账不重发 O1")
	eq(t, e.rexTeamMap(t, id)["pending"] == nil, true, "会话一致后清除 pending")
}

// 冻结会话与 block 上的会话不符：保留 pending，失败，不重发。
func TestRexRebindReconcileMismatchKeepsPending(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", "1")
	o1 := rexPane(e, id, "O1")
	e.mustFail("rebind", "--team", id)
	t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", "")
	e.rexSetAgent(o1, "other-session")
	before := e.rexCount(" send -s ") + e.rexCount("send-key -s ")
	e.mustFail("rebind", "--team", id)
	eq(t, e.rexCount(" send -s ")+e.rexCount("send-key -s "), before, "不符时零输入")
	if e.rexTeamMap(t, id)["pending"] == nil {
		t.Fatal("会话不符时 pending 应保留")
	}
	// 预检只读报告未决恢复，不运行任何东西。
	has(t, e.mustRun("rebind", "--team", id, "--preflight"), "未决的 Rex 恢复", "预检报告未决恢复")
	eq(t, e.rexCount(" send -s ")+e.rexCount("send-key -s "), before, "预检零输入")
	// resolve 不处理 rex_resume，给出专门提示而不是 down 重建。
	has(t, e.mustFail("resolve", "--team", id, "--delivered"), "rebind", "resolve 指向 rebind")
}

// 会话与冻结一致且 block 上已在运行：清除 pending 后 rebind 继续其余计划。
func TestRexRebindReconcileContinuesPlan(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", "1")
	o1 := rexPane(e, id, "O1")
	e.mustFail("rebind", "--team", id)
	t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", "")
	frozen := fmt.Sprint(e.rexTeamMap(t, id)["roles"].(map[string]any)["O1"].(map[string]any)["identity"].(map[string]any)["session"])
	e.rexSetAgent(o1, frozen)
	o1Before := e.rexCount("send -s " + fakeRexSession + " -b " + o1 + " ")
	sendsBefore := e.rexCount(" send -s ")
	e.mustRun("rebind", "--team", id)
	eq(t, e.rexCount(" send -s ")-sendsBefore > 0, true, "其余成员照常接回")
	eq(t, e.rexCount("send -s "+fakeRexSession+" -b "+o1+" "), o1Before, "对账的 O1 不再输入")
	eq(t, e.rexTeamMap(t, id)["pending"] == nil, true, "完成后无 pending")
}

// 首次 Run 后观测到错误会话：pending 保留、失败；首次确认不能省。
func TestRexRebindFirstRunWrongSessionKept(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	t.Setenv("NAKAMA_FAKE_REX_RESUME_SESSION", "wrong-session")
	e.mustFail("rebind", "--team", id)
	p := e.rexTeamMap(t, id)["pending"].(map[string]any)
	eq(t, p["step"], "rex_resume", "错误会话时 pending 保留")
	eq(t, p["role"], "O1", "pending 角色正确")
}

// B1：对账成功后 agent 随即退出回到空闲 shell，本轮不得再次输入。
func TestRexRebindNoResendAfterReconcileExit(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	o1 := rexPane(e, id, "O1")
	frozen := fmt.Sprint(e.rexTeamMap(t, id)["roles"].(map[string]any)["O1"].(map[string]any)["identity"].(map[string]any)["session"])
	t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", "1")
	e.mustFail("rebind", "--team", id)
	t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", "")
	e.rexSetAgent(o1, frozen)
	t.Setenv("NAKAMA_FAKE_REX_EXIT_AFTER_STATUS", o1)
	o1Before := e.rexCount("send -s " + fakeRexSession + " -b " + o1 + " ")
	e.run("rebind", "--team", id)
	eq(t, e.rexCount("send -s "+fakeRexSession+" -b "+o1+" "), o1Before, "对账后退回 shell 也不重发")
	eq(t, e.rexTeamMap(t, id)["pending"] == nil, true, "对账已清除 pending")
}

// B1：会话匹配但 blocked（授权对话框）：不清除 pending，不输入。
func TestRexRebindBlockedMatchingKeepsPending(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	o1 := rexPane(e, id, "O1")
	frozen := fmt.Sprint(e.rexTeamMap(t, id)["roles"].(map[string]any)["O1"].(map[string]any)["identity"].(map[string]any)["session"])
	t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", "1")
	e.mustFail("rebind", "--team", id)
	t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", "")
	e.rexSetAgent(o1, frozen)
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == o1 {
				b.Prog.State = "blocked"
			}
		}
	})
	t.Setenv("NAKAMA_START_WAIT_SECONDS", "1")
	before := e.rexCount(" send -s ") + e.rexCount("send-key -s ")
	e.mustFail("rebind", "--team", id)
	eq(t, e.rexCount(" send -s ")+e.rexCount("send-key -s "), before, "blocked 时零输入")
	if e.rexTeamMap(t, id)["pending"] == nil {
		t.Fatal("blocked 未就绪时 pending 应保留")
	}
}

// B2：第一个 Run 后，第二个 block 变为前台程序占用（同 cwd）：不向它输入。
func TestRexRebindRecheckIdleBeforeEachRun(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	w1 := rexPane(e, id, "W1")
	t.Setenv("NAKAMA_FAKE_REX_OCCUPY_ON_LAUNCH", w1)
	before := e.rexCount("send -s "+fakeRexSession+" -b "+w1+" ") + e.rexCount("send-key -s "+fakeRexSession+" -b "+w1+" ")
	e.run("rebind", "--team", id)
	eq(t, e.rexCount("send -s "+fakeRexSession+" -b "+w1+" ")+e.rexCount("send-key -s "+fakeRexSession+" -b "+w1+" "), before, "前台被占用的 block 零输入")
}
