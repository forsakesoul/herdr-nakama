package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/forsakesoul/nakama/internal/runtime"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 各角色上下文用量：只读该角色已冻结 session 对应的原生记录，不按"最新文件"猜。
// 压缩边界之后尚无新 usage 时报 unknown，避免沿用压缩前的高读数再次触发整理。

// 角色触发整理的比例（占窗口）缺省值，可用 default_profile.compact_pct 覆盖。Worker 由引擎原生自动压缩执行，
// Owner/Advisor 经 long-task。Owner 原为 20%，#44 实测 Claude Owner 很少在 20% 触发、多由 50% 兜底压缩，改为 35%。
// worker_codex：Codex 压缩后基线约占窗口 15%（Claude 约 2%），40% 下 Codex Worker 每 5–8 分钟压缩一次（#44），单独取 60%。
// fallback 是 Owner/Advisor 的原生自动压缩兜底：long-task 依赖模型在安全停点自查读数，漏查时（如长时间与用户直接对话）
// 由引擎在该比例自行压缩，避免一路涨到窗口上限。
// advisor_codex：#44 实测 gpt-6.3-astra（窗口 258k）的 Advisor 在 30% 下压缩间隔中位 16 分钟，单独取 45%；Claude Advisor 不变。
var defaultCompactPct = map[string]int{"worker": 40, "worker_codex": 60, "owner": 35, "advisor": 30, "advisor_codex": 45, "fallback": 50}

// 取配置中的比例：每次读取，改配置立即作用于 status 的 OVER 判定，不必重新建组；Worker 的原生阈值在启动时注入。
// 配置不可读或不合法时回落缺省值（up 会先校验并拒绝不合法的配置）。
// engineRaw 为角色的完整引擎串，用于匹配 compact_pct_by_engine；空串只按 compact_pct。
func compactThreshold(kind, engineRaw string) int {
	if cfg, err := loadConfig(); err == nil {
		if m, err := cfg.compactPctFor(engineRaw); err == nil {
			return m[kind]
		}
	}
	return defaultCompactPct[kind]
}

// 角色在 compact_pct 中对应的键：Codex 的 Worker 与 Advisor 各取自己的键，其余沿用角色名。
func thresholdKey(kind, engineRaw string) string {
	g, _ := parseEngine(engineRaw)
	switch {
	case kind == "worker" && g.launcher == "codex":
		return "worker_codex"
	case kind == "advisor" && g.launcher == "codex":
		return "advisor_codex"
	}
	return kind
}

// status 判定 OVER 用的比例：Worker 由引擎按启动时注入的比例压缩，改配置不影响已在运行的实例，故优先取实际注入值。
func roleThreshold(r *Role, kind string) int {
	if kind == "worker" && r.NativeCompactPct > 0 {
		return r.NativeCompactPct
	}
	pct := compactThreshold(thresholdKey(kind, r.Engine), r.Engine)
	// 兜底在启动时注入，运行中改配置不会改变实例的兜底；OVER 阈值须低于它，否则引擎会先于 long-task 自行压缩。
	if r.NativeCompactPct > 0 && pct >= r.NativeCompactPct {
		return r.NativeCompactPct - 1
	}
	return pct
}

type ctxReading struct {
	used, window      int // used<0 表示没有可用读数
	model, why        string
	nativeCompactions int       // Codex boundaries visible in the bounded tail of the current turn.
	mtime             time.Time // 冻结原生记录的修改时间；零值表示没读到记录，不显示 idle。
}

// 各引擎提示缓存 TTL（分钟）；超过它再继续，下一轮要整段重新计费。
// 来源：Claude、Codex 按 #73 本机实测（Codex：60 分钟内基本命中，60–90 分钟混合，90 分钟以上未命中，保守取 60）；
// agy、pi 没有本机样本，暂取 60。
// ponytail: 写死；有人需要按账号调整时再加 idle_ttl_min 配置键。
var cacheTTLMin = map[string]int{"claude": 60, "codex": 60, "agy": 60, "pi": 60}

// idleSuffix 给 status 行追加 idle=<N>m；超过缓存 TTL 且 ctx≥10% 时再加 cold。
// mtime 只是近似（记录可能因其他原因被改写），cold 只表示缓存可能已过期，不触发任何动作。
func (c ctxReading) idleSuffix(kind string, now time.Time) string {
	if c.mtime.IsZero() {
		return ""
	}
	n := int(now.Sub(c.mtime) / time.Minute)
	if n < 0 {
		n = 0
	}
	s := fmt.Sprintf(" idle=%dm", n)
	if ttl, ok := cacheTTLMin[kind]; ok && n > ttl && c.used >= 0 && c.window > 0 && c.used*100/c.window >= 10 {
		s += " cold"
	}
	return s
}

