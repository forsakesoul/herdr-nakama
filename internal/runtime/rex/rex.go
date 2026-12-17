// Package rex 是 runtime.Host 的 Rex 实现：只经 rex CLI，argv 逐参数直传、不经 shell，且从不自动拉起 Rex server。
// 成员地址是 block ID（Rex server 重启后不变）；Rex 没有 agent 名字，label 只作显示。
// 状态取自 block 的 program_status（OSC 7501），session 由各引擎按进程 pid 反查，见 session.go。
package rex

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

// Runtime 无状态。Exec、Getenv、OpenFiles 为空时使用真实 CLI、进程环境与 lsof；测试注入样本。
type Runtime struct {
	Exec      func(stdin []byte, args ...string) (stdout []byte, code int)
	Getenv    func(string) string
	OpenFiles func(pid int) []string
	Poll      time.Duration
}

var _ runtime.Host = Runtime{}

func New() Runtime { return Runtime{} }

// bin 依次取 NAKAMA_REX_BIN、REX_BIN_DIR/rex（Rex 注入到每个终端）、PATH 中的 rex、Rex for Mac 的默认安装位置。
func bin(getenv func(string) string) string {
	if b := getenv("NAKAMA_REX_BIN"); b != "" {
		return b
	}
	if d := getenv("REX_BIN_DIR"); d != "" {
		return filepath.Join(d, "rex")
	}
	if p, err := exec.LookPath("rex"); err == nil {
		return p
	}
	return filepath.Join(getenv("HOME"), "Library", "Application Support", "com.superlogical.rex", "RexServer", "Versions", "Current", "Rex Server.app", "Contents", "MacOS", "rex")
}

func (r Runtime) getenv(k string) string {
	if r.Getenv != nil {
		return r.Getenv(k)
	}
	return os.Getenv(k)
}

func (r Runtime) poll() time.Duration {
	if r.Poll > 0 {
		return r.Poll
	}
	return 250 * time.Millisecond
}

// exitNotFound 是 rex 对“目标不存在”的退出码（block、session 均如此）。
const exitNotFound = 3

func (r Runtime) run(stdin []byte, args ...string) ([]byte, int) {
	args = append([]string{"--autostart=false"}, args...)
	if r.Exec != nil {
		return r.Exec(stdin, args...)
	}
	var so bytes.Buffer
	c := exec.Command(bin(os.Getenv), args...)
	c.Stdout = &so
	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}
	err := c.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return so.Bytes(), 0
	case errors.As(err, &ee):
		return so.Bytes(), ee.ExitCode()
	}
	return nil, -1
}

func (r Runtime) callJSON(v any, args ...string) bool {
	out, code := r.run(nil, args...)
	return code == 0 && json.Unmarshal(out, v) == nil
}

// block 是一个已定位的 block：所在 session 与 label。
type block struct{ Session, ID, Window, Label string }

// locate 在所有 session 中查找 block。gone=true 仅当每个 session 都列举成功且都没有它。
func (r Runtime) locate(id string) (b block, ok, gone bool) {
	if id == "" {
		return block{}, false, false
	}
	var ss struct {
		Sessions []struct {
			ID string `json:"session_id"`
		} `json:"sessions"`
	}
	if !r.callJSON(&ss, "api", "call", "session.list") {
		return block{}, false, false
	}
	complete := true
	for _, s := range ss.Sessions {
		var bl struct {
			Blocks []struct {
				ID     string `json:"block_id"`
				Label  string `json:"label"`
				Window string `json:"window_id"`
			} `json:"blocks"`
		}
		if !r.callJSON(&bl, "api", "call", "-s", s.ID, "session.list_blocks") {
			complete = false
			continue
		}
		for _, x := range bl.Blocks {
			if x.ID == id {
				return block{Session: s.ID, ID: x.ID, Window: x.Window, Label: x.Label}, true, false
			}
		}
	}
	return block{}, false, complete
}

type procInfo struct {
	PID  int    `json:"pid"`
	Name string `json:"name"`
	CWD  string `json:"cwd"`
}

type process struct {
	Child      *procInfo `json:"child"`
	Foreground *procInfo `json:"foreground"`
}

func (r Runtime) process(b block) (process, bool) {
	var p process
	ok := r.callJSON(&p, "block", "call", "-s", b.Session, "-b", b.ID, "process")
	return p, ok && p.Child != nil && p.Child.PID > 0
}

// statusRecord 是 program_status 的一条记录（OSC 7501）。
type statusRecord struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	App       string `json:"app"`
	UpdatedAt string `json:"updated_at"`
	Owner     struct {
		PID int `json:"pid"`
	} `json:"owner"`
}

