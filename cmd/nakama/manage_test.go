package main

import (
	"bufio"
	"errors"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 以给定 stdin 在进程内运行命令（clean 的交互选择用）。
func (e *tenv) runIn(in string, args ...string) (bool, string) {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader(in))}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	return a.dispatch(args) == nil, buf.String()
}

func (e *tenv) lastPrompt(name string) string {
	e.t.Helper()
	ps := e.prompts(name)
	if len(ps) == 0 {
		e.t.Fatalf("%s 没有收到 prompt", name)
	}
	return ps[len(ps)-1]
}

func TestTaskDirCreatedAndInPrompt(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	dir := filepath.Join(realPath(e.proj), ".nakama", id)
	eq(t, e.str("task_dir"), dir, "task_dir 落盘")
	eq(t, e.str("schema_version"), "5", "写出当前 schema")
	if !realDir(dir) {
		t.Fatalf("任务目录未创建：%s", dir)
	}
	b, _ := os.ReadFile(filepath.Join(realPath(e.proj), ".nakama", ".gitignore"))
	eq(t, string(b), "*\n", ".nakama 整体被 git 忽略")
	e.mustRun("init", "--team", id)
	p := e.lastPrompt(id + "_design")
	has(t, p, "任务目录="+dir, "prompt 给出任务目录")
	has(t, p, "clean --team "+id+" --task <task_id> --yes", "prompt 给出清理命令")
	has(t, p, "HERDR_PLUGIN_STATE_DIR=", "清理命令带状态目录")
	has(t, e.mustRun("status", "--team", id), "task_dir="+dir+" tasks=0", "status 显示任务目录")
}

func TestAddDropSwapFlow(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	owner, worker := id+"_design", id+"_execute"

	// add：split + 启动，初始化与通知留给 init
	e.mustRun("add", "--team", id, "--engine", "cc")
	eq(t, e.count("pane", "split"), 3, "add 新增 1 次 split")
	eq(t, e.str("phase"), "launched", "add 后待 init")
	eq(t, e.str("team_rev"), "2", "team_rev 加一")
	eq(t, e.str("roles", "A1", "name"), id+"_advisor", "首个 advisor 沿用原名")
	eq(t, e.str("roles", "O1", "team_update_pending"), "true", "owner 待通知")
	before := len(e.prompts(owner))
	e.mustRun("init", "--team", id)
	eq(t, e.str("phase"), "initialized", "init 后 initialized")
	has(t, e.lastPrompt(id+"_advisor"), "任务已在进行中加入", "中途加入的 advisor 带 mid-task 块")
	eq(t, len(e.prompts(owner)), before+1, "owner 只收到 1 条 TEAM_UPDATE")
	up := e.lastPrompt(owner)
	has(t, up, "[TEAM_UPDATE] team_rev=2", "TEAM_UPDATE 头")
	has(t, up, "当前有一个或多个独立 advisor", "按新编组给出分工规则块")
	hasNot(t, up, "当前没有独立 advisor", "不带另一变体")
	has(t, e.lastPrompt(worker), "[TEAM_UPDATE] team_rev=2", "worker 也收到")
	eq(t, e.str("roles", "O1", "team_update_pending"), "<nil>", "标记清除")
	e.mustRun("init", "--team", id)
	eq(t, len(e.prompts(owner)), before+1, "重复 init 不重发 TEAM_UPDATE")

	// drop：无 Herdr 写操作，立即通知
	splits := e.count("pane", "split")
	e.mustRun("drop", "--team", id)
	eq(t, e.count("pane", "split"), splits, "drop 不 split")
	eq(t, e.str("roles", "A1"), "<nil>", "advisor 移除")
	eq(t, e.state()["retired"].([]any)[0].(map[string]any)["name"], any(id+"_advisor"), "记入 retired")
	up = e.lastPrompt(owner)
	has(t, up, "[TEAM_UPDATE] team_rev=3", "drop 后通知")
	has(t, up, "已停用实例", "列出停用实例")
	has(t, up, "A1="+id+"_advisor", "停用实例含实例号")
	has(t, up, "当前没有独立 advisor", "回到无 advisor 规则")
	eq(t, e.count("agent", "rename"), 2, "不改名、不触碰已停用 pane")

	// 再次 add：实例号不复用
	e.mustRun("add", "--team", id, "--engine", "cc")
	eq(t, e.str("roles", "A2", "name"), id+"_advisor2", "新实例名带实例号")
	eq(t, e.str("roles", "A2", "instance"), "2", "A2")
	e.mustRun("init", "--team", id)

	// swap worker：旧实例停用，新实例 W2
	out := e.mustRun("swap", "--team", id, "--role", "worker")
	has(t, out, "已停用但未关闭", "提示旧 pane 保留")
	eq(t, e.str("roles", "W2", "name"), id+"_execute2", "新 worker 名")
	eq(t, e.str("roles", "W2", "engine"), "pi/model-x:low", "缺省沿用原引擎")
	e.mustRun("init", "--team", id)
	has(t, e.lastPrompt(id+"_execute2"), "Worker=W2", "新 worker 的映射实例")
	up = e.lastPrompt(owner)
	has(t, up, "W1="+worker, "owner 得知旧 worker 停用")
	has(t, up, "执行者="+id+"_execute2", "owner 得知新 worker")
	for _, v := range e.argvs() {
		if len(v) > 2 && v[0] == "agent" && v[1] == "prompt" && v[2] == worker && strings.Contains(v[3], "team_rev=5") {
			t.Fatalf("不得向已停用的旧 worker 投递")
		}
	}
	st := e.mustRun("status", "--team", id)
	has(t, st, "retired W1 name="+worker, "status 列出停用实例")
	has(t, st, "phase=initialized", "最终 initialized")
}

func TestChangeGuards(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	splits := e.count("pane", "split")
	e.mustRun("init", "--team", id)
	has(t, e.mustFail("swap", "--team", id, "--role", "owner"), "Owner 不可替换", "owner 不可替换")
	has(t, e.mustFail("swap", "--team", id, "--role", "advisor"), "没有独立 Advisor", "无 advisor 不可 swap")
	has(t, e.mustFail("drop", "--team", id), "没有独立 Advisor", "无 advisor 不可 drop")
	has(t, e.mustFail("add", "--team", id, "--engine", "bogus/x"), "无法识别", "非法引擎")
	has(t, e.mustFail("add", "--team", id), "无法识别", "profile 的 none 不是引擎")
	eq(t, e.count("pane", "split"), splits, "拒绝路径零 split")
	eq(t, e.str("team_rev"), "1", "拒绝路径不改状态")

	// protocol 漂移：新角色会收到完整 prompt，必须零副作用拒绝
	e.stateSet(func(m map[string]any) { m["protocol_version"] = "deadbeef" })
	has(t, e.mustFail("add", "--team", id, "--engine", "cc"), "protocol.md 已变化", "protocol 漂移拒绝")
	eq(t, e.count("pane", "split"), splits, "漂移零 split")
}

