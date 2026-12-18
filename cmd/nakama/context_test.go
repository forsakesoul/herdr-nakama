package main

import (
	"fmt"
	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 样本行取自本机真实记录的字段结构（内容已删减）。
const (
	claudeUsage    = `{"type":"assistant","message":{"model":"claude-haiku-5-5","usage":{"input_tokens":4,"cache_read_input_tokens":400000,"cache_creation_input_tokens":12000}}}`
	claudeSynth    = `{"type":"assistant","message":{"model":"<synthetic>","usage":{"input_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`
	claudeBoundary = `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"auto","preTokens":967000}}`
	codexUsage     = `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":130000,"output_tokens":6000,"total_tokens":136000},"model_context_window":258400}}}`
	codexZero      = `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":0,"total_tokens":0},"model_context_window":258400}}}`
	codexCompacted = `{"type":"compacted","payload":{}}`
	piUsage        = `{"type":"message","message":{"role":"assistant","model":"deepseek-v4.1-flash","usage":{"input":12114,"cacheRead":200000,"cacheWrite":0}}}`
	piAborted      = `{"type":"message","message":{"role":"assistant","model":"deepseek-v4.1-flash","usage":{"input":0,"cacheRead":0,"cacheWrite":0}}}`
	piCompaction   = `{"type":"compaction","summary":"..."}`
	agyUsage       = `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-hydrogen-low","input_tokens":2710,"cache_read_tokens":161727,"output_tokens":1617,"created_at":"2026-12-05T15:57:21Z"}`
	agyErr         = `{"step_index":2,"type":"PLANNER_RESPONSE","status":"ERROR","model":"gemini-4-hydrogen-low","input_tokens":999999,"cache_read_tokens":0,"output_tokens":0,"created_at":"2026-12-05T15:57:25Z"}`
	agyCanceled    = `{"step_index":3,"type":"PLANNER_RESPONSE","status":"CANCELED","model":"gemini-4-hydrogen-low","input_tokens":888888,"cache_read_tokens":0,"output_tokens":0,"created_at":"2026-12-05T15:57:26Z"}`
	agyCheckpoint  = `{"step_index":4,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","input_tokens":18030,"cache_read_tokens":507983,"output_tokens":5273,"created_at":"2026-12-05T15:58:03Z"}`
	agyPostCompact = `{"step_index":5,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-hydrogen-low","input_tokens":14512,"cache_read_tokens":0,"output_tokens":124,"created_at":"2026-12-05T15:58:29Z"}`
)

func lines(ls ...string) []byte { return []byte(strings.Join(ls, "\n") + "\n") }

func TestParseContextReadings(t *testing.T) {
	for _, c := range []struct {
		name   string
		parse  func([]byte) ctxReading
		in     []byte
		used   int
		window int
		why    string
	}{
		{"claude 取最后 usage，跳过 synthetic", parseClaudeCtx, lines(claudeUsage, claudeSynth), 412004, 0, ""},
		{"claude 压缩边界后无读数", parseClaudeCtx, lines(claudeUsage, claudeBoundary), -1, 0, "after_compaction"},
		{"claude 边界后的新 usage 生效", parseClaudeCtx, lines(claudeBoundary, claudeUsage), 412004, 0, ""},
		{"codex 带自报窗口", parseCodexCtx, lines(codexUsage), 136000, 258400, ""},
		{"codex 压缩后的零读数不算 0%", parseCodexCtx, lines(codexUsage, codexCompacted, codexZero), -1, 0, "after_compaction"},
		{"pi 跳过中止回合的全零 usage", parsePiCtx, lines(piUsage, piAborted), 212114, 0, ""},
		{"pi 压缩后无读数", parsePiCtx, lines(piUsage, piCompaction), -1, 0, "after_compaction"},
		{"agy 正常读数含 output_tokens 且跳过 ERROR/CANCELED", parseAgyCtx, lines(agyUsage, agyErr, agyCanceled), 166054, 0, ""},
		{"agy CHECKPOINT 忽略自身压缩前 token 并报 after_compaction", parseAgyCtx, lines(agyUsage, agyCheckpoint), -1, 0, "after_compaction"},
		{"agy CHECKPOINT 后的新 PLANNER_RESPONSE 生效", parseAgyCtx, lines(agyUsage, agyCheckpoint, agyPostCompact), 14636, 0, ""},
		{"不认识的行与空记录", parseClaudeCtx, lines("not json", `{"type":"user"}`), -1, 0, "no_usage"},
	} {
		got := c.parse(c.in)
		eq(t, got.used, c.used, c.name+"：used")
		eq(t, got.why, c.why, c.name+"：why")
		if c.window != 0 {
			eq(t, got.window, c.window, c.name+"：window")
		}
	}
}

func TestReadTailDropsPartialLine(t *testing.T) {
	f := filepath.Join(t.TempDir(), "x.jsonl")
	os.WriteFile(f, lines(strings.Repeat("a", 50), claudeUsage), 0o644)
	b, err := readTail(f, int64(len(claudeUsage)+10))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, string(b), claudeUsage+"\n", "截断处的残行被丢弃")
	eq(t, parseClaudeCtx(b).used, 412004, "尾部读数")
}

