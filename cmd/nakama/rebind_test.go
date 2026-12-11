package main

import (
	"bufio"
	"bytes"
	"fmt"
	"github.com/forsakesoul/herdr-nakama/internal/runtime/herdr"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// 重绑测试只使用假 herdr（NAKAMA_FAKE_HERDR_LOG 的 argv 记录与 .names 行表），不触碰真实编组或 ~/.local/state。
// 假 herdr 的 rename 在 NAKAMA_FAKE_RENAME_INPLACE 下就地改名，与真实 Herdr 行为一致。

// rebindSetup：up + init 得到稳定组。owner（codex，native）与 worker（pi，手动 rename）的 session 先经第二次 init 回填。
// withWorkerSession=false 时 worker 的记录 session 保持为空，用于验证 --confirm-session 路径。
// anchorIdentity=true 时锚点先登记为 agent（kind shell），用于验证有 Identity 的锚点规则。
func rebindSetup(t *testing.T, withWorkerSession, anchorIdentity bool) (*tenv, string) {
	t.Helper()
	e := newEnv(t)
	t.Setenv("NAKAMA_FAKE_RENAME_INPLACE", "1")
	if anchorIdentity {
		e.paneRowSet("w0:p1", "term_w0:p1", "shell", "")
	}
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	e.rowSet(e.str("roles", "O1", "name"), e.str("roles", "O1", "pane"), e.str("roles", "O1", "identity", "terminal_id"), "codex", "sess-owner")
	if withWorkerSession {
		e.rowSet(e.str("roles", "W1", "name"), e.str("roles", "W1", "pane"), e.str("roles", "W1", "identity", "terminal_id"), "pi", "sess-worker")
	}
	e.mustRun("init", "--team", id)
	if anchorIdentity {
		e.paneRowSet("w0:p1", "term_w0:p1", "shell", "sess-anchor")
	}
	eq(t, e.str("phase"), "initialized", "setup 应得到稳定组")
	return e, id
}

type restartOpt struct {
	auto     bool              // 任务名改为 Bridge 自动名（否则清空）
	sessions map[string]string // 覆盖观测 session（缺省沿用记录）
	skip     map[string]bool   // 本次保持不变的角色（用于混合变化）
}

// restart 模拟 Herdr/电脑重启：pane、kind 与 session 保持，terminal 全部改变，任务名清空或改为 Bridge 自动名。
// 锚点 terminal 由调用方另行通过 FAKE_ANCHOR_TERM 设置。
func restart(e *tenv, o restartOpt) {
	cwd := e.str("cwd")
	for _, rn := range []string{"O1", "W1"} {
		if o.skip[rn] {
			continue
		}
		pane := e.str("roles", rn, "pane")
		name := e.str("roles", rn, "name")
		kind := e.str("roles", rn, "identity", "kind")
		sess := e.str("roles", rn, "identity", "session")
		if s, ok := o.sessions[rn]; ok {
			sess = s
		}
		newTerm := "term_new_" + pane
		key := "@" + pane
		if o.auto {
			key = bridgeAutoName(cwd, newTerm)
		}
		e.rowDel(name)
		e.rowDel("@" + pane)
		e.rowSet(key, pane, newTerm, kind, sess)
	}
}

// stateAt 读取状态中的嵌套值；整数路径元素按数组下标取值（e.str 只支持对象键）。
func stateAt(e *tenv, path ...any) string {
	var cur any = e.state()
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, ok := cur.(map[string]any)
			if !ok {
				return "<bad>"
			}
			cur = m[k]
		case int:
			l, ok := cur.([]any)
			if !ok || k >= len(l) {
				return "<bad>"
			}
			cur = l[k]
		}
	}
	if cur == nil {
		return "" // 省略的 omitempty 字段按空读取
	}
	if s, ok := cur.(string); ok {
		return s
	}
	return fmt.Sprint(cur)
}

func readState(t *testing.T, e *tenv) []byte {
	t.Helper()
	b, err := os.ReadFile(e.stateFile())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// rebindInProc 在进程内执行 rebind 并允许注入钩子；假 herdr 仍是独立子进程。
func (e *tenv) rebindInProc(hook func(a *app), args ...string) (error, string) {
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, root: e.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader(""))}
	if hook != nil {
		hook(a)
	}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	err := a.cmdRebind(args)
	a.unlockAll()
	return err, out.String() + errb.String()
}

func rowKeyFor(rows []nameRow, pane string) string {
	for _, r := range rows {
		if r.pane == pane {
			return r.key
		}
	}
	return ""
}