func TestChangeResumeAfterInterruptedLaunch(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	e.mustRun("add", "--team", id, "--engine", "cc")
	pane := e.str("roles", "A1", "pane")
	// 模拟 split 完成后、启动前被中断：pane 已记录，实例未启动
	e.stateSet(func(m map[string]any) {
		m["phase"] = "changing"
		adv := dig(m, "roles", "A1").(map[string]any)
		adv["launched"], adv["launch_identity"] = false, nil
	})
	e.rowDel("@" + pane)
	has(t, e.mustFail("init", "--team", id), "phase=changing", "变更未完成时 init 拒绝")
	has(t, e.mustFail("drop", "--team", id), "add / swap 或 up", "drop 指向补齐入口")
	runs := e.count("pane", "run")
	// swap 遇到未完成变更：补齐上一次，本次不执行
	has(t, e.mustFail("swap", "--team", id, "--role", "worker"), "本次请求未执行", "不静默执行别的操作")
	eq(t, e.count("pane", "run"), runs+1, "补齐启动")
	eq(t, e.str("roles", "W1", "instance"), "1", "本次 swap 未执行")
	eq(t, e.count("pane", "split"), 3, "不重复 split")
	eq(t, e.str("phase"), "launched", "补齐后 launched")
	e.mustRun("init", "--team", id)
	eq(t, e.str("phase"), "initialized", "可继续 init")
}

func TestTeamUpdateDeferredWhileBusy(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	n := e.count("agent", "prompt")
	t.Setenv("FAKE_STATUS", "working")
	out := e.mustFail("drop", "--team", id)
	has(t, out, "[TEAM_UPDATE] 未投递", "忙碌时不投递")
	has(t, out, "init --team "+id, "提示带 --team，编组外 pane 也能照抄（#104）")
	eq(t, e.count("agent", "prompt"), n, "不向 working 角色发 prompt")
	eq(t, e.str("roles", "A1"), "<nil>", "变更本身已落盘")
	eq(t, e.str("roles", "W1", "team_update_pending"), "true", "标记保留")
	has(t, e.mustRun("status", "--team", id), "team_update=pending", "status 显示待通知")
	t.Setenv("FAKE_STATUS", "idle")
	e.mustRun("init", "--team", id)
	eq(t, e.count("agent", "prompt"), n+2, "空闲后补投 owner + worker")
	eq(t, e.str("roles", "W1", "team_update_pending"), "<nil>", "标记清除")
}

func TestCleanTaskDirs(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	dir := e.str("task_dir")
	mk := func(task string) {
		os.MkdirAll(filepath.Join(dir, task), 0o700)
		os.WriteFile(filepath.Join(dir, task, "W1-000.md"), []byte("done"), 0o600)
	}
	exists := func(p string) bool { _, err := os.Lstat(p); return err == nil }
	mk("op_1")
	mk("op_2")
	mk("op_3")
	outside := filepath.Join(e.root, "outside")
	os.MkdirAll(outside, 0o700)
	os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("x"), 0o600)
	os.Symlink(outside, filepath.Join(dir, "evil"))

	withTTY(t, false)
	out := e.mustRun("clean")
	has(t, out, id+"/op_1  files=1 size=4B", "列出任务目录")
	hasNot(t, out, "evil", "符号链接不列出")
	has(t, out, "未删除任何内容", "非交互且未选择：只列出")
	has(t, e.mustFail("clean", "--team", id, "--task", "op_1"), "需要 --yes", "非交互无 --yes 拒绝")
	has(t, e.mustFail("clean", "--task", "op_1", "--yes"), "--task 需要同时指定 --team", "--task 需 --team")
	for _, bad := range []string{"evil", "../outside", "nope"} {
		has(t, e.mustFail("clean", "--team", id, "--task", bad, "--yes"), "任务目录不存在", "拒绝 "+bad)
	}
	if !exists(filepath.Join(dir, "op_1")) || !exists(filepath.Join(outside, "keep.txt")) {
		t.Fatal("拒绝路径不得删除任何内容")
	}

	has(t, e.mustRun("clean", "--team", id, "--task", "op_1", "--yes"), "已删除", "按任务删除")
	if exists(filepath.Join(dir, "op_1")) || !exists(filepath.Join(dir, "op_2")) {
		t.Fatal("只删除选中的任务目录")
	}

	// 交互选择：编号 + 确认
	withTTY(t, true)
	ok, out := e.runIn("1\nn\n", "clean")
	if !ok || !exists(filepath.Join(dir, "op_2")) {
		t.Fatalf("未确认不得删除：\n%s", out)
	}
	ok, out = e.runIn("1 1\ny\n", "clean") // 重复编号只删一次，不报错
	if !ok || exists(filepath.Join(dir, "op_2")) || !exists(filepath.Join(dir, "op_3")) {
		t.Fatalf("确认后只删选中项：\n%s", out)
	}
	withTTY(t, false)

	// 在册角色状态查不到（Herdr 不可用）：按忙碌处理
	t.Setenv("NAKAMA_FAKE_GET_FAIL", "1")
	has(t, e.mustFail("clean", "--all", "--yes"), "无法确认", "状态未知不清理")
	t.Setenv("NAKAMA_FAKE_GET_FAIL", "")
	if !exists(filepath.Join(dir, "op_3")) {
		t.Fatal("状态未知不得删除")
	}

	// Worker 仍在执行：默认拒绝，--force 才删
	t.Setenv("FAKE_STATUS", "working")
	has(t, e.mustFail("clean", "--all", "--yes"), "任务目录仍可能在使用", "执行中默认不清理")
	if !exists(filepath.Join(dir, "op_3")) {
		t.Fatal("执行中不得删除")
	}
	e.mustRun("clean", "--all", "--yes", "--force")
	if exists(filepath.Join(dir, "op_3")) || !exists(filepath.Join(outside, "keep.txt")) || !exists(filepath.Join(dir, "evil")) {
		t.Fatal("--force 只删任务目录，不跟随符号链接")
	}
	t.Setenv("FAKE_STATUS", "idle")

	// 状态里的 task_dir 被改成别处：不列出、不删除
	mk("op_4")
	e.stateSet(func(m map[string]any) { m["task_dir"] = outside })
	has(t, e.mustRun("clean", "--all", "--yes"), "没有可清理的任务目录", "非记录路径不清理")
	if !exists(filepath.Join(outside, "keep.txt")) || !exists(filepath.Join(dir, "op_4")) {
		t.Fatal("被篡改的 task_dir 不得用于删除")
	}
}

