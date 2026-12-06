package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
)

// 与 long-task（awesome-skills/long-task/scripts/compact.py）共享的跨进程契约：
//   - 压缩锁：<root>/locks/<D>/ 目录存在即该身份正处于压缩窗口（含失败后保留的现场）。
//   - 输入锁：<root>/input/<D>.lock，双方都用 flock 持有；"开始压缩"与"提交 prompt"在它之内互斥。
//     文件运行中不删除、不替换，进程退出时锁由内核释放，所以没有过期回收。
//   - D = sha256(Python json.dumps({pane_id, terminal_id, session}, sort_keys=True))，按其默认的
//     ", "/": " 分隔与 ensure_ascii 转义逐字节复现。
//   - compact.py contract 输出 {"input_lock": 1, "agents": [...]}；旧版不含 agents 字段时视为仅支持 claude/codex/pi。
// 修改任一项须两仓同步，并更新两侧的固定样例测试。

func ltRoot() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		base = filepath.Join(os.Getenv("HOME"), ".local", "state")
	}
	return filepath.Join(base, "long-task", "compactions")
}

func ltDigest(id Ident) string {
	s := `{"pane_id": ` + pyJSONString(id.PaneID) + `, "session": ` + pyJSONString(id.Session) + `, "terminal_id": ` + pyJSONString(id.TerminalID) + `}`
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Python json.dumps 的字符串编码（ensure_ascii=True）。
func pyJSONString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r < 0x20 || (r >= 0x7f && r <= 0xffff):
			fmt.Fprintf(&b, `\u%04x`, r)
		case r > 0xffff:
			r1, r2 := utf16.EncodeRune(r)
			fmt.Fprintf(&b, `\u%04x\u%04x`, r1, r2)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// 压缩锁状态：active 表示该身份处于 long-task 压缩窗口；err 非空表示状态不可读（不能当作"没有压缩"）。
func compactionState(id Ident) (active bool, since time.Time, err error) {
	st, err := os.Lstat(filepath.Join(ltRoot(), "locks", ltDigest(id)))
	switch {
	case err == nil:
		return true, st.ModTime(), nil
	case errors.Is(err, os.ErrNotExist):
		return false, time.Time{}, nil
	}
	return false, time.Time{}, err
}

// ponytail: 锁目录没有关联到具体请求的超时，按 long-task 默认 300 秒的两倍判定卡住；需要精确时改读 request.json。
const compactionStuckAfter = 10 * time.Minute

var inputLockWait = 10 * time.Second

// 输入门：在该身份的输入锁内重验压缩状态并执行 fn（落盘与提交）。返回非空 reason 表示未执行 fn：
// input_busy（锁被长时间占用）、compacting、compaction_state_unreadable、input_lock_unavailable。
// 等收件人空闲应在门外完成，持锁时间只覆盖重验与提交。
func withInputGate(id Ident, fn func()) string {
	dir := filepath.Join(ltRoot(), "input")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "input_lock_unavailable"
	}
	f, err := os.OpenFile(filepath.Join(dir, ltDigest(id)+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return "input_lock_unavailable"
	}
	defer f.Close()
	if !flockWithin(f, inputLockWait) {
		return "input_busy"
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	switch active, _, err := compactionState(id); {
	case err != nil:
		return "compaction_state_unreadable"
	case active:
		return "compacting"
	}
	fn()
	return ""
}

func (a *app) withComposerGate(id Ident, submit func()) string {
	var veto string
	reason := withInputGate(id, func() {
		veto = a.composerVeto(id)
		if veto == "" {
			submit()
		}
	})
	if reason != "" {
		return reason
	}
	return veto
}

func flockWithin(f *os.File, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return true
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// 请求尝试锁：同一请求号的首次发送、显式重投、自动补投串行化，覆盖从写在途记录到最终结果落盘。
// 放在插件状态目录而不是任务目录（任务目录只放消息与台账）；固定文件 + flock，不删除。
func (a *app) lockAttempt(t *Team, req string, d time.Duration) (release func(), ok bool) {
	task, inst, _ := strings.Cut(req, "/")
	dir := filepath.Join(a.st.dir, "attempts", t.TeamID, task)
	if os.MkdirAll(dir, 0o700) != nil {
		return nil, false
	}
	f, err := os.OpenFile(filepath.Join(dir, inst+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false
	}
	if !flockWithin(f, d) {
		f.Close()
		return nil, false
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, true
}

// long-task 的 contract：inputLock=0 表示脚本在但不支持 contract 或输入锁（旧版）；旧版 contract 不输出 agents 时按仅支持 claude/codex/pi。
type ltContract struct {
	inputLock   int
	agents      map[string]bool
	dualRefusal bool // 声明 dual_context_refusal：脚本自己拒绝 Herdr 与 Orca 上下文并存
	unreadable  bool // 目录在但 scripts/compact.py 不是可读文件
}

func legacyLongTaskAgents() map[string]bool {
	return map[string]bool{"claude": true, "codex": true, "pi": true}
}

// 各引擎实际加载 Skill 的位置（spec/v1/profiles/herdr.md「Skill 加载路径」）。
// trusted 是用户级安装目录，只有其中的 contract 会被执行；project 是 cwd 及其祖先（有 Git 根时止于根）下的项目级目录：
// 那里的 long-task 一律不执行，存在副本即判 disabled（同名模块可改变脚本行为，逐字节相同也不例外）。
// ponytail: 插件、引擎配置声明的额外目录、子目录按需发现不在候选集内，是档案记录的已知边界。
func engineSkillRoots(kind string) (trusted, project []string) {
	home := os.Getenv("HOME")
	env := func(k, def string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return def
	}
	agents := filepath.Join(home, ".agents", "skills")
	switch kind {
	case "claude":
		return []string{filepath.Join(env("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude")), "skills")}, []string{".claude/skills"}
	case "codex":
		return []string{filepath.Join(env("CODEX_HOME", filepath.Join(home, ".codex")), "skills"), agents}, []string{".agents/skills"}
	case "pi":
		return []string{filepath.Join(env("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent")), "skills"), agents}, []string{".pi/skills", ".agents/skills"}
	case "agy":
		return []string{filepath.Join(home, ".gemini", "config", "skills"), agents}, []string{".agents/skills", "_agents/skills", ".gemini/skills", ".claude/skills", ".cursor/skills"}
	}
	return nil, nil
}

type ltCandidates struct {
	trusted   []string // 去重后的可信 long-task 目录（真实路径）
	untrusted []string // 项目级副本
}

// longTaskCandidates 展开某引擎在 cwd 下的候选集；只看目录是否存在，不执行任何脚本。
func longTaskCandidates(kind, cwd string) ltCandidates {
	roots, project := engineSkillRoots(kind)
	var c ltCandidates
	seen := map[string]bool{}
	add := func(dir string) {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			if rp := realPath(dir); !seen[rp] {
				seen[rp] = true
				c.trusted = append(c.trusted, rp)
			}
		}
	}
	if d := os.Getenv("NAKAMA_LONG_TASK_DIR"); d != "" {
		add(d)
	}
	trustedRoot := map[string]bool{}
	for _, r := range roots {
		add(filepath.Join(r, "long-task"))
		trustedRoot[realPath(r)] = true
	}
	if cwd == "" {
		return c
	}
	stop := ""
	for d := realPath(cwd); ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			stop = d
			break
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	for d := realPath(cwd); ; d = filepath.Dir(d) {
		for _, p := range project {
			root := filepath.Join(d, p)
			lt := filepath.Join(root, "long-task")
			if _, err := os.Lstat(lt); err != nil || trustedRoot[realPath(root)] || seen[realPath(lt)] {
				continue // 不存在，或就是用户级目录 / 同一份可信安装（符号链接）
			}
			c.untrusted = append(c.untrusted, lt)
		}
		if d == stop || filepath.Dir(d) == d {
			break
		}
	}
	return c
}

var (
	ltMu    sync.Mutex
	ltCache = map[string]ltContract{}
)

// longTaskContract 执行一份可信安装的 contract，进程内按目录缓存。测试可替换。
var longTaskContract = func(dir string) ltContract {
	ltMu.Lock()
	defer ltMu.Unlock()
	if c, ok := ltCache[dir]; ok {
		return c
	}
	c := probeContract(dir)
	ltCache[dir] = c
	return c
}

func probeContract(dir string) ltContract {
	script := filepath.Join(dir, "scripts", "compact.py")
	if !readableFile(script) {
		return ltContract{unreadable: true}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	out, err := exec.CommandContext(ctx, "python3", "-I", script, "contract").Output()
	cancel()
	var c struct {
		InputLock   int      `json:"input_lock"`
		Agents      []string `json:"agents"`
		DualRefusal int      `json:"dual_context_refusal"`
	}
	if err != nil || json.Unmarshal(out, &c) != nil {
		return ltContract{}
	}
	cur := ltContract{inputLock: c.InputLock, dualRefusal: c.DualRefusal >= 1}
	if c.Agents != nil {
		cur.agents = make(map[string]bool, len(c.Agents))
		for _, ag := range c.Agents {
			cur.agents[ag] = true
		}
	} else if cur.inputLock >= 1 {
		cur.agents = legacyLongTaskAgents()
	}
	return cur
}

// Owner/Advisor 经 long-task 自动压缩的判定（GATE-8）：读数、long-task、可靠的空闲状态；候选集无项目副本；
// 所有可信候选都支持输入锁与该引擎（取交集）；角色自己的终端没有双宿主上下文。
// own 为真表示本次 status 运行在该角色自己的终端里；否则读数只作展示，须全部候选声明 dual_context_refusal 才显示 enabled。
func autoCompactState(r *Role, kind, cwd string, own bool) (string, []string) {
	if kind != "owner" && kind != "advisor" {
		return "", nil
	}
	g, ok := parseEngine(r.Engine)
	c := g.caps()
	switch {
	case !ok || !c.read:
		return " auto_compact=disabled(no_reading)", nil
	case !c.longTask:
		return " auto_compact=disabled(no_long_task)", nil
	case !c.idle:
		return " auto_compact=disabled(idle_unreliable)", nil
	}
	cand := longTaskCandidates(g.kind(), cwd)
	switch {
	case len(cand.untrusted) > 0:
		return " auto_compact=disabled(long_task_untrusted_copy)", cand.untrusted
	case len(cand.trusted) == 0:
		return " auto_compact=disabled(long_task_missing)", nil
	}
	allDual := true
	for _, d := range cand.trusted {
		lt := longTaskContract(d)
		switch {
		case lt.unreadable:
			return " auto_compact=disabled(long_task_unreadable)", cand.trusted
		case lt.inputLock < 1:
			return " auto_compact=disabled(long_task_outdated)", cand.trusted
		case !lt.agents[g.kind()]:
			return " auto_compact=disabled(long_task_no_engine)", cand.trusted
		}
		allDual = allDual && lt.dualRefusal
	}
	switch {
	case own && os.Getenv("ORCA_TERMINAL_HANDLE") != "":
		// 已发布的旧脚本不检查 Orca 上下文，可能在双宿主终端里以 Herdr 身份建窗。
		return " auto_compact=disabled(dual_context)", cand.trusted
	case !own && !allDual:
		return " auto_compact=disabled(other_terminal)", cand.trusted
	}
	return " auto_compact=enabled", cand.trusted
}

func compactionMark(r *Role) string {
	if r.Identity == nil {
		return ""
	}
	switch active, since, err := compactionState(*r.Identity); {
	case err != nil:
		return " compaction=unreadable"
	case active && time.Since(since) > compactionStuckAfter:
		return " compaction-stuck"
	case active:
		return " compacting"
	}
	return ""
}

// context_full：收件人用量 ≥90% 且本实例启动时没有注入原生自动压缩时，不再塞新请求。回报、恢复、取消等控制类消息照常投递，
// 以免卡住恢复本身；读数未知时照常投递。
func (a *app) contextFull(r *Role, m *message) bool {
	for _, k := range []string{"status", "resumes", "cancels", "invalidates", "execution_request"} {
		if m.Fields[k] != "" {
			return false
		}
	}
	if r.NativeCompactPct > 0 {
		return false
	}
	c := a.contextUsage(r, agentObj{})
	return c.used >= 0 && c.window > 0 && c.used*100/c.window >= 90
}