func TestRebindRestartedStableTeam(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	ownerPane, workerPane := e.str("roles", "O1", "pane"), e.str("roles", "W1", "pane")
	ownerName, workerName := e.str("roles", "O1", "name"), e.str("roles", "W1", "name")
	origOwnerTerm := e.str("roles", "O1", "identity", "terminal_id")
	restart(e, restartOpt{})
	t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
	before := readState(t, e)
	renames := e.count("agent", "rename")

	ok, out := e.run("rebind", "--team", id)
	if ok {
		t.Fatalf("锚点 terminal 变化但未确认，应拒绝：\n%s", out)
	}
	has(t, out, "--confirm-anchor term_new_anchor", "给出精确确认参数")
	eq(t, string(readState(t, e)), string(before), "缺确认时状态字节不变")
	eq(t, e.count("agent", "rename"), renames, "缺确认时零 rename")

	e.mustRun("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
	eq(t, e.count("agent", "rename")-renames, 2, "两角色各 rename 一次")
	eq(t, e.str("roles", "O1", "identity", "terminal_id"), "term_new_"+ownerPane, "owner identity 已更新")
	eq(t, e.str("roles", "W1", "identity", "terminal_id"), "term_new_"+workerPane, "worker identity 已更新")
	eq(t, e.str("roles", "O1", "launch_identity", "terminal_id"), origOwnerTerm, "launch_identity 保留历史")
	eq(t, e.str("anchor", "terminal_id"), "term_new_anchor", "锚点 terminal 已更新")
	eq(t, e.str("team_rev"), "2", "提交后 team_rev+1")
	eq(t, e.str("schema_version"), "5", "写出当前 schema")
	eq(t, e.str("rebind_pending"), "<nil>", "计划已清除")
	eq(t, stateAt(e, "rebinds", 0, "result"), "committed", "审计记录 committed")
	eq(t, stateAt(e, "rebinds", 0, "anchor_new_terminal"), "term_new_anchor", "审计记录锚点新值")
	rows := readRows(e.names())
	eq(t, rowKeyFor(rows, ownerPane), ownerName, "owner 名称已改回角色名")
	eq(t, rowKeyFor(rows, workerPane), workerName, "worker 名称已改回角色名")

	// 第二次执行：完整 no-op，不增 rev，不加审计，不写状态。
	settled := readState(t, e)
	out2 := e.mustRun("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
	has(t, out2, "无需重绑", "重复执行为 no-op")
	eq(t, string(readState(t, e)), string(settled), "no-op 不改动状态字节")
	eq(t, e.str("team_rev"), "2", "no-op 不增 rev")

	st := e.mustRun("status", "--team", id)
	has(t, st, "binding=bound", "重绑后两角色均为 bound")
	hasNot(t, st, "candidate", "重绑后不再有候选")
}

func TestRebindRenameModes(t *testing.T) {
	// 任务名为空与为 Bridge 精确自动名都可改回。
	for name, auto := range map[string]bool{"清空": false, "Bridge 自动名": true} {
		t.Run(name, func(t *testing.T) {
			e, id := rebindSetup(t, true, false)
			restart(e, restartOpt{auto: auto})
			e.mustRun("rebind", "--team", id)
			eq(t, e.str("roles", "O1", "identity", "terminal_id"), "term_new_"+e.str("roles", "O1", "pane"), "owner 已绑定")
			has(t, e.mustRun("status", "--team", id), "binding=bound", "绑定有效")
		})
	}
}

func TestRebindRefusalsWriteNothing(t *testing.T) {
	cases := map[string]struct {
		withWorkerSession bool
		restart           restartOpt
		mutate            func(e *tenv, ownerPane, workerPane string)
		extra             []string
		want              string
	}{
		"他人占用的名称": {true, restartOpt{}, func(e *tenv, p, _ string) {
			e.rowDel("@" + p)
			e.rowSet("other-name", p, "term_new_"+p, "codex", "sess-owner")
		}, nil, "当前名称"},
		"目标任务名被其它 pane 占用": {true, restartOpt{}, func(e *tenv, _, _ string) {
			e.rowSet(e.str("roles", "O1", "name"), "w0:p99", "term_x", "claude", "")
		}, nil, "已被其它 pane 占用"},
		"session 漂移伴随 terminal 变化": {true, restartOpt{sessions: map[string]string{"O1": "sess-other"}}, func(*tenv, string, string) {}, nil, "证据不足"},
		"kind 变化": {true, restartOpt{}, func(e *tenv, p, _ string) {
			e.rowDel("@" + p)
			e.rowSet("@"+p, p, "term_new_"+p, "claude", "sess-owner")
		}, nil, "kind 变化"},
		"agent get 失败（角色不可观测）": {true, restartOpt{}, func(e *tenv, p, _ string) {
			e.rowDel("@" + p)
		}, nil, "无法观测"},
		"记录 session 非空时确认值不一致": {true, restartOpt{}, func(*tenv, string, string) {}, []string{"--confirm-session", "owner=sess-wrong"}, "不一致"},
		"确认值与观测不一致":            {false, restartOpt{sessions: map[string]string{"W1": "sess-worker"}}, func(*tenv, string, string) {}, []string{"--confirm-session", "worker=sess-wrong"}, "不一致"},
		"确认参数指向不存在的角色":         {true, restartOpt{}, func(*tenv, string, string) {}, []string{"--confirm-session", "advisor=sess-x"}, "未被使用"},
		"锚点确认值不一致":             {true, restartOpt{}, func(*tenv, string, string) {}, []string{"--confirm-anchor", "term_wrong"}, "不一致"},
		"工作区上下文不一致": {true, restartOpt{}, func(e *tenv, _, _ string) {
			e.stateSet(func(m map[string]any) { m["anchor"].(map[string]any)["workspace_id"] = "w9" })
		}, nil, "workspace/tab/cwd 与编组记录不一致"},
		"部分角色不满足（worker kind 变化，owner 本可重绑）": {true, restartOpt{}, func(e *tenv, _, workerPane string) {
			e.rowDel(e.str("roles", "W1", "name"))
			e.rowDel("@" + workerPane)
			e.rowSet("@"+workerPane, workerPane, "term_new_"+workerPane, "claude", "sess-worker")
		}, nil, "kind 变化"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e, id := rebindSetup(t, c.withWorkerSession, false)
			restart(e, c.restart)
			t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
			c.mutate(e, e.str("roles", "O1", "pane"), e.str("roles", "W1", "pane"))
			before, renames := readState(t, e), e.count("agent", "rename")
			args := append([]string{"rebind", "--team", id}, c.extra...)
			if !containsArg(c.extra, "--confirm-anchor") {
				args = append(args, "--confirm-anchor", "term_new_anchor")
			}
			ok, out := e.run(args...)
			if ok {
				t.Fatalf("应拒绝：\n%s", out)
			}
			has(t, out, c.want, "拒绝原因")
			eq(t, string(readState(t, e)), string(before), "拒绝时状态字节不变")
			eq(t, e.count("agent", "rename"), renames, "拒绝时零 rename")
		})
	}
}

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func TestRebindRequiresSessionConfirmation(t *testing.T) {
	e, id := rebindSetup(t, false, false) // worker 记录 session 为空
	restart(e, restartOpt{sessions: map[string]string{"W1": "sess-worker"}})
	t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
	before, renames := readState(t, e), e.count("agent", "rename")

	ok, out := e.run("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
	if ok {
		t.Fatalf("记录 session 为空，缺确认应拒绝：\n%s", out)
	}
	has(t, out, "--confirm-session W1=sess-worker", "输出精确确认参数")
	eq(t, string(readState(t, e)), string(before), "零状态写入")
	eq(t, e.count("agent", "rename"), renames, "零 rename")

	e.mustRun("rebind", "--team", id, "--confirm-anchor", "term_new_anchor", "--confirm-session", "worker=sess-worker")
	eq(t, e.str("roles", "W1", "identity", "session"), "sess-worker", "确认后 session 写入 identity")
	eq(t, e.str("roles", "W1", "launch_identity", "session"), "", "launch_identity 历史不变")
}

func TestRebindAnchorWithIdentity(t *testing.T) {
	e, id := rebindSetup(t, true, true)
	restart(e, restartOpt{})
	e.paneRowSet("w0:p1", "term_new_anchor", "shell", "sess-anchor")
	ok, out := e.run("rebind", "--team", id)
	if ok {
		t.Fatalf("锚点有 identity 且 session 为空时应要求确认：\n%s", out)
	}
	has(t, out, "--confirm-session anchor=sess-anchor", "锚点 session 确认参数")
	e.mustRun("rebind", "--team", id, "--confirm-session", "anchor=sess-anchor")
	eq(t, e.str("anchor", "identity", "terminal_id"), "term_new_anchor", "锚点 identity 已更新")
	eq(t, e.str("anchor", "identity", "session"), "sess-anchor", "锚点 session 已确认")
}

func TestRebindMixedTerminalChanges(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	restart(e, restartOpt{skip: map[string]bool{"W1": true}})
	ownerRenames := e.count("agent", "rename")
	e.mustRun("rebind", "--team", id)
	eq(t, e.count("agent", "rename")-ownerRenames, 1, "只有 owner 需要改名")
	eq(t, e.str("roles", "W1", "identity", "terminal_id"), "term_"+e.str("roles", "W1", "pane"), "未变化的 worker 保持原 identity")
	eq(t, e.str("team_rev"), "2", "混合变化仍提交一次")
}

func TestRebindPreflightWritesNothing(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	restart(e, restartOpt{})
	t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
	before, renames := readState(t, e), e.count("agent", "rename")
	out := e.mustRun("rebind", "--team", id, "--preflight", "--confirm-anchor", "term_new_anchor")
	has(t, out, "预检通过", "只读预检通过")
	eq(t, string(readState(t, e)), string(before), "预检不写状态")
	eq(t, e.count("agent", "rename"), renames, "预检不 rename")
}

func TestRebindRefusesUnstableStates(t *testing.T) {
	cases := map[string]func(e *tenv){
		"phase 为 changing": func(e *tenv) { e.stateSet(func(m map[string]any) { m["phase"] = "changing" }) },
		"已 stale": func(e *tenv) {
			e.stateSet(func(m map[string]any) { dig(m, "roles", "O1").(map[string]any)["stale"] = true })
		},
		"存在 pending": func(e *tenv) {
			e.stateSet(func(m map[string]any) {
				m["pending"] = map[string]any{"op_id": "1", "role": "O1", "step": "prompt", "delivery": "UNKNOWN"}
			})
		},
		"角色未初始化": func(e *tenv) {
			e.stateSet(func(m map[string]any) { dig(m, "roles", "W1").(map[string]any)["inited"] = false })
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			e, id := rebindSetup(t, true, false)
			restart(e, restartOpt{})
			t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
			mutate(e)
			before, renames := readState(t, e), e.count("agent", "rename")
			ok, _ := e.run("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
			if ok {
				t.Fatal("不稳定状态应拒绝")
			}
			eq(t, string(readState(t, e)), string(before), "拒绝时状态字节不变")
			eq(t, e.count("agent", "rename"), renames, "拒绝时零 rename")
		})
	}
}

func TestRebindPartialFailuresKeepPendingAndNeverBlindRollback(t *testing.T) {
	// 两角色均需改名（Bridge 自动名），锚点已确认；每个子用例在失败点之后用无注入的命令对账。
	prepare := func(t *testing.T) (*tenv, string, string) {
		e, id := rebindSetup(t, true, false)
		origOwnerTerm := e.str("roles", "O1", "identity", "terminal_id")
		restart(e, restartOpt{auto: true})
		t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
		return e, id, origOwnerTerm
	}
	t.Run("第二个 rename 失败：pending 保留、非零、不回滚，重跑只补剩余步骤", func(t *testing.T) {
		e, id, origOwnerTerm := prepare(t)
		base := e.count("agent", "rename")
		t.Setenv("NAKAMA_FAKE_RENAME_FAIL_AT", strconv.Itoa(base+2)) // owner 为 base+1，worker 为 base+2
		ok, out := e.run("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
		if ok {
			t.Fatalf("第二步失败应非零：\n%s", out)
		}
		eq(t, stateAt(e, "rebind_pending", "steps", 0, "result"), "done", "第一步已复核")
		eq(t, stateAt(e, "rebind_pending", "steps", 1, "result"), "started", "第二步保留 started")
		eq(t, e.str("roles", "O1", "identity", "terminal_id"), origOwnerTerm, "未提交前 identity 仍为记录值")
		t.Setenv("NAKAMA_FAKE_RENAME_FAIL_AT", "")
		e.mustRun("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
		eq(t, e.count("agent", "rename")-base, 3, "owner 一次 + worker 失败一次 + 重跑一次")
		eq(t, e.str("team_rev"), "2", "最终提交一次")
	})
	t.Run("rename 已生效但返回错误：重跑时按观测判定已完成，不重发", func(t *testing.T) {
		e, id, _ := prepare(t)
		base := e.count("agent", "rename")
		t.Setenv("NAKAMA_FAKE_RENAME_APPLY_ERR_AT", strconv.Itoa(base+1))
		ok, out := e.run("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
		if ok {
			t.Fatalf("返回错误应非零：\n%s", out)
		}
		eq(t, stateAt(e, "rebind_pending", "steps", 0, "result"), "started", "未确认的 rename 保留 started")
		t.Setenv("NAKAMA_FAKE_RENAME_APPLY_ERR_AT", "")
		e.mustRun("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
		eq(t, e.count("agent", "rename")-base, 2, "owner 生效一次不重发 + worker 一次")
	})
	t.Run("中断信号：在 rename 前停止，计划保留，重跑完成", func(t *testing.T) {
		e, id, _ := prepare(t)
		hook := func(a *app) {
			a.hookBeforeRename = func(role string) {
				if role == "O1" {
					a.stop.Store(true)
				}
			}
		}
		err, _ := e.rebindInProc(hook, "--team", id, "--confirm-anchor", "term_new_anchor")
		if err == nil {
			t.Fatal("信号后应非零")
		}
		eq(t, stateAt(e, "rebind_pending", "steps", 0, "result"), "", "信号时 owner 未开始")
		e.mustRun("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
		eq(t, e.str("team_rev"), "2", "重跑完成提交")
	})
	t.Run("预检后到提交前身份漂移：不提交，discard 后按当前观测重新绑定", func(t *testing.T) {
		e, id, origOwnerTerm := prepare(t)
		ownerName, ownerPane := e.str("roles", "O1", "name"), e.str("roles", "O1", "pane")
		hook := func(a *app) {
			a.hookBeforeCommit = func() { e.rowSet(ownerName, ownerPane, "term_drift", "codex", "sess-owner") }
		}
		err, _ := e.rebindInProc(hook, "--team", id, "--confirm-anchor", "term_new_anchor")
		if err == nil {
			t.Fatal("提交前漂移应拒绝提交")
		}
		eq(t, e.str("roles", "O1", "identity", "terminal_id"), origOwnerTerm, "漂移时 identity 不变")
		e.mustRun("rebind", "--team", id, "--discard-pending")
		eq(t, e.str("rebind_pending"), "<nil>", "计划已放弃")
		e.mustRun("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
		eq(t, e.str("roles", "O1", "identity", "terminal_id"), "term_drift", "按当前观测重新绑定")
	})
	t.Run("Bridge 在途自动命名：rename 后复核失败，重跑时允许再次改回", func(t *testing.T) {
		e, id, _ := prepare(t)
		workerName, workerPane := e.str("roles", "W1", "name"), e.str("roles", "W1", "pane")
		hook := func(a *app) {
			a.hookAfterRename = func(role string) {
				if role == "W1" {
					// 模拟 Bridge 在改名之后又自动命名：先删除该 pane 的既有行，避免同 pane 出现两行。
					e.rowDel(workerName)
					e.rowSet(bridgeAutoName(e.str("cwd"), "term_new_"+workerPane), workerPane, "term_new_"+workerPane, "pi", "sess-worker")
				}
			}
		}
		err, _ := e.rebindInProc(hook, "--team", id, "--confirm-anchor", "term_new_anchor")
		if err == nil {
			t.Fatal("Bridge 竞争后复核应失败")
		}
		eq(t, stateAt(e, "rebind_pending", "steps", 1, "result"), "started", "worker 保留 started")
		e.mustRun("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
		eq(t, e.str("team_rev"), "2", "重跑完成提交")
		has(t, e.mustRun("status", "--team", id), "binding=bound", "最终绑定有效")
	})
	t.Run("保存失败：非零且不 rename", func(t *testing.T) {
		e, id, _ := prepare(t)
		teams := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "teams")
		renames := e.count("agent", "rename")
		hook := func(a *app) {
			a.hookBeforeRename = func(role string) {
				// 把 teams 目录换成普通文件：后续保存的目录创建失败。
				os.Rename(teams, teams+".bak")
				os.WriteFile(teams, []byte("x"), 0o600)
			}
		}
		err, _ := e.rebindInProc(hook, "--team", id, "--confirm-anchor", "term_new_anchor")
		os.Remove(teams)
		os.Rename(teams+".bak", teams)
		if err == nil {
			t.Fatal("保存失败应非零")
		}
		eq(t, e.count("agent", "rename"), renames, "保存失败时未 rename")
	})
}

func TestRebindDiscardWithoutPlanRefused(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	restart(e, restartOpt{})
	t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
	e.mustFail("rebind", "--team", id, "--discard-pending")
	e.mustRun("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
	eq(t, stateAt(e, "rebinds", 0, "result"), "committed", "已提交的记录仍保留")
}

func TestRebindCLIUsage(t *testing.T) {
	e := newEnv(t)
	for _, args := range [][]string{
		{"rebind"},
		{"rebind", "--team", "x", "--preflight", "--discard-pending"},
		{"rebind", "--team", "x", "--confirm-session", "bogus=1"},
		{"rebind", "--team", "x", "--confirm-session", "owner"},
		{"rebind", "--team", "x", "--confirm-session", "owner=1", "--confirm-session", "owner=2"},
	} {
		if ok, _ := e.run(args...); ok {
			t.Fatalf("%v 应非零", args)
		}
	}
	// 不存在的编组：非零且不创建任何状态文件。
	if ok, _ := e.run("rebind", "--team", "task_missing"); ok {
		t.Fatal("不存在的编组应非零")
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "teams", "task_missing.json")); err == nil {
		t.Fatal("不应创建状态文件")
	}
}

func TestStatusAndInitHintsAreReadOnly(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	restart(e, restartOpt{})
	t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
	before := readState(t, e)
	st := e.mustRun("status", "--team", id)
	has(t, st, "binding=candidate", "status 标注候选")
	has(t, st, "rebind --team", "status 提示可能需要 rebind")
	eq(t, string(readState(t, e)), string(before), "status 不写状态")

	ok, out := e.run("init", "--team", id)
	if ok {
		t.Fatal("候选状态下 init 应拒绝")
	}
	has(t, out, "rebind", "init 提示显式 rebind")
	eq(t, string(readState(t, e)), string(before), "init 拒绝不写状态（不标 stale）")
}

func TestRoleCandidateHintWithoutAnchorChange(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	restart(e, restartOpt{}) // 锚点 terminal 不变，只有角色变化
	before := readState(t, e)
	ok, out := e.run("init", "--team", id)
	if ok {
		t.Fatal("角色候选下 init 应拒绝")
	}
	has(t, out, "可能需要显式 rebind", "角色候选提示")
	hasNot(t, out, "stale", "候选不标 stale")
	eq(t, string(readState(t, e)), string(before), "init 拒绝不写状态")
}

func TestStateSchemaCompatibility(t *testing.T) {
	t.Run("写出当前 schema", func(t *testing.T) {
		e, _ := rebindSetup(t, true, false)
		eq(t, e.str("schema_version"), "5", "新写出的状态为当前 schema")
	})
	t.Run("schema 1 无 rebind 字段仍可读取，保存后升级", func(t *testing.T) {
		e, id := rebindSetup(t, true, false)
		e.stateSet(func(m map[string]any) {
			m["schema_version"] = 1
			toLegacy(m)
			delete(m, "rebinds")
			delete(m, "task_dir")
		})
		e.mustRun("status", "--team", id)
		e.mustRun("init", "--team", id)
		eq(t, e.str("schema_version"), "5", "保存后升级")
	})
	t.Run("schema 1 携带 rebind 字段视为损坏", func(t *testing.T) {
		e, id := rebindSetup(t, true, false)
		e.stateSet(func(m map[string]any) { m["schema_version"] = 1; m["rebinds"] = []any{} })
		has(t, e.mustFail("status", "--team", id), "校验失败", "拒绝损坏状态")
	})
	t.Run("未知 schema 拒绝", func(t *testing.T) {
		e, id := rebindSetup(t, true, false)
		e.stateSet(func(m map[string]any) { m["schema_version"] = schemaVersion + 1 })
		has(t, e.mustFail("status", "--team", id), "校验失败", "拒绝未知 schema")
	})
}

// retireSetup：两个 Worker 的稳定组（owner codex，worker pi），三个成员的 session 都已回填。
func retireSetup(t *testing.T) (*tenv, string) {
	t.Helper()
	e := newEnv(t)
	t.Setenv("NAKAMA_FAKE_RENAME_INPLACE", "1")
	e.config("normal")
	e.mustRun("up", "--workers", "2")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	for rn, sess := range map[string]string{"W1": "sess-w1", "W2": "sess-w2"} {
		e.rowSet(e.str("roles", rn, "name"), e.str("roles", rn, "pane"), e.str("roles", rn, "identity", "terminal_id"), "pi", sess)
	}
	e.rowSet(e.str("roles", "O1", "name"), e.str("roles", "O1", "pane"), e.str("roles", "O1", "identity", "terminal_id"), "codex", "sess-owner")
	e.mustRun("init", "--team", id)
	eq(t, e.str("phase"), "initialized", "setup 应得到稳定组")
	return e, id
}

// 重启后一个 Worker 的 pane 已不存在：不带 --retire 时整组拒绝并提示；带 --retire 时停用它，其余成员照常重绑。
// 重启后锚点 terminal 已变，drop 无法单独执行，所以这是找回编组的唯一路径。
func TestRebindRetiresLostMember(t *testing.T) {
	e, id := retireSetup(t)
	w2Name, w2Pane := e.str("roles", "W2", "name"), e.str("roles", "W2", "pane")
	restart(e, restartOpt{})
	e.rowDel(w2Name)
	e.rowDel("@" + w2Pane)
	t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
	before, renames, rev := readState(t, e), e.count("agent", "rename"), e.str("team_rev")

	ok, out := e.run("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
	if ok {
		t.Fatalf("W2 不可观测时应拒绝：\n%s", out)
	}
	has(t, out, "--retire W2", "提示可停用丢失的成员")
	eq(t, string(readState(t, e)), string(before), "拒绝时状态字节不变")
	eq(t, e.count("agent", "rename"), renames, "拒绝时零 rename")

	out = e.mustRun("rebind", "--team", id, "--confirm-anchor", "term_new_anchor", "--retire", "W2")
	has(t, out, "init --team", "提示投递 [TEAM_UPDATE]")
	eq(t, e.str("roles", "W2"), "<nil>", "W2 已移出在册")
	eq(t, stateAt(e, "retired", 0, "name"), w2Name, "W2 记入停用")
	eq(t, stateAt(e, "retired", 0, "op"), "rebind", "停用来源为 rebind")
	eq(t, e.str("roles", "W1", "identity", "terminal_id"), "term_new_"+e.str("roles", "W1", "pane"), "W1 已重绑")
	eq(t, e.str("anchor", "terminal_id"), "term_new_anchor", "锚点已更新")
	eq(t, e.str("roles", "O1", "team_update_pending"), "true", "在册成员待收 [TEAM_UPDATE]")
	eq(t, stateAt(e, "rebinds", 0, "retire", 0), "W2", "审计记录停用成员")
	eq(t, e.str("rebind_pending"), "<nil>", "计划已清除")
	if r, _ := strconv.Atoi(rev); e.str("team_rev") != strconv.Itoa(r+1) {
		t.Fatalf("team_rev 应只加一：%s → %s", rev, e.str("team_rev"))
	}
	st := e.mustRun("status", "--team", id)
	hasNot(t, st, "candidate", "重绑后不再有候选")
}

func TestRebindRetireRefusalsWriteNothing(t *testing.T) {
	cases := map[string]struct {
		workers string
		retire  []string
		want    string
	}{
		"不能停用 Owner":    {"2", []string{"O1"}, "Owner"},
		"不能停用唯一 Worker": {"1", []string{"W1"}, "至少保留一个 Worker"},
		"不在册的成员":        {"2", []string{"W9"}, "不是编组在册成员"},
		"重复指定":          {"2", []string{"W2", "W2"}, "重复"},
		"停用后其余成员仍须满足预检": {"2", []string{"W1"}, "--retire W2"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var e *tenv
			var id string
			if c.workers == "1" {
				e, id = rebindSetup(t, true, false)
			} else {
				e, id = retireSetup(t)
				e.rowDel(e.str("roles", "W2", "name")) // W2 丢失；只停用 W1 时 W2 仍会让预检失败
				e.rowDel("@" + e.str("roles", "W2", "pane"))
			}
			restart(e, restartOpt{})
			t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
			before, renames := readState(t, e), e.count("agent", "rename")
			args := []string{"rebind", "--team", id, "--confirm-anchor", "term_new_anchor"}
			for _, k := range c.retire {
				args = append(args, "--retire", k)
			}
			ok, out := e.run(args...)
			if ok {
				t.Fatalf("应拒绝：\n%s", out)
			}
			has(t, out, c.want, "拒绝原因")
			eq(t, string(readState(t, e)), string(before), "拒绝时状态字节不变")
			eq(t, e.count("agent", "rename"), renames, "拒绝时零 rename")
		})
	}
}

// launched（add/swap 后待投）与 initialized 同样是稳定组：成员均已 init 时可重绑，phase 保持不变。
func TestRebindAcceptsLaunchedPhase(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	restart(e, restartOpt{})
	t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
	e.stateSet(func(m map[string]any) { m["phase"] = "launched" })
	e.mustRun("rebind", "--team", id, "--confirm-anchor", "term_new_anchor")
	eq(t, e.str("phase"), "launched", "rebind 不改 phase")
	eq(t, e.str("roles", "O1", "identity", "terminal_id"), "term_new_"+e.str("roles", "O1", "pane"), "launched 下 owner 已重绑")
}

// 非空 session 漂移若同时伴随 terminal 或任务名变化（重启式变化）证据不足：拒绝，即使给出确认值，也零写入。
func TestRebindSessionDriftWithTerminalChangeRefused(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	restart(e, restartOpt{sessions: map[string]string{"O1": "sess-other"}})
	t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
	before, renames := readState(t, e), e.count("agent", "rename")
	for _, extra := range [][]string{nil, {"--confirm-session", "O1=sess-other"}} {
		ok, out := e.run(append([]string{"rebind", "--team", id, "--confirm-anchor", "term_new_anchor"}, extra...)...)
		if ok {
			t.Fatalf("terminal/名称同时变化的 session 漂移应拒绝（extra=%v）：\n%s", extra, out)
		}
		has(t, out, "证据不足", "说明证据不足")
		eq(t, string(readState(t, e)), string(before), "拒绝时状态字节不变")
		eq(t, e.count("agent", "rename"), renames, "拒绝时零 rename")
	}
}

// 原 terminal 不变且任务名仍为原角色名时，session 漂移可经显式确认更新身份；phase 与 TeamUpdate 保留。
func TestRebindSessionDriftSameTerminalConfirmed(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	name, pane := e.str("roles", "O1", "name"), e.str("roles", "O1", "pane")
	term, kind := e.str("roles", "O1", "identity", "terminal_id"), e.str("roles", "O1", "identity", "kind")
	e.rowDel(name)
	e.rowDel("@" + pane)

	body := filepath.Join(e.root, "draft.md")
	if err := os.WriteFile(body, []byte("检查会话漂移\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	send := func(to string) []string {
		return []string{"send", "--team", id, "--task", "op_drift", "--to", to, "--title", "检查", "--file", body}
	}
	before, prompts := readState(t, e), e.count("agent", "prompt")
	preflight := "rebind --team " + id + " --preflight"
	t.Setenv("HERDR_PANE_ID", pane)
	e.rowSet(name, "w0:p99", term, kind, "sess-other")
	out := e.mustFail(send("W1")...)
	has(t, out, "发件人身份核验失败", "pane 变化时保留原核验错误")
	hasNot(t, out, "--preflight", "pane 变化不能按纯会话漂移恢复")

	e.rowSet(name, pane, term, kind, "sess-other")
	out = e.mustFail(send("W1")...)
	has(t, out, "发件人会话 ID 已漂移；消息已登记为 NOT_SENT（req=op_drift/O1-000）", "仅会话漂移的发件人：消息登记为 NOT_SENT")
	has(t, out, preflight, "发件人错误给出只读预检入口")
	has(t, out, "send --team "+id+" --resend 'op_drift/O1-000'", "重绑后在本 pane 补投")
	rows := readLedger(filepath.Join(e.str("task_dir"), "op_drift"))
	if len(rows) != 1 || rows[0].Delivery != "NOT_SENT" || rows[0].Note != "sender_identity_drift" || rows[0].Sender == nil || rows[0].Sender.Session != "sess-other" {
		t.Fatalf("台账应只有一行 NOT_SENT/sender_identity_drift 且 sender 记录观测身份：%+v", rows)
	}
	if _, err := os.Stat(rows[0].File); err != nil {
		t.Fatalf("消息正文应已落盘：%v", err)
	}
	has(t, e.mustFail("rules", "--team", id), preflight, "重读规则时同样给出恢复入口")
	// 重绑之前补投一律拒绝：显式 --resend、--wait-idle，以及不落账的 --no-deliver。
	e.mustFail("send", "--team", id, "--resend", "op_drift/O1-000")
	e.mustFail("send", "--team", id, "--resend", "op_drift/O1-000", "--wait-idle", "1s")
	e.mustFail(append(send("W1"), "--no-deliver")...)
	eq(t, len(readLedger(filepath.Join(e.str("task_dir"), "op_drift"))), 1, "上述拒绝不写台账")

	t.Setenv("HERDR_PANE_ID", e.str("roles", "W1", "pane"))
	out = e.mustFail(send("O1")...)
	has(t, out, "收件人 O1 会话绑定失配", "同一角色作为收件人时应明确指出对端")
	has(t, out, "req=op_drift/W1-000 delivery=NOT_SENT", "收件人核验失败时保留请求")
	eq(t, e.count("agent", "prompt"), prompts, "身份核验失败均未投递")

	out = e.mustFail("rebind", "--team", id, "--preflight")
	has(t, out, "--confirm-session O1=sess-other", "预检给出精确确认参数")
	eq(t, string(readState(t, e)), string(before), "投递失败与预检都不写编组状态")

	ok, out := e.run("rebind", "--team", id)
	if ok {
		t.Fatalf("未确认的 session 漂移应拒绝：\n%s", out)
	}
	has(t, out, "--confirm-session O1=sess-other", "给出精确确认参数")
	e.mustFail("rebind", "--team", id, "--confirm-session", "O1=wrong")
	eq(t, string(readState(t, e)), string(before), "错误确认不写入")
	original := e.str("roles", "O1", "identity", "session")
	e.rowSet(name, pane, term, kind, original)
	has(t, e.mustRun("status", "--team", id), "binding=bound", "瞬时观测恢复")
	eq(t, string(readState(t, e)), string(before), "瞬时漂移不写入")
	e.rowSet(name, pane, term, kind, "sess-other")
	e.mustRun("rebind", "--team", id, "--confirm-session", "O1=sess-other")
	eq(t, e.str("roles", "O1", "identity", "session"), "sess-other", "确认后身份更新为新 session")
	eq(t, e.str("roles", "O1", "identity", "terminal_id"), term, "terminal 不变")
	eq(t, e.str("phase"), "initialized", "rebind 不改 phase")
	has(t, e.mustRun("status", "--team", id), "binding=bound", "提交后绑定有效")
	prompts = e.count("agent", "prompt")
	st := e.mustRun("status", "--team", id)
	has(t, st, "task op_drift: messages=2 open=2", "未送达请求计入 open，补投提示不计入")
	has(t, st, "NOT_SENT op_drift/O1-000 O1→W1", "列出漂移发件人登记的请求")
	has(t, st, "NOT_SENT op_drift/W1-000 W1→O1", "列出未送达请求")
	has(t, st, "先确认原 send 已结束并重跑 status；仍为 NOT_SENT 时在 W1 的 pane 中运行", "NOT_SENT 先确认在途结束再补投")
	has(t, st, "--resend 'op_drift/W1-000'", "提示带引号的补投命令")
	eq(t, e.count("agent", "prompt"), prompts, "status 不投递")
	e.mustFail("send", "--team", id, "--resend", "op_drift/W1-000", "--wait-idle", "1s")
	eq(t, e.count("agent", "prompt"), prompts, "冻结旧身份的后台补投不驱动新会话")
	has(t, e.mustRun("send", "--team", id, "--resend", "op_drift/W1-000"), "delivery=SENT to=O1", "确认后可按原请求补投")
	t.Setenv("HERDR_PANE_ID", pane)
	has(t, e.mustRun("send", "--team", id, "--resend", "op_drift/O1-000"), "delivery=SENT to=W1", "重绑确认新会话后，漂移期间登记的消息可补投")
	has(t, e.mustRun(send("W1")...), "delivery=SENT to=W1", "确认后 Owner 可重新发件")
}

func TestRebindMissingCandidateTranscript(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	t.Setenv("CODEX_HOME", filepath.Join(e.root, ".codex"))
	pane := e.str("roles", "O1", "pane")
	e.rowSet(e.str("roles", "O1", "name"), pane, e.str("roles", "O1", "identity", "terminal_id"), "codex", "background")
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions/2026/11/30")
	path := filepath.Join(dir, "rollout-test-sess-owner.jsonl")
	writeFile(t, path, []byte("original session\n"))
	body := filepath.Join(e.root, "report.md")
	writeFile(t, body, []byte("done"))
	t.Setenv("HERDR_PANE_ID", e.str("roles", "W1", "pane"))
	out := e.mustFail("send", "--team", id, "--task", "drift", "--to", "O1", "--title", "report", "--file", body)
	has(t, out, "req=drift/W1-000 delivery=NOT_SENT", "身份漂移期间保留原回报")
	before := readState(t, e)
	args := []string{"rebind", "--team", id, "--preflight"}
	out = e.mustFail(args...)
	has(t, out, "候选 background 的原生记录：未找到", "候选没有记录")
	has(t, out, "冻结记录最后修改于", "原会话静默时给出可对照的时刻")
	hasNot(t, out, "--confirm-session O1=background", "不诱导确认后台 ID")

	t.Run("menu rejects before confirmation", func(t *testing.T) {
		e.anchorEnv(t)
		withTTY(t, true)
		renames := e.count("agent", "rename")
		ok, menu := e.pick("b\ny\n")
		if ok {
			t.Fatal("菜单预检应拒绝没有记录的候选")
		}
		hasNot(t, menu, "确认？[y/N]", "不应邀请用户确认已被拒绝的候选")
		has(t, menu, "无法核实候选 ID", "在菜单预检中解释拒绝原因")
		header := strings.Index(menu, "== rebind 预检")
		if header < 0 || strings.Index(menu, "候选 background 的原生记录") < header {
			t.Fatal("预检标题应在候选证据之前")
		}
		eq(t, string(readState(t, e)), string(before), "菜单拒绝时零状态写入")
		eq(t, e.count("agent", "rename"), renames, "菜单拒绝时零改名")
	})

	out = e.mustFail("rebind", "--team", id, "--confirm-session", "O1=background")
	has(t, out, "无法核实候选 ID", "安静的采样窗口也不能确认缺失记录的候选")
	eq(t, string(readState(t, e)), string(before), "保留原绑定")

	// 同步将 CLI 输出追加到模拟的 rollout，确保两次 stat 之间确有写入，不依赖定时器。
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err, out = e.rebindInProc(func(a *app) {
		a.stdout = io.MultiWriter(a.stdout, f)
	}, "--team", id, "--confirm-session", "O1=background")
	if err == nil {
		t.Fatal("活跃冻结记录且候选缺失，应拦下误确认")
	}
	has(t, out, "冻结记录继续增长", "检测真实文件增长")
	has(t, out, "--agent-session-id 'sess-owner' --session-start-source resume --seq", "纠正 Herdr 原会话")
	has(t, out, posixQuote(herdr.Bin())+" pane get '"+pane+"'", "要求回读实际 ID")
	hasNot(t, out, "--retire", "可恢复的漂移不推荐停用")
	eq(t, string(readState(t, e)), string(before), "拒绝错误确认时零写入")
	eq(t, e.count("pane", "report-agent-session"), 0, "不会自动改 Herdr")

	name, term := e.str("roles", "O1", "name"), e.str("roles", "O1", "identity", "terminal_id")
	e.rowSet(name, pane, term, "codex", "sess-owner")
	has(t, e.mustRun(args...), "预检通过", "上报回到原 ID 即恢复")
	eq(t, string(readState(t, e)), string(before), "无需重绑")
	has(t, e.mustRun("send", "--team", id, "--resend", "drift/W1-000"), "delivery=SENT", "原编号回报可以补投")

	e.rowSet(name, pane, term, "codex", "background")
	candidatePath := filepath.Join(dir, "rollout-test-background.jsonl")
	writeFile(t, candidatePath, []byte("candidate session\n"))
	out = e.mustFail(args...)
	has(t, out, "候选 background 的原生记录：存在", "真实候选记录可核对")
	has(t, out, "--confirm-session O1=background", "有候选记录仍需人工确认")
	// 候选记录在落计划后消失时，提交前和恢复旧计划时都须重新核对。
	err, out = e.rebindInProc(func(a *app) {
		a.hookBeforeCommit = func() {
			if err := os.Rename(candidatePath, candidatePath+".moved"); err != nil {
				t.Fatal(err)
			}
		}
	}, "--team", id, "--confirm-session", "O1=background")
	if err == nil {
		t.Fatal("提交前应拒绝消失的候选")
	}
	has(t, out, "无法核实候选 ID", "提交前复核")
	eq(t, e.str("roles", "O1", "identity", "session"), "sess-owner", "保留原绑定")
	pending := readState(t, e)
	out = e.mustFail("rebind", "--team", id)
	has(t, out, "无法核实候选 ID", "重试时重新核对原生记录")
	eq(t, string(readState(t, e)), string(pending), "未完成计划不变")
	if err := os.Rename(candidatePath+".moved", candidatePath); err != nil {
		t.Fatal(err)
	}
	e.mustRun("rebind", "--team", id)
	eq(t, e.str("roles", "O1", "identity", "session"), "background", "证据完整后提交先前明确确认的候选")
}

// 未完成的重绑计划存在时 init 必须在任何写入或 prompt 之前拒绝：状态字节不变、零 prompt。
func TestInitRefusesWhileRebindPending(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	e.stateSet(func(m map[string]any) {
		r := dig(m, "roles", "O1").(map[string]any)
		ident := r["identity"]
		step := map[string]any{"role": "O1", "pane": r["pane"], "name": r["name"], "rename": false, "old": ident, "new": ident}
		m["rebind_pending"] = map[string]any{"op_id": "op_x", "at": "2026-01-01T00:00:00Z", "steps": []any{step}, "anchor_old_terminal": "a", "anchor_new_terminal": "b"}
	})
	before, prompts := readState(t, e), e.count("agent", "prompt")
	ok, out := e.run("init", "--team", id)
	if ok {
		t.Fatalf("存在未完成重绑计划时 init 应拒绝：\n%s", out)
	}
	has(t, out, "rebind 计划", "说明未完成的重绑计划")
	eq(t, string(readState(t, e)), string(before), "拒绝时状态字节不变")
	eq(t, e.count("agent", "prompt"), prompts, "拒绝时零 prompt")
}

// 候选成员不能因为 #68 的解耦而被放行成 initialized。
func TestInitCandidateKeepsLaunched(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	restart(e, restartOpt{})
	e.stateSet(func(m map[string]any) { m["phase"] = "launched" })
	ok, out := e.run("init", "--team", id)
	if ok {
		t.Fatal("候选下 init 应非零")
	}
	eq(t, e.str("phase"), "launched", "phase 仍 launched")
	hasNot(t, out, "READY", "不输出 READY")
}

func TestStatusWaitingHintsRecipientBindingMismatch(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	body := filepath.Join(e.root, "draft.md")
	writeFile(t, body, []byte("正文\n"))
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单", "--file", body, "--reply", "async")

	st := e.mustRun("status", "--team", id)
	has(t, st, "task op_x: messages=1 open=1", "绑定正常时 WAITING 计入 open")
	hasNot(t, st, "绑定失配", "绑定正常不挂提示")

	restart(e, restartOpt{})
	st = e.mustRun("status", "--team", id)
	has(t, st, "task op_x: messages=1 open=1", "提示不改变 open 计数")
	has(t, st, "WAITING  op_x/O1-000 O1→W1 派单\n      收件人 W1 绑定失配（binding=candidate）：其回报会被发送端拒绝", "提示挂在 WAITING 行下面")
	has(t, st, "rebind --team "+id+" --preflight 核对", "提示给出预检命令")
}

// 发件人仅会话漂移：回报仍登记为 NOT_SENT（O1 侧可见，原请求保持 WAITING）；重绑确认新会话后补投才结清。
func TestSenderSessionDriftRegistersReport(t *testing.T) {
	e := newEnv(t)
	t.Setenv("NAKAMA_FAKE_RENAME_INPLACE", "1")
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	name, pane := e.str("roles", "A1", "name"), e.str("roles", "A1", "pane")
	term, kind := e.str("roles", "A1", "identity", "terminal_id"), e.str("roles", "A1", "identity", "kind")
	e.rowSet(name, pane, term, kind, "sess-a1")
	for _, rn := range []string{"O1", "W1"} {
		e.rowSet(e.str("roles", rn, "name"), e.str("roles", rn, "pane"), e.str("roles", rn, "identity", "terminal_id"), e.str("roles", rn, "identity", "kind"), "sess-"+rn)
	}
	e.mustRun("init", "--team", id)
	body := filepath.Join(e.root, "draft.md")
	writeFile(t, body, []byte("审查结论\n"))
	t.Setenv("HERDR_PANE_ID", e.str("roles", "O1", "pane"))
	e.mustRun("send", "--team", id, "--task", "op_x", "--to", "A1", "--title", "审查", "--file", body, "--reply", "async")

	t.Setenv("HERDR_PANE_ID", pane)
	report := []string{"send", "--team", id, "--task", "op_x", "--to", "O1", "--title", "完成", "--file", body, "--status", "DONE", "--responds-to", "op_x/O1-000"}
	e.rowSet(name, pane, term, kind, "sess-a1-new")
	prompts := e.count("agent", "prompt")
	out := e.mustFail(report...)
	has(t, out, "消息已登记为 NOT_SENT（req=op_x/A1-000）", "A1 会话漂移：回报登记为 NOT_SENT")
	has(t, out, "req=op_x/A1-000 delivery=NOT_SENT to=O1", "与 reportSend 同格式的 stdout")
	eq(t, e.count("agent", "prompt"), prompts, "不投递")
	rows := readLedger(filepath.Join(e.str("task_dir"), "op_x"))
	last := rows[len(rows)-1]
	if last.Req != "op_x/A1-000" || last.Delivery != "NOT_SENT" || last.Note != "sender_identity_drift" || last.Sender == nil || last.Sender.Session != "sess-a1-new" {
		t.Fatalf("台账末行不符：%+v", last)
	}
	if _, err := os.Stat(last.File); err != nil {
		t.Fatalf("消息文件应存在：%v", err)
	}
	st := e.mustRun("status", "--team", id)
	has(t, st, "NOT_SENT op_x/A1-000 A1→O1", "O1 侧列出这条 NOT_SENT")
	has(t, st, "WAITING  op_x/O1-000", "原请求仍为 WAITING")
	e.mustFail("send", "--team", id, "--resend", "op_x/A1-000")
	e.mustFail("send", "--team", id, "--resend", "op_x/A1-000", "--wait-idle", "1s")
	has(t, st, "rebind --team", "补投提示先重绑")

	// 非作者在重绑前也不能转交或补投这条漂移消息。
	sub := filepath.Join(e.str("task_dir"), "op_x")
	n := len(readLedger(sub))
	t.Setenv("HERDR_PANE_ID", e.str("roles", "W1", "pane"))
	has(t, e.mustFail("send", "--team", id, "--resend", "op_x/A1-000"), "会话绑定失配", "W1 转交被拒")
	has(t, e.mustFail("send", "--team", id, "--resend", "op_x/A1-000", "--wait-idle", "1s"), "会话绑定失配", "W1 后台补投被拒")
	eq(t, len(readLedger(sub)), n, "拒绝不写台账")
	t.Setenv("HERDR_PANE_ID", pane)

	// 反例：任务名（name）或 terminal 变化不是纯会话漂移，照旧拒绝且不留文件、不写台账。
	before := len(readLedger(filepath.Join(e.str("task_dir"), "op_x")))
	files := len(mustReadDir(t, sub))
	for _, row := range [][4]string{{name, pane, "term_other", "sess-a1-new"}, {name + "_x", pane, term, "sess-a1-new"}} {
		e.rowDel(name)
		e.rowDel(row[0])
		e.rowSet(row[0], row[1], row[2], kind, row[3])
		has(t, e.mustFail(report...), "发件人身份核验失败", "非纯会话漂移照旧拒绝")
		eq(t, len(readLedger(filepath.Join(e.str("task_dir"), "op_x"))), before, "拒绝不写台账")
		eq(t, len(mustReadDir(t, sub)), files, "拒绝不生成消息文件")
	}
	e.rowDel(name + "_x")
	e.rowSet(name, pane, term, kind, "sess-a1-new")

	e.mustRun("rebind", "--team", id, "--confirm-session", "A1=sess-a1-new")
	has(t, e.mustRun("send", "--team", id, "--resend", "op_x/A1-000"), "delivery=SENT to=O1", "重绑确认后补投")
	has(t, e.mustRun("status", "--team", id), "open=0", "补投后 O1-x 变为 REPLIED")
}

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return ents
}

// #92：锚点已关闭时 rebind 只重绑成员，锚点记录原样保留；之后编组恢复可管理。
func TestRebindWithClosedAnchor(t *testing.T) {
	for _, anchorIdentity := range []bool{false, true} {
		e, id := rebindSetup(t, true, anchorIdentity)
		restart(e, restartOpt{})
		t.Setenv("FAKE_CLOSED_PANES", "w0:p1")
		anchorBefore := e.str("anchor")
		has(t, e.mustFail("add", "--team", id, "--engine", "cc"), "rebind --team "+id+" --preflight", "成员重启后先 rebind")
		out := e.mustRun("rebind", "--team", id)
		has(t, out, "锚点 pane w0:p1 已关闭", "预检说明跳过锚点")
		eq(t, e.str("roles", "W1", "identity", "terminal_id"), "term_new_"+e.str("roles", "W1", "pane"), "成员已重绑")
		eq(t, e.str("anchor"), anchorBefore, "锚点记录不变")
		eq(t, e.str("rebind_pending"), "<nil>", "计划已提交")
		e.mustRun("add", "--team", id, "--engine", "cc")
		t.Setenv("FAKE_CLOSED_PANES", "")
	}
}