// programStatus 返回根记录（没有 id 的那条；引擎只报根记录，启动中的对话框例外，如 codex 的 startup/trust）。
func (r Runtime) programStatus(b block) (statusRecord, bool, bool) {
	var v struct {
		Records []statusRecord `json:"records"`
	}
	if !r.callJSON(&v, "block", "call", "-s", b.Session, "-b", b.ID, "program_status") {
		return statusRecord{}, false, false
	}
	var root *statusRecord
	for i := range v.Records {
		if v.Records[i].App == "" {
			continue
		}
		// 子记录处于 blocked 时（启动授权）整体按 blocked 报。
		if v.Records[i].State == "blocked" {
			return v.Records[i], true, true
		}
		if v.Records[i].ID == "" || root == nil {
			root = &v.Records[i]
		}
	}
	if root == nil {
		return statusRecord{}, false, true
	}
	return *root, true, true
}

// appKind 把 Rex 上报的 app 名映射为 Nakama 的 agent 种类；未列出的 app 不是编组成员。
var appKind = map[string]string{"claude-code": "claude", "codex": "codex", "pi": "pi", "antigravity": "agy", "qodercli": "qodercli"}

// agentStatus 把 OSC 7501 状态映射为 Herdr 的状态词。error 是一轮失败后回到输入框，按 idle；未知值按规范视为 idle。
func agentStatus(state string) string {
	switch state {
	case "working", "blocked", "done", "idle":
		return state
	}
	return "idle"
}

func terminalID(p process) string { return "pid:" + strconv.Itoa(p.Child.PID) }

// Agent：block 上有已知引擎上报状态才算有 agent。TerminalID 是 block 内顶层进程（split 出的 shell）的 pid，
// 同一 block 在 Rex 重启后换成新进程，因此重启即表现为 terminal 变化。
func (r Runtime) Agent(target string) (runtime.Agent, bool) {
	b, ok, _ := r.locate(target)
	if !ok {
		return runtime.Agent{}, false
	}
	rec, has, ok := r.programStatus(b)
	kind := appKind[rec.App]
	if !ok || !has || kind == "" {
		return runtime.Agent{}, false
	}
	p, ok := r.process(b)
	if !ok {
		return runtime.Agent{}, false
	}
	return runtime.Agent{
		PaneID: b.ID, TerminalID: terminalID(p), Kind: kind,
		Session: r.session(b, kind, rec.Owner.PID), Status: agentStatus(rec.State),
	}, true
}

func (r Runtime) paneOf(b block) (runtime.Pane, bool) {
	p, ok := r.process(b)
	if !ok {
		return runtime.Pane{}, false
	}
	// Screen 恒读终端底部一屏，与客户端视口滚到哪里无关，所以滚动位置总是 0。
	bottom := 0
	return runtime.Pane{PaneID: b.ID, CWD: r.cwd(b, p), WorkspaceID: b.Session, TabID: b.Window, TerminalID: terminalID(p), ScrollOffset: &bottom}, true
}

// cwd 依次取 shell 经 OSC 7 上报的目录、前台进程的目录、顶层进程的目录（shell block 的顶层是 root 的 login，读不到）。
func (r Runtime) cwd(b block, p process) string {
	var v struct {
		PWD string `json:"pwd"`
	}
	if r.callJSON(&v, "block", "call", "-s", b.Session, "-b", b.ID, "pwd") {
		if u, err := url.Parse(v.PWD); err == nil && u.Scheme == "file" && u.Path != "" {
			return u.Path
		}
	}
	if p.Foreground != nil && p.Foreground.CWD != "" {
		return p.Foreground.CWD
	}
	return p.Child.CWD
}

func (r Runtime) Pane(id string) (runtime.Pane, bool) {
	b, ok, _ := r.locate(id)
	if !ok {
		return runtime.Pane{}, false
	}
	return r.paneOf(b)
}

func (r Runtime) PaneGone(id string) bool {
	_, _, gone := r.locate(id)
	return gone
}

// Caller 返回调用者所在的 block：REX_BLOCK 必须存在，且 rex whoami 读回同一个 block。
func (r Runtime) Caller() (string, error) {
	id := r.getenv("REX_BLOCK")
	if id == "" {
		return "", &Error{"rex_context_missing"}
	}
	var who struct {
		Block string `json:"block_id"`
	}
	if !r.callJSON(&who, "whoami", "--json") {
		return "", &Error{"rex_unreachable"}
	}
	if who.Block != id {
		return "", &Error{"rex_context_mismatch"}
	}
	return id, nil
}

// Error 的 Code 是稳定的英文原因码。
type Error struct{ Code string }

func (e *Error) Error() string { return "rex: " + e.Code }

func (r Runtime) CurrentPane() (runtime.Pane, bool) {
	id, err := r.Caller()
	if err != nil {
		return runtime.Pane{}, false
	}
	return r.Pane(id)
}