func TestEngineWindowAndString(t *testing.T) {
	eq(t, engineWindow("ccenv/deepseek-v4.1-flash[1M]", ""), 1_000_000, "引擎后缀 M")
	eq(t, engineWindow("cc/foo[200k]", "claude-opus-5-5"), 200_000, "后缀优先于查表")
	eq(t, engineWindow("cc/haiku", "claude-haiku-5-5"), 1_000_000, "按实际模型查表")
	eq(t, engineWindow("agy/gemini-4-hydrogen-low", "gemini-4-hydrogen-low"), 1_048_576, "agy gemini-4 窗口 1<<20")
	eq(t, engineWindow("agy/claude-opus-5-5-medium", "claude-opus-5-5-medium"), 1_000_000, "agy claude 型号沿用 1M")
	eq(t, engineWindow("cc", "claude-fable-5-2"), 0, "未实测的型号窗口未知")
	eq(t, engineWindow("codex/gpt-6.3-astra:medium", "gpt-6.3-astra"), 258_400, "gpt-6.3-astra 窗口 258400（rollout 55 条全为 258400）")

	eq(t, ctxReading{used: 400_000, window: 1_000_000}.String("worker"), "ctx=400k/1M(40%) OVER", "Worker 到 40% 标 OVER")
	eq(t, ctxReading{used: 340_000, window: 1_000_000}.String("owner"), "ctx=340k/1M(34%)", "Owner 未到缺省 35%")
	eq(t, ctxReading{used: 350_000, window: 1_000_000}.String("owner"), "ctx=350k/1M(35%) OVER", "Owner 到 35%")
	eq(t, ctxReading{used: 120_000, window: 258_400}.String(thresholdKey("worker", "codex/gpt-6-luna:max")), "ctx=120k/258k(46%)", "Codex Worker 按 worker_codex 60%")
	eq(t, ctxReading{used: 120_000, window: 258_400}.String(thresholdKey("worker", "cc/haiku")), "ctx=120k/258k(46%) OVER", "其他 Worker 仍按 40%")
	eq(t, thresholdKey("advisor", "codex/gpt-6.2-sol:high"), "advisor_codex", "Codex Advisor 按 advisor_codex")
	eq(t, thresholdKey("advisor", "cc/haiku"), "advisor", "其他 Advisor 仍按 advisor")
	eq(t, roleThreshold(&Role{Engine: "codex/gpt-6-luna:max", NativeCompactPct: 50}, "advisor"), 45, "Advisor 不看启动注入的兜底值")
	eq(t, roleThreshold(&Role{Engine: "cc", NativeCompactPct: 50}, "advisor"), 30, "Claude Advisor 仍为 30%")
	if ctx := (ctxReading{used: 116_279, window: 258_400}); ctx.overAt(roleThreshold(&Role{Engine: "codex/gpt-6-luna:max"}, "advisor")) {
		t.Fatal("Codex Advisor 未到 45% 不应标 OVER")
	}
	if ctx := (ctxReading{used: 116_280, window: 258_400}); !ctx.overAt(roleThreshold(&Role{Engine: "codex/gpt-6-luna:max"}, "advisor")) {
		t.Fatal("Codex Advisor 正好 45% 应标 OVER")
	}
	eq(t, thresholdKey("worker", "agy/gemini-4-hydrogen-low"), "worker", "agy Worker 沿用 worker 阈值")
	eq(t, roleThreshold(&Role{Engine: "codex/gpt-6-luna:max", NativeCompactPct: 40}, "worker"), 40, "运行中的 Worker 按启动时注入的比例")
	eq(t, roleThreshold(&Role{Engine: "codex/gpt-6-luna:max"}, "worker"), 60, "未记录注入时按当前配置")
	eq(t, roleThreshold(&Role{Engine: "cc", NativeCompactPct: 50}, "owner"), 35, "Owner 按配置阈值，不看兜底注入值")
	eq(t, roleThreshold(&Role{Engine: "codex/gpt-6-luna:max", NativeCompactPct: 40}, "advisor"), 39, "Codex Advisor 注入 40 时 OVER 阈值让出一格")
	eq(t, roleThreshold(&Role{Engine: "codex/gpt-6-luna:max", NativeCompactPct: 45}, "advisor"), 44, "Codex Advisor 注入等于配置 45 时也让出一格")
	eq(t, roleThreshold(&Role{Engine: "cc", NativeCompactPct: 30}, "owner"), 29, "Owner 注入 30、配置 35 时阈值为 29")
	eq(t, roleThreshold(&Role{Engine: "cc", NativeCompactPct: 35}, "owner"), 34, "Owner 注入等于配置 35 时也让出一格")
	eq(t, roleThreshold(&Role{Engine: "cc"}, "advisor"), 30, "未记录注入时 Advisor 按配置")
	eq(t, ctxReading{used: 290_000, window: 1_000_000}.String("advisor"), "ctx=290k/1M(29%)", "Advisor 未到缺省 30%")
	eq(t, ctxReading{used: 300_000, window: 1_000_000}.String("advisor"), "ctx=300k/1M(30%) OVER", "Advisor 到 30%")
	eq(t, ctxReading{used: 136_000, window: 258_400}.String("advisor"), "ctx=136k/258k(52%) OVER", "codex 窗口")
	eq(t, ctxReading{used: 87_000}.String("worker"), "ctx=87k/?", "窗口未知不判断 OVER")
	eq(t, ctxReading{used: -1, why: "no_session"}.String("worker"), "ctx=unknown(no_session)", "无读数")
}

