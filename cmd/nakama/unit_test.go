package main

import (
	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrefixLength(t *testing.T) {
	prefix, err := genPrefix("abcdefgh")
	if err != nil {
		t.Fatal(err)
	}
	if !regexpMust(`^abcdefgh_[0-9a-f]{12}$`).MatchString(prefix) {
		t.Fatalf("后缀格式不兼容：%s", prefix)
	}
	for _, role := range []string{"_design", "_execute", "_advisor"} {
		if !nameValid(prefix + role) {
			t.Fatalf("最长项目前缀的角色名非法：%s", prefix+role)
		}
	}
}

func TestBridgeAutoName(t *testing.T) {
	for _, c := range []struct{ cwd, terminal, want string }{
		{"/x/My Project_v2", "t-1", "my-project_v2-46e9"},
		{"/x/123abc", "t-1", "a-123abc-46e9"},
		{"/x/..weird..name", "t-1", "weird-name-46e9"},
		{"/x/tail-", "t-2", "tail-b1ad"},
		{"", "t-1", "agent-46e9"},
		{"/x/中文", "t-1", "agent-46e9"},
		{"/x/" + strings.Repeat("a", 40), "t-1", strings.Repeat("a", 27) + "-46e9"},
	} {
		eq(t, bridgeAutoName(c.cwd, c.terminal), c.want, "Bridge 自动名契约")
	}
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "tests", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestNameValid(t *testing.T) { // 旧 hr_name_valid 整串校验（换行、大写、空、长度、合法）
	for s, want := range map[string]bool{
		"ok\nbad": false, "Bad_Name": false, "": false, "1abc": false, "a b": false,
		"dm_1a2b3c4d5e6f_design": true, "a": true, strings.Repeat("a", 32): true, strings.Repeat("a", 33): false,
	} {
		eq(t, nameValid(s), want, "nameValid("+s+")")
	}
	eq(t, prefixValid("dm\nx"), false, "prefix 含换行")
	eq(t, prefixValid("abcdefgh"), true, "8 位上限")
	eq(t, prefixValid("abcdefghi"), false, "9 位超限")
}

func TestIdentOf(t *testing.T) {
	o := runtime.Agent{TerminalID: "term_65db61a36ff8b61", PaneID: "w1P:p4", Kind: "codex", Session: "s"}
	eq(t, identOf(o), Ident{TerminalID: "term_65db61a36ff8b61", PaneID: "w1P:p4", Kind: "codex", Session: "s"}, "ident")
}

func TestIdentSessionEmptyVsNonEmptyIsDrift(t *testing.T) {
	a := Ident{"t", "p", "k", ""}
	eq(t, sameIdent(a, a), true, "同值")
	eq(t, sameIdent(a, Ident{"t", "p", "k", "s"}), false, "session 空→非空算漂移")
	eq(t, sameIdent(Ident{"t", "p", "k", "s"}, Ident{"t", "p", "k", "s2"}), false, "session 变化")
	eq(t, sameIdent(a, Ident{"t", "p", "k2", ""}), false, "kind 变化")
	eq(t, (Ident{"t", "p", "", ""}).complete(), false, "缺 kind 不完整")
}

func TestParseEngine(t *testing.T) {
	ok := map[string]engine{
		"codex/gpt-6.2-sol":         {"codex", "gpt-6.2-sol", "medium", ""},
		"codex/gpt-6.1-luna":        {"codex", "gpt-6.1-luna", "medium", ""},
		"codex/gpt-6.2-sol[1M]:max": {"codex", "gpt-6.2-sol[1M]", "max", ""},
		"pi/m:low":                  {"pi", "m", "low", ""},
		"pi/m":                      {"pi", "m", "medium", ""},
		"cc":                        {"cc", "", "", ""},
		"cc/opus:high":              {"cc", "opus", "high", ""},
		"cc/haiku":                  {"cc", "haiku", "", ""},
		"ccenv/model-x[1M]":         {"ccenv", "model-x[1M]", "", ""},
		"qoder/Qwen3.8-Flash":       {"qoder", "Qwen3.8-Flash", "", ""},
		"agy/gemini-4-neon-high":    {"agy", "gemini-4-neon-high", "", ""},
		"ccenv.official/model-x":    {"ccenv", "model-x", "", "official"},
	}
	for in, want := range ok {
		got, valid := parseEngine(in)
		if !valid || got != want {
			t.Errorf("%s → %+v,%v，期望 %+v", in, got, valid, want)
		}
	}
	for _, in := range []string{"", "codex", "codex/m\nx", "pi", "cc:high", "ccenv/m:high", "ccenv./m", "ccenv.official/m:high", "qoder/m:low", "x/y", "pi/m with space", "pi/m:Low", "agy", "agy/m:high", "agy/m[1M]", "agy/gemini-4-hydrogen-low[200k]"} {
		if _, valid := parseEngine(in); valid {
			t.Errorf("%q 应非法", in)
		}
	}
	for in, kind := range map[string]string{"codex/m": "codex", "qoder/m": "qodercli", "cc": "claude", "ccenv/m": "claude", "pi/m": "pi", "agy/m": "agy"} {
		e, _ := parseEngine(in)
		eq(t, e.kind(), kind, "kind("+in+")")
	}
}

func TestPaneCommandQuoting(t *testing.T) {
	e, _ := parseEngine("pi/model-x:low")
	eq(t, e.paneCommand("it's", "", 0), `pi --approve --provider 'it'\''s' --model 'model-x' --thinking 'low'`, "pi 命令")
	ce, _ := parseEngine("ccenv/m")
	eq(t, ce.paneCommand("", "/a b/$(x)'.env", 0), `set -a; . '/a b/$(x)'\''.env' || exit 1; set +a; cc --model 'm'`, "ccenv 命令")
	cc, _ := parseEngine("cc")
	eq(t, cc.paneCommand("", "", 0), "cc", "裸 cc 使用本机 Claude 默认值")
	haiku, _ := parseEngine("cc/haiku")
	eq(t, haiku.paneCommand("", "", 0), "cc --model 'haiku'", "cc/haiku 不传 --effort")
	eq(t, posixQuote(""), "''", "空串")
}

func TestSafeName(t *testing.T) {
	eq(t, safeName("anchor-w0:p1"), "anchor-w0_p1", "锁 key")
	eq(t, safeName("a b/../c"), "a_b_.._c", "路径分隔符")
	eq(t, safeName("中"), "___", "非 ASCII 逐字节")
}

func TestRenderRoleBlocks(t *testing.T) {
	tpl := "head\n<!-- team-rule:advisor -->\nA\n<!-- /team-rule:advisor -->\n<!-- team-rule:none -->\nN\n<!-- /team-rule:none -->\n<!-- mid-task -->\nM\n<!-- /mid-task -->\ntail"
	eq(t, renderRole(tpl, "advisor", false, false), "head\nA\ntail\n", "advisor 变体")
	eq(t, renderRole(tpl, "none", true, false), "head\nN\nM\ntail\n", "none + mid")
}

func TestValidateRejectsLooseStates(t *testing.T) {
	good := `{"schema_version":1,"team_id":"dm_x","prefix":"dm_x","anchor":{"pane_id":"p"},"phase":"launched","pending":null,
"roles":{"owner":{"name":"dm_x_design","engine":"cc","instance":1,"launched":true,"inited":false,"pane":"p1","identity":null,"launch_identity":null},
"worker":{"name":"dm_x_execute","engine":"cc","instance":1,"launched":true,"inited":false,"pane":"p2"},"advisor":null}}`
	if err := validateTeam([]byte(good)); err != nil {
		t.Fatalf("基线应合法：%v", err)
	}
	bad := map[string]string{
		"phase 非法":           strings.Replace(good, `"launched","pending"`, `"weird","pending"`, 1),
		"pending 无 delivery": strings.Replace(good, `"pending":null`, `"pending":{"step":"x"}`, 1),
		"identity 缺 kind":    strings.Replace(good, `"identity":null`, `"identity":{"terminal_id":"t","pane_id":"p1","session":""}`, 1),
		"identity pane 不符":   strings.Replace(good, `"identity":null`, `"identity":{"terminal_id":"t","pane_id":"zz","kind":"claude"}`, 1),
		"launched 缺失":        strings.Replace(good, `"launched":true,"inited":false,"pane":"p2"`, `"inited":false,"pane":"p2"`, 1),
		"worker 为 null":      strings.Replace(good, `"worker":{"name":"dm_x_execute","engine":"cc","instance":1,"launched":true,"inited":false,"pane":"p2"}`, `"worker":null`, 1),
		"launched 阶段 pane 缺": strings.Replace(good, `"pane":"p2"`, `"pane":null`, 1),
	}
	for name, s := range bad {
		if validateTeam([]byte(s)) == nil {
			t.Errorf("%s 应被拒绝", name)
		}
	}
}

func TestPendingGuardAndStoreRoundTrip(t *testing.T) {
	e := newEnv(t)
	e.config("codex")
	e.mustRun("up")
	a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	tm, err := a.st.load(e.teamID())
	if err != nil {
		t.Fatal(err)
	}
	tm.setPending("O1", "prompt", "SENT")
	eq(t, a.pendingGuard(tm), true, "SENT 放行并清除")
	if tm.Pending != nil {
		t.Fatal("SENT 应清除 pending")
	}
	tm.setPending("O1", "prompt", "NOT_SENT")
	eq(t, a.pendingGuard(tm), false, "非 SENT 阻止")
	eq(t, tm.Pending.Delivery, "UNKNOWN", "标 UNKNOWN")
	reloaded, err := a.st.load(tm.TeamID)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, reloaded.Pending != nil && reloaded.Pending.Delivery == "UNKNOWN", true, "UNKNOWN 已持久化")
}

// cc 的 session 由 SessionStart hook 在进程被识别后才上报：启动观测须等到 session 出现，
// 否则 init 首次冻结会把空→非空判为指纹漂移。
func TestCaptureIdentityWaitsForLateSession(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "herdr")
	os.WriteFile(bin, []byte(`#!/bin/sh
n=$(cat "$0.count" 2>/dev/null || echo 0); n=$((n+1)); echo "$n" > "$0.count"
sess=null; [ "$n" -ge 3 ] && sess='{"value":"sess-late"}'
printf '{"result":{"agent":{"name":"","pane_id":"w0:p2","terminal_id":"term_p2","agent":"claude","agent_session":%s}}}\n' "$sess"
`), 0o755)
	t.Setenv("HERDR_BIN_PATH", bin)
	t.Setenv("NAKAMA_START_POLL_TRIES", "6")
	a := &app{stdout: os.Stdout, stderr: os.Stderr, st: store{dir: dir}}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	tm := &Team{TeamID: "t1", Roles: map[string]*Role{"W1": {Name: "x_execute", Engine: "cc", Pane: "w0:p2"}}}
	if !a.captureIdentity(tm, "W1") {
		t.Fatal("captureIdentity 应成功")
	}
	eq(t, tm.role("W1").LaunchIdentity.Session, "sess-late", "启动观测等到迟到的 session")
}

