package main

import (
	"bufio"
	"errors"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func (e *tenv) anchorEnv(t *testing.T) {
	t.Setenv("NAKAMA_ANCHOR_PANE", "w0:p1")
	t.Setenv("NAKAMA_ANCHOR_CWD", e.proj)
	t.Setenv("HERDR_PANE_ID", "w9:p9") // overlay 自身；绝不能被当作锚点
}

func withTTY(t *testing.T, tty bool) {
	old := stdinIsTTY
	stdinIsTTY = func() bool { return tty }
	t.Cleanup(func() { stdinIsTTY = old })
}

// 以给定输入在进程内运行 pick（假 herdr 仍是子进程）。
func (e *tenv) pick(in string) (bool, string) {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader(in))}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	return a.cmdPick(nil) == nil, buf.String()
}

func (e *tenv) noSideEffects(t *testing.T) {
	t.Helper()
	eq(t, e.count("pane", "split"), 0, "0 split")
	eq(t, e.count("agent", "start"), 0, "0 start")
	eq(t, e.count("pane", "run"), 0, "0 run")
	ents, _ := os.ReadDir(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "teams"))
	eq(t, len(ents), 0, "无 Team 文件")
}

func TestOpenPicker(t *testing.T) { // a
	e := newEnv(t)
	t.Setenv("HERDR_PLUGIN_CONTEXT_JSON", string(fixture(t, "plugin_context_invoke.json")))
	a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	if err := a.cmdOpenPicker(nil); err != nil {
		t.Fatal(err)
	}
	var open []string
	for _, v := range e.argvs() {
		if len(v) > 2 && v[0] == "plugin" && v[1] == "pane" && v[2] == "open" {
			open = v
		}
	}
	if open == nil {
		t.Fatal("应调用 plugin pane open")
	}
	line := strings.Join(open, " ")
	for _, bad := range []string{"--target-pane", "--workspace", "--direction"} {
		hasNot(t, line, bad, "overlay 不得带")
	}
	cwd, _ := filepath.EvalSymlinks(e.proj)
	has(t, line, "--placement overlay", "placement")
	has(t, line, "--entrypoint picker", "entrypoint")
	has(t, line, "--env NAKAMA_ANCHOR_PANE=w1P:p2", "锚点 pane 来自 context")
	has(t, line, "--env NAKAMA_ANCHOR_CWD="+cwd, "锚点 cwd")

	// 锚点核验失败 → 不 open
	e2 := newEnv(t)
	t.Setenv("HERDR_PLUGIN_CONTEXT_JSON", string(fixture(t, "plugin_context_invoke.json")))
	t.Setenv("NAKAMA_FAKE_PANE_GET_FAIL", "1")
	b := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: e2.repoRoot, st: newStore()}
	b.rt = herdr.Runtime{Stdout: b.stdout, Stderr: b.stderr}
	if b.cmdOpenPicker(nil) == nil {
		t.Fatal("核验失败应拒绝")
	}
	eq(t, e2.count("plugin", "pane"), 0, "不调用 open")

	// open 失败 → 非零，不重试
	t.Setenv("NAKAMA_FAKE_PANE_GET_FAIL", "")
	t.Setenv("NAKAMA_FAKE_PLUGIN_OPEN_FAIL", "1")
	c := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: e2.repoRoot, st: newStore()}
	c.rt = herdr.Runtime{Stdout: c.stdout, Stderr: c.stderr}
	if c.cmdOpenPicker(nil) == nil {
		t.Fatal("open 失败应非零")
	}
	eq(t, e2.count("plugin", "pane"), 1, "不重试")
}

