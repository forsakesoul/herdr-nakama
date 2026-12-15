package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// newHandoffEnv：所有非交互测试固定 withTTY(false)，避免在真实终端里跑测试时 a.in 为 nil 或触发询问。
func newHandoffEnv(t *testing.T) *tenv {
	t.Helper()
	withTTY(t, false)
	e := newEnv(t)
	e.config("normal")
	return e
}

func writeHandoffFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "handoff.md")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func handoffMarkPath(id string) string {
	return filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "handoffs", id+".pending.json")
}

func handoffSnapPath(id string) string {
	return filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "handoffs", id+".md")
}

// noTeamSide：零 split、零编组状态。
func noTeamSide(t *testing.T, e *tenv, msg string) {
	t.Helper()
	eq(t, e.count("pane", "split"), 0, msg+"：零 split")
	ents, _ := os.ReadDir(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "teams"))
	eq(t, len(ents), 0, msg+"：零状态")
}

func handoffPrompts(e *tenv, name string) int {
	n := 0
	for _, p := range e.prompts(name) {
		if strings.Contains(p, "[HANDOFF]") {
			n++
		}
	}
	return n
}

func TestParseRoles(t *testing.T) {
	ok := map[string][2]int{"ow": {1, 0}, "oww": {2, 0}, "oaw": {1, 1}, "oaaw": {1, 2}, "wao": {1, 1}}
	for in, want := range ok {
		w, a, err := parseRoles(in)
		if err != nil || w != want[0] || a != want[1] {
			t.Errorf("parseRoles(%q) = %d,%d,%v; want %v", in, w, a, err, want)
		}
	}
	for _, in := range []string{"", "o", "w", "aw", "oo w", "owx", "oowww", "owwwww"} {
		if _, _, err := parseRoles(in); err == nil {
			t.Errorf("parseRoles(%q) 应报错", in)
		}
	}
}

func TestUpRolesCombinations(t *testing.T) {
	cases := []struct {
		roles   string
		args    []string
		members int
	}{
		{"ow", nil, 2},
		{"oww", nil, 3},
		{"oaw", []string{"--advisor", "cc"}, 3},
		{"oaaw", []string{"--advisor", "cc"}, 4},
	}
	for _, c := range cases {
		t.Run(c.roles, func(t *testing.T) {
			e := newHandoffEnv(t)
			e.mustRun(append([]string{"up", "--roles", c.roles}, c.args...)...)
			eq(t, e.count("pane", "split"), c.members, "成员数对应 split 次数")
			if strings.Contains(c.roles, "a") {
				eq(t, e.str("roles", "A1", "engine"), "cc", "Advisor 引擎")
			} else {
				roles, _ := e.state()["roles"].(map[string]any)
				if _, ok := roles["A1"]; ok {
					t.Fatal("无 a 不应建 Advisor")
				}
			}
		})
	}
}

func TestUpRolesIllegalCombinationsHaveNoSideEffects(t *testing.T) {
	e := newHandoffEnv(t)
	for _, args := range [][]string{
		{"up", "--roles", "x"},
		{"up", "--roles", ""},
		{"up", "--roles", "o"},
		{"up", "--roles", "wwa"},
		{"up", "--roles", "owwwww"},
		{"up", "--roles", "ow", "--workers", "2"},
		{"up", "--roles", "ow", "--advisors", "1"},
		{"up", "--roles", "oaw", "--advisor", "none"},
		{"up", "--roles", "ow", "--advisor", "cc"},
		{"up", "--roles", "ow", "--roles", "ow"},
		{"up", "--roles", "oaw"}, // normal 配置的 advisor 为 none：缺 Advisor 引擎，任何 split 前拒绝
	} {
		e.mustFail(args...)
		noTeamSide(t, e, strings.Join(args, " "))
	}
}

func TestUpHandoffRejectsBadContentWithoutSideEffects(t *testing.T) {
	e := newHandoffEnv(t)
	cases := map[string]string{
		"blank":   writeHandoffFile(t, " \n\t\n"),
		"oversz":  writeHandoffFile(t, strings.Repeat("a", handoffMaxBytes+1)),
		"missing": filepath.Join(t.TempDir(), "nope.md"),
	}
	for name, p := range cases {
		e.mustFail("up", "--handoff", p)
		noTeamSide(t, e, name)
	}
}