func writeFile(t *testing.T, path string, b []byte) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestContextUsageLocatesFrozenSession(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "PI_CODING_AGENT_DIR"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	a := &app{}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	role := func(kind, sess string) *Role {
		return &Role{Name: "dm_x_execute", Engine: "cc/haiku", Identity: &Ident{TerminalID: "term1", PaneID: "w0:p2", Kind: kind, Session: sess}}
	}

	writeFile(t, filepath.Join(home, ".claude/projects/-proj/s1.jsonl"), lines(claudeUsage))
	writeFile(t, filepath.Join(home, ".claude/projects/-other/s9.jsonl"), lines(claudeUsage))
	eq(t, a.contextUsage(role("claude", "s1"), runtime.Agent{}).String("worker"), "ctx=412k/1M(41%) OVER", "按冻结 session 找到 Claude 记录")
	eq(t, a.contextUsage(role("claude", "s2"), runtime.Agent{}).why, "transcript_0", "没有该 session 的记录时不挑别的文件")
	writeFile(t, filepath.Join(home, ".claude/projects/-dup/s1.jsonl"), lines(claudeUsage))
	eq(t, a.contextUsage(role("claude", "s1"), runtime.Agent{}).why, "transcript_2", "多个同名记录时拒绝猜")
	eq(t, a.contextUsage(role("claude", "../s9"), runtime.Agent{}).why, "bad_session", "session 不能带路径")
	eq(t, a.contextUsage(role("qodercli", "q1"), runtime.Agent{}).why, "unsupported_engine", "无读数能力的引擎")

	// codex 首条 prompt 后才上报 session：冻结值为空时只在其余字段与名称一致时采用观测值。
	writeFile(t, filepath.Join(home, ".codex/sessions/2026/11/29/rollout-2026-11-29T18-48-03-c1.jsonl"), lines(codexUsage))
	cx := role("codex", "")
	obs := runtime.Agent{Name: cx.Name, PaneID: "w0:p2", TerminalID: "term1", Kind: "codex"}
	obs.Session = "c1"
	eq(t, a.contextUsage(cx, obs).String("advisor"), "ctx=136k/258k(52%) OVER", "空 session 按单向补全采用观测")
	obs.TerminalID = "term-other"
	eq(t, a.contextUsage(cx, obs).why, "identity_drift", "terminal 不一致时报身份漂移")
	obs.TerminalID, obs.Name = "term1", "someone_else"
	eq(t, a.contextUsage(cx, obs).why, "identity_drift", "名称不一致时报身份漂移")
	obs.Name, obs.Session = cx.Name, ""
	eq(t, a.contextUsage(cx, obs).why, "no_session", "冻结与观测都还没有 session")

	// 已冻结 session 的角色换了会话：不再展示旧会话的读数。
	cl := role("claude", "s1")
	os.Remove(filepath.Join(home, ".claude/projects/-dup/s1.jsonl"))
	same := runtime.Agent{Name: cl.Name, PaneID: "w0:p2", TerminalID: "term1", Kind: "claude"}
	same.Session = "s1"
	eq(t, a.contextUsage(cl, same).used, 412004, "观测与冻结一致时照常读")
	same.Session = "s-new"
	eq(t, a.contextUsage(cl, same).why, "identity_drift", "换了会话时报身份漂移")

	// Herdr 对 pi 上报会话文件的绝对路径。
	pf := filepath.Join(home, ".pi/agent/sessions/--proj--/2026-11-26T11-57-31-612Z_p1.jsonl")
	writeFile(t, pf, lines(piUsage))
	eq(t, a.contextUsage(role("pi", pf), runtime.Agent{}).used, 212114, "pi 绝对路径")
	outside := filepath.Join(home, "elsewhere/x.jsonl")
	writeFile(t, outside, lines(piUsage))
	eq(t, a.contextUsage(role("pi", outside), runtime.Agent{}).why, "bad_session", "pi 路径须在 sessions 目录下")
	eq(t, a.contextUsage(role("pi", "p1"), runtime.Agent{}).used, 212114, "pi 裸 session id")

	// agy 固定在 ~/.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript.jsonl。
	agyUUID := "5f669d45-4ec9-42ec-bf6d-d11e34583d8d"
	agyRole := func(sess string) *Role {
		return &Role{Name: "dm_x_execute", Engine: "agy/gemini-4-hydrogen-low", Identity: &Ident{TerminalID: "term1", PaneID: "w0:p2", Kind: "agy", Session: sess}}
	}
	writeFile(t, filepath.Join(home, ".gemini/antigravity-cli/brain", agyUUID, ".system_generated/logs/transcript.jsonl"), lines(agyUsage))
	eq(t, a.contextUsage(agyRole(agyUUID), runtime.Agent{}).String("worker"), "ctx=166k/1049k(15%)", "agy 按冻结 UUID 读数")
	eq(t, a.contextUsage(agyRole("00000000-0000-0000-0000-000000000000"), runtime.Agent{}).why, "transcript_0", "agy 无记录时不猜别的文件")
	eq(t, a.contextUsage(agyRole("not-a-uuid"), runtime.Agent{}).why, "bad_session", "agy 只接受 UUID")
	eq(t, a.contextUsage(agyRole("../"+agyUUID), runtime.Agent{}).why, "bad_session", "agy 拒绝路径穿越")
	agyObs := runtime.Agent{Name: "dm_x_execute", PaneID: "w0:p2", TerminalID: "term1", Kind: "agy"}
	agyObs.Session = agyUUID
	eq(t, a.contextUsage(agyRole(""), agyObs).used, 166054, "agy 首条 prompt 后按单向补全读数")
	agyObs.Session = "11111111-1111-1111-1111-111111111111"
	eq(t, a.contextUsage(agyRole(agyUUID), agyObs).why, "identity_drift", "agy 换会话报身份漂移")
}

