package main

import "testing"

// 遗留编组现场：锚点换了 terminal；旧成员 O1 已关闭；W1 的 pane ID 被 pick 覆盖层复用（新 terminal、无 agent）；
// W2 是复用到的异目录空闲新 shell。variant 改写 W1 / W2 以构造证据不足的情形。
type leftoverVariant int

const (
	vShell        leftoverVariant = iota // 覆盖层与异目录空闲新 shell：应判为遗留
	vOverlayOrig                         // 覆盖层 ID 仍在原 terminal（原成员）：证据不足，进菜单
	vSameCWD                             // W2 为同目录新 shell：进菜单
	vQueryFail                           // W2 查询失败：进菜单
	vAgentAlive                          // W2 仍有同 kind agent：进菜单
	vOriginalTerm                        // W2 仍在原 terminal：进菜单
	vNoRecord                            // W2 缺 terminal 记录：进菜单
)

func leftoverScene(t *testing.T, v leftoverVariant) (*tenv, string, string) {
	t.Helper()
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--workers", "2")
	id := e.teamID()
	o, w1, w2 := e.str("roles", "O1", "pane"), e.str("roles", "W1", "pane"), e.str("roles", "W2", "pane")
	name1, name2 := e.str("roles", "W1", "name"), e.str("roles", "W2", "name")
	t.Setenv("FAKE_ANCHOR_TERM", "term_moved")
	t.Setenv("FAKE_CLOSED_PANES", o)
	e.anchorEnv(t)
	t.Setenv("HERDR_PANE_ID", w1) // 覆盖层复用了 W1 的旧 pane ID
	withTTY(t, true)

	w1Term := "term_new_overlay"
	if v == vOverlayOrig {
		w1Term = "term_" + w1 // 覆盖层 ID 仍在原成员的 terminal 上：原成员，不是遗留
	} else {
		e.rowDel(name1)
		e.rowDel("@" + w1)
	}

	cwd, term := "/elsewhere", "term_new_shell"
	switch v {
	case vSameCWD:
		cwd = e.str("cwd")
	case vOriginalTerm:
		term = "term_" + w2
	case vAgentAlive:
		term = "term_moved_w2"
	}
	if v != vAgentAlive {
		e.rowDel(name2)
		e.rowDel("@" + w2)
	}
	t.Setenv("FAKE_PANE_TERM", w1+"="+w1Term+";"+w2+"="+term)
	t.Setenv("FAKE_PANE_CWD", w2+"="+cwd)
	if v == vQueryFail {
		t.Setenv("FAKE_PANE_QUERY_FAIL", w2)
	}
	if v == vNoRecord {
		e.stateSet(func(m map[string]any) {
			r := dig(m, "roles", "W2").(map[string]any)
			r["pane_terminal"] = ""
			if ident, ok := r["identity"].(map[string]any); ok {
				ident["terminal_id"] = ""
			}
		})
	}
	return e, id, w2
}

// 现场：弹遗留提示；N 保留旧编组；y 归档并新建。
func TestLeftoverPromptOnlyWhenEverySurvivorIsProvenGone(t *testing.T) {
	t.Run("N 保留", func(t *testing.T) {
		e, id, _ := leftoverScene(t, vShell)
		ok, out := e.pick("n\n")
		eq(t, ok, true, "取消正常退出")
		has(t, out, "疑似旧 workspace", "弹出遗留提示")
		hasNot(t, out, "管理编组", "不进管理菜单")
		eq(t, e.teamID(), id, "旧编组保留")
	})
	t.Run("y 归档后新建", func(t *testing.T) {
		e, id, _ := leftoverScene(t, vShell)
		ok, out := e.pick("y\n\n\n\n\ny\n")
		if !ok {
			t.Fatalf("应成功：\n%s", out)
		}
		has(t, out, "编组 "+id+" 已解散", "旧编组归档")
		if e.teamID() == id {
			t.Fatalf("应建出新编组：\n%s", out)
		}
	})
}

// 证据不足的每一种情形都必须进管理菜单，不弹归档提示。
func TestLeftoverInsufficientEvidenceGoesToMenu(t *testing.T) {
	for name, v := range map[string]leftoverVariant{
		"同目录新 shell":      vSameCWD,
		"查询失败":            vQueryFail,
		"同 kind agent 仍在": vAgentAlive,
		"原 terminal":      vOriginalTerm,
		"缺 terminal 记录":   vNoRecord,
		"覆盖层仍在原 terminal": vOverlayOrig,
	} {
		t.Run(name, func(t *testing.T) {
			e, id, _ := leftoverScene(t, v)
			ok, out := e.pick("\n")
			eq(t, ok, true, "回车关闭")
			has(t, out, "管理编组 "+id, "进入管理菜单")
			hasNot(t, out, "疑似旧 workspace", "不弹遗留提示")
		})
	}
}

// 成员入口：当前 pane 是旧成员，锚点已换成异目录的空闲新 shell。唯一阻挡条件是成员自身仍有同 kind agent。
func memberEntry(t *testing.T, v leftoverVariant) (*tenv, string) {
	t.Helper()
	e, id, w2 := leftoverScene(t, v)
	t.Setenv("NAKAMA_ANCHOR_PANE", w2)
	t.Setenv("FAKE_PANE_CWD", w2+"="+e.str("cwd")+";w0:p1=/elsewhere")
	return e, id
}

func TestLeftoverMemberEntryProtectsLiveMember(t *testing.T) {
	e, id := memberEntry(t, vAgentAlive)
	ok, out := e.pick("\n")
	eq(t, ok, true, "回车关闭")
	has(t, out, "管理编组 "+id, "成员入口进入管理菜单")
	hasNot(t, out, "疑似旧 workspace", "成员仍在不弹遗留提示")
}

func TestLeftoverMemberEntryWithoutAgentPrompts(t *testing.T) {
	e, id := memberEntry(t, vShell)
	ok, out := e.pick("n\n")
	eq(t, ok, true, "取消正常退出")
	has(t, out, "疑似旧 workspace", "成员已无 agent 时弹遗留提示")
	hasNot(t, out, "管理编组", "不进管理菜单")
	eq(t, e.teamID(), id, "旧编组保留")
}

// 锚点入口：锚点换了 terminal 并跑着新 agent（不要求空闲），其余成员全部已关闭，仍弹提示（#107 行为）。
func TestLeftoverAnchorWithNewAgentStillPrompts(t *testing.T) {
	e, _, w2 := leftoverScene(t, vShell)
	o, w1 := e.str("roles", "O1", "pane"), e.str("roles", "W1", "pane")
	t.Setenv("FAKE_CLOSED_PANES", o+","+w1+","+w2)
	e.paneRowSet("w0:p1", "term_moved", "codex", "")
	ok, out := e.pick("n\n")
	eq(t, ok, true, "取消正常退出")
	has(t, out, "疑似旧 workspace", "锚点上的新 agent 不阻止遗留提示")
	hasNot(t, out, "管理编组", "不进管理菜单")
}

// Herdr 重启：成员 pane 与同 kind agent 仍在，只换了 terminal，不判遗留。
func TestLeftoverNotTriggeredByRestart(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	restart(e, restartOpt{})
	e.anchorEnv(t)
	t.Setenv("FAKE_ANCHOR_TERM", "term_restart")
	withTTY(t, true)
	ok, out := e.pick("\n")
	eq(t, ok, true, "回车关闭")
	has(t, out, "管理编组 "+id, "重启后进入管理菜单")
	hasNot(t, out, "疑似旧 workspace", "重启不判遗留")
}
