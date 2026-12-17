// Package orca 是 runtime.Host 的 Orca 实现，按 P0′ 实测样本编写：只经 Orca CLI，argv 逐参数直传、不经 shell。
// 分类遵守"unknown 不得报成 ok 或 refused"：只有 Orca 明确声明未产生副作用（effectsApplied:false）才算 refused。
// 错误原因码为英文标识，不引入 i18n。
package orca

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

// Runtime 无状态。Exec、Getenv 为空时使用真实 CLI 与进程环境；测试注入样本。
type Runtime struct {
	Stdout, Stderr io.Writer
	Exec           func(args ...string) (stdout []byte, code int)
	Getenv         func(string) string
}

var _ runtime.Host = Runtime{}

func New(stdout, stderr io.Writer) Runtime { return Runtime{Stdout: stdout, Stderr: stderr} }

const defaultBin = "/Applications/Orca.app/Contents/Resources/bin/orca"

// Bin 依次取 NAKAMA_ORCA_BIN、ORCA_CLI_BIN_DIR/orca、默认安装位置。
// Contents/MacOS/orca 是 Electron 主程序，任何参数都会拉起整个应用，一律跳过。
func Bin() string { return bin(os.Getenv) }

func bin(getenv func(string) string) string {
	cands := []string{getenv("NAKAMA_ORCA_BIN")}
	if d := getenv("ORCA_CLI_BIN_DIR"); d != "" {
		cands = append(cands, filepath.Join(d, "orca"))
	}
	for _, c := range cands {
		if c != "" && !strings.Contains(filepath.ToSlash(c), "/Contents/MacOS/") {
			return c
		}
	}
	return defaultBin
}

func (r Runtime) getenv(k string) string {
	if r.Getenv != nil {
		return r.Getenv(k)
	}
	return os.Getenv(k)
}

func (r Runtime) run(args ...string) ([]byte, int) {
	if r.Exec != nil {
		return r.Exec(args...)
	}
	var so bytes.Buffer
	c := exec.Command(bin(os.Getenv), args...)
	c.Stdout = &so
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

// reply 是 Orca --json 的统一信封。
type reply struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code string `json:"code"`
		Data struct {
			EffectsApplied *bool `json:"effectsApplied"`
		} `json:"data"`
	} `json:"error"`
}

func (e *reply) code() string {
	if e.Error == nil || e.Error.Code == "" {
		return "error"
	}
	return e.Error.Code
}

// call 执行命令并解析信封；ok=false 且 rep.Error 可能为空（无法执行或 JSON 不可解析）。
func (r Runtime) call(args ...string) (rep reply, ok bool) {
	out, code := r.run(append(args, "--json")...)
	if json.Unmarshal(out, &rep) != nil {
		return reply{}, false
	}
	return rep, code == 0 && rep.OK
}

type terminalJSON struct {
	Handle          string   `json:"handle"`
	IncarnationID   string   `json:"incarnationId"`
	Orphaned        bool     `json:"orphaned"`
	RecordedPaneKey string   `json:"recordedPaneKey"`
	WorktreeID      string   `json:"worktreeId"`
	WorktreePath    string   `json:"worktreePath"`
	TabID           string   `json:"tabId"`
	LeafID          string   `json:"leafId"`
	Connected       bool     `json:"connected"`
	Writable        bool     `json:"writable"`
	Tail            []string `json:"tail"`
	Draft           *string  `json:"draft"`
}

func (t terminalJSON) paneKey() string {
	if t.RecordedPaneKey != "" {
		return t.RecordedPaneKey
	}
	return t.TabID + ":" + t.LeafID
}

func (r Runtime) show(handle string) (terminalJSON, reply, bool) {
	rep, ok := r.call("terminal", "show", "--terminal", handle)
	if !ok {
		return terminalJSON{}, rep, false
	}
	var v struct {
		Terminal terminalJSON `json:"terminal"`
	}
	if json.Unmarshal(rep.Result, &v) != nil || v.Terminal.Handle == "" {
		return terminalJSON{}, rep, false
	}
	return v.Terminal, rep, true
}