// 恢复已有重绑计划时，确认参数只能回显计划里已确认的值；任何不同都拒绝，不把新值套到旧计划上。
func TestCheckPlanConfirm(t *testing.T) {
	p := &RebindPlan{
		Steps:             []RebindStep{{Role: "O1", New: Ident{Session: "s-owner"}}, {Role: "W1", New: Ident{Session: "s-worker"}}},
		AnchorNew:         "term_new",
		AnchorIdentityNew: &Ident{Session: "s-anchor"},
	}
	ok := map[string]rebindOpts{
		"无确认参数":  {},
		"回显单个角色": {confirm: map[string]string{"O1": "s-owner"}},
		"回显全部":   {confirm: map[string]string{"O1": "s-owner", "W1": "s-worker", "anchor": "s-anchor"}, confirmAnchor: "term_new"},
	}
	for name, o := range ok {
		eq(t, checkPlanConfirm(p, o), "", name+"：回显计划值应放行")
	}
	bad := map[string]rebindOpts{
		"角色 session 不同":  {confirm: map[string]string{"O1": "other"}},
		"计划里没有的角色":       {confirm: map[string]string{"A1": "s-owner"}},
		"锚点 session 不同":  {confirm: map[string]string{"anchor": "other"}},
		"锚点 terminal 不同": {confirmAnchor: "term_other"},
		"跨角色借用 session":  {confirm: map[string]string{"W1": "s-owner"}},
	}
	for name, o := range bad {
		if checkPlanConfirm(p, o) == "" {
			t.Errorf("%s：应拒绝", name)
		}
	}
	if checkPlanConfirm(&RebindPlan{}, rebindOpts{confirm: map[string]string{"anchor": "s"}}) == "" {
		t.Error("计划没有锚点身份时，确认锚点 session 应拒绝")
	}
}