func TestParseAgyFixturesAndDedup(t *testing.T) {
	full := parseAgyCtx(fixture(t, "agy_transcript.jsonl"))
	eq(t, full.used, 16155, "真实脱敏夹具末条 PLANNER_RESPONSE 含 output")
	eq(t, full.model, "gemini-4-hydrogen-low", "真实模型名")
	eq(t, full.why, "", "有效读数")

	after := parseAgyCtx(fixture(t, "agy_transcript_after_compact.jsonl"))
	eq(t, after.used, -1, "CHECKPOINT 后无新用量")
	eq(t, after.why, "after_compaction", "CHECKPOINT 后报 after_compaction")
	eq(t, after.nativeCompactions, 1, "单次 CHECKPOINT 计 1")

	// 重写重复同一 CHECKPOINT（相同 step_index + created_at）不重复计数；不同 CHECKPOINT 累加；非 /compact 的 USER_INPUT 清零。
	cp2 := `{"step_index":8,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-12-05T15:59:00Z"}`
	compactIn := `{"step_index":2,"type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\n/compact\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\n</ADDITIONAL_METADATA>"}`
	userIn := `{"step_index":9,"type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\n继续下一步\n</USER_REQUEST>"}`
	eq(t, parseAgyCtx(lines(agyUsage, compactIn, agyCheckpoint, agyCheckpoint)).nativeCompactions, 1, "同一 CHECKPOINT 去重")
	eq(t, parseAgyCtx(lines(agyUsage, agyCheckpoint, agyPostCompact, compactIn, cp2)).nativeCompactions, 2, "同轮两次压缩计 2")
	eq(t, parseAgyCtx(lines(agyUsage, agyCheckpoint, cp2, userIn)).nativeCompactions, 0, "新用户轮次清零")
}

