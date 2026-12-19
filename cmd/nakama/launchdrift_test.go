package main

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// procEnv 在进程内被调用：测试按 pid 无关地返回指定的环境变量串。
func fakeProcEnv(t *testing.T, env string) {
	old := procEnv
	procEnv = func(int) string { return "claude --model x " + env }
	t.Cleanup(func() { procEnv = old })
}

func TestLaunchDriftFlags(t *testing.T) {
	agy := &Role{Engine: "agy/gemini-4-neon-medium"}
	eq(t, len(launchDrift(agy, "worker", launchObs{})), 0, "读不到进程不下结论")
	d := launchDrift(agy, "worker", launchObs{ok: true})
	eq(t, len(d), 2, "缺 --model 且未注入")
	eq(t, d[0], "model_mismatch(未带 --model)", "模型")
	eq(t, d[1], "native_compact=not_injected", "压缩")
	eq(t, len(launchDrift(agy, "worker", launchObs{ok: true, pct: 40, model: "gemini-4-neon-medium"})), 0, "参数齐全不报")
	eq(t, len(launchDrift(&Role{Engine: "pi/m:low"}, "worker", launchObs{ok: true, model: "m"})), 0, "pi 本就不注入，不报 not_injected")
}

// #124：Herdr 重绑后按进程实际带的启动参数记录原生压缩比例，不再一律清零。
func TestRebindKeepsObservedNativeCompact(t *testing.T) {
	e, id := rebindSetup(t, true, true)
	e.stateSet(func(m map[string]any) { m["roles"].(map[string]any)["O1"].(map[string]any)["native_compact_pct"] = 50 })
	o1 := e.str("roles", "O1", "pane")
	eng := e.str("roles", "O1", "engine")
	t.Logf("O1 engine=%s", eng)
	g, _ := parseEngine(eng)
	argv := "codex --no-daemon --model " + g.model + " -c model_auto_compact_token_limit=" + strconv.Itoa(codexCompactLimit(g, 50))
	t.Setenv("FAKE_PROC_ARGV", o1+"="+argv)
	restart(e, restartOpt{})
	e.paneRowSet("w0:p1", "term_new_anchor", "shell", "sess-anchor")
	e.mustRun("rebind", "--team", id, "--confirm-session", "anchor=sess-anchor")
	eq(t, e.str("roles", "O1", "native_compact_pct"), "50", "进程仍带注入参数时保留比例")
}

func TestRebindAndStatusFlagLostLaunchArgs(t *testing.T) {
	e, id := rebindSetup(t, true, true)
	o1 := e.str("roles", "O1", "pane")
	t.Setenv("FAKE_PROC_ARGV", o1+"=codex resume sess-owner")
	restart(e, restartOpt{})
	e.paneRowSet("w0:p1", "term_new_anchor", "shell", "sess-anchor")
	pre := e.mustRun("rebind", "--team", id, "--preflight", "--confirm-session", "anchor=sess-anchor")
	has(t, pre, "O1 的进程与编组记录的启动参数不一致：model_mismatch(未带 --model)", "预检提示模型丢失")
	has(t, pre, "codex resume", "给出按原参数接回原会话的命令")
	has(t, pre, "sess-owner", "命令接回原会话")
	e.mustRun("rebind", "--team", id, "--confirm-session", "anchor=sess-anchor")
	eq(t, e.str("roles", "O1", "native_compact_pct"), "<nil>", "进程没带注入参数时记 0")
	has(t, e.mustRun("status", "--team", id), "model_mismatch(未带 --model)", "status 标出模型不一致")
}

// cc/agy 的注入在环境变量里：按 ps 读到的环境取比例。
func TestObserveProcessReadsInjectedEnv(t *testing.T) {
	newEnv(t)
	a := &app{rt: herdr.Runtime{}}
	for _, c := range []struct{ engine, argv, env string }{
		// 前台进程组里 MCP 等子进程可能排在前面：只认程序名相符的 agent。
		{"cc/haiku", "caffeinate -i -t 300|/opt/mcp/server --mcp|/usr/local/bin/claude --dangerously-skip-permissions --model haiku", "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=40"},
		{"agy/gemini-4-neon-medium", "agy --model gemini-4-neon-medium", "AGY_CLI_AUTO_COMPACT_OVERRIDE=40%"},
	} {
		t.Setenv("FAKE_PROC_ARGV", "w9:p9="+c.argv)
		fakeProcEnv(t, c.env)
		o := a.observeProcess(&Role{Engine: c.engine, Pane: "w9:p9"})
		eq(t, o.pct, 40, c.engine+" 从环境变量读到比例")
		eq(t, len(launchDrift(&Role{Engine: c.engine}, "worker", o)), 0, c.engine+" 参数齐全")
		fakeProcEnv(t, "")
		eq(t, a.observeProcess(&Role{Engine: c.engine, Pane: "w9:p9"}).pct, 0, c.engine+" 环境里没有就是未注入")
	}
}