func TestStartArgs(t *testing.T) {
	cx, _ := parseEngine("codex/gpt-6.2-sol:max")
	eq(t, strings.Join(cx.startArgs(0), " "),
		`--no-daemon --model gpt-6.2-sol -c model_reasoning_effort="max" --dangerously-bypass-approvals-and-sandbox --no-alt-screen`, "codex 参数")
	qd, _ := parseEngine("qoder/Qwen3.8-Flash")
	eq(t, strings.Join(qd.startArgs(0), " "), `--model Qwen3.8-Flash --permission-mode bypass_permissions --settings {"promptSuggestionEnabled":false}`, "qoder 参数")
	ag, _ := parseEngine("agy/gemini-4-neon-high")
	eq(t, ag.paneCommand("", "", 0), "agy --model 'gemini-4-neon-high' --dangerously-skip-permissions", "agy 命令")
	eq(t, ag.paneCommand("", "", 40), "AGY_CLI_AUTO_COMPACT_OVERRIDE=40% agy --model 'gemini-4-neon-high' --dangerously-skip-permissions", "agy Worker 注入阈值")
	eq(t, cx.sessionAfterPrompt(), true, "codex 首条 prompt 后才上报 session")
	eq(t, ag.sessionAfterPrompt(), true, "agy 首条 prompt 后才上报 session")
	eq(t, qd.sessionAfterPrompt(), false, "qoder 启动后即上报 session")
	for in, kind := range map[string]string{"codex/m": "codex", "qoder/m": "qoder", "ccenv/m": "ccenv", "agy/m": "agy"} {
		e, _ := parseEngine(in)
		if e.hint() == "" {
			t.Errorf("%s 缺少启动提示", kind)
		}
	}
}