func TestPickCreatesTeamFromPickedEngines(t *testing.T) { // b
	e := newEnv(t)
	e.config("normal")
	e.anchorEnv(t)
	withTTY(t, true)
	ok, out := e.pick("\n\n\n\ny\n") // 三次默认：sol / ds(按角色展开) / none
	if !ok {
		t.Fatalf("应成功：\n%s", out)
	}
	has(t, out, "Owner   codex/gpt-6.2-sol:high", "摘要")
	has(t, out, "Worker  pi/model-x:low", "摘要按角色展开对象别名")
	eq(t, e.str("roles", "O1", "engine"), "codex/gpt-6.2-sol:high", "Owner 引擎=摘要")
	eq(t, e.str("roles", "W1", "engine"), "pi/model-x:low", "Worker 引擎=摘要")
	eq(t, e.str("anchor", "pane_id"), "w0:p1", "锚点来自 env 而非 HERDR_PANE_ID")
	eq(t, e.argvOf("pane", "split", "--pane")[3], "w0:p1", "split 到锚点")
	for _, v := range e.argvs() {
		for _, x := range v {
			if x == "w9:p9" {
				t.Fatalf("不得触碰 overlay 自身 pane：%v", v)
			}
		}
	}
	hasNot(t, out, "demo-provider", "不显示 provider")

	e = newEnv(t)
	e.config("normal")
	e.anchorEnv(t)
	ok, out = e.pick("codex/gpt-6.1-luna:medium\ncodex/gpt-6.2-sol\n\nnone\nyes\n")
	if !ok {
		t.Fatalf("完整写法应成功：\n%s", out)
	}
	eq(t, e.str("roles", "O1", "engine"), "codex/gpt-6.1-luna:medium", "完整写法 Owner")
	eq(t, e.str("roles", "W1", "engine"), "codex/gpt-6.2-sol", "完整写法 Worker")
	eq(t, e.str("roles", "A1"), "<nil>", "Advisor none")
}

func TestPickRepromptsOnInvalid(t *testing.T) { // c
	e := newEnv(t)
	e.config("normal")
	e.anchorEnv(t)
	withTTY(t, true)
	ok, out := e.pick("bogus\npi/model with space\nnone\n\n\n\n\ny\n")
	if !ok {
		t.Fatalf("重问后应成功：\n%s", out)
	}
	has(t, out, "无法识别的引擎：bogus", "未知简写")
	has(t, out, "无法识别的引擎：pi/model with space", "坏格式")
	has(t, out, "Owner 不能是 none", "Owner 拒绝 none")
	eq(t, e.count("pane", "split"), 2, "最终只建一次组")

	e = newEnv(t)
	e.config("normal")
	e.anchorEnv(t)
	ok, _ = e.pick("bogus\n") // 确认前输入结束
	eq(t, ok, false, "EOF 应非零")
	e.noSideEffects(t)
}

func TestPickCancelAndRejections(t *testing.T) { // d
	cases := map[string]struct {
		in  string
		tty bool
		pre func(e *tenv, t *testing.T)
	}{
		"确认答 n":       {"\n\n\n\nn\n", true, nil},
		"确认为空(默认 N)":  {"\n\n\n\n\n", true, nil},
		"确认前 EOF":     {"\n\n\n\n", true, nil},
		"非 TTY":       {"\n\n\n\ny\n", false, nil},
		"锚点 env 缺失":   {"\n\n\n\ny\n", true, func(e *tenv, t *testing.T) { t.Setenv("NAKAMA_ANCHOR_PANE", "") }},
		"pane get 失败": {"\n\n\n\ny\n", true, func(e *tenv, t *testing.T) { t.Setenv("NAKAMA_FAKE_PANE_GET_FAIL", "1") }},
		"cwd 漂移":      {"\n\n\n\ny\n", true, func(e *tenv, t *testing.T) { t.Setenv("NAKAMA_ANCHOR_CWD", filepath.Join(e.root, "elsewhere")) }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.config("normal")
			e.anchorEnv(t)
			withTTY(t, c.tty)
			if c.pre != nil {
				c.pre(e, t)
			}
			e.pick(c.in)
			e.noSideEffects(t)
		})
	}
}

func TestPickExistingTeamShowsFrozenEngines(t *testing.T) { // e
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	splits := e.count("pane", "split")
	e.anchorEnv(t)
	withTTY(t, true)
	ok, out := e.pick("\n")
	if !ok {
		t.Fatalf("应正常退出：\n%s", out)
	}
	has(t, out, e.teamID(), "显示现有组")
	has(t, out, "codex/gpt-6.2-sol:high", "显示冻结引擎")
	has(t, out, "选择 [回车关闭]", "进入管理菜单")
	hasNot(t, out, "引擎 [默认", "不再询问")
	eq(t, e.count("pane", "split"), splits, "零新增副作用")
}