func TestTaskDirRefusesSymlink(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	outside := filepath.Join(e.root, "outside")
	os.MkdirAll(outside, 0o700)
	os.Symlink(outside, filepath.Join(e.proj, ".nakama"))
	out := e.mustRun("up")
	has(t, out, "不是真实目录", "提示符号链接")
	eq(t, e.str("task_dir"), "<nil>", "不记录任务目录")
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("不得写到项目外：%v", ents)
	}
}

func TestTeamMenuAddsAdvisor(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	e.anchorEnv(t)
	withTTY(t, true)
	ok, out := e.pick("a\ncc\nn\n")
	if !ok || e.str("roles", "A1") != "<nil>" {
		t.Fatalf("未确认不得变更：\n%s", out)
	}
	ok, out = e.pick("a\ncc\ny\n\n")
	if !ok {
		t.Fatalf("菜单 add 应成功：\n%s", out)
	}
	has(t, out, "Advisor → cc", "确认摘要")
	eq(t, e.str("roles", "A1", "engine"), "cc", "菜单完成 add")
	ents, _ := os.ReadDir(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "locks"))
	eq(t, len(ents), 0, "结果页前已放锁")

	// 从角色 pane 打开也进入同一菜单；替换时默认沿用原引擎
	t.Setenv("NAKAMA_ANCHOR_PANE", e.str("roles", "O1", "pane"))
	e.mustRun("init", "--team", id)
	ok, out = e.pick("w\n\ny\n\n")
	if !ok {
		t.Fatalf("菜单 swap 应成功：\n%s", out)
	}
	has(t, out, "Worker 引擎 [默认 pi/model-x:low]", "默认沿用原引擎")
	eq(t, e.str("roles", "W2", "instance"), "2", "菜单完成 swap")
	ok, out = e.pick("z\n\n")
	if ok {
		t.Fatalf("未知选项应非零：\n%s", out)
	}
}

func TestSchemaGuardsNewFields(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	// 低版本 schema 携带新字段视为损坏
	e.stateSet(func(m map[string]any) { m["schema_version"] = 2; toLegacy(m) })
	has(t, e.mustFail("status", "--team", id), "状态文件校验失败", "schema 2 不得带 task_dir")
	// 去掉新字段的 schema 2 仍可读，且不会凭空得到任务目录
	e.stateSet(func(m map[string]any) { delete(m, "task_dir") })
	hasNot(t, e.mustRun("status", "--team", id), "task_dir=", "旧组没有任务目录")
	for _, f := range []func(m map[string]any){
		func(m map[string]any) { m["phase"] = "changing" },
		func(m map[string]any) { dig(m, "roles", "worker").(map[string]any)["team_update_pending"] = true },
	} {
		e.stateSet(f)
		has(t, e.mustFail("status", "--team", id), "状态文件校验失败", "schema 2 不得带 schema 3 字段")
		e.stateSet(func(m map[string]any) {
			m["phase"] = "launched"
			delete(dig(m, "roles", "worker").(map[string]any), "team_update_pending")
		})
	}
	// changing 中 Owner 也必须有 pane（Owner 不可变更）
	ownerPane := e.str("roles", "owner", "pane")
	e.stateSet(func(m map[string]any) {
		m["schema_version"], m["phase"] = 3, "changing"
		dig(m, "roles", "owner").(map[string]any)["pane"] = nil
	})
	has(t, e.mustFail("status", "--team", id), "状态文件校验失败", "changing 下 Owner 无 pane 视为损坏")
	e.stateSet(func(m map[string]any) {
		m["schema_version"], m["phase"] = 2, "launched"
		dig(m, "roles", "owner").(map[string]any)["pane"] = ownerPane
	})
	e.mustRun("init", "--team", id)
	eq(t, e.str("schema_version"), "5", "保存后升级")
	hasNot(t, e.lastPrompt(id+"_design"), "任务目录=", "旧组 prompt 不提任务目录")
}

// toLegacy 把 schema 4 的成员键还原为 schema 1-3 的 owner/worker/advisor 三槽，用于伪造旧版本状态。
func toLegacy(m map[string]any) {
	out := map[string]any{}
	for k, v := range m["roles"].(map[string]any) {
		switch k[0] {
		case 'O':
			out["owner"] = v
		case 'W':
			out["worker"] = v
		case 'A':
			out["advisor"] = v
		}
	}
	m["roles"] = out
}

// PR #9 修复：替换菜单回车采用成员当前引擎（提示中的默认值），不回落到 profile 默认。
func TestTeamMenuReplaceEnterKeepsMemberEngine(t *testing.T) {
	e := newEnv(t)
	e.config("normal") // profile 的 worker 默认为 pi/model-x:low
	e.mustRun("up", "--worker", "cc")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	e.anchorEnv(t)
	withTTY(t, true)
	t.Setenv("NAKAMA_ANCHOR_PANE", e.str("roles", "O1", "pane"))
	ok, out := e.pick("w\n\ny\n")
	if !ok {
		t.Fatalf("菜单替换应成功：\n%s", out)
	}
	has(t, out, "Worker 引擎 [默认 cc]", "提示默认为成员当前引擎")
	has(t, out, "替换 W1 → cc", "确认摘要使用成员当前引擎")
	eq(t, e.str("roles", "W2", "engine"), "cc", "回车后替换实例沿用成员当前引擎")
}

// #68：TEAM_UPDATE 待投不拖住 phase；add/swap 接受 launched 的稳定组，drop 仍可清掉未稳定成员。
func TestPhaseIndependentOfTeamUpdate(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	e.mustRun("add", "--team", id, "--engine", "cc")
	out := e.mustFail("init", "--team", id)
	eq(t, e.str("phase"), "initialized", "Owner 忙碌：成员稳定即 initialized")
	eq(t, e.str("roles", "O1", "team_update_pending"), "true", "待投标记保留")
	has(t, out, "仍有 [TEAM_UPDATE] 待投递", "READY 后提示待投")
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	e.mustRun("add", "--team", id, "--role", "worker", "--engine", "cc")
	eq(t, e.str("phase"), "launched", "紧接 add 未被拒绝")
	e.mustRun("init", "--team", id)
	eq(t, e.str("phase"), "initialized", "补投后 initialized")
}