const ctxTailBytes = 2 << 20

// 只收录本机记录中自动压缩前用量接近 98 万（1M 窗口）的型号。同一型号的会话也可能被调小自动压缩窗口，
// 那只会更早压缩；此时百分比偏低，属已知上限。
var ctxWindowByModel = []struct {
	prefix string
	window int
}{
	{"claude-opus-5", 1_000_000}, {"claude-sonnet-5", 1_000_000}, {"claude-haiku-5", 1_000_000},
	// agy 实测 /context 与 statusLine 的 context_window_size（1<<20，40% 为 419.4k）。
	{"gemini-4-", 1_048_576},
	// codex 会话自报的 model_context_window（本机 rollout 统计）。
	{"gpt-6.1-sol", 475_000}, {"gpt-6.2-sol", 475_000}, {"gpt-6-luna", 258_400}, {"gpt-6.2-astra", 258_400}, {"gpt-6.3-astra", 258_400},
}

var (
	engineWindowRe = regexp.MustCompile(`\[([0-9]+)([KkMm])\]$`)
	agyUUIDRe      = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// obs 是 status 刚取得的 pane 观测。观测到的身份与冻结身份不一致（换了会话、终端或名称）时报
// identity_drift，不再展示冻结会话的旧读数。codex/agy 首条 prompt 后才上报 session，冻结值可能仍为空，
// 此时按 fillSession 的单向补全规则采用观测值，不落盘。没有观测（pane 不在）时只能按冻结身份读。
func (a *app) contextUsage(r *Role, obs runtime.Agent) ctxReading {
	if r.Identity == nil {
		return ctxReading{used: -1, why: "no_session"}
	}
	frozen, s := *r.Identity, r.Identity.Session
	if got := identOf(obs); obs.PaneID != "" {
		sameButSession := got.TerminalID == frozen.TerminalID && got.PaneID == frozen.PaneID && got.Kind == frozen.Kind
		switch filled, fill := fillSession(frozen, got); {
		case (a.named() && obs.Name != r.Name) || !sameButSession:
			return ctxReading{used: -1, why: "identity_drift"}
		case s == "" && fill:
			s = filled.Session
		case s != "" && got.Session != "" && got.Session != s:
			return ctxReading{used: -1, why: "identity_drift"}
		}
	}
	if s == "" {
		return ctxReading{used: -1, why: "no_session"}
	}
	if a.isOrca() {
		// Orca 只暴露自己的 session id，读不到 agent 原生 transcript，用量按未知显示。
		return ctxReading{used: -1, why: "orca_unsupported"}
	}
	path, parse, why := sessionTranscript(r.Identity.Kind, s)
	if why != "" {
		return ctxReading{used: -1, why: why}
	}
	tail, err := readTail(path, ctxTailBytes)
	if err != nil {
		return ctxReading{used: -1, why: "unreadable"}
	}
	c := parse(tail)
	if fi, err := os.Stat(path); err == nil {
		c.mtime = fi.ModTime()
	}
	// 窗口优先级：会话自报 → 引擎写法后缀 → 型号表（记录里的实际模型，缺失时用配置模型）。
	if c.window <= 0 {
		model := c.model
		if g, ok := parseEngine(r.Engine); model == "" && ok {
			model = g.model
		}
		c.window = engineWindow(r.Engine, model)
	}
	return c
}

func sessionTranscript(kind, s string) (string, func([]byte) ctxReading, string) {
	home := os.Getenv("HOME")
	envOr := func(k, def string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return def
	}
	var root, pattern string
	var parse func([]byte) ctxReading
	switch kind {
	case "claude":
		root, parse = filepath.Join(envOr("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude")), "projects"), parseClaudeCtx
		pattern = filepath.Join(root, "*", s+".jsonl")
	case "codex":
		root, parse = filepath.Join(envOr("CODEX_HOME", filepath.Join(home, ".codex")), "sessions"), parseCodexCtx
		pattern = filepath.Join(root, "*", "*", "*", "rollout-*-"+s+".jsonl")
	case "pi":
		root, parse = filepath.Join(envOr("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent")), "sessions"), parsePiCtx
		pattern = filepath.Join(root, "*", "*_"+s+".jsonl")
	case "agy":
		if !agyUUIDRe.MatchString(s) {
			return "", nil, "bad_session"
		}
		root, parse = filepath.Join(home, ".gemini", "antigravity-cli", "brain"), parseAgyCtx
		pattern = filepath.Join(root, s, ".system_generated", "logs", "transcript.jsonl")
	default:
		return "", nil, "unsupported_engine"
	}
	var files []string
	switch {
	// Herdr 对 pi 上报的 session 就是会话文件的绝对路径：须恰在 sessions/<目录>/ 下，才直接采用。
	case kind == "pi" && filepath.IsAbs(s):
		if filepath.Clean(s) != s || filepath.Dir(filepath.Dir(s)) != root || !strings.HasSuffix(s, ".jsonl") {
			return "", nil, "bad_session"
		}
		files = []string{s}
	case strings.ContainsAny(s, `/\*?[`):
		return "", nil, "bad_session"
	default:
		files, _ = filepath.Glob(pattern)
	}
	if len(files) != 1 {
		return "", nil, fmt.Sprintf("transcript_%d", len(files))
	}
	return files[0], parse, ""
}