func TestStatusShowsContextReading(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	sess := "sess-a1"
	pane := e.str("roles", "A1", "pane")
	e.rowDel("@" + pane)
	e.rowSet(e.str("roles", "A1", "name"), pane, e.str("roles", "A1", "identity", "terminal_id"), "claude", sess)
	e.stateSet(func(m map[string]any) {
		m["roles"].(map[string]any)["A1"].(map[string]any)["identity"].(map[string]any)["session"] = sess
	})
	writeFile(t, filepath.Join(e.root, ".claude/projects/-proj", sess+".jsonl"), lines(claudeUsage))
	st := e.mustRun("status", "--team", id)
	has(t, st, "ctx=412k/1M(41%)", "status 显示 advisor 读数")
	has(t, st, "ctx=unknown(", "其余角色无记录时显示 unknown")
}

// 计入输出 token 才越线：codex 取 total_tokens，pi 与原生算法一致（totalTokens 或含 output 的四项和）。
func TestContextCountsOutputTokens(t *testing.T) {
	cx := parseCodexCtx(lines(`{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":100000,"output_tokens":8000,"total_tokens":108000},"model_context_window":258400}}}`))
	eq(t, cx.String("worker"), "ctx=108k/258k(41%) OVER", "codex 计入输出后越过 40%")

	pi := parsePiCtx(lines(`{"type":"message","message":{"role":"assistant","usage":{"input":395000,"output":10000,"cacheRead":0,"cacheWrite":0}}}`))
	pi.window = 1_000_000
	eq(t, pi.String("worker"), "ctx=405k/1M(40%) OVER", "pi 回退公式含 output")
	tot := parsePiCtx(lines(`{"type":"message","message":{"role":"assistant","usage":{"totalTokens":500000,"input":1,"output":1,"cacheRead":0,"cacheWrite":0}}}`))
	eq(t, tot.used, 500000, "pi 优先用 totalTokens")
	ab := parsePiCtx(lines(piUsage, `{"type":"message","message":{"role":"assistant","stopReason":"aborted","usage":{"totalTokens":900000}}}`))
	eq(t, ab.used, 212114, "pi 跳过中止回合")
}

// 窗口优先级：会话自报 → 引擎写法后缀 → 型号表（记录中的模型，缺失时用配置模型）。
func TestContextWindowPriority(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "PI_CODING_AGENT_DIR"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	a := &app{}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	write := func(sess string, ls ...string) {
		writeFile(t, filepath.Join(home, ".codex/sessions/2026/11/29/rollout-2026-11-29T00-00-00-"+sess+".jsonl"), lines(ls...))
	}
	role := func(eng, sess string) *Role {
		return &Role{Name: "x", Engine: eng, Identity: &Ident{TerminalID: "t", PaneID: "p", Kind: "codex", Session: sess}}
	}
	noWin := `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":110000}}}}`

	write("c1", `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":136000},"model_context_window":475000}}}`)
	eq(t, a.contextUsage(role("codex/gpt-6.1-sol[1M]:high", "c1"), runtime.Agent{}).String("advisor"), "ctx=136k/475k(28%)", "会话自报窗口优先于引擎后缀")

	write("c2", noWin)
	eq(t, a.contextUsage(role("codex/gpt-6-luna:max", "c2"), runtime.Agent{}).String("worker"), "ctx=110k/258k(42%) OVER", "缺自报窗口时用配置模型查表")
	eq(t, a.contextUsage(role("codex/gpt-6-luna[1M]:max", "c2"), runtime.Agent{}).String("worker"), "ctx=110k/1M(11%)", "缺自报窗口时引擎后缀优先于查表")

	write("c3", `{"type":"turn_context","payload":{"model":"gpt-6.2-sol"}}`, noWin)
	eq(t, a.contextUsage(role("codex/gpt-6-luna:max", "c3"), runtime.Agent{}).String("worker"), "ctx=110k/475k(23%)", "记录中的实际模型优先于配置模型")
}