// 旧 workspace 关闭后锚点 pane ID 被新 pane 复用：terminal 变了且成员 pane 全部关闭 → 提示归档后新建；
// 成员 pane 仍在（重启）则照旧进入管理菜单。
func TestPickLeftoverTeamOnReusedPaneID(t *testing.T) {
	setup := func(t *testing.T, closeMembers bool) (*tenv, string) {
		e := newEnv(t)
		e.config("normal")
		e.mustRun("up")
		old := e.teamID()
		t.Setenv("FAKE_ANCHOR_TERM", "term_reused")
		if closeMembers {
			t.Setenv("FAKE_CLOSED_PANES", e.str("roles", "O1", "pane")+","+e.str("roles", "W1", "pane"))
		}
		e.anchorEnv(t)
		withTTY(t, true)
		return e, old
	}
	t.Run("重启后成员仍在", func(t *testing.T) {
		e, old := setup(t, false)
		ok, out := e.pick("\n")
		eq(t, ok, true, "回车关闭")
		has(t, out, "nakama：管理编组 "+old, "进入管理菜单")
		hasNot(t, out, "被复用的 pane ID", "不误判为遗留编组")
	})
	t.Run("拒绝归档", func(t *testing.T) {
		e, old := setup(t, true)
		ok, out := e.pick("n\n")
		eq(t, ok, true, "取消正常退出")
		has(t, out, "被复用的 pane ID", "说明原因")
		hasNot(t, out, "管理编组", "不进管理菜单")
		eq(t, e.teamID(), old, "旧编组保留")
	})
	t.Run("归档后新建", func(t *testing.T) {
		e, old := setup(t, true)
		ok, out := e.pick("y\n\n\n\n\ny\n")
		if !ok {
			t.Fatalf("应成功：\n%s", out)
		}
		has(t, out, "编组 "+old+" 已解散", "旧编组归档")
		has(t, out, "nakama：选择引擎并建组", "进入新建")
		if e.teamID() == old {
			t.Fatalf("应建出新编组：\n%s", out)
		}
		eq(t, e.str("anchor", "terminal_id"), "term_reused", "新编组记录当前 terminal")
	})
}

// f：结果页等回车时锁已释放、状态已落盘（成功与失败各一）。
func TestPickReleasesLocksBeforeResultPage(t *testing.T) {
	for name, failSplit := range map[string]bool{"成功": false, "失败": true} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.config("normal")
			e.anchorEnv(t)
			withTTY(t, true)
			if failSplit {
				t.Setenv("NAKAMA_FAKE_SPLIT_FAIL_AT", "1")
			}
			pr, pw := io.Pipe()
			var buf syncBuf
			a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), in: bufio.NewReader(pr)}
			a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
			done := make(chan error, 1)
			go func() { done <- a.cmdPick(nil) }()
			io.WriteString(pw, "\n\n\n\ny\n")
			deadline := time.Now().Add(20 * time.Second)
			for !strings.Contains(buf.String(), "按回车关闭") {
				if time.Now().After(deadline) {
					t.Fatalf("未到结果页：\n%s", buf.String())
				}
				time.Sleep(20 * time.Millisecond)
			}
			locks, _ := filepath.Glob(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "locks", "*.lock"))
			eq(t, len(locks), 0, "等待回车时锁已释放")
			if _, err := os.Stat(e.stateFile()); err != nil {
				t.Fatal("状态应已落盘")
			}
			io.WriteString(pw, "\n")
			err := <-done
			eq(t, err != nil, failSplit, "返回值反映 cmdUp 结果")
		})
	}
}