// shells 是可以接收一行命令的交互 shell。Rex 的 shell block 顶层是 login，前台才是 shell。
var shells = map[string]bool{"zsh": true, "bash": true, "fish": true, "sh": true, "dash": true, "ksh": true, "tcsh": true, "nu": true}

// Occupancy：block 上没有任何程序上报状态、且前台进程是 shell 才算 idle；其余一律 occupied。
func (r Runtime) Occupancy(pane string) (string, string) {
	b, ok, gone := r.locate(pane)
	switch {
	case gone:
		return "unknown", "block_not_found"
	case !ok:
		return "unknown", "rex_unreachable"
	}
	_, has, ok := r.programStatus(b)
	p, pok := r.process(b)
	switch {
	case !ok || !pok:
		return "unknown", "invalid_response"
	case has:
		return "occupied", ""
	case p.Foreground == nil || !shells[strings.TrimPrefix(p.Foreground.Name, "-")]:
		return "occupied", "foreground_program"
	}
	return "idle", ""
}

// NameOwner 按 label 查找：Rename 把 label 设为角色名，名字只用于显示与查重。
func (r Runtime) NameOwner(name string) (string, string) {
	var ss struct {
		Sessions []struct {
			ID string `json:"session_id"`
		} `json:"sessions"`
	}
	if !r.callJSON(&ss, "api", "call", "session.list") {
		return "", "unknown"
	}
	for _, s := range ss.Sessions {
		var bl struct {
			Blocks []struct {
				ID    string `json:"block_id"`
				Label string `json:"label"`
			} `json:"blocks"`
		}
		if !r.callJSON(&bl, "api", "call", "-s", s.ID, "session.list_blocks") {
			return "", "unknown"
		}
		for _, x := range bl.Blocks {
			if x.Label == name {
				return x.ID, "taken"
			}
		}
	}
	return "", "free"
}

func (r Runtime) Rename(pane, name string) bool {
	b, ok, _ := r.locate(pane)
	if !ok {
		return false
	}
	_, code := r.run(nil, "block", "rename", "-s", b.Session, b.ID, name)
	return code == 0
}

// Rex 的 block label 就是显示名，与 Rename 相同。
func (r Runtime) Label(pane, label string) bool { return r.Rename(pane, label) }

// Split 在 base 旁新开一个 shell block，不抢焦点；方向沿用 Herdr 的 right/down。
func (r Runtime) Split(base, dir, cwd string) (runtime.Pane, bool) {
	b, ok, _ := r.locate(base)
	if !ok {
		return runtime.Pane{}, false
	}
	if dir == "down" {
		dir = "below"
	}
	var v struct {
		Blocks []string `json:"block_ids"`
	}
	args := []string{"split", "-s", b.Session, "-b", b.ID, "--split", dir, "-c", cwd, "--focus=false", "--json"}
	// 成员里的 rex 调用（send、rules --initial）必须连回同一个 server；Rex 并不总是注入 REX_SERVER。
	if r.getenv("REX_SERVER") != "" {
		args = append(args, "--env", "REX_SERVER")
	}
	if !r.callJSON(&v, args...) || len(v.Blocks) != 1 {
		return runtime.Pane{}, false
	}
	nb := block{Session: b.Session, ID: v.Blocks[0], Window: b.Window}
	if p, ok := r.paneOf(nb); ok {
		return p, true
	}
	return runtime.Pane{PaneID: nb.ID, WorkspaceID: b.Session, TabID: b.Window}, true
}

// paste 以粘贴事件输入文本：多行正文不会在中途被当成回车提交。
func (r Runtime) paste(b block, text string) bool {
	req, _ := json.Marshal(map[string]any{"session_id": b.Session, "block_id": b.ID,
		"event": map[string]any{"type": "paste", "payload": map[string]string{"text": text}}})
	_, code := r.run(req, "api", "call", "-s", b.Session, "block.event", "-")
	return code == 0
}

func (r Runtime) key(b block, keys ...string) bool {
	_, code := r.run(nil, append([]string{"send-key", "-s", b.Session, "-b", b.ID}, keys...)...)
	return code == 0
}

// Run 在 block 的 shell 里键入一行命令并回车（此时 block 上还没有 agent）。
func (r Runtime) Run(pane, command string) bool {
	b, ok, _ := r.locate(pane)
	if !ok {
		return false
	}
	_, code := r.run(nil, "send", "-s", b.Session, "-b", b.ID, command)
	return code == 0 && r.key(b, "enter")
}

// Rex 下所有引擎都经 Run 启动（调用方按 manualLaunch 绕开），不模拟 Herdr 的 agent start。
func (r Runtime) StartOnce(name, kind, pane string, extra []string) runtime.StartOutcome {
	return runtime.StartFailed
}