func TestChangeGateLaunchedStability(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	e.stateSet(func(m map[string]any) { m["phase"] = "launched" })
	e.mustRun("add", "--team", id, "--engine", "cc") // launched 且全部稳定：放行
	// stale 成员：init 也拒绝，add / swap 必须零副作用拒绝并点名该成员；drop 仍可移除它。
	e.stateSet(func(m map[string]any) {
		m["phase"] = "launched"
		dig(m, "roles", "A1").(map[string]any)["stale"] = true
	})
	rev, splits := e.str("team_rev"), e.count("pane", "split")
	has(t, e.mustFail("add", "--team", id, "--role", "worker", "--engine", "cc"), "stale 或身份缺失的成员 A1；先用 nakama status 核对，必要时 drop 该成员后再变更", "可 drop 的 stale 成员：add 拒绝并给出 drop 提示")
	eq(t, e.str("phase"), "launched", "add 拒绝后仍 launched")
	eq(t, e.str("team_rev"), rev, "add 拒绝不改 team_rev")
	eq(t, e.count("pane", "split"), splits, "add 拒绝零 split")
	has(t, e.mustFail("swap", "--team", id, "--role", "advisor"), "stale 或身份缺失的成员 A1；先用 nakama status 核对，必要时 drop 该成员后再变更", "可 drop 的 stale 成员：swap 拒绝并给出 drop 提示")
	eq(t, e.str("phase"), "launched", "swap 拒绝后仍 launched")
	eq(t, e.str("team_rev"), rev, "swap 拒绝不改 team_rev")
	eq(t, e.count("pane", "split"), splits, "swap 拒绝零 split")
	e.mustRun("drop", "--team", id)
	eq(t, e.str("roles", "A1"), "<nil>", "drop 仍可移除 stale 成员")
}

// 唯一 Worker 为 stale：它不能 drop，拒绝文案不得建议 drop。
func TestChangeRefuseStaleNonDroppable(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	e.stateSet(func(m map[string]any) {
		m["phase"] = "launched"
		dig(m, "roles", "W1").(map[string]any)["stale"] = true
	})
	has(t, e.mustFail("add", "--team", id, "--role", "advisor", "--engine", "cc"), "且它不能 drop；先用 nakama status 核对，必要时重新 up 新组", "唯一 Worker stale：拒绝且不建议 drop")
	eq(t, e.str("phase"), "launched", "拒绝后仍 launched")
}

// #144 B1：全新 launched 组（无人 init）可直接 add；随后 init 按 initOrder（Worker、Advisor、Owner）逐个首次初始化，没有 TEAM_UPDATE，新成员无 mid-task 段。
func TestLaunchedGroupAddThenInit(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	eq(t, e.str("phase"), "launched", "up 后为 launched，未 init")
	e.mustRun("add", "--team", id, "--engine", "cc")
	start := len(e.argvs())
	e.mustRun("init", "--team", id)
	eq(t, e.str("phase"), "initialized", "init 后 initialized")
	var got []string
	for _, v := range e.argvs()[start:] {
		if len(v) > 3 && v[0] == "agent" && v[1] == "prompt" {
			got = append(got, v[2])
			eq(t, isTeamUpdate(v[3]), false, "全新组 init 不发 TEAM_UPDATE："+v[2])
		}
	}
	want := []string{id + "_execute", id + "_advisor", e.str("roles", "O1", "name")}
	eq(t, strings.Join(got, ","), strings.Join(want, ","), "按 initOrder 逐个首次初始化")
	hasNot(t, e.lastPrompt(id+"_advisor"), "任务已在进行中加入", "新成员首次初始化不带 mid-task 段")
}

// #144 B2：部分 init 组（A1 未 init）add 后：未 init 的 A1 恰好增加一次完整初始化，已 init 的 W1 恰好增加一次 TEAM_UPDATE，新 W2 收一次初始化。
func TestLaunchedPartialInitAdd(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	e.stateSet(func(m map[string]any) {
		m["phase"] = "launched"
		dig(m, "roles", "A1").(map[string]any)["inited"] = false
	})
	a1, w1 := len(e.prompts(id+"_advisor")), len(e.prompts(id+"_execute"))
	e.mustRun("add", "--team", id, "--role", "worker", "--engine", "cc")
	e.mustRun("init", "--team", id)
	eq(t, e.str("phase"), "initialized", "init 后 initialized")
	eq(t, len(e.prompts(id+"_advisor")), a1+1, "A1 恰好增加一次投递")
	eq(t, isTeamUpdate(e.lastPrompt(id+"_advisor")), false, "A1 收到完整初始化而非 TEAM_UPDATE")
	eq(t, len(e.prompts(id+"_execute")), w1+1, "W1 恰好增加一次投递")
	eq(t, isTeamUpdate(e.lastPrompt(id+"_execute")), true, "已 init 的 W1 只收到 TEAM_UPDATE")
	eq(t, len(e.prompts(id+"_execute2")), 1, "新 W2 收到一次初始化")
	eq(t, isTeamUpdate(e.lastPrompt(id+"_execute2")), false, "新 W2 不收 TEAM_UPDATE")
}

// [TEAM_UPDATE] 以 team_rev 行开头；初始化 prompt 的规则正文里也会出现该字样，所以只看前缀。
func isTeamUpdate(p string) bool { return strings.HasPrefix(p, "[TEAM_UPDATE] team_rev=") }

// #144 B3：up 后未 init 的 W1 直接 swap：init 之后旧 W1 的投递总数仍为 0，新实例收到一次初始化。
func TestLaunchedSwapUninitNoOldDelivery(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("swap", "--team", id, "--role", "worker")
	e.mustRun("init", "--team", id)
	eq(t, len(e.prompts(id+"_execute")), 0, "旧 W1 投递总数为 0")
	eq(t, len(e.prompts(id+"_execute2")), 1, "新 W2 收到一次初始化")
	eq(t, e.str("phase"), "initialized", "init 后 initialized")
}

// #70①：任务目录被误删。
func TestTaskDirLostRecovery(t *testing.T) {
	e, id, body := sendSetup(t, false)
	dir := filepath.Join(realPath(e.proj), ".nakama", id)
	os.RemoveAll(dir)
	st := e.mustRun("status", "--team", id)
	has(t, st, "task_dir="+dir+" missing", "status 显示 missing")
	has(t, st, "WARN", "同时 WARN")
	send := func() []string {
		return []string{"send", "--team", id, "--from", "O1", "--task", "op_new", "--to", "W1", "--title", "t", "--file", body}
	}
	out := e.mustFail(send()...)
	has(t, out, "无法恢复", "send 说明不可恢复")
	has(t, out, "init --team "+id, "send 给出 init 恢复入口")
	has(t, e.mustRun("init", "--team", id), "已重建任务目录", "init 重建")
	if !realDir(dir) {
		t.Fatal("任务目录未重建")
	}
	b, _ := os.ReadFile(filepath.Join(filepath.Dir(dir), ".gitignore"))
	eq(t, string(b), "*\n", "重建补 .gitignore")
	e.mustRun(send()...)

	// 换成符号链接：init 不动它，也不改 TaskDir。
	os.RemoveAll(dir)
	real := dir + ".real"
	os.Mkdir(real, 0o700)
	os.Symlink(real, dir)
	has(t, e.mustRun("status", "--team", id), "not_dir", "status 显示 not_dir")
	has(t, e.mustFail("init", "--team", id), "不是真实目录", "init 只报错")
	if fi, err := os.Lstat(dir); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("符号链接被改动")
	}
	eq(t, e.str("task_dir"), dir, "不改 TaskDir")
}

