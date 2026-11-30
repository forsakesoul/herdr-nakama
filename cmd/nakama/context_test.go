package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 样本行取自本机真实记录的字段结构（内容已删减）。
const (
	claudeUsage    = `{"type":"assistant","message":{"model":"claude-haiku-5-5","usage":{"input_tokens":4,"cache_read_input_tokens":400000,"cache_creation_input_tokens":12000}}}`
	claudeSynth    = `{"type":"assistant","message":{"model":"<synthetic>","usage":{"input_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`
	claudeBoundary = `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"auto","preTokens":967000}}`
	codexUsage     = `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":136000},"model_context_window":258400}}}`
	codexZero      = `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":0},"model_context_window":258400}}}`
	codexCompacted = `{"type":"compacted","payload":{}}`
	piUsage        = `{"type":"message","message":{"role":"assistant","model":"deepseek-v4.1-flash","usage":{"input":12114,"cacheRead":200000,"cacheWrite":0}}}`
	piAborted      = `{"type":"message","message":{"role":"assistant","model":"deepseek-v4.1-flash","usage":{"input":0,"cacheRead":0,"cacheWrite":0}}}`
	piCompaction   = `{"type":"compaction","summary":"..."}`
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
	eq(t, engineWindow("cc", "claude-fable-5-2"), 0, "未实测的型号窗口未知")

	eq(t, ctxReading{used: 400_000, window: 1_000_000}.String("worker"), "ctx=400k/1M(40%) OVER", "Worker 到 40% 标 OVER")
	eq(t, ctxReading{used: 400_000, window: 1_000_000}.String("owner"), "ctx=400k/1M(40%)", "Owner 未到 50%")
	eq(t, ctxReading{used: 500_000, window: 1_000_000}.String("advisor"), "ctx=500k/1M(50%) OVER", "Advisor 到 50%")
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
	role := func(kind, sess string) *Role {
		return &Role{Name: "dm_x_execute", Engine: "cc/haiku", Identity: &Ident{TerminalID: "term1", PaneID: "w0:p2", Kind: kind, Session: sess}}
	}

	writeFile(t, filepath.Join(home, ".claude/projects/-proj/s1.jsonl"), lines(claudeUsage))
	writeFile(t, filepath.Join(home, ".claude/projects/-other/s9.jsonl"), lines(claudeUsage))
	eq(t, a.contextUsage(role("claude", "s1"), agentObj{}).String("worker"), "ctx=412k/1M(41%) OVER", "按冻结 session 找到 Claude 记录")
	eq(t, a.contextUsage(role("claude", "s2"), agentObj{}).why, "transcript_0", "没有该 session 的记录时不挑别的文件")
	writeFile(t, filepath.Join(home, ".claude/projects/-dup/s1.jsonl"), lines(claudeUsage))
	eq(t, a.contextUsage(role("claude", "s1"), agentObj{}).why, "transcript_2", "多个同名记录时拒绝猜")
	eq(t, a.contextUsage(role("claude", "../s9"), agentObj{}).why, "bad_session", "session 不能带路径")
	eq(t, a.contextUsage(role("qodercli", "q1"), agentObj{}).why, "unsupported_engine", "无读数能力的引擎")

	// codex 首条 prompt 后才上报 session：冻结值为空时只在其余字段与名称一致时采用观测值。
	writeFile(t, filepath.Join(home, ".codex/sessions/2026/11/29/rollout-2026-11-29T18-48-03-c1.jsonl"), lines(codexUsage))
	cx := role("codex", "")
	obs := agentObj{Name: cx.Name, PaneID: "w0:p2", TerminalID: "term1", Agent: "codex"}
	obs.AgentSession = &struct {
		Value string `json:"value"`
	}{"c1"}
	eq(t, a.contextUsage(cx, obs).String("advisor"), "ctx=136k/258k(52%) OVER", "空 session 按单向补全采用观测")
	obs.TerminalID = "term-other"
	eq(t, a.contextUsage(cx, obs).why, "no_session", "terminal 不一致时不采用观测")
	obs.TerminalID, obs.Name = "term1", "someone_else"
	eq(t, a.contextUsage(cx, obs).why, "no_session", "名称不一致时不采用观测")

	// Herdr 对 pi 上报会话文件的绝对路径。
	pf := filepath.Join(home, ".pi/agent/sessions/--proj--/2026-11-26T11-57-31-612Z_p1.jsonl")
	writeFile(t, pf, lines(piUsage))
	eq(t, a.contextUsage(role("pi", pf), agentObj{}).used, 212114, "pi 绝对路径")
	outside := filepath.Join(home, "elsewhere/x.jsonl")
	writeFile(t, outside, lines(piUsage))
	eq(t, a.contextUsage(role("pi", outside), agentObj{}).why, "bad_session", "pi 路径须在 sessions 目录下")
	eq(t, a.contextUsage(role("pi", "p1"), agentObj{}).used, 212114, "pi 裸 session id")
}

func TestStatusShowsContextReading(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	sess := "sess-a1"
	e.stateSet(func(m map[string]any) {
		m["roles"].(map[string]any)["A1"].(map[string]any)["identity"].(map[string]any)["session"] = sess
	})
	writeFile(t, filepath.Join(e.root, ".claude/projects/-proj", sess+".jsonl"), lines(claudeUsage))
	st := e.mustRun("status", "--team", id)
	has(t, st, "ctx=412k/1M(41%)", "status 显示 advisor 读数")
	has(t, st, "ctx=unknown(", "其余角色无记录时显示 unknown")
}