func TestUpHandoffDeliversExactSnapshotToOwnerOnce(t *testing.T) {
	e := newHandoffEnv(t)
	body := "# 任务\n第一行\n  第二行 含 ünïcode 与尾随空格  \n\n"
	e.mustRun("up", "--handoff", writeHandoffFile(t, body))
	id := e.teamID()
	eq(t, handoffPrompts(e, id+"_design"), 1, "Owner 恰好一条 [HANDOFF]")
	eq(t, handoffPrompts(e, id+"_execute"), 0, "Worker 不收交接")
	p := e.prompts(id + "_design")
	has(t, p[len(p)-1], handoffSnapPath(id), "提示中给出快照路径")
	got, err := os.ReadFile(handoffSnapPath(id))
	if err != nil || string(got) != body {
		t.Fatalf("快照应与原文逐字节一致：err=%v got=%q", err, got)
	}
	if _, err := os.Stat(handoffMarkPath(id)); !os.IsNotExist(err) {
		t.Fatalf("投递后标记应已删除：%v", err)
	}
	eq(t, e.str("phase"), "initialized", "强制自动初始化")
}

func TestUpHandoffFromStdin(t *testing.T) {
	e := newHandoffEnv(t)
	f, err := os.Open(writeHandoffFile(t, "stdin 任务\n"))
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = old; f.Close() })
	e.mustRun("up", "--handoff", "-")
	id := e.teamID()
	eq(t, handoffPrompts(e, id+"_design"), 1, "stdin 交接恰好一条")
}

func TestUpHandoffOrRolesRefusedOnExistingGroup(t *testing.T) {
	e := newHandoffEnv(t)
	e.mustRun("up")
	id := e.teamID()
	splits := e.count("pane", "split")
	e.mustFail("up", "--handoff", writeHandoffFile(t, "新任务\n"))
	e.mustFail("up", "--roles", "ow")
	eq(t, e.count("pane", "split"), splits, "已有组拒绝后零新增 split")
	ents, _ := os.ReadDir(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "teams"))
	eq(t, len(ents), 1, "仍只有一个编组")
	if _, err := os.Stat(handoffMarkPath(id)); !os.IsNotExist(err) {
		t.Fatal("拒绝后不应留下待投标记")
	}
}

