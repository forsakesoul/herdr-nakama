package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// ccWorkerSetup 的 Worker 为 cc：空闲状态可靠，后台补投只对这类引擎派生（test 默认的 pi 不可靠）。
func ccWorkerSetup(t *testing.T) (e *tenv, id, body string) {
	t.Helper()
	e = newEnv(t)
	e.config("ccworker")
	e.mustRun("up")
	id = e.teamID()
	e.mustRun("init", "--team", id)
	body = filepath.Join(e.root, "draft.md")
	os.WriteFile(body, []byte("正文\n"), 0o644)
	return e, id, body
}

// runWith 与 tenv.run 相同，但装上后台派生记录器。
func (e *tenv) runWith(spawns *[][]string, args ...string) (bool, string) {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.spawn = func(args []string) error { *spawns = append(*spawns, args); return nil }
	defer a.unlockAll()
	err := a.dispatch(args)
	return err == nil, buf.String()
}

// spawnApp 直接构造 app（不经 CLI），输出丢弃，派生记录到 spawns。
func (e *tenv) spawnApp(spawns *[][]string) *app {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.spawn = func(args []string) error { *spawns = append(*spawns, args); return nil }
	return a
}

func TestBusyRecipientSpawnsBackgroundResend(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	var spawns [][]string
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	ok, out := e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "async")
	eq(t, ok, false, "忙碌时投递失败")
	has(t, out, "delivery=NOT_SENT", "仍登记未投递")
	has(t, out, "已在后台等待收件人空闲后补投", "追加后台补投说明")
	eq(t, len(spawns), 1, "忙碌派生一个后台补投")
	eq(t, strings.Join(spawns[0], " "), "send --team "+id+" --resend op_x/O1-000 --wait-idle 30m --from O1 --background", "派生参数")
}

func TestSyncSendDoesNotSpawnBackgroundResend(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	var spawns [][]string
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	_, out := e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "sync")
	hasNot(t, out, "已在后台等待", "同步答复不派生")
	eq(t, len(spawns), 0, "同步答复不派生")
	_, out = e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：y", "--file", body, "--no-deliver")
	hasNot(t, out, "已在后台等待", "--no-deliver 不派生")
	eq(t, len(spawns), 0, "--no-deliver 不派生")
}

func TestSpawnResendGuards(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	var spawns [][]string
	a := e.spawnApp(&spawns)
	tm, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	released := 0
	rel := func() { released++ }
	m := func(waitable bool, delivery string) *message {
		return &message{Req: "op_x/O1-000", From: "O1", To: "W1", Delivery: delivery, waitable: waitable}
	}
	eq(t, a.spawnResend(tm, "O1", m(false, "NOT_SENT"), false, rel), false, "失败类原因不派生")
	eq(t, a.spawnResend(tm, "O1", m(true, "UNKNOWN"), false, rel), false, "UNKNOWN 不派生")
	eq(t, a.spawnResend(tm, "O1", m(true, "NOT_SENT"), true, rel), false, "同步答复不派生")
	eq(t, released, 0, "未派生则不释放尝试锁")

	engine := tm.role("W1").Engine
	tm.role("W1").Engine = "qoder/model-x"
	if g, ok := parseEngine("qoder/model-x"); !ok || g.caps().idle {
		t.Fatal("测试前提：qoder 的空闲状态不可靠")
	}
	eq(t, a.spawnResend(tm, "O1", m(true, "NOT_SENT"), false, rel), false, "空闲不可靠的引擎不派生")
	tm.role("W1").Engine = engine

	eq(t, a.spawnResend(tm, "O1", m(true, "NOT_SENT"), false, rel), true, "忙态 NOT_SENT 派生")
	eq(t, released, 1, "派生前释放尝试锁")
	eq(t, len(spawns), 1, "只派生一次")
}

func TestResendWaiterIsSingleFlight(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	var spawns [][]string
	a := e.spawnApp(&spawns)
	tm, _ := a.st.load(id)

	rel, ok := a.tryWaiter("resend-op_x/O1-000")
	eq(t, ok, true, "首个等待者取得锁")
	_, again := a.tryWaiter("resend-op_x/O1-000")
	eq(t, again, false, "同一请求第二个等待者被拦下")
	eq(t, a.spawnResend(tm, "O1", &message{Req: "op_x/O1-000", From: "O1", To: "W1", Delivery: "NOT_SENT", waitable: true}, false, func() {}), false, "已有等待者时不派生")
	eq(t, len(spawns), 0, "未派生")

	rel()
	_, free := a.tryWaiter("resend-op_x/O1-000")
	eq(t, free, true, "释放后可再取得")
}