// Rex：Nakama 自己用原参数接回的成员，提交时保留实际注入的比例。
func TestRexRebindKeepsResumedNativeCompact(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	anchor := e.rexTeamMap(t, id)["anchor"].(map[string]any)["pane_id"]
	e.rexEditState(func(st *fakeRexState) { // 真实重启后成员 block 的顶层进程换了：terminal 变化，需要提交重绑
		for _, b := range st.Blocks {
			if b.ID != anchor {
				b.Pid += 100
			}
		}
	})
	e.mustRun("rebind", "--team", id)
	m := e.rexTeamMap(t, id)
	eq(t, fmt.Sprint(len(m["rebinds"].([]any))), "1", "重绑已提交")
	for rn, v := range m["roles"].(map[string]any) {
		r := v.(map[string]any)
		eng := r["engine"].(string)
		g, _ := parseEngine(eng)
		want := g.injectedPct(launchCompactPct(thresholdKey(kindOf(rn), eng), eng))
		got := 0
		if f, ok := r["native_compact_pct"].(float64); ok {
			got = int(f)
		}
		eq(t, got, want, rn+" 保留接回时注入的比例")
	}
}

// #146：codex/agy 首条 prompt 前启动观测 session 为空是正常的，只允许补全为观测到的 session；
// terminal 变化、或其他引擎、或启动 session 已非空，仍拒绝，且报错列出漂移字段。
func TestLaunchSessionFillOnlyForSessionAfterPrompt(t *testing.T) {
	tm := &Team{Roles: map[string]*Role{
		"W1": {Engine: "agy/gemini-4-neon-medium"},
		"A1": {Engine: "cc/haiku"},
	}}
	launch := Ident{TerminalID: "pid:1", PaneID: "w0:p2", Kind: "agy"}
	seen := Ident{TerminalID: "pid:1", PaneID: "w0:p2", Kind: "agy", Session: "uuid-1"}
	got, ok := launchSessionFill(tm, "W1", launch, seen)
	eq(t, ok, true, "agy 启动 session 为空时接受补全")
	eq(t, got.Session, "uuid-1", "补全为观测到的 session")
	_, ok = launchSessionFill(tm, "A1", Ident{TerminalID: "pid:1", PaneID: "w0:p2", Kind: "claude"}, Ident{TerminalID: "pid:1", PaneID: "w0:p2", Kind: "claude", Session: "uuid-2"})
	eq(t, ok, false, "cc 等非 sessionAfterPrompt 引擎仍严格比较")
	_, ok = launchSessionFill(tm, "W1", Ident{TerminalID: "pid:1", PaneID: "w0:p2", Kind: "agy", Session: "old"}, seen)
	eq(t, ok, false, "启动 session 已非空：严格比较")
	moved := seen
	moved.TerminalID = "pid:2"
	_, ok = launchSessionFill(tm, "W1", launch, moved)
	eq(t, ok, false, "terminal 变化仍拒绝")
	eq(t, identDiff(launch, moved), `terminal pid:1→pid:2, session ""→uuid-1`, "报错列出漂移字段")
}

// #146 端到端：agy 启动观测 session 为空，init 前已观测到 session，首次冻结补全为观测值并 init 成功。
func TestAgyFirstFreezeFillsObservedSession(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--worker", "agy/gemini-4-neon-medium")
	id := e.teamID()
	eq(t, e.str("roles", "W1", "launch_identity", "session"), "", "启动观测 session 为空")
	e.rowSet(e.str("roles", "W1", "name"), e.str("roles", "W1", "pane"), e.str("roles", "W1", "launch_identity", "terminal_id"), "agy", "sess-agy")
	e.mustRun("init", "--team", id)
	eq(t, e.str("roles", "W1", "identity", "session"), "sess-agy", "冻结为观测到的 session")
	eq(t, e.str("phase"), "initialized", "init 成功")
}
