package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// long-task 的 contract：inputLock=0 表示脚本在但不支持 contract 或输入锁（旧版）。
type ltContract struct {
	inputLock  int
	agents     map[string]bool
	unreadable bool // 目录在但 scripts/compact.py 不是可读文件
}

// 缺少 agents 字段的旧 contract 视为只支持这三个引擎（GATE-6）；字段在但不是字符串数组（含 null）时不支持任何引擎。
func legacyLongTaskAgents() map[string]bool {
	return map[string]bool{"claude": true, "codex": true, "pi": true}
}

// Claude Code 企业托管 Skill 目录（managed settings 目录下的 .claude/skills）。
var claudeManagedSkills = func() string {
	if runtime.GOOS == "darwin" {
		return "/Library/Application Support/ClaudeCode/.claude/skills"
	}
	return "/etc/claude-code/.claude/skills"
}()

// 子树扫描的条目上限：超出即视为覆盖未证实，避免 status 在巨大目录里卡住。
const ltScanLimit = 100000

// 各引擎实际加载 Skill 的位置（spec/v1/profiles/herdr.md「Skill 加载路径」）。
// trusted 是用户级与托管安装目录，只有其中的 contract 会被执行；project 是 cwd 及其祖先（有 Git 根时止于根）下的项目级目录。
func engineSkillRoots(kind string) (trusted, project []string) {
	home := os.Getenv("HOME")
	agents := filepath.Join(home, ".agents", "skills")
	switch kind {
	case "claude":
		cfg := envOr("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
		return []string{filepath.Join(cfg, "skills"), filepath.Join(cfg, "skills", "synced"), claudeManagedSkills}, []string{".claude/skills"}
	case "codex":
		skills := filepath.Join(envOr("CODEX_HOME", filepath.Join(home, ".codex")), "skills")
		return []string{skills, filepath.Join(skills, ".system"), agents}, []string{".agents/skills"}
	case "pi":
		return []string{filepath.Join(envOr("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent")), "skills"), agents}, []string{".pi/skills", ".agents/skills"}
	case "agy":
		return []string{filepath.Join(home, ".gemini", "config", "skills"), agents}, []string{".agents/skills", "_agents/skills", ".gemini/skills", ".claude/skills", ".cursor/skills"}
	}
	return nil, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func under(p, root string) bool {
	return root != "" && (p == root || strings.HasPrefix(p, root+string(filepath.Separator)))
}

type ltCandidates struct {
	trusted   []string // 可信安装（真实路径），参与交集
	untrusted []string // 项目、插件或配置声明位置的副本，以及受项目控制的“可信”入口：存在即 disabled，从不执行
	unproven  []string // 无法确认是否含 long-task 的来源：查询失败、扫描超限、Go 不解析的引擎配置
}

// status 展示用：可信安装在前，副本与未证实来源带标记。
func (c ltCandidates) list() []string {
	l := append([]string(nil), c.trusted...)
	for _, p := range c.untrusted {
		l = append(l, p+"(untrusted)")
	}
	for _, p := range c.unproven {
		l = append(l, p+"(unproven)")
	}
	return l
}

// longTaskCandidates 展开某引擎在 cwd 下的候选集；只查文件系统与配置，不执行任何脚本。
// ponytail: 运行期 /add-dir、--plugin-dir 等启动后才出现的来源看不到；Nakama 自己启动成员时不传这些参数。
func longTaskCandidates(kind, cwd string) ltCandidates {
	var c ltCandidates
	home := os.Getenv("HOME")
	unproven := func(p string) { c.unproven = append(c.unproven, p) }
	// 只有确认不存在才算没有；权限、I/O 等错误让覆盖无法确认。
	present := func(p string) bool {
		_, err := os.Lstat(p)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			unproven(p)
		}
		return err == nil
	}
	seenCopy := map[string]bool{}
	copyAt := func(p string) {
		if rp := realPath(p); !seenCopy[rp] {
			seenCopy[rp] = true
			c.untrusted = append(c.untrusted, p)
		}
	}

	roots, project := engineSkillRoots(kind)
	trustedRoot := map[string]bool{}
	for _, r := range roots {
		trustedRoot[realPath(r)] = true
	}
	// cwd 及其祖先（有 Git 根时止于根），以及其中存在的项目级 Skill 目录（真实路径即用户级目录的除外）。
	var dirs, projRoots []string
	gitRoot := ""
	if cwd != "" {
		for d := realPath(cwd); ; d = filepath.Dir(d) {
			dirs = append(dirs, d)
			if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
				gitRoot = d
				break
			}
			if filepath.Dir(d) == d {
				break
			}
		}
	}
	for _, d := range dirs {
		for _, p := range project {
			if r := filepath.Join(d, p); present(r) && !trustedRoot[realPath(r)] {
				projRoots = append(projRoots, realPath(r))
			}
		}
	}
	inProject := func(p string) bool {
		if under(p, gitRoot) {
			return true
		}
		for _, r := range projRoots {
			if under(p, r) {
				return true
			}
		}
		return false
	}

	// 可信入口：目录或脚本的真实位置落在项目内时，实际执行的是项目控制的文件，按副本处理。
	seenTrusted := map[string]bool{}
	trust := func(lt string) {
		st, err := os.Stat(lt)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				unproven(lt)
			}
			return
		}
		if !st.IsDir() {
			return
		}
		rp := realPath(lt)
		script, _ := filepath.EvalSymlinks(filepath.Join(rp, "scripts", "compact.py"))
		switch {
		case inProject(rp) || script != "" && inProject(script):
			copyAt(lt)
		case !seenTrusted[rp]:
			seenTrusted[rp] = true
			c.trusted = append(c.trusted, rp)
		}
	}
	if d := os.Getenv("NAKAMA_LONG_TASK_DIR"); d != "" {
		trust(d)
	}
	for _, r := range roots {
		trust(filepath.Join(r, "long-task"))
	}

	// 项目级副本：真实路径等于某份可信安装的（项目目录链接到同一安装）不算副本。
	for _, d := range dirs {
		for _, p := range project {
			if lt := filepath.Join(d, p, "long-task"); present(lt) && !seenTrusted[realPath(lt)] {
				copyAt(lt)
			}
		}
	}

	// scan 在子树中找父目录以 parent 结尾的 long-task（不跟随目录符号链接）。
	scan := func(root, parent string) {
		if root == "" || !present(root) {
			return
		}
		n := 0
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				unproven(p)
				return nil
			case n >= ltScanLimit:
				unproven(root)
				return fs.SkipAll
			}
			n++
			skip := d.IsDir() && p != root && (d.Name() == ".git" || d.Name() == "node_modules")
			if d.Name() == "long-task" && strings.HasSuffix(filepath.Dir(p), string(filepath.Separator)+parent) {
				if !seenTrusted[realPath(p)] {
					copyAt(p)
				}
				skip = d.IsDir()
			}
			if skip {
				return fs.SkipDir
			}
			return nil
		})
	}
	switch kind {
	case "claude":
		scan(filepath.Join(envOr("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude")), "plugins"), "skills")
		if len(dirs) > 0 {
			scan(dirs[0], ".claude/skills") // 子目录的 .claude/skills 在处理其中文件时按需加载
		}
	case "codex":
		codexHome := envOr("CODEX_HOME", filepath.Join(home, ".codex"))
		scan(filepath.Join(codexHome, "plugins"), "skills")
		files := []string{filepath.Join(codexHome, "config.toml")}
		for _, d := range dirs {
			files = append(files, filepath.Join(d, ".codex", "config.toml"))
		}
		for _, f := range files {
			codexSkillConfig(f, func(dir string) {
				if !seenTrusted[realPath(dir)] {
					copyAt(dir)
				}
			}, present, unproven)
		}
	case "agy":
		scan(filepath.Join(home, ".gemini", "config", "plugins"), "skills")
		// skills.json / plugins.json 可把共享目录引入加载范围，格式未公开，存在即覆盖未证实。
		opaque := []string{filepath.Join(home, ".agents", "skills.json"), filepath.Join(home, ".gemini", "config", "skills.json")}
		for _, d := range dirs {
			opaque = append(opaque, filepath.Join(d, ".agents", "skills.json"), filepath.Join(d, ".agents", "plugins.json"))
		}
		for _, f := range opaque {
			if present(f) {
				unproven(f)
			}
		}
	}
	return c
}