// g：输入阶段对真实入口发信号 → 及时退出、零副作用。
func TestPickSignalDuringInput(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			e := newEnv(t)
			e.config("normal")
			e.anchorEnv(t)
			exe, _ := os.Executable()
			cmd := exec.Command(exe, "--hr-run-main", "pick")
			cmd.Env = append(os.Environ(), "HERDR_PLUGIN_ROOT="+e.repoRoot, "NAKAMA_TEST_TTY=1")
			in, _ := cmd.StdinPipe()
			defer in.Close()
			out, _ := cmd.StdoutPipe()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			rd := bufio.NewReader(out)
			for { // 等到首个提示出现，确保已阻塞在读入上
				line, err := rd.ReadString(':')
				if err != nil {
					t.Fatalf("未见提示：%v", err)
				}
				if strings.Contains(line, "Owner 引擎") {
					break
				}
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
			e.noSideEffects(t)
		})
	}
}

// F1①：执行期间收到信号 → 在途 split 落盘后非零退出，不停在结果页等输入，锁已释放。
func TestPickSignalDuringExecutionExitsWithoutResultPage(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.anchorEnv(t)
	barrier := filepath.Join(e.root, "split-barrier")
	os.MkdirAll(barrier, 0o755)
	t.Setenv("NAKAMA_FAKE_SPLIT_BARRIER", barrier)
	exe, _ := os.Executable()
	cmd := exec.Command(exe, "--hr-run-main", "pick")
	cmd.Env = append(os.Environ(), "HERDR_PLUGIN_ROOT="+e.repoRoot, "NAKAMA_TEST_TTY=1")
	in, _ := cmd.StdinPipe()
	defer in.Close() // 保持打开：若进程错误地停在结果页，会卡住而不是读到 EOF
	var out syncBuf
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	io.WriteString(in, "\n\n\n\ny\n")
	waitFile(t, filepath.Join(barrier, "ready"))
	cmd.Process.Signal(syscall.SIGTERM)
	os.WriteFile(filepath.Join(barrier, "release"), nil, 0o644)
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err := <-waited:
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 1 {
			t.Fatalf("应以 1 退出：%v\n%s", err, out.String())
		}
	case <-time.After(15 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("不应停在结果页等待输入：\n%s", out.String())
	}
	has(t, out.String(), "被信号中断：已完成的结果已落盘", "中断提示")
	hasNot(t, out.String(), "按回车关闭", "不进入结果页")
	locks, _ := filepath.Glob(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "locks", "*.lock"))
	eq(t, len(locks), 0, "锁已释放")
	eq(t, e.str("roles", "O1", "pane"), "w0:p10", "在途 split 已落盘")
	eq(t, e.count("agent", "start"), 0, "之后无 start")
}

// F1②：信号恰落在 cmdUp 返回与锁释放之间 → 锁仍被释放，不遗留。
func TestPickSignalInLockReleaseWindow(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.anchorEnv(t)
	withTTY(t, true)
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader("\n\n\n\ny\n"))}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.beforeUnlock = func() {
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
		for i := 0; i < 200 && !a.stop.Load(); i++ {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if a.cmdPick(nil) == nil {
		t.Fatal("被信号中断应非零")
	}
	locks, _ := filepath.Glob(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "locks", "*.lock"))
	eq(t, len(locks), 0, "锁已释放")
	has(t, buf.String(), "被信号中断", "提示")
	hasNot(t, buf.String(), "按回车关闭", "不进入结果页")
}

// F2：确认期间同 anchor 出现 starting 半组 → picker 不恢复、不接管。
func TestPickRefusesTeamCreatedDuringConfirm(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.anchorEnv(t)
	withTTY(t, true)
	pr, pw := io.Pipe()
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), in: bufio.NewReader(pr)}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	done := make(chan error, 1)
	go func() { done <- a.cmdPick(nil) }()
	io.WriteString(pw, "\n\n\n\n")
	for i := 0; i < 500 && !strings.Contains(buf.String(), "确认建组？"); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	e.mustRun("up", "--pane", "w0:p1")
	e.stateSet(func(m map[string]any) {
		m["phase"] = "starting"
		w := dig(m, "roles", "W1").(map[string]any)
		w["pane"], w["launched"], w["launch_identity"], w["identity"] = nil, false, nil, nil
	})
	before, _ := os.ReadFile(e.stateFile())
	splits, starts := e.count("pane", "split"), e.count("agent", "start")
	io.WriteString(pw, "y\n")
	io.WriteString(pw, "\n") // 拒绝后同样停在结果页等回车
	if err := <-done; err == nil {
		t.Fatal("应拒绝")
	}
	after, _ := os.ReadFile(e.stateFile())
	eq(t, string(after), string(before), "状态未变")
	eq(t, e.count("pane", "split"), splits, "零新 split")
	eq(t, e.count("agent", "start"), starts, "零新 start")
	has(t, buf.String(), "不恢复/不换模型", "拒绝提示")
	hasNot(t, buf.String(), "建组完成", "不得报成功")
}