// 引擎写法后缀（如 [1M]）优先，其次 default_profile.model_windows 的最长前缀，再按记录中的实际模型查内置表；都没有则 0（窗口未知）。
func engineWindow(eng, model string) int {
	if g, ok := parseEngine(eng); ok {
		if m := engineWindowRe.FindStringSubmatch(g.model); m != nil {
			n, _ := strconv.Atoi(m[1])
			if strings.EqualFold(m[2], "m") {
				return n * 1_000_000
			}
			return n * 1_000
		}
	}
	if cfg, err := loadConfig(); err == nil {
		if ws, err := cfg.modelWindows(); err == nil {
			best, n := "", 0
			for p, w := range ws {
				if strings.HasPrefix(model, p) && len(p) > len(best) {
					best, n = p, w
				}
			}
			if best != "" {
				return n
			}
		}
	}
	for _, w := range ctxWindowByModel {
		if strings.HasPrefix(model, w.prefix) {
			return w.window
		}
	}
	return 0
}

func readTail(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	off := st.Size() - max
	if off < 0 {
		off = 0
	}
	b, err := io.ReadAll(io.NewSectionReader(f, off, st.Size()-off))
	if err != nil {
		return nil, err
	}
	if off > 0 { // 丢掉被截断的首行
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			b = b[i+1:]
		} else {
			b = nil
		}
	}
	return b, nil
}

// 逐行解码；格式不认识的行跳过。全程没有读数时 why=no_usage。
func scanCtx(b []byte, line func(raw map[string]json.RawMessage, c *ctxReading)) ctxReading {
	c := ctxReading{used: -1, why: "no_usage"}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), ctxTailBytes)
	for sc.Scan() {
		var raw map[string]json.RawMessage
		if json.Unmarshal(sc.Bytes(), &raw) == nil {
			line(raw, &c)
		}
	}
	if c.used >= 0 {
		c.why = ""
	}
	return c
}

func str(raw map[string]json.RawMessage, k string) string {
	var s string
	_ = json.Unmarshal(raw[k], &s)
	return s
}

func compacted(c *ctxReading) { c.used, c.why = -1, "after_compaction" }

func parseClaudeCtx(b []byte) ctxReading {
	return scanCtx(b, func(raw map[string]json.RawMessage, c *ctxReading) {
		switch str(raw, "type") {
		case "system":
			if str(raw, "subtype") == "compact_boundary" {
				compacted(c)
			}
		case "assistant":
			var m struct {
				Model string
				Usage *struct {
					Input  int `json:"input_tokens"`
					Read   int `json:"cache_read_input_tokens"`
					Create int `json:"cache_creation_input_tokens"`
				}
			}
			if json.Unmarshal(raw["message"], &m) != nil || m.Usage == nil || m.Model == "<synthetic>" {
				return
			}
			if n := m.Usage.Input + m.Usage.Read + m.Usage.Create; n > 0 {
				c.used, c.model = n, m.Model
			}
		}
	})
}

func parseCodexCtx(b []byte) ctxReading {
	return scanCtx(b, func(raw map[string]json.RawMessage, c *ctxReading) {
		switch str(raw, "type") {
		case "compacted":
			c.nativeCompactions++
			compacted(c)
		case "turn_context":
			var p struct{ Model string }
			if json.Unmarshal(raw["payload"], &p) == nil && p.Model != "" {
				c.model = p.Model
			}
		case "event_msg":
			var p struct {
				Type string
				Info *struct {
					Last struct {
						Total int `json:"total_tokens"`
					} `json:"last_token_usage"`
					Window int `json:"model_context_window"`
				}
			}
			// 用量取该轮 total_tokens（含输出，下一轮会进入上下文）。压缩后 codex 先记一条全零的 token_count：
			// 那不是 0%，仍按压缩后无读数处理。
			if json.Unmarshal(raw["payload"], &p) != nil {
				return
			}
			switch p.Type {
			case "task_started", "task_complete", "turn_aborted":
				c.nativeCompactions = 0
			}
			if p.Type != "token_count" || p.Info == nil || p.Info.Last.Total <= 0 {
				return
			}
			c.used, c.window = p.Info.Last.Total, p.Info.Window
		}
	})
}