// Codex config.toml 中的 Skill 配置：[[skills.config]] 的 path 指向 long-task 时交给 found；
// 其他 skills 表或键 Go 不解析，视为覆盖未证实。
func codexSkillConfig(file string, found func(dir string), present func(string) bool, unproven func(string)) {
	if !present(file) {
		return
	}
	b, err := os.ReadFile(file)
	if err != nil {
		unproven(file)
		return
	}
	table := ""
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "[") {
			table = strings.Trim(ln, "[] \t")
			if table == "skills" || strings.HasPrefix(table, "skills.") && table != "skills.config" {
				unproven(file)
				return
			}
			continue
		}
		k, v, ok := strings.Cut(ln, "=")
		k = strings.TrimSpace(k)
		switch {
		case !ok || strings.HasPrefix(ln, "#"):
		case table == "" && (k == "skills" || strings.HasPrefix(k, "skills.")):
			unproven(file)
			return
		case table == "skills.config" && k == "path":
			if dir := filepath.Dir(strings.Trim(strings.TrimSpace(v), `"'`)); filepath.Base(dir) == "long-task" {
				found(dir)
			}
		}
	}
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
		InputLock int             `json:"input_lock"`
		Agents    json.RawMessage `json:"agents"` // 显式 null 也会落到这里（非 nil），与字段缺失区分
	}
	if err != nil || json.Unmarshal(out, &c) != nil {
		return ltContract{}
	}
	cur := ltContract{inputLock: c.InputLock}
	var agents []string
	switch {
	case c.Agents == nil:
		if cur.inputLock >= 1 {
			cur.agents = legacyLongTaskAgents()
		}
	case json.Unmarshal(c.Agents, &agents) == nil:
		cur.agents = make(map[string]bool, len(agents))
		for _, ag := range agents {
			cur.agents[ag] = true
		}
	}
	return cur
}