func TestTeamUpdateRetrySpawnGuards(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	var spawns [][]string
	a := e.spawnApp(&spawns)
	tm, _ := a.st.load(id)

	eq(t, a.spawnTeamUpdateRetry(tm), false, "没有待投成员不派生")

	tm.role("W1").TeamUpdate = true
	eq(t, a.spawnTeamUpdateRetry(tm), true, "对端忙延后且引擎可靠时派生")
	eq(t, strings.Join(spawns[0], " "), "init --team "+id+" --wait-idle 30m", "派生 init --wait-idle")
	eq(t, len(spawns), 1, "只派生一次")

	tm2, _ := a.st.load(id)
	tm2.role("W1").TeamUpdate = true
	tm2.setPending("W1", "team_update", "UNKNOWN")
	eq(t, a.spawnTeamUpdateRetry(tm2), false, "结果不明（UNKNOWN）不派生")

	tm3, _ := a.st.load(id)
	tm3.role("W1").TeamUpdate = true
	tm3.role("W1").Engine = "qoder/model-x"
	eq(t, a.spawnTeamUpdateRetry(tm3), false, "空闲不可靠的引擎不派生")
}

func TestWaitTeamUpdatesFailsFastWithoutWaiting(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	var spawns [][]string
	a := e.spawnApp(&spawns)

	tm, _ := a.st.load(id)
	tm.role("W1").TeamUpdate = true
	tm.setPending("W1", "team_update", "UNKNOWN")
	a.save(tm)
	eq(t, a.waitTeamUpdates(id, 0), "pending", "结果不明立即返回")

	tm, _ = a.st.load(id)
	tm.Pending = nil
	tm.role("W1").TeamUpdate = true
	tm.role("W1").Inited = false
	a.save(tm)
	eq(t, a.waitTeamUpdates(id, 0), "member_not_ready", "未初始化成员立即返回")
}

func TestWaitTeamUpdatesReturnsWhenIdleAndTimesOutWhenBusy(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	var spawns [][]string
	a := e.spawnApp(&spawns)

	tm, _ := a.st.load(id)
	tm.role("W1").TeamUpdate = true
	a.save(tm)
	eq(t, a.waitTeamUpdates(id, time.Second), "", "空闲成员立即就绪")

	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	eq(t, a.waitTeamUpdates(id, 50*time.Millisecond), "timeout", "忙碌成员超时即退出")
}

func TestInitRejectsBadWaitIdle(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	has(t, e.mustFail("init", "--team", id, "--wait-idle", "bogus"), "--wait-idle 时长须为 1s–60m", "非法时长被拒绝")
}

func TestWaitableVetoIsBusyOnly(t *testing.T) {
	for reason, want := range map[string]bool{
		"awaiting_user":          true,
		"codex_active":           true,
		"input_draft_or_unknown": true,
		"pane_unreadable":        false,
		"identity_changed":       false,
		"":                       false,
	} {
		eq(t, waitableVeto(reason), want, "可等待判定："+reason)
	}
}

// 自动派生的子进程持有请求锁：另一个自动等待者已在等待时，本进程静默退出、不提交。
func TestBackgroundWaiterYieldsToHolder(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	var spawns [][]string
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "async")
	worker := id + "_execute"
	before := len(e.prompts(worker))
	t.Setenv("FAKE_WORKING_SUFFIX", "")

	a := e.spawnApp(&spawns)
	rel, ok := a.tryWaiter("resend-op_x/O1-000")
	eq(t, ok, true, "第一个自动等待者取得请求锁")
	defer rel()
	ok2, out := e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--resend", "op_x/O1-000", "--wait-idle", "30m", "--background")
	eq(t, ok2, true, "已有持有者时后台进程静默退出")
	eq(t, out, "", "静默退出不输出")
	eq(t, len(e.prompts(worker)), before, "不重复提交")
}
