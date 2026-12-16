package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const orcaCfg = `{ "default_profile": { "owner": "cc", "worker": "codex/gpt-6.1-luna:medium", "advisor": "none" }, "projects": {} }`

// orcaUp 在假 Orca 的 term_1 里建组并 init（auto_init），返回编组 id。
func orcaUp(t *testing.T) (*tenv, string) {
	t.Helper()
	e := newEnv(t)
	e.rawConfig(orcaCfg)
	e.fakeOrca()
	t.Setenv("HERDR_BIN_PATH", "/nonexistent/herdr") // Orca 编组不得触碰 Herdr
	if ok, out := e.run("up"); !ok {
		t.Fatalf("up 失败：\n%s", out)
	}
	id, _ := e.orcaTeamFile()
	if ok, out := e.run("init", "--team", id); !ok {
		t.Fatalf("init 失败：\n%s", out)
	}
	return e, id
}

func TestSelectHostWiring(t *testing.T) {
	// 双上下文：拒绝，不创建任何状态，也不调用 Herdr 的 pane。
	e := newEnv(t)
	e.rawConfig(orcaCfg)
	e.fakeOrca()
	t.Setenv("HERDR_PANE_ID", "w0:p1")
	ok, out := e.run("up")
	eq(t, ok, false, "双上下文拒绝")
	has(t, out, "dual_context", "原因")
	if _, err := os.Stat(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes")); err == nil {
		t.Error("拒绝后不应创建 Orca 状态")
	}
	eq(t, len(e.orcaCalls("terminal split")), 0, "没有 split")

	// 显式选择 herdr 可消歧：走 Herdr（建出 Herdr 状态），且完全不调用 Orca。
	t.Setenv("NAKAMA_RUNTIME", "herdr")
	probed := len(e.orcaLog())
	e.mustRun("up")
	eq(t, len(e.orcaLog()), probed, "选择 herdr 时不调用 orca")
	if _, err := os.Stat(e.stateFile()); err != nil {
		t.Errorf("应建出 Herdr 状态：%v", err)
	}
}

// Orca 上下文存在但核验失败：拒绝，不改用 Herdr（即便 Herdr 可用）。
func TestSelectHostOrcaUnverifiedNoFallback(t *testing.T) {
	e := newEnv(t)
	e.rawConfig(orcaCfg)
	e.fakeOrca()
	t.Setenv("ORCA_RUNTIME_SOURCE_INCARNATION", "stale-runtime")
	ok, out := e.run("up")
	eq(t, ok, false, "核验失败拒绝")
	has(t, out, "orca 的上下文存在但未通过核验", "原因")
	if b, _ := os.ReadFile(e.log); strings.Contains(string(b), "pane") {
		t.Errorf("不得回退到 Herdr：%s", b)
	}
	eq(t, len(e.orcaCalls("terminal split")), 0, "没有 split")
}

// 没有任何上下文：行为与现状一致（Herdr），Orca 一次都不调用。
func TestSelectHostNoContextStaysHerdr(t *testing.T) {
	e, id, _ := ccSetup(t)
	if _, err := os.Stat(filepath.Join(e.root, "orca.log")); err == nil {
		t.Error("不应触碰 orca")
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes")); err == nil {
		t.Error("不应创建 Orca 状态")
	}
	_ = id
}