func (r Runtime) runtimeID() string {
	rep, ok := r.call("status")
	if !ok {
		return ""
	}
	var v struct {
		Runtime struct {
			RuntimeID string `json:"runtimeId"`
		} `json:"runtime"`
	}
	_ = json.Unmarshal(rep.Result, &v)
	return v.Runtime.RuntimeID
}

// Error 的 Code 是稳定的英文原因码；文本不含环境变量值。
type Error struct{ Code string }

func (e *Error) Error() string { return "orca: " + e.Code }

// Self 是已读回核对的调用者终端。
type Self struct{ Handle, PaneKey, WorktreeID, RuntimeID string }

// Caller 读回注入上下文并逐项核对；任一不满足即拒绝，调用方不得回退到其他宿主。
// 只读取 handle、paneKey、worktree、incarnation 四个变量；ORCA_AGENT_HOOK_TOKEN 等敏感变量从不读取。
func (r Runtime) Caller() (Self, error) {
	handle, pk := r.getenv("ORCA_TERMINAL_HANDLE"), r.getenv("ORCA_PANE_KEY")
	wt, inc := r.getenv("ORCA_WORKTREE_ID"), r.getenv("ORCA_RUNTIME_SOURCE_INCARNATION")
	if handle == "" || pk == "" || wt == "" || inc == "" {
		return Self{}, &Error{"orca_context_missing"}
	}
	t, rep, ok := r.show(handle)
	if !ok {
		if rep.Error != nil && rep.Error.Code == "terminal_handle_stale" {
			return Self{}, &Error{"terminal_handle_stale"}
		}
		return Self{}, &Error{"orca_show_failed"}
	}
	switch {
	// 已关闭的终端仍能 show，且同时带 orphaned，所以先判关闭。
	case !t.Connected || !t.Writable:
		return Self{}, &Error{"orca_terminal_closed"}
	case t.Orphaned:
		return Self{}, &Error{"orca_orphaned"}
	}
	cur := r.runtimeID()
	switch {
	case cur == "":
		return Self{}, &Error{"orca_unreachable"}
	case cur != inc:
		return Self{}, &Error{"orca_runtime_restarted"}
	case t.paneKey() != pk || t.WorktreeID != wt:
		return Self{}, &Error{"orca_context_mismatch"}
	}
	return Self{Handle: handle, PaneKey: pk, WorktreeID: wt, RuntimeID: cur}, nil
}

// 只映射实测过的 state：PR #69 验收 O-4 观测到 claude 与 codex 只出现 working 与 done；
// 等待授权等其余值未观察过，一律 unknown，不猜。
func agentStatus(t terminalJSON, state string) string {
	if t.Orphaned || !t.Connected {
		return "unknown"
	}
	switch state {
	case "working", "done":
		return state
	}
	return "unknown"
}

// Agent：终端 show + agent list 中 paneKey 相同的一项。该终端上没有 agent（纯 shell）返回 false。
func (r Runtime) Agent(handle string) (runtime.Agent, bool) {
	t, _, ok := r.show(handle)
	if !ok {
		return runtime.Agent{}, false
	}
	rep, ok := r.call("agent", "list")
	if !ok {
		return runtime.Agent{}, false
	}
	var v struct {
		Agents []struct {
			OrcaSessionID *string `json:"orcaSessionId"`
			Agent         string  `json:"agent"`
			State         string  `json:"state"`
			PaneKey       string  `json:"paneKey"`
		} `json:"agents"`
	}
	if json.Unmarshal(rep.Result, &v) != nil {
		return runtime.Agent{}, false
	}
	for _, a := range v.Agents {
		if a.PaneKey != t.paneKey() {
			continue
		}
		o := runtime.Agent{PaneID: handle, TerminalID: t.IncarnationID, Kind: a.Agent, Status: agentStatus(t, a.State)}
		if a.OrcaSessionID != nil {
			o.Session = *a.OrcaSessionID
		}
		return o, true
	}
	return runtime.Agent{}, false
}

