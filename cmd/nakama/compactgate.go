package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	hostrt "github.com/forsakesoul/nakama/internal/runtime"
	"io"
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
	"unicode/utf8"
)

// 与 long-task（awesome-skills/long-task/scripts/compact.py）共享的跨进程契约：
//   - 压缩锁：<root>/locks/<D>/ 目录存在即该身份正处于压缩窗口（含失败后保留的现场）。
//   - 输入锁：<root>/input/<D>.lock，双方都用 flock 持有；"开始压缩"与"提交 prompt"在它之内互斥。
//     文件运行中不删除、不替换，进程退出时锁由内核释放，所以没有过期回收。
//   - D = sha256(Python json.dumps({pane_id, terminal_id, session}, sort_keys=True))，按其默认的
//     ", "/": " 分隔与 ensure_ascii 转义逐字节复现。
//   - compact.py contract 输出 {"input_lock": 1, "agents": [...], "hosts": [...]}；旧版不含 agents 字段时视为仅支持
//     claude/codex/pi，不含 hosts 字段时视为仅支持 herdr。Rex 的身份字段由两侧按同一规则算出（见 internal/runtime/rex）。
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

// 压缩锁键：Herdr 用 D0（字节与 compact.py 一致），Orca 用 §4.10 的 JCS 键。键算不出来时调用方按状态不可读 fail-closed。
func lockKeyFor(runtime string, id Ident) (string, error) {
	if runtime == "orca" {
		return orcaLockKey(id)
	}
	return ltDigest(id), nil
}

func (a *app) lockKey(id Ident) (string, error) { return lockKeyFor(a.st.runtime, id) }

// Orca 锁键 = sha256_hex(JCS({"incarnation_id": TerminalID, "runtime": "orca", "terminal_handle": PaneID}))。
// 只为这个固定对象编码：键按 UTF-16 码元序已排好，字符串按 JCS 转义（只转义 " \ 与控制字符，非 ASCII 原样）。
// session 不参与，所以首轮后补全 session 不会换键。
func orcaLockKey(id Ident) (string, error) {
	for _, s := range []string{id.TerminalID, id.PaneID} {
		if s == "" || !utf8.ValidString(s) {
			return "", errors.New("orca lock key needs non-empty valid UTF-8 incarnation id and terminal handle")
		}
	}
	s := `{"incarnation_id":` + jcsString(id.TerminalID) + `,"runtime":"orca","terminal_handle":` + jcsString(id.PaneID) + `}`
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:]), nil
}