// Worker 启动时注入自身的原生自动压缩阈值；Owner/Advisor 注入更高的兜底比例（平时由协议经 long-task 在安全停点整理）。
func TestLaunchCompactThreshold(t *testing.T) {
	eq(t, launchCompactPct("worker", ""), 40, "Worker 40%")
	eq(t, launchCompactPct("owner", ""), 50, "Owner 注入兜底 50%")
	eq(t, launchCompactPct("advisor", ""), 50, "Advisor 注入兜底 50%")
	for g, want := range map[string]int{"cc": 50, "ccenv/m": 50, "agy/m": 50, "codex/gpt-6.2-sol:high": 50, "codex/gpt-9-unknown:high": 0, "pi/m:low": 0, "qoder/m": 0} {
		e, _ := parseEngine(g)
		eq(t, e.injectedPct(50), want, g+" 实际注入的比例")
	}

	cc, _ := parseEngine("cc/haiku")
	eq(t, cc.paneCommand("", "", 40), "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=40 cc --model 'haiku'", "cc 注入比例")
	ce, _ := parseEngine("ccenv/m")
	eq(t, ce.paneCommand("", "/e.env", 40), `set -a; . '/e.env' || exit 1; set +a; CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=40 cc --model 'm'`, "ccenv 在 env 文件之后注入，env 文件不能覆盖")
	pi, _ := parseEngine("pi/model-x:low")
	eq(t, pi.paneCommand("p", "", 40), `pi --approve --provider 'p' --model 'model-x' --thinking 'low'`, "pi 没有按角色的阈值参数，不注入")

	cx, _ := parseEngine("codex/gpt-6.2-sol:high")
	has(t, strings.Join(cx.startArgs(40), " "), "-c model_auto_compact_token_limit=190000 --dangerously", "codex 按窗口 475k × 40% 注入")
	lu, _ := parseEngine("codex/gpt-6-luna:max")
	has(t, strings.Join(lu.startArgs(40), " "), "model_auto_compact_token_limit=103360", "luna 窗口 258.4k")
	un, _ := parseEngine("codex/gpt-9-unknown:high")
	hasNot(t, strings.Join(un.startArgs(40), " "), "model_auto_compact_token_limit", "窗口未知时不注入")
	eq(t, codexCompactLimit(lu, 20), 0, "低于 6 万时不注入（会每轮压缩）")
	sx, _ := parseEngine("codex/gpt-6.1-sol[1M]:high")
	eq(t, codexCompactLimit(sx, 40), 400_000, "引擎后缀 [1M] 优先于查表")
	for _, g := range []string{"qoder/Qwen3.8-Flash"} {
		e, _ := parseEngine(g)
		hasNot(t, strings.Join(e.startArgs(40), " "), "compact", g+" 暂不注入")
	}
}