// Pane 的 ScrollOffset 恒为 nil：Orca 不提供滚动位置，composer 判定改走 ScreenDraft。
func paneOf(t terminalJSON) runtime.Pane {
	return runtime.Pane{PaneID: t.Handle, CWD: t.WorktreePath, WorkspaceID: t.WorktreeID, TabID: t.TabID, TerminalID: t.IncarnationID}
}

func (r Runtime) Pane(handle string) (runtime.Pane, bool) {
	t, _, ok := r.show(handle)
	if !ok {
		return runtime.Pane{}, false
	}
	return paneOf(t), true
}

// Orca 不支持编组变更与 rebind，无需区分 pane 已关闭，按无法判断处理。
func (r Runtime) PaneGone(string) bool { return false }

func (r Runtime) CurrentPane() (runtime.Pane, bool) {
	self, err := r.Caller()
	if err != nil {
		return runtime.Pane{}, false
	}
	return r.Pane(self.Handle)
}

// ScreenDraft 返回当前屏幕纯文本与 Orca 的 draft 字段（无草稿为 nil）。
func (r Runtime) ScreenDraft(handle string) (string, *string, bool) {
	rep, ok := r.call("terminal", "read", "--terminal", handle, "--screen")
	if !ok {
		return "", nil, false
	}
	var v struct {
		Terminal terminalJSON `json:"terminal"`
	}
	if json.Unmarshal(rep.Result, &v) != nil || v.Terminal.Tail == nil {
		return "", nil, false
	}
	return strings.Join(v.Terminal.Tail, "\n"), v.Terminal.Draft, true
}

// Orca 不提供 ANSI；要求样式的调用方必须拒绝，而不是拿纯文本降级。
func (r Runtime) Screen(handle string, ansi bool) (string, bool) {
	if ansi {
		return "", false
	}
	text, _, ok := r.ScreenDraft(handle)
	return text, ok
}

// Herdr 的 right/down 对应 Orca 的 horizontal/vertical（对应关系待 P3c 真机核对）；cwd 沿用 base 终端，Orca split 不接受。
func (r Runtime) Split(base, dir, cwd string) (runtime.Pane, bool) {
	switch dir {
	case "right":
		dir = "horizontal"
	case "down":
		dir = "vertical"
	}
	rep, ok := r.call("terminal", "split", "--terminal", base, "--direction", dir)
	if !ok {
		return runtime.Pane{}, false
	}
	var v struct {
		Split struct {
			Handle string `json:"handle"`
			TabID  string `json:"tabId"`
		} `json:"split"`
	}
	if json.Unmarshal(rep.Result, &v) != nil || v.Split.Handle == "" {
		return runtime.Pane{}, false
	}
	if p, ok := r.Pane(v.Split.Handle); ok {
		return p, true
	}
	return runtime.Pane{PaneID: v.Split.Handle, TabID: v.Split.TabID}, true
}

const waitSubmitSeconds = 20

var refusedCodes = map[string]bool{"agent_prompt_blocked": true, "terminal_not_writable": true, "terminal_handle_stale": true}