func jcsString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// 压缩锁状态：active 表示该身份处于 long-task 压缩窗口；err 非空表示状态不可读（不能当作"没有压缩"）。
func (a *app) compactionState(id Ident) (active bool, since time.Time, err error) {
	key, err := a.lockKey(id)
	if err != nil {
		return false, time.Time{}, err
	}
	st, err := os.Lstat(filepath.Join(ltRoot(), "locks", key))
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
func (a *app) withInputGate(id Ident, fn func()) string {
	key, err := a.lockKey(id)
	if err != nil {
		return "compaction_state_unreadable"
	}
	dir := filepath.Join(ltRoot(), "input")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "input_lock_unavailable"
	}
	f, err := os.OpenFile(filepath.Join(dir, key+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return "input_lock_unavailable"
	}
	defer f.Close()
	if !flockWithin(f, inputLockWait) {
		return "input_busy"
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	switch active, _, err := a.compactionState(id); {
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
	reason := a.withInputGate(id, func() {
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
	hosts      map[string]bool // 支持的宿主；旧脚本不声明即只有 herdr
	unreadable bool            // 目录在但 scripts/compact.py 不是可读文件
	failed     bool            // 脚本可读，但 contract 执行失败、超时或输出不是 JSON
}

// 缺少 agents 字段的旧 contract 视为只支持这三个引擎（GATE-6）；字段在但不是字符串数组（含 null）时不支持任何引擎。
func legacyLongTaskAgents() map[string]bool {
	return map[string]bool{"claude": true, "codex": true, "pi": true}
}

// 管理员安装的 Skill 根（Claude Code 企业托管目录、Codex 系统配置层），按可信处理。测试替换为临时目录。
var adminSkillRoots = map[string]string{
	"claude": func() string {
		if runtime.GOOS == "darwin" {
			return "/Library/Application Support/ClaudeCode/.claude/skills"
		}
		return "/etc/claude-code/.claude/skills"
	}(),
	"codex": "/etc/codex/skills",
}

// 每个根各自的扫描目录数上限：超出即视为覆盖未证实，避免 status 在巨大目录里卡住；
// 分根计数，免得 cwd 子树耗尽额度后把其余根一并带成未证实。
var ltScanLimit = 20000 // 测试可调小

// 各引擎加载 Skill 的根（spec/v1/profiles/herdr.md「Skill 加载路径」），均按引擎规则递归发现：
// trusted 是用户级与管理员目录，只有其中的 contract 会被执行；project 是 cwd 及其祖先（有 Git 根时止于根）下的相对目录；
// extra 是插件等额外来源。
func engineSkillRoots(kind string) (trusted, project, extra []string) {
	home := os.Getenv("HOME")
	agents := filepath.Join(home, ".agents", "skills")
	admin := adminSkillRoots[kind]
	switch kind {
	case "claude":
		cfg := envOr("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
		return []string{filepath.Join(cfg, "skills"), admin}, []string{".claude/skills"}, []string{filepath.Join(cfg, "plugins")}
	case "codex":
		codexHome := envOr("CODEX_HOME", filepath.Join(home, ".codex"))
		return []string{filepath.Join(codexHome, "skills"), agents, admin}, []string{".agents/skills", ".codex/skills"}, []string{filepath.Join(codexHome, "plugins")}
	case "pi":
		return []string{filepath.Join(envOr("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent")), "skills"), agents}, []string{".pi/skills", ".agents/skills"}, nil
	case "agy":
		gem := filepath.Join(home, ".gemini", "config")
		return []string{filepath.Join(gem, "skills"), agents}, []string{".agents/skills", "_agents/skills", ".gemini/skills", ".claude/skills", ".cursor/skills"}, []string{filepath.Join(gem, "plugins")}
	}
	return nil, nil, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// within 判断 p 是否为 root 或其后代。按文件系统对象逐级比较祖先（os.SameFile），不比路径字符串：
// 大小写不敏感的卷上同一目录可有多种拼写。
func within(p, root string) bool {
	rs, err := os.Stat(root)
	if err != nil {
		return false
	}
	for d := p; ; d = filepath.Dir(d) {
		if st, err := os.Stat(d); err == nil && os.SameFile(st, rs) {
			return true
		}
		if filepath.Dir(d) == d {
			return false
		}
	}
}

// tomlQuoted 取一行值开头的单/双引号字符串（其后可跟空白与 # 注释）；含转义、未闭合或后面另有内容时 ok=false。
func tomlQuoted(v string) (string, bool) {
	if v == "" || v[0] != '"' && v[0] != '\'' {
		return "", false
	}
	end := strings.IndexByte(v[1:], v[0])
	if end < 0 {
		return "", false
	}
	val, rest := v[1:1+end], strings.TrimSpace(v[2+end:])
	if strings.Contains(val, `\`) || rest != "" && !strings.HasPrefix(rest, "#") {
		return "", false
	}
	return val, true
}

func sameFile(a, b string) bool {
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}

type ltCandidates struct {
	trusted   []string // 可信安装（真实路径），参与交集
	untrusted []string // 项目或额外来源中的副本，以及真实位置落在项目或额外来源里的可信入口：存在即 disabled，从不执行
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

// isLongTaskDir：目录名为 long-task，或 SKILL.md frontmatter 的 name 为 long-task（Codex 按 YAML 读 name）。
// SKILL.md 读不了，或 name 的写法超出这里能确定的范围（转义、块标量、锚点、未闭合等）时 unknown。
func isLongTaskDir(dir string) (yes, unknown bool) {
	if filepath.Base(dir) == "long-task" {
		return true, false
	}
	p := filepath.Join(dir, "SKILL.md")
	st, err := os.Stat(p)
	if err != nil {
		return false, !errors.Is(err, fs.ErrNotExist)
	}
	if !st.Mode().IsRegular() {
		return false, true // FIFO 等特殊文件：打开即可能阻塞
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, true
	}
	defer f.Close()
	if fst, err := f.Stat(); err != nil || !fst.Mode().IsRegular() {
		return false, true // 初查与打开之间被换成了别的对象
	}
	b := make([]byte, 64<<10)
	m, err := io.ReadFull(f, b)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return false, true
	}
	lines := strings.Split(string(b[:m]), "\n")
	if strings.TrimSpace(strings.TrimPrefix(lines[0], "\ufeff")) != "---" {
		return false, false // 没有 frontmatter 的 SKILL.md 不会被加载为 Skill
	}
	named := false
	for _, ln := range lines[1:] {
		if strings.TrimSpace(ln) == "---" {
			return named, false
		}
		k, v, ok := strings.Cut(ln, ":")
		if !ok || strings.HasPrefix(ln, " ") || strings.HasPrefix(ln, "\t") || strings.Trim(strings.TrimSpace(k), `"'`) != "name" {
			continue
		}
		v = strings.TrimSpace(v)
		if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		if v == "" || strings.ContainsAny(v[:1], "|>&*!{[") || strings.Contains(v, `\`) {
			return false, true
		}
		named = named || strings.Trim(v, `"'`) == "long-task"
	}
	return false, true // frontmatter 在读取范围内未闭合
}

// longTaskCandidates 展开某引擎在 cwd 下的候选集；只查文件系统，不执行任何脚本。
// 先收集全部发现，再按真实位置裁决：只有从可信根发现、且目录与脚本的真实位置都不在项目或额外来源里的，才是可信安装。
// ponytail: 会话中手动 /add-dir 等启动后才加入的来源看不到；Nakama 启动成员时不传这类参数。
func longTaskCandidates(kind, cwd string) ltCandidates {
	var c ltCandidates
	unproven := func(p string) { c.unproven = append(c.unproven, p) }
	// 只有确认不存在才算没有；权限、I/O 等错误让覆盖无法确认。
	present := func(p string) bool {
		_, err := os.Lstat(p)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			unproven(p)
		}
		return err == nil
	}

	// cwd 及其祖先（有 Git 根时止于根）。
	var dirs []string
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

	// 递归发现，跟随目录符号链接（按真实路径防环），跳过 .git 与 node_modules。
	const (
		fromTrusted = iota
		fromOther
	)
	type hit struct {
		path string
		from int
	}
	var hits []hit
	n, over := 0, false
	var walk func(dir string, visited map[string]bool, visit func(string))
	walk = func(dir string, visited map[string]bool, visit func(string)) {
		rp := realPath(dir)
		if over || visited[rp] {
			return
		}
		visited[rp] = true
		if n++; n > ltScanLimit {
			over = true
			unproven(dir)
			return
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				unproven(dir)
			}
			return
		}
		visit(dir)
		for _, e := range ents {
			if e.Name() == ".git" || e.Name() == "node_modules" {
				continue
			}
			p := filepath.Join(dir, e.Name())
			isDir := e.IsDir()
			if e.Type()&fs.ModeSymlink != 0 {
				st, err := os.Stat(p)
				if err != nil {
					if !errors.Is(err, fs.ErrNotExist) {
						unproven(p)
					}
					continue
				}
				isDir = st.IsDir()
			}
			if isDir {
				walk(p, visited, visit)
			}
		}
	}

	trusted, project, extra := engineSkillRoots(kind)
	trustedRoot, trustedPath := map[string]bool{}, map[string]bool{}
	for _, r := range trusted {
		trustedRoot[realPath(r)] = true
		trustedPath[filepath.Clean(r)] = true
	}
	// 受项目或额外来源控制的位置（真实路径）：Git 根、存在的项目级根（真实路径即用户级根的除外）、额外来源根。
	var controlled []string
	if gitRoot != "" {
		controlled = append(controlled, gitRoot)
	}
	var projRoots []string
	// 项目级根与某个可信根是同一目录时：二者本就是同一路径（cwd 为 HOME），或目录实体在项目目录 d、编组 cwd 与 Git 根之外（项目入口指回用户安装），
	// 才算用户安装；用户级根链接进项目里的实体目录时，该目录归项目。
	addProj := func(d, r string) {
		rp := realPath(r)
		ours := within(rp, d) || within(rp, dirs[0]) || gitRoot != "" && within(rp, gitRoot)
		if trustedPath[filepath.Clean(r)] || trustedRoot[rp] && !ours {
			return
		}
		projRoots = append(projRoots, r)
		controlled = append(controlled, realPath(r))
	}
	for _, d := range dirs {
		for _, p := range project {
			if r := filepath.Join(d, p); present(r) {
				addProj(d, r)
			}
		}
	}
	if kind == "claude" && len(dirs) > 0 {
		// 子目录的 .claude/skills 在处理其中文件时按需加载：先找出这些根，再与其他项目级根同样扫描、裁决。
		// 按每个子目录的逻辑入口 <dir>/.claude/skills 认定（入口可链接到任意名字的目录）。
		walk(dirs[0], map[string]bool{}, func(d string) {
			if r := filepath.Join(d, ".claude", "skills"); d != dirs[0] && present(r) {
				addProj(realPath(d), r)
			}
		})
	}
	for _, r := range extra {
		if present(r) {
			controlled = append(controlled, realPath(r))
		}
	}

	if d := os.Getenv("NAKAMA_LONG_TASK_DIR"); d != "" && present(d) {
		hits = append(hits, hit{d, fromTrusted})
	}
	// 同一真实目录只扫一次；归属不看从哪个入口走到，裁决时按真实位置判定。
	visited := map[string]bool{}
	scan := func(r string, from int) {
		if r != "" && present(r) {
			n, over = 0, false
			walk(r, visited, func(d string) {
				switch yes, unknown := isLongTaskDir(d); {
				case unknown:
					unproven(d)
				case yes:
					hits = append(hits, hit{d, from})
				}
			})
		}
	}
	for _, r := range trusted {
		scan(r, fromTrusted)
	}
	for _, r := range projRoots {
		scan(r, fromOther)
	}
	for _, r := range extra {
		scan(r, fromOther)
	}
	// 可把额外目录引入加载范围、格式未公开或 Go 不解析的配置：存在即覆盖未证实。
	var opaque []string
	var pathSel [][2]string // {配置文件, path 值}
	switch kind {
	case "codex":
		// project_root_markers 会改变 Codex 向上查找 .agents/skills 的终点；[[skills.config]] 可停用 long-task。
		// 不解析 TOML：非注释行提到这两者、或含 Unicode 转义（键名可借此改写）即覆盖未证实。
		files := []string{filepath.Join(envOr("CODEX_HOME", filepath.Join(os.Getenv("HOME"), ".codex")), "config.toml"), filepath.Join(filepath.Dir(adminSkillRoots["codex"]), "config.toml")}
		for _, d := range dirs {
			files = append(files, filepath.Join(d, ".codex", "config.toml"))
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					unproven(f)
				}
				continue
			}
			for _, ln := range strings.Split(string(b), "\n") {
				if ln = strings.TrimSpace(ln); !strings.HasPrefix(ln, "#") && (strings.Contains(ln, "project_root_markers") || strings.Contains(ln, "long-task") || strings.Contains(ln, `\u`) || strings.Contains(ln, `\U`)) {
					opaque = append(opaque, f)
					break
				}
				// [[skills.config]] 的 path 选择器可按路径停用某份安装，名称里不必出现 long-task。
				// 内联表（config = [{ path = ... }]）里的 path 不在行首，不解析，直接按不透明处理。
				if !strings.HasPrefix(ln, "#") && strings.Contains(ln, "{") && strings.Contains(ln, "path") {
					opaque = append(opaque, f)
					break
				}
				if k, v, ok := strings.Cut(ln, "="); ok && strings.Trim(strings.TrimSpace(k), `"'`) == "path" {
					if sel, ok := tomlQuoted(strings.TrimSpace(v)); ok {
						pathSel = append(pathSel, [2]string{f, sel})
					} else {
						opaque = append(opaque, f)
					}
				}
			}
		}
	case "agy":
		home := os.Getenv("HOME")
		for _, f := range []string{filepath.Join(home, ".agents", "skills.json"), filepath.Join(home, ".gemini", "config", "skills.json")} {
			if present(f) {
				opaque = append(opaque, f)
			}
		}
		for _, d := range dirs {
			for _, f := range []string{filepath.Join(d, ".agents", "skills.json"), filepath.Join(d, ".agents", "plugins.json")} {
				if present(f) {
					opaque = append(opaque, f)
				}
			}
		}
	}
	c.unproven = append(c.unproven, opaque...)

	// 裁决：先定可信安装，再把其余发现中真实路径不同于任何可信安装的记为副本。
	isControlled := func(p string) bool {
		for _, r := range controlled {
			if within(p, r) {
				return true
			}
		}
		return false
	}
	trustedSet, copySeen := map[string]bool{}, map[string]bool{}
	var rest []hit
	for _, h := range hits {
		rp := realPath(h.path)
		script, _ := filepath.EvalSymlinks(filepath.Join(rp, "scripts", "compact.py"))
		if h.from == fromTrusted && !isControlled(rp) && (script == "" || !isControlled(script)) {
			if !trustedSet[rp] {
				trustedSet[rp] = true
				c.trusted = append(c.trusted, rp)
			}
			continue
		}
		rest = append(rest, h)
	}
	for _, h := range rest {
		if rp := realPath(h.path); !trustedSet[rp] && !copySeen[rp] {
			copySeen[rp] = true
			c.untrusted = append(c.untrusted, h.path)
		}
	}
	// path 选择器按配置层目录解析相对路径（与 Codex 一致），按 SKILL.md 文件或其目录的身份比较。
	for _, ps := range pathSel {
		sel := ps[1]
		if strings.HasPrefix(sel, "~/") {
			sel = filepath.Join(os.Getenv("HOME"), sel[2:])
		} else if !filepath.IsAbs(sel) {
			sel = filepath.Join(filepath.Dir(ps[0]), sel)
		}
		for _, t := range c.trusted {
			if sameFile(sel, filepath.Join(t, "SKILL.md")) || sameFile(filepath.Dir(sel), t) || sameFile(sel, t) {
				unproven(ps[0]) // 可能停用了这份可信安装
			}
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
	timedOut := ctx.Err() != nil
	cancel()
	var c struct {
		InputLock int             `json:"input_lock"`
		Agents    json.RawMessage `json:"agents"` // 显式 null 也会落到这里（非 nil），与字段缺失区分
		Hosts     json.RawMessage `json:"hosts"`  // 同 agents：缺字段为 nil，显式 null 与其他非法形态都不能沿用默认宿主
	}
	// 旧版脚本没有 contract 子命令，argparse 以 2 退出：按旧版处理；超时、其他失败或输出不是 JSON 单独报出。
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 2 && !timedOut {
		return ltContract{}
	}
	if err != nil || json.Unmarshal(out, &c) != nil {
		return ltContract{failed: true}
	}
	cur := ltContract{inputLock: c.InputLock, hosts: map[string]bool{"herdr": true}}
	if c.Hosts != nil {
		cur.hosts = parseHosts(c.Hosts)
	}
	if c.Agents == nil {
		if cur.inputLock >= 1 {
			cur.agents = legacyLongTaskAgents()
		}
		return cur
	}
	// 逐项必须是字符串；null、非数组或混入非字符串元素时整份声明无效（[]string 会把 null 元素静默解成空串）。
	var agents []any
	cur.agents = map[string]bool{}
	if json.Unmarshal(c.Agents, &agents) != nil {
		return cur
	}
	for _, ag := range agents {
		s, ok := ag.(string)
		if !ok {
			return ltContract{inputLock: cur.inputLock, agents: map[string]bool{}, hosts: cur.hosts}
		}
		cur.agents[s] = true
	}
	return cur
}

// parseHosts 只接受纯字符串数组；null、非数组或含非字符串元素时整份声明无效，返回空集（不支持任何宿主）。
func parseHosts(raw json.RawMessage) map[string]bool {
	hosts := map[string]bool{}
	var list []any
	if json.Unmarshal(raw, &list) != nil {
		return hosts
	}
	for _, h := range list {
		s, ok := h.(string)
		if !ok {
			return map[string]bool{}
		}
		hosts[s] = true
	}
	return hosts
}

// Owner/Advisor 经 long-task 自动压缩的判定（GATE-7）：读数、long-task、可靠的空闲状态；候选集无副本、覆盖已证实；
// 所有可信候选都支持输入锁与该引擎（取交集）；只在角色自己的终端里（own：pane 一致且身份 bound）、无双宿主上下文时 enabled。
// 其他终端无法证明该角色的启动环境与候选集，那里的行只作展示。
// host 是编组所在运行时（herdr/rex；Orca 由调用方另行禁用）：long-task 必须声明支持该宿主。
func autoCompactState(r *Role, kind, cwd, host string, own bool) (string, []string) {
	if kind != "owner" && kind != "advisor" {
		return "", nil
	}
	if !own {
		// 他人终端看到的行只作展示：不展开查看者自己的候选集，也不执行任何 contract。
		return " auto_compact=disabled(other_terminal)", nil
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
		case lt.failed:
			return " auto_compact=disabled(long_task_contract_failed)", dirs
		case lt.inputLock < 1:
			return " auto_compact=disabled(long_task_outdated)", dirs
		case !lt.agents[g.kind()]:
			return " auto_compact=disabled(long_task_no_engine)", dirs
		case !lt.hosts[host]:
			return " auto_compact=disabled(long_task_no_host)", dirs
		}
	}
	if os.Getenv("ORCA_TERMINAL_HANDLE") != "" {
		// 已发布的旧脚本不检查 Orca 上下文，可能在双宿主终端里以 Herdr 身份建窗。
		return " auto_compact=disabled(dual_context)", dirs
	}
	return " auto_compact=enabled", dirs
}

func (a *app) compactionMark(r *Role) string {
	if r.Identity == nil {
		return ""
	}
	switch active, since, err := a.compactionState(*r.Identity); {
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
	c := a.contextUsage(r, hostrt.Agent{})
	return c.used >= 0 && c.window > 0 && c.used*100/c.window >= 90
}