func TestHandoffWaitsForIdleOwnerThenDeliversOnce(t *testing.T) {
	statusFile := filepath.Join(t.TempDir(), "status")
	if err := os.WriteFile(statusFile, []byte("working"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NAKAMA_FAKE_STATUS_FILE", statusFile)
	old := handoffIdleWait
	handoffIdleWait = 30 * time.Millisecond
	t.Cleanup(func() { handoffIdleWait = old })

	e := newHandoffEnv(t)
	ok, out := e.run("up", "--handoff", writeHandoffFile(t, "忙时交接\n"))
	if ok {
		t.Fatalf("Owner 忙时 up 应非零退出：\n%s", out)
	}
	has(t, out, "交接未投递", "忙时提示保留待投")
	id := e.teamID()
	if _, err := os.Stat(handoffMarkPath(id)); err != nil {
		t.Fatalf("忙时标记应保留：%v", err)
	}
	eq(t, handoffPrompts(e, id+"_design"), 0, "忙时不投递")

	if err := os.WriteFile(statusFile, []byte("idle"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.mustRun("init", "--team", id)
	eq(t, handoffPrompts(e, id+"_design"), 1, "空闲后重跑 init 投递一次")
	e.mustRun("init", "--team", id)
	eq(t, handoffPrompts(e, id+"_design"), 1, "再次 init 不重投")
}

func TestHandoffUnknownResolvedAndNeverResentWithoutDecision(t *testing.T) {
	e := newHandoffEnv(t)
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	raw := []byte("UNKNOWN 路径任务\n")
	if err := (&app{st: newStore()}).stageHandoff(id, raw, 1); err != nil {
		t.Fatal(err)
	}

	t.Setenv("FAKE_PROMPT_ERROR", "timeout") // 超时同样不证明未送达：必须走 UNKNOWN
	ok, out := e.run("init", "--team", id)
	if ok {
		t.Fatalf("投递不明时 init 应非零退出：\n%s", out)
	}
	has(t, out, "UNKNOWN", "提示走 resolve")
	eq(t, e.str("pending", "step"), "handoff", "pending 记为 handoff")
	eq(t, e.str("pending", "delivery"), "UNKNOWN", "pending 为 UNKNOWN")

	t.Setenv("FAKE_PROMPT_ERROR", "")
	ok, out = e.run("init", "--team", id)
	if ok {
		t.Fatalf("UNKNOWN 未决时不得自动重投：\n%s", out)
	}
	if _, err := os.Stat(handoffMarkPath(id)); err != nil {
		t.Fatalf("UNKNOWN 期间标记必须保留：%v", err)
	}

	e.mustRun("resolve", "--team", id, "--not-delivered")
	if _, err := os.Stat(handoffMarkPath(id)); err != nil {
		t.Fatalf("--not-delivered 应保留标记：%v", err)
	}
	before := handoffPrompts(e, id+"_design")
	e.mustRun("init", "--team", id)
	eq(t, handoffPrompts(e, id+"_design")-before, 1, "--not-delivered 后下次 init 重投一次")
	if _, err := os.Stat(handoffMarkPath(id)); !os.IsNotExist(err) {
		t.Fatal("投递成功后标记应删除")
	}
}

func TestHandoffResolveDeliveredDoesNotResend(t *testing.T) {
	e := newHandoffEnv(t)
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	if err := (&app{st: newStore()}).stageHandoff(id, []byte("已送达任务\n"), 1); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_PROMPT_ERROR", "prompt_failed")
	e.run("init", "--team", id)
	t.Setenv("FAKE_PROMPT_ERROR", "")
	e.mustRun("resolve", "--team", id, "--delivered")
	if _, err := os.Stat(handoffMarkPath(id)); !os.IsNotExist(err) {
		t.Fatal("--delivered 应先删标记")
	}
	before := handoffPrompts(e, id+"_design")
	e.mustRun("init", "--team", id)
	eq(t, handoffPrompts(e, id+"_design"), before, "--delivered 后不再投递")
}

// runTTY：以 TTY 与给定输入进程内运行 up（取代真实 stdin，供交互选引擎测试）。
func runTTY(t *testing.T, e *tenv, in string, args ...string) (bool, string) {
	t.Helper()
	withTTY(t, true)
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader(in))}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	err := a.dispatch(args)
	return err == nil, buf.String()
}

func TestUpRolesInteractiveEnginesOnlyOnTTY(t *testing.T) {
	e := newHandoffEnv(t)
	ok, out := runTTY(t, e, "cc\ncc\n", "up", "--roles", "ow")
	if !ok {
		t.Fatalf("交互建组应成功：\n%s", out)
	}
	eq(t, e.str("roles", "O1", "engine"), "cc", "交互选择的 Owner 引擎")
	eq(t, e.str("roles", "W1", "engine"), "cc", "交互选择的 Worker 引擎")
}

func TestUpRolesInteractiveEOFCancelsWithoutSideEffects(t *testing.T) {
	e := newHandoffEnv(t)
	ok, _ := runTTY(t, e, "", "up", "--roles", "ow")
	if ok {
		t.Fatal("EOF 应取消")
	}
	noTeamSide(t, e, "交互 EOF")
}

func TestUpRolesNonTTYKeepsConfiguredEngines(t *testing.T) {
	withTTY(t, false)
	e := newHandoffEnv(t)
	e.mustRun("up", "--roles", "ow")
	eq(t, e.str("roles", "O1", "engine"), "codex/gpt-6.2-sol:high", "非 TTY 沿用配置 Owner")
	eq(t, e.str("roles", "W1", "engine"), "pi/model-x:low", "非 TTY 沿用配置 Worker")
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestExplicitEmptyFlagsRejectedNewAndExisting(t *testing.T) {
	e := newHandoffEnv(t)
	for _, args := range [][]string{
		{"up", "--handoff", ""},
		{"up", "--roles", "ow", "--workers", ""},
		{"up", "--roles", "ow", "--advisors", ""},
	} {
		e.mustFail(args...)
		noTeamSide(t, e, strings.Join(args, " "))
	}

	e.mustRun("up")
	splits := e.count("pane", "split")
	e.mustFail("up", "--handoff", "")
	e.mustFail("up", "--roles", "ow", "--workers", "")
	eq(t, e.count("pane", "split"), splits, "已有组显式空值零副作用")
	eq(t, e.str("phase"), "launched", "已有组状态未变")
}

func TestPartialGroupRefusesHandoffAndRolesWithoutSideEffects(t *testing.T) {
	e := newHandoffEnv(t)
	e.mustRun("up")
	e.stateSet(func(m map[string]any) { m["phase"] = "starting" })
	splits := e.count("pane", "split")
	e.mustFail("up", "--handoff", writeHandoffFile(t, "半组任务\n"))
	e.mustFail("up", "--roles", "ow")
	eq(t, e.count("pane", "split"), splits, "半组拒绝后零 split")
	eq(t, e.str("phase"), "starting", "半组状态未被恢复")
	if _, err := os.Stat(handoffMarkPath(e.teamID())); !os.IsNotExist(err) {
		t.Fatal("半组拒绝后不应留下待投标记")
	}
}

func TestHandoffOwnerOnlyWithAdvisorsAndHashedPrompt(t *testing.T) {
	e := newHandoffEnv(t)
	body := "多角色任务\n第二行\n"
	e.mustRun("up", "--roles", "oaw", "--advisor", "cc", "--handoff", writeHandoffFile(t, body))
	id := e.teamID()
	eq(t, handoffPrompts(e, id+"_design"), 1, "Owner 独收一条")
	eq(t, handoffPrompts(e, id+"_execute"), 0, "Worker 零收")
	eq(t, handoffPrompts(e, id+"_advisor"), 0, "Advisor 零收")
	p := e.prompts(id + "_design")
	has(t, p[len(p)-1], "sha256："+sha256Hex(body), "提示带正文 sha256")
	has(t, p[len(p)-1], "字节数："+fmt.Sprint(len(body)), "提示带字节数")
}

func TestUpHandoffFromStdinIsByteExact(t *testing.T) {
	e := newHandoffEnv(t)
	body := "stdin 第一行\n\n  缩进第二行 ünï  \n"
	f, err := os.Open(writeHandoffFile(t, body))
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = old; f.Close() })
	e.mustRun("up", "--handoff", "-")
	got, err := os.ReadFile(handoffSnapPath(e.teamID()))
	if err != nil || string(got) != body {
		t.Fatalf("stdin 快照应逐字节一致：err=%v got=%q", err, got)
	}
}

func TestHandoffSnapshotDriftRefusedAtDeliveryAndOriginalRewriteIgnored(t *testing.T) {
	statusFile := filepath.Join(t.TempDir(), "status")
	os.WriteFile(statusFile, []byte("working"), 0o644)
	t.Setenv("NAKAMA_FAKE_STATUS_FILE", statusFile)
	old := handoffIdleWait
	handoffIdleWait = 30 * time.Millisecond
	t.Cleanup(func() { handoffIdleWait = old })

	e := newHandoffEnv(t)
	orig := writeHandoffFile(t, "原文\n")
	e.run("up", "--handoff", orig)
	id := e.teamID()
	// 投递前改写原文件：不影响投递内容。
	os.WriteFile(orig, []byte("改写后的原文件\n"), 0o600)
	// 等待期间改写快照：必须拒绝投递。
	os.WriteFile(handoffSnapPath(id), []byte("被篡改\n"), 0o600)
	os.WriteFile(statusFile, []byte("idle"), 0o644)
	ok, out := e.run("init", "--team", id)
	if ok {
		t.Fatalf("快照被改写应拒绝投递：\n%s", out)
	}
	has(t, out, "sha256", "拒绝原因说明快照不符")
	eq(t, handoffPrompts(e, id+"_design"), 0, "快照被改写时零投递")
}

func TestHandoffUsesSnapshotNotRewrittenOriginal(t *testing.T) {
	statusFile := filepath.Join(t.TempDir(), "status")
	os.WriteFile(statusFile, []byte("working"), 0o644)
	t.Setenv("NAKAMA_FAKE_STATUS_FILE", statusFile)
	old := handoffIdleWait
	handoffIdleWait = 30 * time.Millisecond
	t.Cleanup(func() { handoffIdleWait = old })

	e := newHandoffEnv(t)
	orig := writeHandoffFile(t, "原文\n")
	e.run("up", "--handoff", orig)
	id := e.teamID()
	os.WriteFile(orig, []byte("改写后的原文件\n"), 0o600)
	os.WriteFile(statusFile, []byte("idle"), 0o644)
	e.mustRun("init", "--team", id)
	p := e.prompts(id + "_design")
	has(t, p[len(p)-1], "sha256："+sha256Hex("原文\n"), "投递的是快照（原文）而非改写后的文件")
}

func TestHandoffStatusThreeStates(t *testing.T) {
	e := newHandoffEnv(t)
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	if err := (&app{st: newStore()}).stageHandoff(id, []byte("状态任务\n"), 1); err != nil {
		t.Fatal(err)
	}
	has(t, e.mustRun("status", "--team", id), "交接：待投", "标记在为待投")

	t.Setenv("FAKE_PROMPT_ERROR", "prompt_failed")
	e.run("init", "--team", id)
	t.Setenv("FAKE_PROMPT_ERROR", "")
	has(t, e.mustRun("status", "--team", id), "结果不明", "UNKNOWN 优先显示")

	e.mustRun("resolve", "--team", id, "--delivered")
	has(t, e.mustRun("status", "--team", id), "交接：已投", "凭据存在即已投")
}

func TestHandoffCrashAfterRenameDoesNotResend(t *testing.T) {
	e := newHandoffEnv(t)
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	st := newStore()
	if err := (&app{st: st}).stageHandoff(id, []byte("崩溃任务\n"), 1); err != nil {
		t.Fatal(err)
	}
	// 模拟：凭据已改名成功，但 Team.pending 尚未清除就崩溃。
	if err := os.Rename(st.handoffMarkFile(id), st.handoffDeliveredFile(id)); err != nil {
		t.Fatal(err)
	}
	e.stateSet(func(m map[string]any) {
		m["pending"] = map[string]any{"op_id": "x", "role": "O1", "step": "handoff", "delivery": "UNKNOWN"}
	})
	before := handoffPrompts(e, id+"_design")
	e.mustRun("resolve", "--team", id, "--delivered")
	e.mustRun("init", "--team", id)
	eq(t, handoffPrompts(e, id+"_design"), before, "凭据已在：不重投")
	if e.state()["pending"] != nil {
		t.Fatal("pending 应已清除")
	}
}

func TestHandoffGateRechecksOwnerInsideGate(t *testing.T) {
	e := newHandoffEnv(t)
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	a := &app{st: newStore(), root: e.repoRoot, stdout: io.Discard, stderr: io.Discard}
	a.rt = herdr.Runtime{Stdout: io.Discard, Stderr: io.Discard}
	if err := a.stageHandoff(id, []byte("门内任务\n"), 1); err != nil {
		t.Fatal(err)
	}
	tm, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	_, mark, err := a.pendingHandoff(tm)
	if err != nil {
		t.Fatal(err)
	}
	key, err := a.lockKey(*tm.role(ownerKey).Identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_STATUS", "working")
	if why := a.handoffGateCheck(tm, ownerKey, key, mark); why == "" {
		t.Fatal("Owner 忙时门内复核应拒绝")
	}
	t.Setenv("FAKE_STATUS", "idle")
	if why := a.handoffGateCheck(tm, ownerKey, key, mark); why != "" {
		t.Fatalf("Owner 空闲时门内复核应通过：%s", why)
	}
	if err := a.stageHandoff(id, []byte("被改写\n"), 1); err != nil {
		t.Fatal(err)
	}
	if why := a.handoffGateCheck(tm, ownerKey, key, mark); why == "" {
		t.Fatal("快照在门前被改写时应拒绝")
	}
}

// 输入期信号：TTY 询问与 --handoff - 读 stdin 期间收到信号须立即零副作用退出。
func TestUpSignalDuringInputExitsWithoutSideEffects(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		tty  string
	}{
		{"tty-question", []string{"up", "--roles", "ow"}, "1"},
		{"stdin-handoff", []string{"up", "--handoff", "-"}, ""},
	} {
		for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
			t.Run(tc.name+"/"+sig.String(), func(t *testing.T) {
				e := newHandoffEnv(t)
				e.anchorEnv(t)
				exe, _ := os.Executable()
				cmd := exec.Command(exe, append([]string{"--hr-run-main"}, tc.args...)...)
				cmd.Env = append(os.Environ(), "HERDR_PLUGIN_ROOT="+e.repoRoot, "NAKAMA_TEST_TTY="+tc.tty)
				in, _ := cmd.StdinPipe()
				defer in.Close()
				out, _ := cmd.StdoutPipe()
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				if tc.tty != "" {
					rd := bufio.NewReader(out)
					for {
						line, err := rd.ReadString(':')
						if err != nil {
							t.Fatalf("未见提示：%v", err)
						}
						if strings.Contains(line, "Owner 引擎") {
							break
						}
					}
				} else {
					time.Sleep(200 * time.Millisecond) // 让进程阻塞在读 stdin
				}
				cmd.Process.Signal(sig)
				waited := make(chan error, 1)
				go func() { waited <- cmd.Wait() }()
				select {
				case err := <-waited:
					if err == nil {
						t.Fatal("应非零退出")
					}
				case <-time.After(5 * time.Second):
					cmd.Process.Kill()
					t.Fatal("输入阶段收到信号应立即退出")
				}
				noTeamSide(t, e, "输入期信号")
			})
		}
	}
}