func TestUpInjectsWorkerThresholdAndBackstop(t *testing.T) {
	e := newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "codex/gpt-6.2-sol:high" }, "projects": {} }`)
	e.mustRun("up")
	var runs, starts []string
	for _, a := range e.argvs() {
		switch {
		case len(a) > 2 && a[0] == "pane" && a[1] == "run":
			runs = append(runs, strings.Join(a, " "))
		case len(a) > 2 && a[0] == "agent" && a[1] == "start":
			starts = append(starts, strings.Join(a, " "))
		}
	}
	eq(t, len(runs), 2, "owner 与 worker 两条 cc 启动命令")
	has(t, strings.Join(runs, "\n"), "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=40 cc --model 'haiku'", "worker 注入自身阈值")
	has(t, strings.Join(runs, "\n"), "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=50 cc", "owner 注入兜底")
	eq(t, len(starts), 1, "advisor 经 agent start 启动")
	has(t, starts[0], "model_auto_compact_token_limit=237500", "advisor 按窗口 475k × 50% 注入兜底")
	for rn, want := range map[string]string{"O1": "50", "W1": "40", "A1": "50"} {
		eq(t, e.str("roles", rn, "native_compact_pct"), want, rn+" 记录实际注入的比例")
	}

	// codex 窗口未知时不注入，也不记录：投递端不能据此豁免 90% 保护。
	e = newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "codex/gpt-9-unknown:high" }, "projects": {} }`)
	e.mustRun("up")
	eq(t, e.str("roles", "A1", "native_compact_pct"), "<nil>", "未注入时不记录")

	// Codex Worker 按 worker_codex 注入：luna 258.4k × 60%。
	e = newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "codex/gpt-6-luna:max", "advisor": "none" }, "projects": {} }`)
	e.mustRun("up")
	var all []string
	for _, a := range e.argvs() {
		all = append(all, strings.Join(a, " "))
	}
	has(t, strings.Join(all, "\n"), "model_auto_compact_token_limit=155040", "Codex Worker 按 worker_codex 60% 注入")
	eq(t, e.str("roles", "W1", "native_compact_pct"), "60", "Codex Worker 记录 60%")

	// Codex Advisor 启动时按 fallback 注入：gpt-6.3-astra 窗口 258.4k × 50%（窗口表原先缺此型号，启动查不到窗口）。
	e = newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "codex/gpt-6.3-astra:medium" }, "projects": {} }`)
	e.mustRun("up")
	all = nil
	for _, a := range e.argvs() {
		all = append(all, strings.Join(a, " "))
	}
	has(t, strings.Join(all, "\n"), "model_auto_compact_token_limit=129200", "Codex Advisor 按 fallback 50% 注入")
	eq(t, e.str("roles", "A1", "native_compact_pct"), "50", "Codex Advisor 记录兜底 50%")
}