// F3：EOF 前的半截输入不算确认。
func TestPickPartialLineIsCancel(t *testing.T) {
	for _, in := range []string{"\n\n\n\ny", "\n\n\n\nyes"} {
		e := newEnv(t)
		e.config("normal")
		e.anchorEnv(t)
		withTTY(t, true)
		ok, _ := e.pick(in)
		eq(t, ok, false, "半截确认应取消："+in)
		e.noSideEffects(t)
	}
}

// F4：/dev/zero 是字符设备但不是终端。
func TestRealStdinIsTTYRejectsCharDevice(t *testing.T) {
	f, err := os.Open("/dev/zero")
	if err != nil {
		t.Skip(err)
	}
	defer f.Close()
	old := os.Stdin
	os.Stdin = f
	defer func() { os.Stdin = old }()
	eq(t, realStdinIsTTY(), false, "/dev/zero 不是 TTY")
}

// F3：确认答 n 必须到达确认摘要并正常取消（返回 nil、输出“已取消”），零副作用。
func TestPickDeclineReachesConfirmAndCancels(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.anchorEnv(t)
	withTTY(t, true)
	ok, out := e.pick("\n\n\n\nn\n")
	if !ok {
		t.Fatalf("确认答 n 应正常取消（返回 nil）：\n%s", out)
	}
	has(t, out, "确认建组？", "到达确认摘要")
	has(t, out, "已取消", "输出取消")
	e.noSideEffects(t)
}