// Orca 下 up 走完 split → run → 观测 → 首次绑定（无 rename），状态写入 Orca store。
func TestOrcaUpInit(t *testing.T) {
	e, id := orcaUp(t)
	m := e.orcaState()
	eq(t, m["runtime"], any("orca"), "runtime")
	eq(t, m["schema_version"], any(float64(7)), "schema")
	eq(t, m["spec_version"], any("1"), "spec_version")
	eq(t, m["phase"], any("initialized"), "phase")
	wantDir := filepath.Join(realPath(e.proj), ".nakama-orca", id)
	eq(t, m["task_dir"], any(wantDir), "任务目录")
	if _, err := os.Stat(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "teams")); err == nil {
		t.Error("Herdr store 不应有编组")
	}
	if b, _ := os.ReadFile(e.log); len(strings.TrimSpace(string(b))) > 0 {
		t.Errorf("Orca 编组不得调用 Herdr：%s", b)
	}
	e.t.Helper()
	// split 两次（owner、worker），启动命令经 terminal send 键入，没有 rename。
	eq(t, len(e.orcaCalls("terminal split")), 2, "split 次数")
	var launches []string
	for _, l := range e.orcaCalls("terminal send") {
		if fakeLaunchText.MatchString(l) {
			launches = append(launches, l)
		}
	}
	eq(t, len(launches), 2, "启动命令条数")
	has(t, strings.Join(launches, "\n"), "cc --enter", "claude 启动命令（owner 引擎 cc 无 model 参数）")
	has(t, strings.Join(launches, "\n"), "--text codex '--no-daemon' '--model' 'gpt-6.1-luna'", "codex 启动命令带 model")
	has(t, strings.Join(launches, "\n"), "model_reasoning_effort=", "codex 启动命令带 effort")
	// 每个成员都冻结了身份，init prompt 寄往各自 handle。
	for _, rn := range []string{"O1", "W1"} {
		pane := e.orcaStr("roles", rn, "pane")
		eq(t, e.orcaStr("roles", rn, "inited"), "true", rn+" inited")
		eq(t, e.orcaStr("roles", rn, "identity", "pane_id"), pane, rn+" identity.pane_id")
		found := false
		for _, l := range e.orcaCalls("terminal send") {
			found = found || (strings.Contains(l, "--terminal "+pane+" --text ") && !fakeLaunchText.MatchString(l))
		}
		if !found {
			t.Errorf("%s 的 init prompt 应寄往 handle %s", rn, pane)
		}
	}
}

var fakeLaunchText = regexp.MustCompile(`--text (?:[A-Z_]+=\S+ )*(?:cc|codex)\b`)

func (e *tenv) orcaStr(path ...string) string {
	if s, ok := dig(e.orcaState(), path...).(string); ok {
		return s
	}
	return fmtAny(dig(e.orcaState(), path...))
}

func fmtAny(v any) string { return fmt.Sprint(v) }