// 门内最后一次中断检查：核验期间（agent get 阻塞中）收到信号，首个任务不得提交。
func TestHandoffInterruptedDuringGateCheckSubmitsNothing(t *testing.T) {
	e := newHandoffEnv(t)
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	var buf syncBuf
	a := &app{st: newStore(), root: e.repoRoot, stdout: &buf, stderr: &buf}
	a.rt = herdr.Runtime{Stdout: &buf, Stderr: &buf}
	if err := a.stageHandoff(id, []byte("中断任务\n"), 1); err != nil {
		t.Fatal(err)
	}
	tm, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	barrier := t.TempDir()
	t.Setenv("NAKAMA_FAKE_GET_BARRIER", barrier)
	// 前两次 get 是 awaitOwnerIdle 的空闲确认；第三次落在门内身份核验上。
	t.Setenv("NAKAMA_FAKE_GET_BARRIER_SKIP", "2")
	done := make(chan bool, 1)
	go func() { done <- a.deliverHandoff(tm) }()
	waitFile(t, filepath.Join(barrier, "ready"))
	a.stop.Store(true)
	os.WriteFile(filepath.Join(barrier, "release"), nil, 0o644)
	if <-done {
		t.Fatal("门内被中断后不应报告送达")
	}
	// 必须是门内分支（而非等待 Owner 空闲的分支）拒绝，否则测试没有覆盖门内检查。
	has(t, buf.String(), "暂不能接收交接", "拒绝发生在输入门内")
	eq(t, handoffPrompts(e, id+"_design"), 0, "中断后零 [HANDOFF] 提交")
	after, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Pending != nil {
		t.Fatal("未提交分支应清空 pending")
	}
	if _, err := os.Stat(handoffMarkPath(id)); err != nil {
		t.Fatalf("未提交分支应保留标记：%v", err)
	}
}

