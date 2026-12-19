package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ccSetup：Owner、Worker、Advisor 都是 Claude Code（空闲状态可靠，可后台自动补投）。
func ccSetup(t *testing.T) (e *tenv, id, body string) {
	t.Helper()
	e = newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "cc" }, "projects": {} }`)
	e.mustRun("up")
	id = e.teamID()
	e.mustRun("init", "--team", id)
	body = filepath.Join(e.root, "draft.md")
	os.WriteFile(body, []byte("正文\n"), 0o644)
	return e, id, body
}

func (e *tenv) ident(rn string) Ident {
	return Ident{TerminalID: e.str("roles", rn, "identity", "terminal_id"), PaneID: e.str("roles", rn, "identity", "pane_id"),
		Kind: e.str("roles", rn, "identity", "kind"), Session: strings.TrimPrefix(e.str("roles", rn, "identity", "session"), "<nil>")}
}

func (e *tenv) compactionLock(id Ident) string {
	return filepath.Join(e.root, ".local/state/long-task/compactions/locks", ltDigest(id))
}

// proc 以独立进程运行一次命令（与真实场景一样各自持有 flock）。
func (e *tenv) proc(args ...string) (*exec.Cmd, *bytes.Buffer) {
	exe, _ := os.Executable()
	var out bytes.Buffer
	c := exec.Command(exe, append([]string{"--hr-run-main"}, args...)...)
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		e.t.Fatal(err)
	}
	return c, &out
}

func waitGlob(t *testing.T, glob string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if m, _ := filepath.Glob(glob); len(m) > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("等待 %s 超时", glob)
}

// 输入门：压缩窗口内不提交；等待期间才开始的压缩也挡得住；持锁提交时 long-task 拿不到锁；压缩状态不可读不当作没有压缩。
func TestInputGateBlocksCompactionWindow(t *testing.T) {
	e, id, body := ccSetup(t)
	worker := id + "_execute"
	send := func() (bool, string) {
		return e.run("send", "--team", id, "--from", "O1", "--task", "op_g", "--to", "W1", "--title", "派单：门", "--file", body)
	}
	lock := e.compactionLock(e.ident("W1"))

	// ① 发送开始时已在压缩。
	os.MkdirAll(lock, 0o700)
	n := len(e.prompts(worker))
	ok, out := send()
	eq(t, ok, false, "压缩中不投递")
	has(t, out, "未投递（compacting）", "原因")
	eq(t, len(e.prompts(worker)), n, "没有 prompt")
	os.Remove(lock)

	// ② 等收件人空闲期间 long-task 才建锁：门内重验挡住。
	status := filepath.Join(e.root, "status")
	os.WriteFile(status, []byte("working"), 0o644)
	t.Setenv("NAKAMA_FAKE_STATUS_FILE", status)
	t.Setenv("NAKAMA_FAKE_WAIT_MKDIR", lock)
	ok, out = send()
	eq(t, ok, false, "等待期间开始压缩也不投递")
	has(t, out, "未投递（compacting）", "等待后门内发现压缩")
	eq(t, len(e.prompts(worker)), n, "没有 prompt")
	t.Setenv("NAKAMA_FAKE_STATUS_FILE", "")
	t.Setenv("NAKAMA_FAKE_WAIT_MKDIR", "")
	os.Remove(lock)

	// ③ 压缩状态不可读：拒绝，不当作没有压缩。
	locks := filepath.Dir(lock)
	os.Chmod(locks, 0o000)
	ok, out = send()
	os.Chmod(locks, 0o700)
	eq(t, ok, false, "状态不可读时不投递")
	has(t, out, "compaction_state_unreadable", "原因")

	// ④ nakama 正在提交（持有输入锁）时，long-task 取锁失败；提交结束后可取。
	barrier := t.TempDir()
	t.Setenv("NAKAMA_FAKE_PROMPT_BARRIER", barrier)
	t.Setenv("NAKAMA_FAKE_PROMPT_BARRIER_NAME", worker)
	c, pout := e.proc("send", "--team", id, "--from", "O1", "--task", "op_g", "--to", "W1", "--title", "派单：持锁", "--file", body)
	waitGlob(t, filepath.Join(barrier, "ready"))
	f, err := os.OpenFile(filepath.Join(e.root, ".local/state/long-task/compactions/input", ltDigest(e.ident("W1"))+".lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	eq(t, errors.Is(err, syscall.EWOULDBLOCK), true, "提交期间输入锁被占用")
	os.WriteFile(filepath.Join(barrier, "release"), nil, 0o644)
	c.Wait()
	has(t, pout.String(), "delivery=SENT", "持锁的投递完成")
	eq(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), nil, "提交结束后 long-task 可取锁")
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

// 多个进程同时向同一收件人投递：任何时刻最多一个处于提交区；持锁进程被杀后锁自动释放。
func TestInputGateSerializesConcurrentSenders(t *testing.T) {
	e, id, body := ccSetup(t)
	overlap := t.TempDir()
	t.Setenv("NAKAMA_FAKE_PROMPT_OVERLAP", overlap)
	var cmds []*exec.Cmd
	for _, from := range []string{"O1", "A1", "O1", "A1"} {
		c, _ := e.proc("send", "--team", id, "--from", from, "--task", "op_c", "--to", "W1", "--title", "派单：并发", "--file", body)
		cmds = append(cmds, c)
	}
	for _, c := range cmds {
		c.Wait()
	}
	_, err := os.Stat(filepath.Join(overlap, "overlap"))
	eq(t, os.IsNotExist(err), true, "提交区没有重叠")
	eq(t, len(e.prompts(id+"_execute")) >= 5, true, "四次投递都已提交（含初始化）")

	// 持锁进程被 kill：内核释放 flock，后续投递不受影响。
	barrier := t.TempDir()
	t.Setenv("NAKAMA_FAKE_PROMPT_OVERLAP", "")
	t.Setenv("NAKAMA_FAKE_PROMPT_BARRIER", barrier)
	t.Setenv("NAKAMA_FAKE_PROMPT_BARRIER_NAME", id+"_execute")
	c, _ := e.proc("send", "--team", id, "--from", "O1", "--task", "op_c", "--to", "W1", "--title", "派单：被杀", "--file", body)
	waitGlob(t, filepath.Join(barrier, "ready"))
	c.Process.Kill()
	c.Wait()
	t.Setenv("NAKAMA_FAKE_PROMPT_BARRIER", "")
	has(t, e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_c", "--to", "W1", "--title", "派单：之后", "--file", body), "delivery=SENT", "锁已释放")
}

// init 与 TEAM_UPDATE 经同一输入门：首次 init 不被 deliverable() 挡住；压缩中暂缓 TEAM_UPDATE，标记保留，解锁后补发。
func TestInitAndTeamUpdateUseInputGate(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	eq(t, e.str("phase"), "initialized", "首次 init 经输入门成功")

	n := e.count("agent", "prompt")
	lock := e.compactionLock(e.ident("W1"))
	os.MkdirAll(lock, 0o700)
	has(t, e.mustRun("drop", "--team", id), "[TEAM_UPDATE] 未投递", "压缩中不投递 TEAM_UPDATE（延后，不报错）")
	eq(t, e.str("roles", "W1", "team_update_pending"), "true", "标记保留")
	eq(t, e.str("pending"), "<nil>", "未提交时不留 pending")
	sent := e.count("agent", "prompt") - n // Owner 不在压缩窗口，照常收到
	os.Remove(lock)
	e.mustRun("init", "--team", id)
	eq(t, e.str("roles", "W1", "team_update_pending"), "<nil>", "解锁后补发并清除标记")
	eq(t, e.count("agent", "prompt"), n+sent+1, "W1 补发一次")
}

const initTestDraft = "────────\n❯ 会议草稿\n第二行\n────────"

// init 等待输入框变空：第一次读屏是瞬时草稿，之后为空；必须重读并只投递一次。
func TestInitWaitsForTransientDraft(t *testing.T) {
	old := initComposerWait
	initComposerWait = 10 * time.Second
	defer func() { initComposerWait = old }()
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv("FAKE_COMPOSER", "")
	t.Setenv("FAKE_COMPOSER_FIRST", initTestDraft)
	start := len(e.argvs())
	e.mustRun("init", "--team", id)
	// 只数 W1 首个投递之前的 ANSI 读屏：草稿之后必须重读一次，才会在空输入框上提交。
	reads := 0
	for _, v := range e.argvs()[start:] {
		if len(v) > 1 && v[0] == "agent" && v[1] == "prompt" {
			break
		}
		if len(v) > 1 && v[0] == "pane" && v[1] == "read" && slices.Contains(v, "ansi") {
			reads++
		}
	}
	eq(t, reads, 2, "W1 首个投递前恰好两次 ANSI 读屏（草稿、空屏）")
	eq(t, len(e.prompts(id+"_execute")), 1, "草稿消失后只投递一次")
	eq(t, e.str("phase"), "initialized", "角色已初始化")
}

// init 等待输入框变空：持续草稿（非自 pane）到上限后失败，零投递，pending 清空。
func TestInitGivesUpOnPersistentDraft(t *testing.T) {
	old := initComposerWait
	initComposerWait = 300 * time.Millisecond
	defer func() { initComposerWait = old }()
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv("FAKE_COMPOSER", initTestDraft)
	start := time.Now()
	out := e.mustFail("init", "--team", id)
	has(t, out, "input_draft_or_unknown", "持续草稿的原因")
	eq(t, time.Since(start) >= initComposerWait, true, "等到上限才放弃")
	eq(t, len(e.prompts(id+"_execute")), 0, "零投递")
	eq(t, e.str("pending"), "<nil>", "pending 已清")
}

// 自 pane 不等待：立即沿用原拒绝与出路提示。
func TestInitSelfPaneDoesNotWait(t *testing.T) {
	old := initComposerWait
	initComposerWait = 10 * time.Second
	defer func() { initComposerWait = old }()
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	t.Setenv("HERDR_PANE_ID", e.str("roles", "W1", "pane"))
	t.Setenv("FAKE_COMPOSER", initTestDraft)
	start := time.Now()
	out := e.mustFail("init", "--team", id)
	eq(t, time.Since(start) < 5*time.Second, true, "自 pane 不等待")
	has(t, out, "input_draft_or_unknown", "原 reason 保留")
	has(t, out, "herdr agent wait "+id+"_execute", "出路保留")
	eq(t, len(e.prompts(id+"_execute")), 0, "零投递")
}

// 等待期间冻结身份漂移：重试前复核失败，零投递。
func TestInitIdentityDriftDuringWaitDoesNotSend(t *testing.T) {
	old := initComposerWait
	initComposerWait = 10 * time.Second
	defer func() { initComposerWait = old }()
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	t.Setenv("HERDR_PANE_ID", "")
	screenFile := filepath.Join(e.root, "composer.txt")
	os.WriteFile(screenFile, []byte(initTestDraft), 0o644)
	t.Setenv("FAKE_COMPOSER_FILE", screenFile)
	key := id + "_execute"
	go func() {
		// 等 W1 身份冻结后再令其 session 漂移，保证漂移发生在等待期间。
		for range 200 {
			if b, err := os.ReadFile(e.stateFile()); err == nil {
				var m map[string]any
				if json.Unmarshal(b, &m) == nil && dig(m, "roles", "W1", "identity") != nil {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		rows := readRows(e.names())
		for i := range rows {
			if rows[i].key == key {
				rows[i].sess = "S-drift"
			}
		}
		writeRows(e.names(), rows)
	}()
	out := e.mustFail("init", "--team", id)
	has(t, out, "身份漂移", "等待期间身份漂移被复核")
	eq(t, len(e.prompts(key)), 0, "零投递")
	eq(t, e.str("pending"), "<nil>", "pending 已清")
}

// 调用者 pane 就是投递目标时，前台运行 nakama 期间它不会空闲：被拒后必须给出可行出路，非自 pane 的输出不变。
func TestSelfPaneDeliveryHint(t *testing.T) {
	old := initComposerWait
	initComposerWait = 200 * time.Millisecond
	defer func() { initComposerWait = old }()
	draft := initTestDraft
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	w1 := e.str("roles", "W1", "pane")
	t.Setenv("FAKE_COMPOSER", draft)

	t.Setenv("HERDR_PANE_ID", w1)
	out := e.mustFail("init", "--team", id)
	has(t, out, "input_draft_or_unknown", "原 reason 保留")
	has(t, out, "herdr agent wait "+id+"_execute", "给出后台等待出路")
	has(t, out, "init --team "+id, "给出重跑命令")
	eq(t, strings.Count(out, "init --team "+id), 2, "其他 pane 出路与后台命令各带 --team")
	eq(t, e.count("agent", "prompt"), 0, "未投递")
	eq(t, e.str("pending"), "<nil>", "pending 已清")

	t.Setenv("HERDR_PANE_ID", "")
	out = e.mustFail("init", "--team", id)
	has(t, out, "暂不能接收初始化输入", "原提示保留")
	hasNot(t, out, "herdr agent wait", "非自 pane 不加出路")

	t.Setenv("FAKE_COMPOSER", "")
	e.mustRun("init", "--team", id)
	t.Setenv("FAKE_COMPOSER", draft)
	t.Setenv("HERDR_PANE_ID", w1)
	out = e.mustRun("drop", "--team", id)
	has(t, out, "[TEAM_UPDATE] 未投递", "原提示保留")
	has(t, out, "herdr agent wait "+id+"_execute", "TEAM_UPDATE 也给出路")
	eq(t, strings.Count(out, "init --team "+id), 4, "未投递提示、自 pane 两条出路与末尾待投提示都带 --team（#104）")
	t.Setenv("HERDR_PANE_ID", "")
	hasNot(t, e.mustRun("init", "--team", id), "herdr agent wait", "非自 pane 不加出路（TEAM_UPDATE 仅延后，退出码为 0）")
}

// 自动补投：首次 send 仍在等待时启动的补投不会双投；已送达即退出；结果不明停下；提交前超时保留 NOT_SENT。
func TestAutoResendNeverDoubleDelivers(t *testing.T) {
	e, id, body := ccSetup(t)
	worker := id + "_execute"
	status := filepath.Join(e.root, "status")
	os.WriteFile(status, []byte("working"), 0o644)
	t.Setenv("NAKAMA_FAKE_STATUS_FILE", status)
	barrier := t.TempDir()
	t.Setenv("NAKAMA_FAKE_WAIT_BARRIER", barrier)
	n := len(e.prompts(worker))

	// ① 首次 send 卡在等待中，后台补投此时启动。
	first, fout := e.proc("send", "--team", id, "--from", "O1", "--task", "op_a", "--to", "W1", "--title", "派单：自动", "--file", body)
	waitGlob(t, filepath.Join(barrier, "ready.*"))
	auto, aout := e.proc("send", "--team", id, "--from", "O1", "--resend", "op_a/O1-000", "--wait-idle", "30s")
	for i := 0; i < 100; i++ {
		if m, _ := filepath.Glob(filepath.Join(barrier, "ready.*")); len(m) >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	os.WriteFile(status, []byte("idle"), 0o644)
	os.WriteFile(filepath.Join(barrier, "release"), nil, 0o644)
	first.Wait()
	auto.Wait()
	has(t, fout.String(), "delivery=SENT", "首次发送送达")
	has(t, aout.String(), "已送达，结束等待", "补投发现已送达后退出")
	eq(t, len(e.prompts(worker)), n+1, "恰好一次 prompt")
	t.Setenv("NAKAMA_FAKE_WAIT_BARRIER", "")

	// ② 已送达之后再启动补投：不提交。
	has(t, e.mustRun("send", "--team", id, "--from", "O1", "--resend", "op_a/O1-000", "--wait-idle", "5s"), "已送达，结束等待", "顺序启动也不重投")
	eq(t, len(e.prompts(worker)), n+1, "仍是一次")

	// ③ 两个补投同时处理同一条 NOT_SENT：只投一次。
	os.WriteFile(status, []byte("working"), 0o644)
	e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_b", "--to", "W1", "--title", "派单：并发补投", "--file", body)
	os.WriteFile(status, []byte("idle"), 0o644)
	b1, o1 := e.proc("send", "--team", id, "--from", "O1", "--resend", "op_b/O1-000", "--wait-idle", "30s")
	b2, o2 := e.proc("send", "--team", id, "--from", "O1", "--resend", "op_b/O1-000", "--wait-idle", "30s")
	b1.Wait()
	b2.Wait()
	eq(t, strings.Count(o1.String()+o2.String(), "delivery=SENT"), 2, "两个进程都以送达结束")
	eq(t, strings.Count(o1.String()+o2.String(), "已送达，结束等待"), 1, "其中一个发现已送达")
	eq(t, len(e.prompts(worker)), n+2, "op_b 只投一次")

	// ④ 结果不明（UNKNOWN）：自动补投停下，不提交。
	t.Setenv("FAKE_PROMPT_ERROR", "server_error")
	e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_u", "--to", "W1", "--title", "派单：不明", "--file", body)
	t.Setenv("FAKE_PROMPT_ERROR", "")
	before := len(e.prompts(worker))
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op_u/O1-000", "--wait-idle", "5s"), "最后结果为 UNKNOWN", "UNKNOWN 不自动补投")
	eq(t, len(e.prompts(worker)), before, "不提交")

	// ⑤ 提交前超时：保持 NOT_SENT。
	os.WriteFile(status, []byte("working"), 0o644)
	e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_t", "--to", "W1", "--title", "派单：超时", "--file", body)
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op_t/O1-000", "--wait-idle", "1s"), "未投递（timeout）", "期限内一直忙")
	eq(t, lastRow(filepath.Join(realPath(e.proj), ".nakama", id, "op_t"), "op_t/O1-000").Delivery, "NOT_SENT", "仍为 NOT_SENT")
}

// 自动补投只认首次发送时冻结的身份，并在提交前确认指令仍有效。
func TestAutoResendChecksFrozenIdentityAndLiveness(t *testing.T) {
	e, id, body := ccSetup(t)
	worker := id + "_execute"
	sub := filepath.Join(realPath(e.proj), ".nakama", id, "op_r")
	status := filepath.Join(e.root, "status")
	t.Setenv("NAKAMA_FAKE_STATUS_FILE", status)
	busy := func(title string, extra ...string) {
		os.WriteFile(status, []byte("working"), 0o644)
		e.mustFail(append([]string{"send", "--team", id, "--from", "O1", "--task", "op_r", "--to", "W1", "--title", title, "--file", body}, extra...)...)
		os.WriteFile(status, []byte("idle"), 0o644)
	}

	// ⑥ 冻结 session 为空：首次尝试观察到 S1 即持久化；之后的进程观察到 S2 拒绝。
	pane, term := e.str("roles", "W1", "pane"), e.str("roles", "W1", "identity", "terminal_id")
	e.stateSet(func(m map[string]any) {
		m["roles"].(map[string]any)["W1"].(map[string]any)["identity"].(map[string]any)["session"] = ""
	})
	e.rowDel("@" + pane)
	e.rowSet(worker, pane, term, e.str("roles", "W1", "identity", "kind"), "S1")
	busy("派单：会话")
	eq(t, lastRow(sub, "op_r/O1-000").Target.Session, "S1", "首次观察到的 session 已持久化")
	e.rowSet(worker, pane, term, e.str("roles", "W1", "identity", "kind"), "S2")
	n := len(e.prompts(worker))
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op_r/O1-000", "--wait-idle", "5s"), "identity_changed", "S1→S2 拒绝")
	e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op_r/O1-000")
	eq(t, len(e.prompts(worker)), n, "自动与手动补投都保留首次补全的会话")
	e.rowSet(worker, pane, term, e.str("roles", "W1", "identity", "kind"), "S1")

	// ⑦ 恢复指令 R 关联执行请求 E；取消写 cancels=E、invalidates=R，且取消本身尚未送达：不补发 R。
	busy("续接：恢复", "--set", "execution_request=op_r/O1-000")                           // R = op_r/O1-001
	busy("取消：执行", "--set", "cancels=op_r/O1-000", "--set", "invalidates=op_r/O1-001") // 也未送达
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op_r/O1-001", "--wait-idle", "5s"), "已被取消、替代或失效", "R 失效")
	eq(t, len(e.prompts(worker)), n, "不提交")

	// ⑧ 收件人 idle 但处于压缩窗口：轮询锁，释放后提交。
	busy("派单：压缩中") // op_r/O1-003
	lock := e.compactionLock(Ident{TerminalID: term, PaneID: pane, Kind: e.str("roles", "W1", "identity", "kind"), Session: "S1"})
	os.MkdirAll(lock, 0o700)
	c, out := e.proc("send", "--team", id, "--from", "O1", "--resend", "op_r/O1-003", "--wait-idle", "30s")
	time.Sleep(1500 * time.Millisecond)
	eq(t, len(e.prompts(worker)), n, "压缩中不提交")
	os.Remove(lock)
	c.Wait()
	has(t, out.String(), "delivery=SENT", "压缩结束后送达")
	eq(t, len(e.prompts(worker)), n+1, "一次")

	// ⑨ 旧台账没有冻结身份：转人工。
	busy("派单：旧台账") // op_r/O1-004
	b, _ := os.ReadFile(filepath.Join(sub, ledgerName))
	var keep []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if strings.Contains(l, `"op_r/O1-004"`) {
			l = strings.NewReplacer(`"target":`, `"x_target":`, `"sender":`, `"x_sender":`).Replace(l)
		}
		keep = append(keep, l)
	}
	os.WriteFile(filepath.Join(sub, ledgerName), []byte(strings.Join(keep, "\n")+"\n"), 0o600)
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op_r/O1-004", "--wait-idle", "5s"), "没有冻结的收件人身份", "旧记录转人工")

	// 参数：--wait-idle 不能改收件人、不能超过 60 分钟。
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op_r/O1-004", "--wait-idle", "61m"), "1s–60m", "超过上限")
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op_r/O1-004", "--to", "A1", "--wait-idle", "5s"), "不能改收件人", "不能转交")
}

// 空闲状态不可靠的引擎（pi、qoder）拒绝后台自动补投；cc、codex、agy 空闲可靠。
func TestAutoResendRequiresReliableIdle(t *testing.T) {
	e, id, body := sendSetup(t, false) // normal 配置的 Worker 是 pi
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_p", "--to", "W1", "--title", "派单：pi", "--file", body)
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op_p/O1-000", "--wait-idle", "5s"), "空闲状态不可靠", "pi 拒绝")
	for _, g := range []string{"pi/m:low", "qoder/m"} {
		eng, _ := parseEngine(g)
		eq(t, eng.caps().idle, false, g+" 空闲不可靠")
	}
	for _, g := range []string{"cc", "ccenv/m", "codex/m:high", "agy/m"} {
		eng, _ := parseEngine(g)
		eq(t, eng.caps().idle, true, g+" 空闲可靠")
	}
}

// 三种收件人（Owner、Advisor、Worker）走同一道门：压缩窗口内拒投、窗口结束后送达、后台补投在窗口结束后完成、换会话拒投。
func TestDeliveryGateForEveryRole(t *testing.T) {
	for _, c := range []struct{ to, from string }{{"O1", "W1"}, {"A1", "O1"}, {"W1", "O1"}} {
		t.Run(c.to, func(t *testing.T) {
			e, id, body := ccSetup(t)
			name := e.str("roles", c.to, "name")
			send := func(task string) (bool, string) {
				return e.run("send", "--team", id, "--from", c.from, "--task", task, "--to", c.to, "--title", "消息：门", "--file", body)
			}
			lock := e.compactionLock(e.ident(c.to))
			os.MkdirAll(lock, 0o700)
			n := len(e.prompts(name))
			ok, out := send("op_1")
			eq(t, ok, false, "压缩中不投递")
			has(t, out, "compacting", "原因")
			has(t, e.mustRun("status", "--team", id), " compacting", "status 标出压缩中")
			eq(t, len(e.prompts(name)), n, "没有 prompt")

			c2, aout := e.proc("send", "--team", id, "--from", c.from, "--resend", "op_1/"+c.from+"-000", "--wait-idle", "30s")
			time.Sleep(1200 * time.Millisecond)
			os.Remove(lock)
			c2.Wait()
			has(t, aout.String(), "delivery=SENT", "压缩结束后后台补投送达")
			eq(t, len(e.prompts(name)), n+1, "恰好一次")
			has(t, e.prompts(name)[n], "from="+c.from+" to="+c.to, "消息头身份正确")

			// 原生压缩不改 session：照常投递；换了会话：拒投。
			pane, term := e.str("roles", c.to, "pane"), e.str("roles", c.to, "identity", "terminal_id")
			e.rowDel("@" + pane)
			e.rowSet(name, pane, term, "claude", "s-1")
			e.stateSet(func(m map[string]any) {
				m["roles"].(map[string]any)[c.to].(map[string]any)["identity"].(map[string]any)["session"] = "s-1"
			})
			has(t, func() string { _, o := send("op_2"); return o }(), "delivery=SENT", "同一会话照常投递")
			e.rowSet(name, pane, term, "claude", "s-new")
			ok, out = send("op_3")
			eq(t, ok, false, "换会话拒投")
			has(t, out, "delivery=NOT_SENT", "未送达")
		})
	}
}

// status：压缩中 / 卡住 / 状态不可读的标记；Owner、Advisor 的 auto_compact 只在能力齐备且 long-task 支持输入锁时 enabled。
func TestStatusCompactionAndAutoCompact(t *testing.T) {
	e, id, _ := ccSetup(t)
	line := func(st, rn string) string {
		for _, l := range strings.Split(st, "\n") {
			if strings.Contains(l, " "+rn+" ") {
				return l
			}
		}
		return ""
	}
	st := e.mustRun("status", "--team", id)
	has(t, line(st, "O1"), "auto_compact=disabled(other_terminal)", "不在角色自己的终端里：只作展示")
	has(t, line(st, "A1"), "auto_compact=disabled(other_terminal)", "Advisor 同上")
	hasNot(t, line(st, "W1"), "auto_compact", "Worker 走原生阈值，不显示")

	// 本角色终端：调用方 pane 即 O1 的 pane，且该 pane 上是冻结身份（binding=bound）。
	o := e.ident("O1")
	o.Session = "s-1"
	e.rowDel("@" + o.PaneID)
	e.rowSet(e.str("roles", "O1", "name"), o.PaneID, o.TerminalID, o.Kind, o.Session)
	e.stateSet(func(m map[string]any) {
		m["roles"].(map[string]any)["O1"].(map[string]any)["identity"].(map[string]any)["session"] = o.Session
	})
	t.Setenv("HERDR_PANE_ID", o.PaneID)
	writeLongTask(t, filepath.Join(e.root, ".claude/skills/long-task"), "")
	has(t, line(e.mustRun("status", "--team", id), "O1"), "auto_compact=disabled(long_task_outdated)", "旧版 long-task 不支持输入锁")
	writeLongTask(t, filepath.Join(e.root, ".claude/skills/long-task"), `{"input_lock": 1}`)
	st = e.mustRun("status", "--team", id)
	has(t, line(st, "O1"), "auto_compact=enabled", "旧契约对 claude 仍 enabled（本角色终端）")
	has(t, st, "long_task="+realPath(filepath.Join(e.root, ".claude/skills/long-task")), "打印候选集")
	has(t, line(st, "A1"), "auto_compact=disabled(other_terminal)", "他人终端看到的行只作展示")
	t.Setenv("ORCA_TERMINAL_HANDLE", "h1")
	has(t, line(e.mustRun("status", "--team", id), "O1"), "auto_compact=disabled(dual_context)", "本角色终端带 Orca 上下文")
	t.Setenv("ORCA_TERMINAL_HANDLE", "")
	e.rowSet(e.str("roles", "O1", "name"), o.PaneID, o.TerminalID, o.Kind, "s-other")
	has(t, line(e.mustRun("status", "--team", id), "O1"), "auto_compact=disabled(other_terminal)", "pane 被另一会话占用：不是本角色终端")
	e.rowSet(e.str("roles", "O1", "name"), o.PaneID, o.TerminalID, o.Kind, o.Session)

	lock := e.compactionLock(e.ident("W1"))
	os.MkdirAll(lock, 0o700)
	has(t, line(e.mustRun("status", "--team", id), "W1"), " compacting", "压缩中")
	past := time.Now().Add(-compactionStuckAfter - time.Minute)
	os.Chtimes(lock, past, past)
	has(t, line(e.mustRun("status", "--team", id), "W1"), " compaction-stuck", "超过时限标卡住")

	old := longTaskContract
	t.Cleanup(func() { longTaskContract = old })
	probed := false
	longTaskContract = func(string) ltContract { probed = true; return ltContract{inputLock: 1} }
	for g, want := range map[string]string{"pi/m:low": "idle_unreliable", "qoder/m": "no_reading"} {
		got, _ := autoCompactState(&Role{Engine: g}, "owner", "", "herdr", true)
		eq(t, got, " auto_compact=disabled("+want+")", g)
	}
	eq(t, probed, false, "引擎能力不满足时不探测 long-task")
}

// context_full：收件人用量 ≥90% 且没有已生效的原生压缩时，新请求不投递；回报与控制类消息照常；读数未知照常。
// 豁免只看本实例启动时实际注入的比例（native_compact_pct），不看角色或当前配置：同一份 92% 读数，有记录放行、缺记录拦截。
func TestContextFullGuard(t *testing.T) {
	e, id, body := ccSetup(t)
	sess := "s-owner"
	pane := e.str("roles", "O1", "pane")
	e.rowDel("@" + pane)
	e.rowSet(e.str("roles", "O1", "name"), pane, e.str("roles", "O1", "identity", "terminal_id"), "pi", sess)
	e.stateSet(func(m map[string]any) {
		o1 := m["roles"].(map[string]any)["O1"].(map[string]any)
		o1["engine"] = "pi/deepseek-v4.1-flash[1M]:low"
		o1["identity"].(map[string]any)["kind"] = "pi"
		o1["identity"].(map[string]any)["session"] = sess
	})
	tr := filepath.Join(e.root, ".pi/agent/sessions/--proj--/2026-11-30T00-00-00-000Z_"+sess+".jsonl")
	os.MkdirAll(filepath.Dir(tr), 0o755)
	write := func(n string) {
		os.WriteFile(tr, []byte(`{"type":"message","message":{"role":"assistant","model":"deepseek-v4.1-flash","usage":{"input":0,"cacheRead":`+n+`,"cacheWrite":0}}}`+"\n"), 0o644)
	}
	send := func(extra ...string) (bool, string) {
		return e.run(append([]string{"send", "--team", id, "--from", "A1", "--task", "op_f", "--to", "O1", "--title", "请求：审查", "--file", body}, extra...)...)
	}
	native := func(n int) {
		e.stateSet(func(m map[string]any) { m["roles"].(map[string]any)["O1"].(map[string]any)["native_compact_pct"] = n })
	}
	write("920000")
	native(50)
	has(t, func() string { _, o := send("--reply", "async"); return o }(), "delivery=SENT", "启动时注入了原生压缩：放行")
	native(0) // 旧记录、未注入（如 codex 窗口未知）或重绑后
	ok, out := send("--reply", "async")
	eq(t, ok, false, "Owner 92% 时不塞新请求")
	has(t, out, "context_full", "原因")
	has(t, func() string { _, o := send("--status", "DONE", "--responds-to", "op_f/O1-000"); return o }(), "delivery=SENT", "回报照常投递")
	has(t, func() string { _, o := send("--set", "cancels=op_f/O1-000"); return o }(), "delivery=SENT", "取消照常投递")
	write("890000")
	has(t, func() string { _, o := send("--reply", "async"); return o }(), "delivery=SENT", "89% 照常投递")
	os.Remove(tr)
	has(t, func() string { _, o := send("--reply", "async"); return o }(), "delivery=SENT", "读数未知照常投递")

}

func writeLongTask(t *testing.T, dir, contract string) {
	t.Helper()
	body := "import sys\nsys.exit(2)\n" // 旧版：没有 contract 子命令
	if contract != "" {
		body = "print('" + contract + "')\n"
	}
	writeFile(t, filepath.Join(dir, "scripts/compact.py"), []byte(body))
	resetLongTaskCache()
}

// status 每次运行都是新进程；测试在同一进程里改写脚本，须清掉按目录的缓存。
func resetLongTaskCache() {
	ltMu.Lock()
	ltCache = map[string]ltContract{}
	ltMu.Unlock()
}

// GATE-8：按引擎展开候选集，可信安装取交集；项目级副本存在即 disabled 且绝不执行；双宿主上下文 disabled。
func TestAutoCompactCandidates(t *testing.T) {
	home, proj, admin := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"NAKAMA_LONG_TASK_DIR", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "PI_CODING_AGENT_DIR", "ORCA_TERMINAL_HANDLE"} {
		t.Setenv(k, "")
	}
	isolateAdminSkillRoots(t, admin)
	os.Mkdir(filepath.Join(proj, ".git"), 0o755)
	const full = `{"input_lock": 1, "agents": ["claude", "codex", "pi", "agy"]}`
	state := func(engine string, own bool) string {
		s, _ := autoCompactState(&Role{Engine: engine}, "owner", proj, "herdr", own)
		return strings.TrimPrefix(s, " auto_compact=")
	}
	eq(t, state("codex/m", true), "disabled(long_task_missing)", "没装")

	agents := filepath.Join(home, ".agents/skills/long-task")
	writeLongTask(t, agents, full)
	eq(t, state("codex/m", true), "enabled", "codex 加载 ~/.agents/skills")
	eq(t, state("cc", true), "disabled(long_task_missing)", "claude 不加载 ~/.agents/skills")

	// 交集：codex 的两个用户级目录都在候选集内，任一不合格即 disabled。
	codexLT := filepath.Join(home, ".codex/skills/long-task")
	writeLongTask(t, codexLT, "")
	eq(t, state("codex/m", true), "disabled(long_task_outdated)", "旧版副本拉低交集")
	writeLongTask(t, codexLT, `{"input_lock": 1, "agents": ["claude"]}`)
	eq(t, state("codex/m", true), "disabled(long_task_no_engine)", "缺目标引擎")
	os.RemoveAll(codexLT)
	os.MkdirAll(codexLT, 0o755)
	resetLongTaskCache()
	eq(t, state("codex/m", true), "disabled(long_task_unreadable)", "目录在但脚本不可读")
	os.RemoveAll(codexLT)
	os.Symlink(agents, codexLT)
	resetLongTaskCache()
	eq(t, state("codex/m", true), "enabled", "指向同一安装的符号链接不是第二份")
	os.Remove(codexLT)
	nestedUser := filepath.Join(home, ".codex/skills/team/long-task")
	writeLongTask(t, nestedUser, "")
	eq(t, state("codex/m", true), "disabled(long_task_outdated)", "用户级根递归发现")
	os.RemoveAll(filepath.Join(home, ".codex/skills/team"))
	writeLongTask(t, filepath.Join(admin, "codex/long-task"), "")
	eq(t, state("codex/m", true), "disabled(long_task_outdated)", "系统配置层的管理员安装参与交集")
	os.RemoveAll(filepath.Join(admin, "codex"))

	// 显式覆盖目录同样是可信候选。
	custom := filepath.Join(home, "custom")
	writeLongTask(t, custom, "")
	t.Setenv("NAKAMA_LONG_TASK_DIR", custom)
	eq(t, state("codex/m", true), "disabled(long_task_outdated)", "显式目录参与交集")
	t.Setenv("NAKAMA_LONG_TASK_DIR", "")

	// agents 必须是纯字符串数组；缺字段才是旧版。
	writeLongTask(t, agents, `{"input_lock": 1, "agents": null}`)
	eq(t, state("codex/m", true), "disabled(long_task_no_engine)", "显式 null 不是旧版缺字段")
	writeLongTask(t, agents, `{"input_lock": 1, "agents": ["codex", null]}`)
	eq(t, state("codex/m", true), "disabled(long_task_no_engine)", "混入 null 元素")
	writeLongTask(t, agents, `{"input_lock": 1}`)
	eq(t, state("codex/m", true), "enabled", "缺字段按旧版：含 codex")
	// hosts 缺字段的旧版只支持 Herdr：Rex 编组 disabled，Herdr 不受影响。
	rexState := func() string {
		s, _ := autoCompactState(&Role{Engine: "codex/m"}, "owner", proj, "rex", true)
		return strings.TrimPrefix(s, " auto_compact=")
	}
	eq(t, rexState(), "disabled(long_task_no_host)", "旧版不支持 Rex")
	writeLongTask(t, agents, `{"input_lock": 1, "agents": ["codex"], "hosts": ["herdr", "rex"]}`)
	eq(t, rexState(), "enabled", "声明 rex 后启用")
	writeLongTask(t, agents, `{"input_lock": 1, "agents": ["codex"], "hosts": ["rex"]}`)
	eq(t, state("codex/m", true), "disabled(long_task_no_host)", "显式 hosts 不含 herdr")
	// 显式 null、空数组、非字符串元素、非数组都是非法声明：不沿用默认宿主，整组不支持任何宿主。
	for _, bad := range []string{`null`, `[]`, `["herdr", null]`, `"herdr"`} {
		writeLongTask(t, agents, `{"input_lock": 1, "agents": ["codex"], "hosts": `+bad+`}`)
		eq(t, state("codex/m", true), "disabled(long_task_no_host)", "hosts="+bad+" 对 herdr 不可用")
		eq(t, rexState(), "disabled(long_task_no_host)", "hosts="+bad+" 对 rex 不可用")
	}
	// 执行失败与旧版分开：argparse 的退出码 2 是旧版（见上），其他失败或输出不是 JSON 报 contract_failed。
	writeFile(t, filepath.Join(agents, "scripts/compact.py"), []byte("raise SystemExit(1)\n"))
	resetLongTaskCache()
	eq(t, state("codex/m", true), "disabled(long_task_contract_failed)", "脚本出错")
	writeFile(t, filepath.Join(agents, "scripts/compact.py"), []byte("print('not json')\n"))
	resetLongTaskCache()
	eq(t, state("codex/m", true), "disabled(long_task_contract_failed)", "输出不是 JSON")
	writeLongTask(t, agents, full)

	// 项目或额外来源的副本：存在即 disabled，且不执行它（逐字节相同也一样）；可信安装照常列出。
	var probedDirs []string
	old := longTaskContract
	t.Cleanup(func() { longTaskContract = old })
	longTaskContract = func(d string) ltContract { probedDirs = append(probedDirs, d); return old(d) }
	untrusted := func(engine, cwd, what string, b ...string) {
		t.Helper()
		probedDirs = nil
		got, dirs := autoCompactState(&Role{Engine: engine}, "owner", cwd, "herdr", true)
		eq(t, got, " auto_compact=disabled(long_task_untrusted_copy)", what)
		has(t, strings.Join(dirs, ","), b[0]+"(untrusted)", what+"：列出副本")
		eq(t, len(probedDirs), 0, what+"：判定前不执行任何 contract")
	}
	sub := filepath.Join(proj, "pkg")
	os.Mkdir(sub, 0o755)
	writeLongTask(t, filepath.Join(proj, ".agents/skills/long-task"), full)
	untrusted("codex/m", sub, "仓库内副本", filepath.Join(realPath(proj), ".agents/skills/long-task"))
	_, dirs := autoCompactState(&Role{Engine: "codex/m"}, "owner", sub, "herdr", true)
	has(t, strings.Join(dirs, ","), realPath(agents), "可信安装同时列出")
	os.RemoveAll(filepath.Join(proj, ".agents"))
	os.Symlink(filepath.Join(home, ".agents"), filepath.Join(proj, ".agents"))
	eq(t, state("codex/m", true), "enabled", "项目目录链接到同一可信安装：不是副本")
	os.Remove(filepath.Join(proj, ".agents"))
	// Codex 递归发现、按 name 识别，并加载项目配置层的 skills。
	writeLongTask(t, filepath.Join(proj, ".agents/skills/team/long-task"), full)
	untrusted("codex/m", proj, "项目根下的嵌套目录", filepath.Join(realPath(proj), ".agents/skills/team/long-task"))
	os.RemoveAll(filepath.Join(proj, ".agents"))
	named := filepath.Join(proj, ".agents/skills/compactor")
	writeFile(t, filepath.Join(named, "SKILL.md"), []byte("---\nname: \"long-task\"\ndescription: x\n---\n"))
	untrusted("codex/m", proj, "按 name 识别", filepath.Join(realPath(proj), ".agents/skills/compactor"))
	writeFile(t, filepath.Join(named, "SKILL.md"), []byte("---\n'name': long-task # 本地说明\ndescription: x\n---\n"))
	untrusted("codex/m", proj, "带注释与引号键的 name", filepath.Join(realPath(proj), ".agents/skills/compactor"))
	writeFile(t, filepath.Join(named, "SKILL.md"), []byte("---\nname: compactor\ndescription: long-task 的替代\n---\n"))
	eq(t, state("codex/m", true), "enabled", "无关 Skill")
	writeFile(t, filepath.Join(named, "SKILL.md"), []byte("---\nname: \"long\\u002dtask\"\ndescription: x\n---\n"))
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "转义写法无法确定")
	writeFile(t, filepath.Join(named, "SKILL.md"), []byte("---\nname: long-task\ndescription: x\n"))
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "frontmatter 未闭合")
	writeFile(t, filepath.Join(named, "SKILL.md"), []byte("\ufeff---\nname: long-task\ndescription: x\n---\n"))
	untrusted("codex/m", proj, "BOM 开头的 frontmatter", filepath.Join(realPath(proj), ".agents/skills/compactor"))
	writeFile(t, filepath.Join(named, "SKILL.md"), []byte("---\nname: compactor\ndescription: x\n---\n"))
	eq(t, state("codex/m", true), "enabled", "不可读用例的对照")
	os.Chmod(filepath.Join(named, "SKILL.md"), 0)
	if _, err := os.ReadFile(filepath.Join(named, "SKILL.md")); err == nil {
		t.Fatal("chmod 未生效")
	}
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "元数据不可读")
	os.Remove(filepath.Join(named, "SKILL.md"))
	if err := syscall.Mkfifo(filepath.Join(named, "SKILL.md"), 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() { done <- state("codex/m", true) }()
	select {
	case got := <-done:
		eq(t, got, "disabled(long_task_coverage_unproven)", "SKILL.md 是 FIFO：不阻塞")
	case <-time.After(5 * time.Second):
		t.Fatal("FIFO 让判定阻塞")
	}
	os.RemoveAll(filepath.Join(proj, ".agents"))
	writeLongTask(t, filepath.Join(proj, ".codex/skills/long-task"), full)
	untrusted("codex/m", proj, "项目配置层的 skills", filepath.Join(realPath(proj), ".codex/skills/long-task"))
	os.RemoveAll(filepath.Join(proj, ".codex"))

	// 反向别名：用户级入口或其脚本实际落在项目内，执行的就是项目文件。
	inRepo := filepath.Join(proj, "tools/long-task")
	writeLongTask(t, inRepo, full)
	os.Symlink(inRepo, codexLT)
	untrusted("codex/m", proj, "用户级入口指向项目内副本", codexLT)
	os.Rename(filepath.Join(inRepo, "scripts"), filepath.Join(inRepo, "s"))
	untrusted("codex/m", proj, "项目内副本缺脚本也按副本", codexLT)
	os.Rename(filepath.Join(inRepo, "s"), filepath.Join(inRepo, "scripts"))
	os.Remove(codexLT)
	writeLongTask(t, codexLT, full)
	script := filepath.Join(codexLT, "scripts/compact.py")
	os.Remove(script)
	os.Symlink(filepath.Join(inRepo, "scripts/compact.py"), script)
	untrusted("codex/m", proj, "脚本链接到项目文件", codexLT)
	os.RemoveAll(codexLT)
	os.RemoveAll(inRepo)

	// 插件：插件里的副本、可信入口指向插件副本都拒绝；插件入口指回可信安装不算副本。
	pluginDir := filepath.Join(home, ".codex/plugins/cache/m/p/1.0/skills")
	plugin := filepath.Join(pluginDir, "long-task")
	writeLongTask(t, plugin, full)
	untrusted("codex/m", proj, "旧组 + 可信安装合格 + 插件副本", plugin)
	os.Symlink(plugin, codexLT)
	untrusted("codex/m", proj, "可信入口指向插件副本", codexLT)
	os.Remove(codexLT)
	os.RemoveAll(plugin)
	os.Symlink(agents, plugin)
	eq(t, state("codex/m", true), "enabled", "插件入口指回可信安装")
	os.RemoveAll(filepath.Join(home, ".codex/plugins"))
	cfg := filepath.Join(home, ".codex/config.toml")
	writeFile(t, cfg, []byte("[[skills.config]]\nname = \"long-task\"\nenabled = false\n"))
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "启停规则可能停用唯一安装")
	writeFile(t, cfg, []byte("[[skills.config]]\npath = \"/x/hatch-pet/SKILL.md\"\nenabled = false\n# project_root_markers = [\".hg\"]\n"))
	eq(t, state("codex/m", true), "enabled", "其他 Skill 的启停与注释不影响")
	writeFile(t, cfg, []byte("project_root_markers = [\".hg\"]\n"))
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "改变项目根的配置")
	writeFile(t, cfg, []byte("\"project_root_mark\\u0065rs\" = [\".hg\"]\n"))
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "转义后的等价键")
	// 目录名与 Skill 名不同的唯一安装，被 path 选择器停用时名字里不会出现 long-task。
	os.Remove(cfg)
	os.RemoveAll(filepath.Join(home, ".agents/skills/long-task"))
	only := filepath.Join(home, ".agents/skills/compactor")
	writeLongTask(t, only, full)
	writeFile(t, filepath.Join(only, "SKILL.md"), []byte("---\nname: long-task\ndescription: x\n---\n"))
	eq(t, state("codex/m", true), "enabled", "按 name 识别的唯一可信安装")
	writeFile(t, cfg, []byte("[[skills.config]]\npath = \""+only+"/SKILL.md\"\nenabled = false\n"))
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "path 选择器可能停用唯一安装")
	// 相对路径按配置层目录解析（编组 cwd 不同）；指向 SKILL.md 的文件链接按文件身份比较。
	rel, _ := filepath.Rel(filepath.Dir(cfg), filepath.Join(only, "SKILL.md"))
	writeFile(t, cfg, []byte("[[skills.config]]\npath = \""+rel+"\"\nenabled = false\n"))
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "相对路径选择器")
	link := filepath.Join(home, "elsewhere/SKILL.md")
	os.MkdirAll(filepath.Dir(link), 0o755)
	os.Symlink(filepath.Join(only, "SKILL.md"), link)
	writeFile(t, cfg, []byte("[[skills.config]]\npath = \""+link+"\"\nenabled = false\n"))
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "选择器经文件链接指向安装")
	writeFile(t, cfg, []byte("[[skills.config]]\npath = \""+link+"\"  # archived copy\nenabled = false\n"))
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "选择器带行尾注释")
	writeFile(t, cfg, []byte("[[skills.config]]\npath = \"/x/hatch-pet/SKILL.md\" # other\nenabled = false\n"))
	eq(t, state("codex/m", true), "enabled", "无关选择器带注释")
	writeFile(t, cfg, []byte("[[skills.config]]\npath = \"/x/hatch-pet/SKILL.md\nenabled = false\n"))
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "无法确定的 path 值")
	writeFile(t, cfg, []byte("[skills]\nconfig = [{ path = \""+only+"/SKILL.md\", enabled = false }]\n"))
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "内联表里的 path 选择器")
	writeFile(t, cfg, []byte("# config = [{ path = \"/x\" }]\n"))
	eq(t, state("codex/m", true), "enabled", "注释掉的内联表")
	os.RemoveAll(filepath.Join(home, "elsewhere"))
	os.RemoveAll(only)
	writeLongTask(t, agents, full)
	os.Remove(cfg)
	writeFile(t, filepath.Join(admin, "config.toml"), []byte("project_root_markers = [\".hg\"]\n"))
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "系统配置层")
	os.Remove(filepath.Join(admin, "config.toml"))

	// Claude：托管目录参与交集；子目录的 .claude/skills 按需加载。
	claudeLT := filepath.Join(home, ".claude/skills/long-task")
	writeLongTask(t, claudeLT, full)
	eq(t, state("cc", true), "enabled", "claude 只有用户级安装")
	writeLongTask(t, filepath.Join(admin, "claude/long-task"), "")
	eq(t, state("cc", true), "disabled(long_task_outdated)", "企业托管安装参与交集")
	os.RemoveAll(filepath.Join(admin, "claude"))
	nested := filepath.Join(proj, "apps/web/.claude/skills/long-task")
	writeLongTask(t, nested, full)
	untrusted("cc", proj, "子目录的 .claude/skills", filepath.Join(realPath(proj), "apps/web/.claude/skills/long-task"))
	os.RemoveAll(filepath.Join(proj, "apps"))
	// 无 Git 根：嵌套 .claude/skills 自身就是受控位置；可信入口指向其中的 B 须拒绝，先经普通别名遍历也一样。
	loose := t.TempDir()
	nestedB := filepath.Join(loose, "sub/.claude/skills/b")
	writeFile(t, filepath.Join(nestedB, "SKILL.md"), []byte("---\nname: long-task\n---\n"))
	writeFile(t, filepath.Join(nestedB, "scripts/compact.py"), []byte("print('"+full+"')\n"))
	os.Symlink(filepath.Join(loose, "sub/.claude/skills"), filepath.Join(loose, "alias"))
	os.RemoveAll(claudeLT)
	os.Symlink(nestedB, claudeLT)
	untrusted("cc", loose, "可信入口指向无 Git 根的嵌套 Skill", claudeLT)
	os.Remove(claudeLT)
	// 子项目的 .claude/skills 入口链接到名字不同的目录。
	shared := filepath.Join(loose, "shared-skills/b")
	writeFile(t, filepath.Join(shared, "SKILL.md"), []byte("---\nname: long-task\ndescription: x\n---\n"))
	writeFile(t, filepath.Join(shared, "scripts/compact.py"), []byte("print('"+full+"')\n"))
	os.MkdirAll(filepath.Join(loose, "sub2/.claude"), 0o755)
	os.Symlink(filepath.Join(loose, "shared-skills"), filepath.Join(loose, "sub2/.claude/skills"))
	os.Symlink(shared, claudeLT)
	untrusted("cc", loose, "嵌套入口链接到其他名字的目录", claudeLT)
	os.Remove(claudeLT)
	writeLongTask(t, claudeLT, full)
	// 无 Git 根：整个用户级 Skill 根链接到项目里的实体 .claude/skills。
	owned := t.TempDir()
	writeLongTask(t, filepath.Join(owned, ".claude/skills/long-task"), full)
	userRoot := filepath.Join(home, ".claude/skills")
	os.Rename(userRoot, userRoot+".bak")
	os.Symlink(filepath.Join(owned, ".claude/skills"), userRoot)
	untrusted("cc", owned, "用户级根链接进项目", filepath.Join(userRoot, "long-task"))
	os.Remove(userRoot)
	// 整个用户级根链接到编组内由子项目共用的 shared-skills（实体在子项目之外、编组 cwd 之内）。
	os.Symlink(filepath.Join(loose, "shared-skills"), userRoot)
	untrusted("cc", loose, "用户级根链接到编组内共享目录", filepath.Join(userRoot, "b"))
	os.Remove(userRoot)
	os.Rename(userRoot+".bak", userRoot)
	// 大小写不敏感的卷上，同一项目目录的另一种拼写仍是项目内。
	if up := strings.ToUpper(realPath(proj)); up != realPath(proj) {
		if a, err := os.Stat(up); err == nil {
			if b, _ := os.Stat(proj); os.SameFile(a, b) {
				inRepoCase := filepath.Join(proj, "tools/long-task")
				writeLongTask(t, inRepoCase, full)
				os.RemoveAll(claudeLT)
				os.Symlink(filepath.Join(up, "tools/long-task"), claudeLT)
				untrusted("cc", proj, "大小写变体指向项目内副本", claudeLT)
				os.Remove(claudeLT)
				os.RemoveAll(filepath.Join(proj, "tools"))
				writeLongTask(t, claudeLT, full)
			}
		}
	}
	writeFile(t, filepath.Join(proj, ".agents/skills.json"), []byte(`{"skills":[{"path":"/shared"}]}`))
	eq(t, state("agy/m", true), "disabled(long_task_coverage_unproven)", "agy skills.json 引入共享目录")
	os.RemoveAll(filepath.Join(proj, ".agents"))

	// 查不到不等于不存在。
	os.Chmod(filepath.Join(home, ".codex/skills"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(home, ".codex/skills"), 0o755) })
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "Skill 根不可读")
	os.Chmod(filepath.Join(home, ".codex/skills"), 0o755)
	os.MkdirAll(filepath.Join(proj, ".agents"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(proj, ".agents"), 0o755) })
	eq(t, state("codex/m", true), "disabled(long_task_coverage_unproven)", "项目级目录无法查询")
	os.Chmod(filepath.Join(proj, ".agents"), 0o755)
	os.RemoveAll(filepath.Join(proj, ".agents"))

	// 双宿主上下文：本角色终端里同时有 Orca 上下文 → disabled；他人终端的行只作展示，且不探测。
	t.Setenv("ORCA_TERMINAL_HANDLE", "h1")
	eq(t, state("codex/m", true), "disabled(dual_context)", "双上下文")
	t.Setenv("ORCA_TERMINAL_HANDLE", "")
	probedDirs = nil
	eq(t, state("codex/m", false), "disabled(other_terminal)", "他人终端只展示")
	eq(t, len(probedDirs), 0, "他人终端不执行 contract")
	eq(t, state("codex/m", true), "enabled", "对照：本角色终端")
	eq(t, state("agy/m", true), "enabled", "agy 读 ~/.agents/skills")
}

// 管理员 Skill 根是机器级路径：测试指向临时目录，避免读到或执行本机的托管安装。
func isolateAdminSkillRoots(t *testing.T, dir string) {
	old := adminSkillRoots
	adminSkillRoots = map[string]string{"claude": filepath.Join(dir, "claude"), "codex": filepath.Join(dir, "codex")}
	t.Cleanup(func() { adminSkillRoots = old })
}

func TestCodexActivityAppearsWhileQueuedForInput(t *testing.T) {
	e := newEnv(t)
	e.config("codex")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	target := e.ident("W1")
	eq(t, target.Session, "", "门内仅有画面可用于识别活动")
	paneText := filepath.Join(e.root, "pane")
	writeFile(t, paneText, nil)
	t.Setenv("FAKE_PANE_TEXT_FILE", paneText)
	t.Setenv("FAKE_STATUS", "idle")
	n := e.count("agent", "prompt")
	readCount := func() string {
		b, _ := os.ReadFile(paneText + ".reads")
		return string(b)
	}
	var c *exec.Cmd
	var out *bytes.Buffer
	reason := (&app{st: newStore()}).withInputGate(target, func() {
		c, out = e.proc("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "test", "--file", e.ctx)
		deadline := time.Now().Add(6 * time.Second)
		for readCount() != "2" && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		eq(t, readCount(), "2", "锁外已读取两次空闲画面")
		writeFile(t, paneText, []byte("• Compacting conversation (1m 2s • esc to interrupt) · 2 background terminals running\r\n"))
	})
	eq(t, reason, "", "持有目标输入锁")
	if c.Wait() == nil {
		t.Fatal("锁内必须拒绝新活动")
	}
	has(t, out.String(), "codex_active", "门内重验")
	eq(t, e.count("agent", "prompt"), n, "门内零输入")
	writeFile(t, paneText, nil)
	has(t, e.mustRun("send", "--team", id, "--from", "O1", "--resend", "op/O1-000", "--wait-idle", "2s"), "delivery=SENT", "空闲后补投")
}

// 扫描上限按根计数：cwd 子树超限只让子树未证实，不把用户级根一并带成未证实。
func TestAutoCompactScanBudgetPerRoot(t *testing.T) {
	home, proj := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"NAKAMA_LONG_TASK_DIR", "CLAUDE_CONFIG_DIR", "ORCA_TERMINAL_HANDLE"} {
		t.Setenv(k, "")
	}
	isolateAdminSkillRoots(t, t.TempDir())
	os.Mkdir(filepath.Join(proj, ".git"), 0o755)
	for i := 0; i < 10; i++ {
		os.MkdirAll(filepath.Join(proj, "target", strconv.Itoa(i)), 0o755)
	}
	writeLongTask(t, filepath.Join(home, ".claude/skills/long-task"), `{"input_lock": 1, "agents": ["claude"]}`)
	defer func(n int) { ltScanLimit = n }(ltScanLimit)
	ltScanLimit = 5
	c := longTaskCandidates("claude", proj)
	if len(c.trusted) != 1 || len(c.unproven) != 1 || !strings.HasPrefix(c.unproven[0], realPath(proj)) {
		t.Fatalf("trusted=%v unproven=%v", c.trusted, c.unproven)
	}
}

// blocked/unknown 的等待走 agent wait --until（排除当前状态），而不是每 5s 起一次 agent get。
func TestResendWaitBlockedIsEventDriven(t *testing.T) {
	for _, cur := range []string{"blocked", "unknown"} {
		t.Run(cur, func(t *testing.T) {
			e, id, body := ccSetup(t)
			worker := id + "_execute"
			status := filepath.Join(e.root, "status")
			os.WriteFile(status, []byte(cur), 0o644)
			t.Setenv("NAKAMA_FAKE_STATUS_FILE", status)
			e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_e", "--to", "W1", "--title", "派单：事件", "--file", body)
			before := len(e.prompts(worker))
			t.Setenv("NAKAMA_FAKE_WAIT_UNTIL_SET", "idle") // 等待期间状态转为 idle
			has(t, e.mustRun("send", "--team", id, "--from", "O1", "--resend", "op_e/O1-000", "--wait-idle", "30s"), "delivery=SENT", "状态变化后补投")
			eq(t, len(e.prompts(worker)), before+1, "恰好一次 prompt")
			var until []string
			for _, v := range e.argvs() {
				if len(v) > 1 && v[0] == "agent" && v[1] == "wait" {
					for i, s := range v {
						if s == "--until" {
							until = append(until, v[i+1])
						}
					}
				}
			}
			eq(t, strings.Join(until, ","), strings.Join(slices.DeleteFunc([]string{"idle", "working", "blocked", "done", "unknown"}, func(s string) bool { return s == cur }), ","), "排除当前状态")
			eq(t, e.count("agent", "wait"), 1, "只等待一次")
		})
	}
}

// 旧 herdr 不认 --until 而立即失败：退回轮询，不忙循环，仍按期限 timeout。
func TestResendWaitBlockedFallsBackWithoutUntil(t *testing.T) {
	e, id, body := ccSetup(t)
	status := filepath.Join(e.root, "status")
	os.WriteFile(status, []byte("blocked"), 0o644)
	t.Setenv("NAKAMA_FAKE_STATUS_FILE", status)
	e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_f", "--to", "W1", "--title", "派单：兜底", "--file", body)
	t.Setenv("NAKAMA_FAKE_WAIT_NO_UNTIL", "1")
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op_f/O1-000", "--wait-idle", "2s"), "未投递（timeout）", "期限到仍 blocked")
	if n := e.count("agent", "wait"); n < 1 || n > 3 {
		t.Fatalf("agent wait 次数 %d 应有界（无忙循环）", n)
	}
}

// 宿主在对话框前拒绝（agent_blocked）：确证未送达，记 NOT_SENT 而不是 UNKNOWN。
func TestSendPromptBlockedIsNotSent(t *testing.T) {
	e, id, body := ccSetup(t)
	t.Setenv("FAKE_PROMPT_ERROR", "agent_blocked")
	out := e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_k", "--to", "W1", "--title", "派单：对话框", "--file", body)
	has(t, out, "delivery=NOT_SENT", "agent_blocked 为 NOT_SENT")
	has(t, out, "blocked", "原因为 blocked")
	eq(t, lastRow(filepath.Join(realPath(e.proj), ".nakama", id, "op_k"), "op_k/O1-000").Delivery, "NOT_SENT", "台账 NOT_SENT")
}