// Owner/Advisor 经 long-task 自动压缩的判定（GATE-7）：读数、long-task、可靠的空闲状态；候选集无副本、覆盖已证实；
// 所有可信候选都支持输入锁与该引擎（取交集）；只在角色自己的终端里（own：pane 一致且身份 bound）、无双宿主上下文时 enabled。
// 其他终端无法证明该角色的启动环境与候选集，那里的行只作展示。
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
	dirs := cand.list()
	switch {
	case len(cand.untrusted) > 0:
		return " auto_compact=disabled(long_task_untrusted_copy)", dirs
	case len(cand.unproven) > 0:
		return " auto_compact=disabled(long_task_coverage_unproven)", dirs
	case len(cand.trusted) == 0:
		return " auto_compact=disabled(long_task_missing)", dirs
	}
	for _, d := range cand.trusted {
		lt := longTaskContract(d)
		switch {
		case lt.unreadable:
			return " auto_compact=disabled(long_task_unreadable)", dirs
		case lt.inputLock < 1:
			return " auto_compact=disabled(long_task_outdated)", dirs
		case !lt.agents[g.kind()]:
			return " auto_compact=disabled(long_task_no_engine)", dirs
		}
	}
	switch {
	case !own:
		return " auto_compact=disabled(other_terminal)", dirs
	case os.Getenv("ORCA_TERMINAL_HANDLE") != "":
		// 已发布的旧脚本不检查 Orca 上下文，可能在双宿主终端里以 Herdr 身份建窗。
		return " auto_compact=disabled(dual_context)", dirs
	}
	return " auto_compact=enabled", dirs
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