func TestTeamUpdateHintUnknownPointsToResolve(t *testing.T) {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf}
	tm := &Team{TeamID: "x", Roles: map[string]*Role{"O1": {TeamUpdate: true}}, Pending: &Pending{Delivery: "UNKNOWN"}}
	a.teamUpdateHint(tm)
	has(t, buf.String(), "resolve --team x", "UNKNOWN 指向 resolve")
	hasNot(t, buf.String(), "重跑 init", "不让重跑 init")
	var buf2 syncBuf
	a = &app{stdout: &buf2, stderr: &buf2, st: newStore()}
	tm.Pending = nil
	a.teamUpdateHint(tm)
	has(t, buf2.String(), "init --team x", "普通待投才提示重跑，且带 --team")
}

func TestTaskDirMissingNeedsCWD(t *testing.T) {
	cwd := t.TempDir()
	tm := &Team{TeamID: "x", CWD: cwd}
	tm.TaskDir = taskDirFor(tm)
	eq(t, taskDirState(tm), "missing", "cwd 在、目录缺失")
	os.RemoveAll(cwd)
	eq(t, taskDirState(tm), "not_dir", "cwd 已不在：不重建")
}

// #92：锚点 pane 关闭后，成员身份仍与记录一致时编组照常可管理；新 Worker 没有前序同类时从 Owner 向下。
func TestAnchorClosedTeamStaysManageable(t *testing.T) {
	e := newEnv(t)
	t.Setenv("NAKAMA_FAKE_RENAME_INPLACE", "1") // 成员 bound 判定要求按 pane 读回角色名，与真实 Herdr 一致
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	t.Setenv("FAKE_CLOSED_PANES", "w0:p1")
	has(t, e.mustRun("status", "--team", id), "binding=closed", "status 显示锚点已关闭")
	e.anchorEnv(t)
	t.Setenv("NAKAMA_ANCHOR_PANE", e.str("roles", "O1", "pane"))
	withTTY(t, true)
	_, menu := e.pick("\n")
	has(t, menu, "锚点 pane w0:p1 已关闭：成员身份均与记录一致时仍可增删", "菜单一进入就提示锚点已关闭")

	lastSplitBase := func() string {
		base := ""
		for _, v := range e.argvs() {
			if len(v) > 3 && v[0] == "pane" && v[1] == "split" {
				base = v[3]
			}
		}
		return base
	}
	out := e.mustRun("swap", "--team", id, "--role", "worker")
	has(t, out, "锚点 pane w0:p1 已关闭", "放行时提示一次")
	eq(t, lastSplitBase(), e.str("roles", "O1", "pane"), "唯一 Worker 被替换后，新 Worker 从 Owner 分出")
	e.mustRun("init", "--team", id)
	e.mustRun("add", "--team", id, "--role", "worker", "--engine", "cc")
	eq(t, lastSplitBase(), e.str("roles", "W2", "pane"), "已有 Worker 时仍从前序 Worker 分出")
	e.mustRun("init", "--team", id)
	e.mustRun("drop", "--team", id, "--role", "worker", "--instance", "3")
	eq(t, e.str("phase"), "initialized", "变更后仍 initialized")

	// 成员身份变化（如 Herdr 重启）时不放行，指向 rebind；宿主其他失败仍按原样拒绝。
	splits := e.count("pane", "split")
	e.rowSet(e.str("roles", "W2", "name"), e.str("roles", "W2", "pane"), "term_other", "pi", "")
	has(t, e.mustFail("add", "--team", id, "--engine", "cc"), "rebind --team "+id+" --preflight", "成员漂移时提示先 rebind")
	t.Setenv("FAKE_CLOSED_PANES", "")
	t.Setenv("NAKAMA_FAKE_PANE_GET_FAIL", "1")
	has(t, e.mustFail("add", "--team", id, "--engine", "cc"), "无法读取 anchor pane", "非 not_found 失败照旧拒绝")
	eq(t, e.count("pane", "split"), splits, "拒绝路径零 split")
}

// #123：Herdr 新建成员 pane 时把 pane 标签设为成员键，只用于显示；up/add/swap 走同一 split 入口。
func TestHerdrSplitLabelsPaneWithMemberKey(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	e.mustRun("add", "--team", id, "--engine", "cc")
	e.mustRun("init", "--team", id)
	panes := map[string]string{"W1": e.str("roles", "W1", "pane")} // swap 后 W1 停用，先记下
	e.mustRun("swap", "--team", id, "--role", "worker")
	for _, key := range []string{"O1", "A1", "A2", "W2"} {
		panes[key] = e.str("roles", key, "pane")
	}
	for key, pane := range panes {
		v := e.argvOf("pane", "rename", pane)
		if len(v) != 4 || v[3] != key {
			t.Fatalf("%s 的 pane %s 标签应设为 %s：%v", key, pane, key, v)
		}
	}
	eq(t, e.count("pane", "rename"), 5, "每个新 pane 只设一次")
}

func TestHerdrPaneLabelFailureOnlyWarns(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	t.Setenv("NAKAMA_FAKE_PANE_RENAME_FAIL", "1")
	has(t, e.mustRun("up"), "只影响显示", "标签失败给出提示")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	eq(t, e.str("phase"), "initialized", "标签失败不影响 init")
}

// 提示会被复制到 cwd 不同的 pane：相对的 HERDR_PLUGIN_STATE_DIR 必须输出为绝对路径。
func TestCliPrefixUsesAbsoluteStateDir(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HERDR_PLUGIN_STATE_DIR", "state")
	a := &app{st: newStore()}
	want, _ := filepath.Abs("state")
	has(t, a.cliPrefix(), "HERDR_PLUGIN_STATE_DIR="+posixQuote(want)+" ", "相对路径转为绝对路径")
}

// cleanExecTask 在编组任务目录写入一个带索引的执行交接，W1 回报并给出 local 证据（结果 result）。
func cleanExecTask(t *testing.T, e *tenv, task, result string) string {
	t.Helper()
	return execTaskAt(t, filepath.Join(e.str("task_dir"), task), task, result)
}