// R2：回车取到的默认值不可识别时，与手输一样给出错误并重问；EOF 结束循环，不死循环。
func TestPickEnterDefaultIsValidatedLikeTypedInput(t *testing.T) {
	e := newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "bogus words", "advisor": "none" }, "projects": {} }`)
	e.anchorEnv(t)
	withTTY(t, true)
	ok, out := e.pick("\n\ncodex/gpt-6.1-luna:medium\n\nnone\ny\n")
	if !ok {
		t.Fatalf("应在重问后成功：\n%s", out)
	}
	has(t, out, "无法识别的引擎：bogus words", "回车默认值与手输同样校验")
	eq(t, e.str("roles", "W1", "engine"), "codex/gpt-6.1-luna:medium", "重问后手输的值生效")

	e2 := newEnv(t)
	e2.rawConfig(`{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "bogus words", "advisor": "none" }, "projects": {} }`)
	e2.anchorEnv(t)
	withTTY(t, true)
	ok, _ = e2.pick("\n\n")
	eq(t, ok, false, "坏默认值下 EOF 应取消而不是死循环")
	e2.noSideEffects(t)
}

// #88：标题按当前操作分分支，不再一律打印建组标题。
func TestPickHeaderPerBranch(t *testing.T) {
	t.Run("新建分支", func(t *testing.T) {
		e := newEnv(t)
		e.config("normal")
		e.anchorEnv(t)
		withTTY(t, true)
		ok, out := e.pick("\n\n\n\nn\n")
		eq(t, ok, true, "取消也要正常退出")
		has(t, out, "nakama：选择引擎并建组", "新建分支才有建组标题")
		hasNot(t, out, "管理编组", "不出现管理标题")
	})
	for lang, want := range map[string][2]string{
		"zh": {"nakama：管理编组 ", "按字母选择上面的操作"},
		"en": {"nakama: manage team ", "Choose an action above by its letter"},
	} {
		t.Run("管理分支 "+lang, func(t *testing.T) {
			e := newEnv(t)
			e.config("normal")
			e.mustRun("up")
			e.anchorEnv(t)
			withTTY(t, true)
			t.Setenv("NAKAMA_LANG", lang)
			ok, out := e.pick("\n")
			eq(t, ok, true, "回车关闭")
			has(t, out, want[0]+e.teamID(), "管理标题带编组 ID")
			has(t, out, want[1], "给出菜单操作提示")
			hasNot(t, out, "选择引擎并建组", "不再看起来像新建")
		})
	}
}

// #89b：经真实入口运行 pick，stdout / stderr 分开收集：动作失败与菜单拒绝的原因都必须出现在
// overlay 显示的 stdout 上（含 herdr 子进程的 stderr），不能只留在 stderr。
func TestPickErrorsGoToStdout(t *testing.T) {
	for name, c := range map[string]struct{ in, reason string }{
		"动作失败": {"n\n\ny\n\n", "split 失败"},
		"菜单拒绝": {"z\n\n", "未知选项：z"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.config("normal")
			e.mustRun("up")
			e.mustRun("init", "--team", e.teamID()) // add 的 phase 门槛：成员全部稳定
			e.anchorEnv(t)
			// 失败注入按 split 的全局计数判定：让下一次 split 失败。
			b, _ := os.ReadFile(e.log + ".split")
			n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			t.Setenv("NAKAMA_FAKE_SPLIT_FAIL_AT", strconv.Itoa(n+1))
			exe, _ := os.Executable()
			cmd := exec.Command(exe, "--hr-run-main", "pick")
			cmd.Env = append(os.Environ(), "HERDR_PLUGIN_ROOT="+e.repoRoot, "NAKAMA_TEST_TTY=1")
			cmd.Stdin = strings.NewReader(c.in)
			var out, errOut syncBuf
			cmd.Stdout, cmd.Stderr = &out, &errOut
			if err := cmd.Run(); err == nil {
				t.Fatalf("应非零退出：\n%s", out.String())
			}
			has(t, out.String(), "ERROR: ", "原因在 stdout")
			has(t, out.String(), c.reason, "原因原文")
			has(t, out.String(), "按回车关闭", "结果页仍等回车")
			eq(t, errOut.String(), "", "stderr 不另留一份")
		})
	}
}

// #147：未建完的组从锚点再打开只有管理菜单时，菜单提供“继续建组 / 初始化”入口，选中即 init。
func TestTeamMenuContinuesUnfinishedTeam(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	e.anchorEnv(t)
	withTTY(t, true)
	t.Setenv("NAKAMA_ANCHOR_PANE", e.str("roles", "O1", "pane"))
	ok, out := e.pick("i\ny\n")
	eq(t, ok, true, "菜单续建应成功")
	has(t, out, "继续建组 / 初始化", "未完成组的管理菜单显示续建入口")
	has(t, out, "初始化编组", "确认摘要说明将初始化")
	eq(t, e.str("phase"), "initialized", "选中后完成 init")
	eq(t, e.str("roles", "W1", "inited"), "true", "成员已初始化")
}

// h2：菜单续建 changing 组走 upExisting，用编组记录的锚点，不经 cmdUp 的宿主选择与锚点核对。
func TestTeamMenuResumesChangingTeamFromMemberPane(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	e.mustRun("add", "--team", id, "--engine", "cc")
	pane := e.str("roles", "A1", "pane")
	// 与 TestChangeResumeAfterInterruptedLaunch 相同：split 之后、启动之前中断。
	e.stateSet(func(m map[string]any) {
		m["phase"] = "changing"
		adv := dig(m, "roles", "A1").(map[string]any)
		adv["launched"], adv["launch_identity"] = false, nil
	})
	e.rowDel("@" + pane)
	// 从成员 pane 打开菜单：a.anchor 不是锚点，续建必须用编组记录的锚点。
	e.anchorEnv(t)
	withTTY(t, true)
	t.Setenv("NAKAMA_ANCHOR_PANE", e.str("roles", "O1", "pane"))
	runs := e.count("pane", "run")
	ok, out := e.pick("i\ny\n")
	eq(t, ok, true, "菜单续建应成功：\n"+out)
	hasNot(t, out, "无法读取锚点", "不按成员 pane 做锚点核对")
	eq(t, e.count("pane", "run"), runs+1, "续建补齐 A1 的启动")
	eq(t, e.str("phase"), "launched", "续建后回到 launched")
}