// 调用方自己的 OVER 写到 stderr，grep 过滤 stdout 也看得到；其他角色和未到阈值时不写（#42）。
func TestStatusWarnsOwnOverOnStderr(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--worker", "cc", "--advisor", "cc")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	// A1 与 W1 都是 41%：A1 过 30%、W1 过 40%，两者 stdout 都标 OVER。
	for _, rn := range []string{"A1", "W1"} {
		sess := "sess-" + rn
		p := e.str("roles", rn, "pane")
		e.rowDel("@" + p)
		e.rowSet(e.str("roles", rn, "name"), p, e.str("roles", rn, "identity", "terminal_id"), "claude", sess)
		e.stateSet(func(m map[string]any) {
			m["roles"].(map[string]any)[rn].(map[string]any)["identity"].(map[string]any)["session"] = sess
		})
		writeFile(t, filepath.Join(e.root, ".claude/projects/-proj", sess+".jsonl"), lines(claudeUsage))
	}
	pane := e.str("roles", "A1", "pane")
	status := func(callerPane string) (string, string) {
		t.Setenv("HERDR_PANE_ID", callerPane)
		var out, errb syncBuf
		a := &app{stdout: &out, stderr: &errb, root: e.repoRoot, st: newStore()}
		a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
		defer a.unlockAll()
		if err := a.dispatch([]string{"status", "--team", id}); err != nil {
			t.Fatalf("status: %v %s", err, errb.String())
		}
		return out.String(), errb.String()
	}
	out, warn := status(pane)
	has(t, out, "ctx=412k/1M(41%) OVER", "stdout 仍有本角色行")
	has(t, warn, "WARN: 本角色 A1 已到整理阈值（ctx=412k/1M(41%) OVER", "本角色 OVER 另写 stderr")
	if strings.Contains(out, "WARN:") {
		t.Fatalf("提示不应混入 stdout：%s", out)
	}
	_, warn = status(e.str("roles", "O1", "pane"))
	eq(t, warn, "", "其他角色调用时不提示 A1")
	_, warn = status("")
	eq(t, warn, "", "不在 pane 内调用时不提示")
	out, warn = status(e.str("roles", "W1", "pane"))
	has(t, out, " W1  name=", "stdout 有 W1 行")
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, " W1  name=") && !strings.Contains(l, "ctx=412k/1M(41%) OVER") {
			t.Fatalf("Worker 自己的行应标 OVER：%s", l)
		}
	}
	eq(t, warn, "", "Worker 由引擎原生压缩，不提示")
}

func TestCodexCompactionAndActivityBoundaries(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	path := filepath.Join(root, "sessions/2026/12/02/rollout-test-session.jsonl")
	now := time.Now()
	event := func(kind, sub string) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":%q,"payload":{"type":%q}}`, now.UTC().Format(time.RFC3339Nano), kind, sub)
	}
	compaction := event("compacted", "")
	tool := event("response_item", "function_call_output")
	for _, end := range []string{"task_complete", "turn_aborted", "task_started"} {
		b := lines(compaction, compaction, tool)
		eq(t, parseCodexCtx(b).nativeCompactions, 2, "当前轮的原生压缩")
		b = append(b, lines(event("event_msg", end))...)
		writeFile(t, path, b)
		eq(t, parseCodexCtx(b).nativeCompactions, 0, "跨轮清零")
		eq(t, codexTranscriptVeto("session", now) == "codex_active", end == "task_started", "最近的生命周期事件优先")
		eq(t, codexTranscriptVeto("another-session", now), "", "其他会话隔离")
	}
	writeFile(t, filepath.Join(root, "sessions/2026/12/03/rollout-other-session.jsonl"), nil)
	eq(t, codexTranscriptVeto("session", now), "transcript_unreadable", "重复会话文件不能确认空闲")

}