const submitStartWait = 20 * time.Second

// Submit：blocked 时不输入（Blocked）；否则粘贴正文并回车，只有观察到本轮开始（working，或更新时间前进后的 done）才算 Sent。
// 回车被吞（正文留在输入框）时最多补按两次；始终无法证明开始则为 Failed（是否送达不明）。
func (r Runtime) Submit(target, text string, o runtime.SubmitOpts) runtime.SubmitOutcome {
	b, ok, _ := r.locate(target)
	if !ok {
		return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "block_unreachable"}
	}
	before, has, ok := r.programStatus(b)
	switch {
	case !ok || !has:
		return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "agent_not_found"}
	case before.State == "blocked":
		return runtime.SubmitOutcome{Kind: runtime.SubmitBlocked, Code: "agent_blocked"}
	// 正在处理上一轮时粘贴会被当作排队或吞掉，且无法区分于本轮的开始；零输入拒绝。
	case before.State == "working":
		return runtime.SubmitOutcome{Kind: runtime.SubmitBlocked, Code: "agent_working"}
	}
	if !r.paste(b, text) {
		return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "paste_failed"}
	}
	time.Sleep(300 * time.Millisecond) // 让 TUI 先处理完粘贴，紧跟的回车才不会被并入粘贴
	if !r.key(b, "enter") {
		return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "enter_failed"}
	}
	// before 已排除 working，因此 working 必然是本轮开始；done/blocked 须 updated_at 相对 before 前进，否则是上一轮的旧记录。
	started := func(s statusRecord) bool {
		if s.State == "working" {
			return true
		}
		return s.UpdatedAt != before.UpdatedAt && (s.State == "done" || s.State == "blocked")
	}
	deadline, retries := time.Now().Add(submitStartWait), 0
	for {
		s, has, ok := r.programStatus(b)
		if ok && has && started(s) {
			break
		}
		if time.Now().After(deadline) {
			return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "turn_not_started"}
		}
		if retries < 2 && time.Until(deadline) < submitStartWait-time.Duration(retries+1)*3*time.Second {
			retries++
			r.key(b, "enter")
		}
		time.Sleep(r.poll())
	}
	if o.Wait > 0 && !r.Wait(target, o.Wait, "idle", "done") {
		return runtime.SubmitOutcome{Kind: runtime.SubmitTimeout, Code: "timeout"}
	}
	return runtime.SubmitOutcome{Kind: runtime.SubmitSent}
}

// Wait 轮询 program_status：until 为空时等状态变化，否则等到其一；ok=false 为超时或读不到。
func (r Runtime) Wait(target string, timeout time.Duration, until ...string) bool {
	b, ok, _ := r.locate(target)
	if !ok {
		return false
	}
	first, _, ok := r.programStatus(b)
	if !ok {
		return false
	}
	deadline := time.Now().Add(timeout)
	for {
		s, has, ok := r.programStatus(b)
		if ok && has {
			st := agentStatus(s.State)
			if len(until) == 0 && (s.State != first.State || s.UpdatedAt != first.UpdatedAt) {
				return true
			}
			for _, u := range until {
				if u == st {
					return true
				}
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(r.poll())
	}
}

func (r Runtime) Refresh() {}

// Screen 返回当前可见屏幕。ansi=true 时把 Rex 的 VT 输出规范化为 Herdr 同形的“每行 SGR 文本”，供输入框判定使用。
func (r Runtime) Screen(pane string, ansi bool) (string, bool) {
	b, ok, _ := r.locate(pane)
	if !ok {
		return "", false
	}
	var size struct {
		Rows int `json:"rows"`
	}
	if !r.callJSON(&size, "block", "call", "-s", b.Session, "-b", b.ID, "size") || size.Rows <= 0 {
		return "", false
	}
	format := "text"
	if ansi {
		format = "vt"
	}
	out, code := r.run(nil, "capture", "-s", b.Session, "-b", b.ID, "--format", format)
	if code != 0 {
		return "", false
	}
	return VisibleScreen(string(out), size.Rows, ansi), true
}

func (r Runtime) Recent(target string, lines int, stdout, stderr io.Writer) {
	b, ok, _ := r.locate(target)
	if !ok {
		io.WriteString(stderr, "rex: block not found: "+target+"\n")
		return
	}
	out, _ := r.run(nil, "capture", "-s", b.Session, "-b", b.ID, "--unwrap", "--trim")
	rows := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(rows) > lines {
		rows = rows[len(rows)-lines:]
	}
	io.WriteString(stdout, strings.Join(rows, "\n")+"\n")
}

func (r Runtime) RecentCommand(target string, lines int) string {
	return "capture -b " + target + " --unwrap --trim | tail -n " + strconv.Itoa(lines)
}