// execTaskAt 在任务目录 dir 写入同样的执行交接与 local 证据。
func execTaskAt(t *testing.T, dir, task, result string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	repo, base := snapRepo(t)
	indexBody(t, dir, task+"/O1-001", indexLine("gate", "local", repo, base))
	evBody(t, dir, task+"/W1-000", evLine(t, "gate", result, "local", gateSnapJSON(t, repo, base, nil), nil))
	acceptRowsFile(t, dir, handoffRow(task+"/O1-001", "W1", "h1"), replyRow(task+"/W1-000", "W1", task+"/O1-001", "h1"))
	return dir
}

func cleanEnv(t *testing.T) (*tenv, string) {
	t.Helper()
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	withTTY(t, false)
	return e, id
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// 清理前严格核对：通过则删除；失败则保留并列缺口；--force 先 WARN 再删除；批量逐项报告；重复调用再次判定。
func TestCleanStrictGate(t *testing.T) {
	e, id := cleanEnv(t)
	cleanExecTask(t, e, "op_pass", "pass")
	failDir := cleanExecTask(t, e, "op_fail", "fail")

	out := e.mustRun("clean", "--team", id, "--task", "op_pass", "--yes")
	has(t, out, "已删除", "通过任务正常删除")
	if exists(filepath.Join(e.str("task_dir"), "op_pass")) {
		t.Fatal("通过任务应被删除")
	}

	out = e.mustFail("clean", "--team", id, "--task", "op_fail", "--yes")
	has(t, out, "[effective_failure]", "复审失败列出缺口")
	has(t, out, "保留", "失败任务保留")
	if !exists(failDir) {
		t.Fatal("失败任务不得删除")
	}

	out = e.mustRun("clean", "--team", id, "--task", "op_fail", "--yes", "--force")
	iw, id2 := strings.Index(out, "WARN"), strings.Index(out, "已强制删除")
	if iw < 0 || id2 < 0 || iw > id2 {
		t.Fatalf("--force 必须先输出缺口再删除：\n%s", out)
	}
	has(t, out, "强制删除不代表验收通过", "强制删除不等于通过")
	if exists(failDir) {
		t.Fatal("--force 应删除")
	}

	cleanExecTask(t, e, "op_ok", "pass")
	cleanExecTask(t, e, "op_bad", "fail")
	out = e.mustFail("clean", "--team", id, "--task", "op_ok", "--task", "op_bad", "--yes")
	has(t, out, "已删除", "批量中通过项删除")
	has(t, out, "保留", "批量中失败项保留")
	if exists(filepath.Join(e.str("task_dir"), "op_ok")) || !exists(filepath.Join(e.str("task_dir"), "op_bad")) {
		t.Fatal("批量应一删一留")
	}

	// 重复调用：已删任务报不存在；保留任务再次判定（仍保留）。
	has(t, e.mustFail("clean", "--team", id, "--task", "op_ok", "--yes"), "任务目录不存在", "已删任务重复调用")
	has(t, e.mustFail("clean", "--team", id, "--task", "op_bad", "--yes"), "[effective_failure]", "保留任务再次判定")
}

// 检查期间变化：快照第二次起不同 → moved 缺口保留；评估后改写台账 → 保留。
func TestCleanDetectsChangesDuringCheck(t *testing.T) {
	prev := cleanSnap
	t.Cleanup(func() { cleanSnap = prev })

	e, id := cleanEnv(t)
	dir := cleanExecTask(t, e, "op_mv", "pass")
	calls := 0
	cleanSnap = func(repo, base string, paths []string) (snapshot, error) {
		calls++
		s, err := takeSnapshot(repo, base, paths)
		if err == nil && calls > 1 {
			s.PatchSha += "x"
		}
		return s, err
	}
	has(t, e.mustFail("clean", "--team", id, "--task", "op_mv", "--yes"), "[moved_during_check]", "核对期间代码变化")
	if !exists(dir) {
		t.Fatal("核对期间变化不得删除")
	}

	cleanSnap = func(repo, base string, paths []string) (snapshot, error) {
		f, err := os.OpenFile(filepath.Join(dir, ledgerName), os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			f.WriteString("\n")
			f.Close()
		}
		return takeSnapshot(repo, base, paths)
	}
	has(t, e.mustFail("clean", "--team", id, "--task", "op_mv", "--yes"), "检查期间台账变化", "评估后台账改写")
	if !exists(dir) {
		t.Fatal("台账变化不得删除")
	}
}

// 旧任务例外只豁免无索引；新编组、快照损坏、台账坏行一律保留。
func TestCleanLegacyNoIndexException(t *testing.T) {
	noIndex := func(t *testing.T, e *tenv, task string) string {
		dir := filepath.Join(e.str("task_dir"), task)
		os.MkdirAll(dir, 0o700)
		acceptBody(t, dir, task+"/O1-001", "无索引的旧交接正文\n")
		acceptRowsFile(t, dir, handoffRow(task+"/O1-001", "W1", "h1"))
		return dir
	}
	makeLegacy := func(t *testing.T, e *tenv, id string) {
		os.Remove(newStore().ruleFile(id))
		e.stateSet(func(m map[string]any) { delete(m, "rules_sha256") })
	}

	t.Run("new team keeps", func(t *testing.T) {
		e, id := cleanEnv(t)
		dir := noIndex(t, e, "op_new")
		has(t, e.mustFail("clean", "--team", id, "--task", "op_new", "--yes"), "[no_index]", "新编组漏索引")
		if !exists(dir) {
			t.Fatal("新编组漏索引不得删除")
		}
	})
	t.Run("legacy team warns and deletes", func(t *testing.T) {
		e, id := cleanEnv(t)
		makeLegacy(t, e, id)
		dir := noIndex(t, e, "op_old")
		out := e.mustRun("clean", "--team", id, "--task", "op_old", "--yes")
		has(t, out, "旧编组无索引任务", "旧任务提示")
		if exists(dir) {
			t.Fatal("旧编组无索引任务应按原行为清理")
		}
	})
	t.Run("corrupt rule snapshot keeps", func(t *testing.T) {
		e, id := cleanEnv(t)
		makeLegacy(t, e, id)
		os.MkdirAll(filepath.Dir(newStore().ruleFile(id)), 0o700)
		os.WriteFile(newStore().ruleFile(id), []byte("{garbage"), 0o600)
		dir := noIndex(t, e, "op_corrupt")
		e.mustFail("clean", "--team", id, "--task", "op_corrupt", "--yes")
		if !exists(dir) {
			t.Fatal("快照不可读不得豁免")
		}
	})
	t.Run("legacy team with bad ledger line keeps", func(t *testing.T) {
		e, id := cleanEnv(t)
		makeLegacy(t, e, id)
		dir := noIndex(t, e, "op_badline")
		f, _ := os.OpenFile(filepath.Join(dir, ledgerName), os.O_APPEND|os.O_WRONLY, 0o600)
		f.WriteString("{bad json\n")
		f.Close()
		e.mustFail("clean", "--team", id, "--task", "op_badline", "--yes")
		if !exists(dir) {
			t.Fatal("坏台账行不得被旧任务例外吞掉")
		}
	})
}

// 活动成员与状态未知：保留；--force 才删。
func TestCleanBusyMembersKeepTask(t *testing.T) {
	e, id := cleanEnv(t)
	dir := cleanExecTask(t, e, "op_busy", "pass")
	t.Setenv("FAKE_STATUS", "working")
	e.mustFail("clean", "--team", id, "--task", "op_busy", "--yes")
	if !exists(dir) {
		t.Fatal("执行中不得删除")
	}
	t.Setenv("FAKE_STATUS", "idle")
	t.Setenv("NAKAMA_FAKE_GET_FAIL", "1")
	e.mustFail("clean", "--team", id, "--task", "op_busy", "--yes")
	if !exists(dir) {
		t.Fatal("状态未知不得删除")
	}
	t.Setenv("NAKAMA_FAKE_GET_FAIL", "")
	e.mustRun("clean", "--team", id, "--task", "op_busy", "--yes", "--force")
	if exists(dir) {
		t.Fatal("--force 应删除")
	}
}

// 锁失败：逐任务点名“未清理”，退出非零，目录保留。
func TestCleanLockFailureReportsPerTask(t *testing.T) {
	e, id := cleanEnv(t)
	dir := cleanExecTask(t, e, "op_lock", "pass")
	lock := filepath.Join(newStore().locksDir(), safeName("team-"+id)+".lock")
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(lock)
	out := e.mustFail("clean", "--team", id, "--task", "op_lock", "--yes")
	has(t, out, "未清理 "+id+"/op_lock", "逐任务点名")
	if !exists(dir) {
		t.Fatal("锁失败不得删除")
	}
}

// 旧编组例外依赖新编组规则快照含 --strict；锁定中英文 Owner 规则的该标记。
func TestOwnerRulesCarryStrictMarker(t *testing.T) {
	for _, f := range []string{"../../prompts/zh/owner.md", "../../prompts/en/owner.md"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "--strict") {
			t.Fatalf("%s must mention accept --strict", f)
		}
	}
}