// Rex 重绑：在原启动命令上接回冻结的会话（session 按 POSIX 单引号编码）。
func TestResumeCommand(t *testing.T) {
	cases := map[string]string{
		"cc/haiku":                     `CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=60 cc --model 'haiku' --resume 's'\''1'`,
		"codex/m:low":                  `codex resume '--no-daemon' '--model' 'm' '-c' 'model_reasoning_effort="low"' '--dangerously-bypass-approvals-and-sandbox' '--no-alt-screen' 's'\''1'`,
		"pi/m:low":                     `pi --approve --provider 'prov' --model 'm' --thinking 'low' --session 's'\''1'`,
		"agy/gemini-4-hydrogen-medium": `AGY_CLI_AUTO_COMPACT_OVERRIDE=60% agy --model 'gemini-4-hydrogen-medium' --dangerously-skip-permissions --conversation 's'\''1'`,
		"qoder/Qwen3.8-Flash":          `qodercli '--model' 'Qwen3.8-Flash' '--permission-mode' 'bypass_permissions' '--settings' '{"promptSuggestionEnabled":false}' --resume 's'\''1'`,
	}
	for raw, want := range cases {
		g, ok := parseEngine(raw)
		if !ok {
			t.Fatalf("parse %s", raw)
		}
		eq(t, g.resumeCommand("prov", "", 60, "s'1"), want, raw)
	}
}

// resumeHost 是只给 rexResume 用的假 Rex：block 上只剩空闲 shell，运行恢复命令后才有 agent。
type resumeHost struct {
	runtime.Host
	touched, ran map[string]int
}

func (h *resumeHost) Agent(p string) (runtime.Agent, bool) {
	h.touched[p]++
	return runtime.Agent{PaneID: p, Kind: "codex", Session: "s-" + strings.TrimPrefix(p, "block:"), Status: "idle"}, h.ran[p] > 0
}

// 上下文核验：锚点与各 block 都在同一 workspace/tab/cwd。
func (h *resumeHost) Pane(p string) (runtime.Pane, bool) {
	return runtime.Pane{PaneID: p, TerminalID: "pid:1", WorkspaceID: "ws", TabID: "tab", CWD: "/p"}, true
}

func (h *resumeHost) Occupancy(p string) (string, string) { h.touched[p]++; return "idle", "" }

func (h *resumeHost) Run(p, _ string) bool { h.ran[p]++; return true }

// 本次 --retire 停用的成员在 Rex 重绑接回时不查询、不启动；其余成员照常接回。
func TestRexResumeSkipsRetired(t *testing.T) {
	t.Setenv("HERDR_PLUGIN_CONFIG_DIR", t.TempDir())
	t.Setenv("HERDR_PLUGIN_STATE_DIR", t.TempDir())
	h := &resumeHost{touched: map[string]int{}, ran: map[string]int{}}
	a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, rt: h, st: newStore()}
	tm := &Team{Roles: map[string]*Role{}, Anchor: Anchor{PaneID: "anchor", WorkspaceID: "ws", TabID: "tab", CWD: "/p"}}
	for _, k := range []string{"O1", "W1", "W2"} {
		tm.Roles[k] = &Role{Pane: NullStr("block:" + k), Engine: "codex/gpt-6-luna:low", Identity: &Ident{PaneID: "block:" + k, Kind: "codex", Session: "s-" + k}}
	}
	if err := a.rexResume(tm, []string{"W2"}); err != nil {
		t.Fatal(err)
	}
	if h.touched["block:W2"]+h.ran["block:W2"] != 0 || h.ran["block:O1"] != 1 || h.ran["block:W1"] != 1 {
		t.Fatalf("touched=%v ran=%v", h.touched, h.ran)
	}
}