// #73：status 只读显示闲置时长；cold 只在超过缓存 TTL 且 ctx≥10% 时出现。
func TestIdleSuffix(t *testing.T) {
	now := time.Now()
	c := ctxReading{used: 412_000, window: 1_000_000, mtime: now.Add(-90 * time.Minute)}
	eq(t, c.idleSuffix("claude", now), " idle=90m cold", "超过 60 分钟且 41%")
	eq(t, c.idleSuffix("qoder", now), " idle=90m", "其余引擎不判定 cold")
	c.mtime = now.Add(-30 * time.Minute)
	eq(t, c.idleSuffix("claude", now), " idle=30m", "未超 TTL")
	eq(t, c.idleSuffix("codex", now.Add(31*time.Minute)), " idle=61m cold", "codex 61 分钟标 cold")
	eq(t, c.idleSuffix("codex", now.Add(29*time.Minute)), " idle=59m", "codex 59 分钟不标 cold")
	c = ctxReading{used: 50_000, window: 1_000_000, mtime: now.Add(-90 * time.Minute)}
	eq(t, c.idleSuffix("claude", now), " idle=90m", "ctx<10% 不 cold")
	eq(t, ctxReading{used: -1, why: "transcript_0"}.idleSuffix("claude", now), "", "没读到记录不显示 idle")
}

func TestContextUsageRecordsMtimeAndSkipsUnreadable(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "PI_CODING_AGENT_DIR"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	a := &app{}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	f := filepath.Join(home, ".claude/projects/-proj/s1.jsonl")
	writeFile(t, f, lines(claudeUsage))
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(f, old, old); err != nil {
		t.Fatal(err)
	}
	r := &Role{Name: "x", Engine: "cc/haiku", Identity: &Ident{TerminalID: "t", PaneID: "p", Kind: "claude", Session: "s1"}}
	c := a.contextUsage(r, runtime.Agent{})
	if d := time.Since(c.mtime); d < 119*time.Minute || d > 121*time.Minute {
		t.Fatalf("mtime 应为 2 小时前：%v", c.mtime)
	}
	r.Identity.Kind, r.Identity.Session = "qodercli", "q1"
	if !a.contextUsage(r, runtime.Agent{}).mtime.IsZero() {
		t.Error("读不到原生记录的引擎不应有 mtime")
	}
	r.Identity.Kind, r.Identity.Session = "claude", "s1"
	drift := runtime.Agent{Name: "other", PaneID: "p", TerminalID: "t", Kind: "claude"}
	if c := a.contextUsage(r, drift); c.why != "identity_drift" || !c.mtime.IsZero() {
		t.Errorf("identity_drift 不显示 idle：%+v", c)
	}
}

func TestStatusShowsIdleAndCold(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	sess := "sess-a1"
	pane := e.str("roles", "A1", "pane")
	e.rowDel("@" + pane)
	e.rowSet(e.str("roles", "A1", "name"), pane, e.str("roles", "A1", "identity", "terminal_id"), "claude", sess)
	e.stateSet(func(m map[string]any) {
		m["roles"].(map[string]any)["A1"].(map[string]any)["identity"].(map[string]any)["session"] = sess
	})
	f := filepath.Join(e.root, ".claude/projects/-proj", sess+".jsonl")
	writeFile(t, f, lines(claudeUsage))
	old := time.Now().Add(-90 * time.Minute)
	os.Chtimes(f, old, old)
	st := e.mustRun("status", "--team", id)
	has(t, st, " idle=90m cold", "超过 TTL 且 ctx≥10%")
	// working 时不显示 idle/cold。
	t.Setenv("FAKE_WORKING_SUFFIX", "_advisor")
	wk := e.mustRun("status", "--team", id)
	has(t, wk, "status=working", "advisor 处于 working")
	hasNot(t, wk, "idle=90m", "working 不显示 idle")
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	for _, l := range strings.Split(st, "\n") {
		if strings.Contains(l, "ctx=unknown(") && strings.Contains(l, "idle=") {
			t.Errorf("无记录的角色不显示 idle：%s", l)
		}
	}
}