// Submit 只有收据证明 turn_started 才算 Sent；只到 input_accepted 或 provider 不支持观测时无法证明提交，归 Failed（不明）。
// Blocked 要求 Orca 明确声明 effectsApplied:false 且属于已知拒绝码。
func (r Runtime) Submit(handle, text string, o runtime.SubmitOpts) runtime.SubmitOutcome {
	rep, ok := r.call("terminal", "send", "--terminal", handle, "--text", text, "--enter", "--wait-submit", strconv.Itoa(waitSubmitSeconds))
	if !ok {
		if rep.Error == nil {
			return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "invalid_response"}
		}
		if f := rep.Error.Data.EffectsApplied; f != nil && !*f && refusedCodes[rep.Error.Code] {
			return runtime.SubmitOutcome{Kind: runtime.SubmitBlocked, Code: rep.Error.Code}
		}
		return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: rep.code()}
	}
	var v struct {
		Send struct {
			Prompt struct {
				Stages      []string `json:"stages"`
				Provider    string   `json:"provider"`
				Observation string   `json:"observation"`
			} `json:"prompt"`
		} `json:"send"`
	}
	if json.Unmarshal(rep.Result, &v) != nil {
		return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "invalid_response"}
	}
	p := v.Send.Prompt
	started := false
	for _, s := range p.Stages {
		started = started || s == "turn_started"
	}
	switch {
	case p.Provider == "unsupported" || p.Observation == "unsupported":
		return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "provider_unsupported"}
	case !started:
		return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "input_accepted_only"}
	}
	if o.Wait > 0 {
		wrep, wok := r.call("terminal", "wait", "--terminal", handle, "--for", "tui-idle", "--timeout-ms", strconv.FormatInt(max(o.Wait.Milliseconds(), 1), 10))
		// 提交已由 turn_started 证实：等待的任何失败都只是缺答复证据，不能降级成不明（会诱导重投）。
		if !wok {
			code := "invalid_response"
			if wrep.Error != nil {
				code = wrep.code()
			}
			return runtime.SubmitOutcome{Kind: runtime.SubmitTimeout, Code: code}
		}
	}
	return runtime.SubmitOutcome{Kind: runtime.SubmitSent}
}

// Orca 只有 tui-idle 一种状态等待：until 为空或含 idle/done 时用它，其余状态无对应，立即返回 false。
func (r Runtime) Wait(handle string, timeout time.Duration, until ...string) bool {
	idle := len(until) == 0
	for _, s := range until {
		idle = idle || s == "idle" || s == "done"
	}
	if !idle {
		return false
	}
	rep, ok := r.call("terminal", "wait", "--terminal", handle, "--for", "tui-idle", "--timeout-ms", strconv.FormatInt(max(timeout.Milliseconds(), 1), 10))
	if !ok {
		return false
	}
	var v struct {
		Wait struct {
			Satisfied bool `json:"satisfied"`
		} `json:"wait"`
	}
	return json.Unmarshal(rep.Result, &v) == nil && v.Wait.Satisfied
}

// 最近输出取终端 read 的 tail（非 --screen），写最后 lines 行。
func (r Runtime) Recent(handle string, lines int, stdout, stderr io.Writer) {
	rep, ok := r.call("terminal", "read", "--terminal", handle)
	if !ok {
		return
	}
	var v struct {
		Terminal terminalJSON `json:"terminal"`
	}
	if json.Unmarshal(rep.Result, &v) != nil {
		return
	}
	tail := v.Terminal.Tail
	if len(tail) > lines {
		tail = tail[len(tail)-lines:]
	}
	io.WriteString(stdout, strings.Join(tail, "\n")+"\n")
}

func (r Runtime) RecentCommand(handle string, lines int) string {
	return "terminal read --terminal " + handle
}

// 以下能力 Orca 没有对应命令，不模拟：Rename、Occupancy、NameOwner、StartOnce 由调用方在 Orca 下绕开（pane run 启动、不改名）。
func (r Runtime) Rename(pane, name string) bool { return false }
func (r Runtime) Label(pane, label string) bool { return true }
func (r Runtime) Run(pane, command string) bool {
	// 在终端的 shell 里键入命令并回车，不带 --wait-submit：此时终端上还没有 agent，没有 turn 可观测。
	_, ok := r.call("terminal", "send", "--terminal", pane, "--text", command, "--enter")
	return ok
}
func (r Runtime) Occupancy(pane string) (string, string) {
	return "unknown", "orca_unsupported"
}
func (r Runtime) NameOwner(name string) (string, string) { return "", "unknown" }
func (r Runtime) StartOnce(name, kind, pane string, extra []string) runtime.StartOutcome {
	return runtime.StartFailed
}
func (r Runtime) Refresh() {}