// cleanReviewTask 写入带 Advisor 复审的执行交接：A1 回报 review 结果（pass|fail），W1 回报交接。
func cleanReviewTask(t *testing.T, e *tenv, task, result string) string {
	t.Helper()
	dir := filepath.Join(e.str("task_dir"), task)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	repo, base := snapRepo(t)
	indexBody(t, dir, task+"/O1-001", scopeLine("rev", "review", true, repo, base, `"*"`))
	acceptBody(t, dir, task+"/W1-000", "完成\n")
	acceptBody(t, dir, task+"/O1-002", "审查\n")
	evBody(t, dir, task+"/A1-000", evLine(t, "rev", result, "review", gateSnapJSON(t, repo, base, nil), nil))
	acceptRowsFile(t, dir, handoffRow(task+"/O1-001", "W1", "h1"), replyRow(task+"/W1-000", "W1", task+"/O1-001", "h1"),
		reviewReq(task+"/O1-002", "A1", task+"/O1-001", ""), replyRow(task+"/A1-000", "A1", task+"/O1-002", ""))
	return dir
}

// 复审失败（Advisor review fail）：普通 clean 保留；busy + 缺口 + --force 先输出 effective_failure 再删除。
func TestCleanReviewFailureAndForceWhileBusy(t *testing.T) {
	e, id := cleanEnv(t)
	failDir := cleanReviewTask(t, e, "op_rfail", "fail")
	out := e.mustFail("clean", "--team", id, "--task", "op_rfail", "--yes")
	has(t, out, "[effective_failure]", "Advisor 复审失败列出缺口")
	if !exists(failDir) {
		t.Fatal("复审失败不得删除")
	}

	t.Setenv("FAKE_STATUS", "working")
	out = e.mustRun("clean", "--team", id, "--task", "op_rfail", "--yes", "--force")
	iw, ifc := strings.Index(out, "[effective_failure]"), strings.Index(out, "已强制删除")
	if iw < 0 || ifc < 0 || iw > ifc {
		t.Fatalf("--force 必须先输出 effective_failure 再删除：\n%s", out)
	}
	if exists(failDir) {
		t.Fatal("--force 应删除")
	}
	t.Setenv("FAKE_STATUS", "idle")
}

// 删除唯一任务后再次点名 --task：不存在 → 退出非零，不得以“没有可清理”退出 0。
func TestCleanExplicitTaskMissingFails(t *testing.T) {
	e, id := cleanEnv(t)
	cleanExecTask(t, e, "op_only", "pass")
	e.mustRun("clean", "--team", id, "--task", "op_only", "--yes")
	has(t, e.mustFail("clean", "--team", id, "--task", "op_only", "--yes"), "任务目录不存在", "唯一任务已删后再次点名")
}

// 任务目录读取失败（非不存在）：计入失败、退出非零，不得报告为空。
// unreadableOrSkip 把目录改为不可读；若权限不生效（如 root），跳过该用例。
func unreadableOrSkip(t *testing.T, dir string) {
	t.Helper()
	os.Chmod(dir, 0o000)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("chmod 000 不生效（如 root），跳过权限用例")
	}
}

func TestCleanUnreadableTaskDirFails(t *testing.T) {
	e, id := cleanEnv(t)
	dir := e.str("task_dir")
	os.MkdirAll(dir, 0o700)
	unreadableOrSkip(t, dir)
	out := e.mustFail("clean", "--team", id, "--all", "--yes")
	has(t, out, "无法读取编组 "+id+" 的任务目录", "读取失败须定位编组")
	hasNot(t, out, "没有可清理的任务目录", "读取失败不得报告为空")
}

// 任务父目录不可遍历：枚举错误计入失败，不得按空处理。
func TestCleanUntraversableParentFails(t *testing.T) {
	e, id := cleanEnv(t)
	task := e.str("task_dir")
	parent := filepath.Dir(task)
	os.MkdirAll(task, 0o700)
	unreadableOrSkip(t, parent)
	out := e.mustFail("clean", "--team", id, "--all", "--yes")
	has(t, out, "无法读取编组 "+id+" 的任务目录", "父目录不可遍历须报错")
	hasNot(t, out, "没有可清理的任务目录", "不得报告为空")
}