// 不支持的引擎在任何 split 之前拒绝。
func TestOrcaRejectsUnsupportedEngineBeforeSplit(t *testing.T) {
	e := newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "pi/model-x:low", "advisor": "none", "pi_provider": "p" }, "projects": {} }`)
	e.fakeOrca()
	ok, out := e.run("up")
	eq(t, ok, false, "pi 引擎被拒绝")
	has(t, out, "Orca 首版只支持", "原因")
	eq(t, len(e.orcaCalls("terminal split")), 0, "拒绝发生在 split 之前")
	eq(t, len(e.orcaCalls("terminal send")), 0, "也没有任何启动命令")
}

func (e *tenv) orcaSend(from string, args ...string) (bool, string) {
	e.t.Helper()
	body := filepath.Join(e.root, "body.md")
	os.WriteFile(body, []byte("正文\n"), 0o644)
	id, _ := e.orcaTeamFile()
	e.inTerm(e.orcaStr("roles", from, "pane"))
	return e.run(append([]string{"send", "--team", id, "--task", "op_o", "--title", "派单：x", "--file", body}, args...)...)
}

// send 在 Orca 下以 handle 寻址，发件人取自 Caller；composer 走 ScreenDraft。
func TestOrcaSendAddressingAndComposer(t *testing.T) {
	e, _ := orcaUp(t)
	ownerH, workerH := e.orcaStr("roles", "O1", "pane"), e.orcaStr("roles", "W1", "pane")
	before := len(e.orcaCalls("terminal send"))

	// 发件人由 Caller 读回的 handle 确定（W1 → O1），不需要 --from。
	ok, out := e.orcaSend("W1", "--to", "O1")
	if !ok {
		t.Fatalf("send 失败：\n%s", out)
	}
	sends := e.orcaCalls("terminal send")[before:]
	if len(sends) != 1 || !strings.Contains(sends[0], "--terminal "+ownerH+" ") {
		t.Fatalf("消息应寄往 Owner 的 handle %s：%v", ownerH, sends)
	}
	has(t, sends[0], "[W1-000", "发件人来自 Caller（请求号以 W1 开头）")

	// 当前终端不是在册成员：不能发送（不读 HERDR_PANE_ID）。
	e.inTerm("term_1")
	ok, out = e.run("send", "--team", e.teamIDOrca(), "--task", "op_o", "--to", "O1", "--title", "x", "--file", filepath.Join(e.root, "body.md"))
	eq(t, ok, false, "非成员终端不能发送")
	has(t, out, "不是编组", "原因")

	// composer：读不到屏幕 → 拒绝投递（fail-closed）。
	n := len(e.orcaCalls("terminal send"))
	t.Setenv("FAKE_ORCA_SCREEN_FAIL", "1")
	ok, out = e.orcaSend("O1", "--to", "W1")
	eq(t, ok, false, "读不到屏幕不投递")
	has(t, out, "pane_unreadable", "原因")
	t.Setenv("FAKE_ORCA_SCREEN_FAIL", "")
	// 输入框有草稿 → veto，不投递。
	st, _ := e.orcaPaths()
	s := readFakeState(st)
	draft := "没写完的草稿"
	s.Terms[workerH].Draft = &draft
	s.Terms[workerH].Screen = []string{"", "› " + draft, "", "  gpt"}
	writeFakeState(st, s)
	ok, out = e.orcaSend("O1", "--to", "W1")
	eq(t, ok, false, "有草稿不投递")
	eq(t, len(e.orcaCalls("terminal send")), n, "没有新的 send")
}

func (e *tenv) teamIDOrca() string { id, _ := e.orcaTeamFile(); return id }

func TestOrcaRebindRefused(t *testing.T) {
	e, id := orcaUp(t)
	ok, out := e.run("rebind", "--team", id, "--preflight")
	eq(t, ok, false, "Orca 不支持 rebind")
	has(t, out, "Orca 编组不支持 rebind", "原因")
}

// status / clean --all 同时列出两个 store；Orca 行带 runtime=orca，Herdr 行不加。
func TestStatusAndCleanListBothStores(t *testing.T) {
	e, hid, _ := ccSetup(t)
	e.fakeOrca()
	t.Setenv("HERDR_BIN_PATH", os.Getenv("HERDR_BIN_PATH"))
	t.Setenv("HERDR_PANE_ID", "")
	// 在 Orca 中建组（term_1 与 Herdr 锚点 pane 不同，不冲突）。
	t.Setenv("NAKAMA_RUNTIME", "orca")
	if ok, out := e.run("up"); !ok {
		t.Fatalf("up：%s", out)
	}
	oid := e.teamIDOrca()
	e.mustRun("init", "--team", oid)
	t.Setenv("NAKAMA_RUNTIME", "")
	if oid == hid {
		t.Fatal("两个 store 的 id 不应相同")
	}
	out := e.mustRun("status")
	has(t, out, "== 编组 "+hid+"（phase=initialized）==", "Herdr 行不加任何字样")
	has(t, out, "== 编组 "+oid+"（phase=initialized runtime=orca）==", "Orca 行带 runtime=orca")
	has(t, out, "ctx=unknown(orca_unsupported)", "Orca 读不到 transcript")
	has(t, out, "auto_compact=disabled(orca_unsupported)", "不宣告自动压缩")
	hasNot(t, strings.SplitN(out, "== 编组 "+oid, 2)[0], "runtime=orca", "Herdr 部分不含 runtime=orca")

	// 任务目录：两边各放一个，clean 不带 --team 时都列出，Orca 行带标记，删除各回各自的目录。
	hs, os_ := newStore().load, newStore().sub("orca").load
	ht, _ := hs(hid)
	ot, _ := os_(oid)
	os.MkdirAll(filepath.Join(ht.TaskDir, "ht1"), 0o700)
	os.MkdirAll(filepath.Join(ot.TaskDir, "ot1"), 0o700)
	out = e.mustRun("clean")
	has(t, out, hid+"/ht1", "Herdr 任务目录")
	has(t, out, oid+"/ot1", "Orca 任务目录")
	has(t, out, oid+"/ot1  files=0 size=0B modified=", "格式不变")
	has(t, out, "runtime=orca", "Orca 行标注")
	t.Setenv("NAKAMA_RUNTIME", "orca")
	e.mustRun("clean", "--team", oid, "--task", "ot1", "--yes", "--force")
	if _, err := os.Stat(filepath.Join(ht.TaskDir, "ht1")); err != nil {
		t.Errorf("Herdr 任务目录应保留：%v", err)
	}
	if _, err := os.Stat(filepath.Join(ot.TaskDir, "ot1")); !os.IsNotExist(err) {
		t.Error("Orca 任务目录应删除")
	}
}

// 渲染：Herdr 字节不变；Orca、Rex 对两种语言各替换 4 处，每个源片段恰好出现一次；漂移时失败。
func TestOrcaRulesRender(t *testing.T) {
	for _, rt := range []string{"orca", "rex"} {
		testRulesRender(t, rt)
	}
}

func testRulesRender(t *testing.T, rt string) {
	repo, _ := filepath.Abs("../..")
	for _, lang := range []string{"zh", "en"} {
		dir := filepath.Join(repo, "prompts", lang)
		files, err := readRuleFiles(dir, ruleNames...)
		if err != nil {
			t.Fatal(err)
		}
		same, err := renderRules("", dir, files)
		if err != nil || same.digest() != files.digest() {
			t.Fatalf("%s：Herdr 渲染必须逐字节不变：%v", lang, err)
		}
		var swaps []struct{ From, To string }
		raw, err := os.ReadFile(filepath.Join(dir, swapsFile(rt)))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &swaps); err != nil {
			t.Fatal(err)
		}
		eq(t, len(swaps), 4, rt+"/"+lang+" 片段数")
		for _, s := range swaps {
			eq(t, strings.Count(files["protocol"], s.From), 1, rt+"/"+lang+" 源片段恰好出现一次："+s.From)
		}
		out, err := renderRules(rt, dir, files)
		if err != nil {
			t.Fatalf("%s/%s：%v", rt, lang, err)
		}
		hasNot(t, out["protocol"], "herdr agent prompt", rt+"/"+lang+" 渲染后不含 herdr agent prompt")
		hasNot(t, out["protocol"], "herdr pane send-keys", rt+"/"+lang+" 渲染后不含 send-keys")
		for _, s := range swaps {
			eq(t, strings.Count(out["protocol"], s.To), 1, rt+"/"+lang+" 替换文本恰好一次")
		}
		for _, n := range []string{"owner", "worker", "advisor"} {
			eq(t, out[n], files[n], rt+"/"+lang+" "+n+" 不变")
		}
		// 源 prompt 漂移（片段被改）→ 渲染失败，不静默跳过。
		drift := ruleFiles{}
		for k, v := range files {
			drift[k] = v
		}
		drift["protocol"] = strings.Replace(files["protocol"], swaps[2].From, "改动过的文字", 1)
		if _, err := renderRules(rt, dir, drift); err == nil {
			t.Errorf("%s/%s：片段漂移时必须报错", rt, lang)
		}
	}
}

func TestOrcaUpNextHintMentionsOrca(t *testing.T) {
	e := newEnv(t)
	e.rawConfig(orcaCfg)
	e.fakeOrca()
	t.Setenv("HERDR_BIN_PATH", "/nonexistent/herdr")
	ok, out := e.run("up")
	if !ok {
		t.Fatalf("up 失败：\n%s", out)
	}
	has(t, out, "orca agent list", "Orca 措辞")
	hasNot(t, out, "herdr agent list", "不带 Herdr 措辞")
}