func parsePiCtx(b []byte) ctxReading {
	return scanCtx(b, func(raw map[string]json.RawMessage, c *ctxReading) {
		switch str(raw, "type") {
		case "compaction":
			compacted(c)
		case "message":
			var m struct {
				Role       string
				Model      string
				StopReason string
				Usage      *struct{ TotalTokens, Input, Output, CacheRead, CacheWrite int }
			}
			// 与 pi 原生 calculateContextTokens 一致：totalTokens 优先，否则四项相加；跳过中止、出错与全零回合。
			if json.Unmarshal(raw["message"], &m) != nil || m.Role != "assistant" || m.Usage == nil || m.StopReason == "aborted" || m.StopReason == "error" {
				return
			}
			n := m.Usage.TotalTokens
			if n == 0 {
				n = m.Usage.Input + m.Usage.Output + m.Usage.CacheRead + m.Usage.CacheWrite
			}
			if n > 0 {
				c.used, c.model = n, m.Model
			}
		}
	})
}

func parseAgyCtx(b []byte) ctxReading {
	seen := map[string]bool{}
	return scanCtx(b, func(raw map[string]json.RawMessage, c *ctxReading) {
		status := str(raw, "status")
		if status == "ERROR" || status == "CANCELED" || status == "CANCELLED" {
			return
		}
		switch str(raw, "type") {
		case "USER_INPUT":
			// /compact 会记作一条 USER_INPUT，不算新一轮业务输入；其余用户输入清零本轮压缩计数。
			if agyUserText(str(raw, "content")) != "/compact" {
				c.nativeCompactions = 0
			}
		case "CHECKPOINT":
			// 压缩会重写 transcript：用 (step_index, created_at) 去重，且忽略 CHECKPOINT 自身携带的压缩前 token。
			var step int
			_ = json.Unmarshal(raw["step_index"], &step)
			key := strconv.Itoa(step) + "|" + str(raw, "created_at")
			if !seen[key] {
				seen[key] = true
				c.nativeCompactions++
			}
			compacted(c)
		case "PLANNER_RESPONSE":
			var r struct {
				Model string `json:"model"`
				In    int    `json:"input_tokens"`
				Cache int    `json:"cache_read_tokens"`
				Out   int    `json:"output_tokens"`
			}
			if json.Unmarshal(raw["model"], &r.Model) != nil && raw["model"] != nil {
				return
			}
			_ = json.Unmarshal(raw["input_tokens"], &r.In)
			_ = json.Unmarshal(raw["cache_read_tokens"], &r.Cache)
			_ = json.Unmarshal(raw["output_tokens"], &r.Out)
			if n := r.In + r.Cache + r.Out; n > 0 {
				c.used, c.model = n, r.Model
			}
		}
	})
}

func agyUserText(s string) string {
	if _, after, ok := strings.Cut(s, "<USER_REQUEST>"); ok {
		if body, _, ok := strings.Cut(after, "</USER_REQUEST>"); ok {
			return strings.TrimSpace(body)
		}
	}
	return strings.TrimSpace(s)
}

// status 行尾的读数段：ctx=412k/1M(41%)，超过本角色比例时追加 OVER；窗口未知只给用量。
func (c ctxReading) String(kind string) string {
	return c.format(c.over(kind))
}

// format 用调用方已判定的 over 拼读数段：同一次 status 的 stdout 与 stderr 共用一次阈值判定。
func (c ctxReading) format(over bool) string {
	if c.used < 0 {
		return "ctx=unknown(" + c.why + ")"
	}
	if c.window <= 0 {
		return "ctx=" + kTokens(c.used) + "/?"
	}
	s := fmt.Sprintf("ctx=%s/%s(%d%%)", kTokens(c.used), kTokens(c.window), c.used*100/c.window)
	if over {
		s += " OVER"
	}
	return s
}

func (c ctxReading) over(kind string) bool {
	return c.overAt(compactThreshold(kind, ""))
}

func (c ctxReading) overAt(p int) bool {
	return c.used >= 0 && c.window > 0 && p > 0 && c.used*100/c.window >= p
}

func kTokens(n int) string {
	if n >= 1_000_000 && n%1_000_000 == 0 {
		return strconv.Itoa(n/1_000_000) + "M"
	}
	return strconv.Itoa((n+500)/1000) + "k"
}