// 非 Herdr 运行时的枚举错误（teams 为普通文件，ENOTDIR）不被跳过：报该运行时失败、退出非零，另一运行时的可删任务照常删除。
func TestCleanRuntimeEnumerationErrorFails(t *testing.T) {
	e, _ := cleanEnv(t)
	taskDir := e.str("task_dir")
	execTaskAt(t, filepath.Join(taskDir, "op_rt"), "op_rt", "pass")
	base := newStore().dir
	os.MkdirAll(filepath.Join(base, "runtimes", "orca"), 0o700)
	os.WriteFile(filepath.Join(base, "runtimes", "orca", "teams"), []byte("x"), 0o600)
	out := e.mustFail("clean", "--all", "--yes")
	has(t, out, "无法读取编组目录（运行时 orca）", "非 Herdr 运行时枚举错误须报告")
	has(t, out, "已删除", "另一运行时的可删任务照常删除")
	if exists(filepath.Join(taskDir, "op_rt")) {
		t.Fatal("可删任务应删除")
	}
}

// 跨编组：同一运行时第二组（crossSetup），两组同名任务 op 一删一留，逐项报告，复审失败保留。
func TestCrossTeamCleanAllKeepsFailingTeam(t *testing.T) {
	e, a, b, _ := crossSetup(t)
	ta, tb := mustLoad(t, a).TaskDir, mustLoad(t, b).TaskDir
	execTaskAt(t, filepath.Join(ta, "op"), "op", "pass")
	execTaskAt(t, filepath.Join(tb, "op"), "op", "fail")
	out := e.mustFail("clean", "--all", "--yes")
	has(t, out, "已删除", "通过组的任务删除")
	has(t, out, "[effective_failure]", "失败组列出缺口")
	has(t, out, "保留 "+b+"/op", "失败组逐项报告保留")
	if exists(filepath.Join(ta, "op")) || !exists(filepath.Join(tb, "op")) {
		t.Fatal("跨编组应一删一留")
	}
}

// 坏状态编组不进入删除循环：它只报错定位，另一编组的可删任务照常删除，退出非零（不能代替跨编组的一删一留用例）。
func TestCleanBrokenTeamBesideDeletableTask(t *testing.T) {
	e, _ := cleanEnv(t)
	taskDir := e.str("task_dir")
	execTaskAt(t, filepath.Join(taskDir, "op_c"), "op_c", "pass")
	os.WriteFile(newStore().file("dm_broken"), []byte("{not json"), 0o600)
	out := e.mustFail("clean", "--all", "--yes")
	has(t, out, "无法读取编组", "坏状态编组报错")
	has(t, out, "dm_broken", "定位到坏编组")
	has(t, out, "已删除", "可删任务照常删除")
	if exists(filepath.Join(taskDir, "op_c")) {
		t.Fatal("可删任务应照常删除")
	}
}

// injectReadDir 让对 match 目录的枚举返回真实条目与注入的错误（os.ReadDir 的部分读取语义）。
func injectReadDir(t *testing.T, match string, injected error) {
	t.Helper()
	prev := readDir
	t.Cleanup(func() { readDir = prev })
	readDir = func(name string) ([]fs.DirEntry, error) {
		ents, err := prev(name)
		if name == match {
			return ents, injected
		}
		return ents, err
	}
}

// 任务目录部分读取：已读条目仍列出，删除前复核再次读取失败则保留，退出非零。
func TestCleanPartialReadTaskDirKeepsListedEntries(t *testing.T) {
	e, _ := cleanEnv(t)
	taskDir := e.str("task_dir")
	execTaskAt(t, filepath.Join(taskDir, "op_part"), "op_part", "pass")
	injectReadDir(t, taskDir, errors.New("injected partial read"))
	out := e.mustFail("clean", "--all", "--yes")
	has(t, out, "无法读取编组", "任务目录部分读取错误须报告")
	has(t, out, "op_part", "已读条目仍须列出")
	has(t, out, "无法读取任务目录", "删除前复核读取失败须保留")
	if !exists(filepath.Join(taskDir, "op_part")) {
		t.Fatal("复核读取失败时不得删除")
	}
}

// 编组目录部分读取：已读编组仍被收集并处理，报告收集失败，退出非零。
func TestCleanPartialReadTeamsDirKeepsListedTeams(t *testing.T) {
	e, _ := cleanEnv(t)
	taskDir := e.str("task_dir")
	execTaskAt(t, filepath.Join(taskDir, "op_team"), "op_team", "pass")
	injectReadDir(t, newStore().teamsDir(), errors.New("injected partial read"))
	out := e.mustFail("clean", "--all", "--yes")
	has(t, out, "无法读取编组目录", "编组目录部分读取错误须报告")
	has(t, out, "op_team", "已读编组仍须被收集")
}

// 旧包装 list() 忽略错误但保留已读条目，checked 版本同时返回二者。
func TestCleanPartialReadLegacyListKeepsEntries(t *testing.T) {
	cleanEnv(t)
	injectReadDir(t, newStore().teamsDir(), errors.New("injected partial read"))
	if got := newStore().list(); len(got) == 0 {
		t.Fatal("旧包装 list() 不得因读取错误丢弃已读条目")
	}
	ids, err := newStore().listChecked()
	if err == nil || len(ids) == 0 {
		t.Fatalf("listChecked 应同时返回已读条目与错误: ids=%v err=%v", ids, err)
	}
}

// 收集失败后任何未删除的返回（非 TTY 未选择、TTY 回车取消、确认答 n）都须退出非零；无收集失败时仍退出 0。
func TestCleanPartialReadNoDeleteExitsNonZero(t *testing.T) {
	e, _ := cleanEnv(t)
	taskDir := e.str("task_dir")
	execTaskAt(t, filepath.Join(taskDir, "op_nd"), "op_nd", "pass")
	injectReadDir(t, taskDir, errors.New("injected partial read"))

	withTTY(t, false)
	out := e.mustFail("clean")
	has(t, out, "未删除任何内容", "非 TTY 未选择须报告未删除")
	withTTY(t, true)
	if ok, out := e.runIn("\n", "clean"); ok {
		t.Fatalf("TTY 回车取消在收集失败时须非零：\n%s", out)
	}
	if ok, out := e.runIn("1\nn\n", "clean"); ok {
		t.Fatalf("TTY 答 n 在收集失败时须非零：\n%s", out)
	}
	withTTY(t, false)
	if !exists(filepath.Join(taskDir, "op_nd")) {
		t.Fatal("未确认或未选择时不得删除")
	}
}

// 无收集失败时，同样的取消仍退出 0（对照用例）。
func TestCleanCancelWithoutFailureExitsZero(t *testing.T) {
	e, _ := cleanEnv(t)
	taskDir := e.str("task_dir")
	execTaskAt(t, filepath.Join(taskDir, "op_ok"), "op_ok", "pass")
	withTTY(t, true)
	if ok, out := e.runIn("\n", "clean"); !ok {
		t.Fatalf("无收集失败的取消应退出 0：\n%s", out)
	}
	withTTY(t, false)
	if !exists(filepath.Join(taskDir, "op_ok")) {
		t.Fatal("取消不得删除")
	}
}