// 半组续建中途收到信号：在途 split 落盘，之后不启动后续副作用，锁释放。
func TestSignalDuringHalfGroupResumeLetsSplitFinishThenStops(t *testing.T) {
	e := newHandoffEnv(t)
	e.mustRun("up")
	e.stateSet(func(m map[string]any) {
		m["phase"] = "starting"
		w := dig(m, "roles", "W1").(map[string]any)
		w["pane"], w["launched"], w["launch_identity"], w["identity"] = nil, false, nil, nil
	})
	splitsBefore, startsBefore, runsBefore := e.count("pane", "split"), e.count("agent", "start"), e.count("pane", "run")
	// 假 herdr 的第 n 次 split 返回 w0:p(9+n)：在途的那次即 splitsBefore+1。
	wantPane := fmt.Sprintf("w0:p%d", 9+splitsBefore+1)
	exe, _ := os.Executable()
	barrier := filepath.Join(e.root, "resume-barrier")
	os.MkdirAll(barrier, 0o755)
	t.Setenv("NAKAMA_FAKE_SPLIT_BARRIER", barrier)
	cmd := exec.Command(exe, "--hr-run-main", "up")
	cmd.Env = append(os.Environ(), "HERDR_PLUGIN_ROOT="+e.repoRoot)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFile(t, filepath.Join(barrier, "ready"))
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(barrier, "release"), nil, 0o644)
	err := cmd.Wait()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 1 {
		t.Fatalf("应以 1 退出，得到 %v", err)
	}
	eq(t, e.count("pane", "split"), splitsBefore+1, "仅在途的那次 split")
	eq(t, e.str("roles", "W1", "pane"), wantPane, "在途 split 的结果（W1 pane）已落盘")
	if e.state()["pending"] != nil {
		t.Fatal("中断后 Team.pending 应为空")
	}
	eq(t, e.count("agent", "start"), startsBefore, "之后无新 start")
	eq(t, e.count("pane", "run"), runsBefore, "之后无新 pane run")
	left, _ := filepath.Glob(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "locks", "*.lock"))
	eq(t, len(left), 0, "锁已释放")
}
