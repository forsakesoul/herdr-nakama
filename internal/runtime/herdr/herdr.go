// Package herdr 是 runtime.Host 的 Herdr 实现：所有调用走 HERDR_BIN_PATH（缺省 herdr），argv 逐参数直传，不经 shell。
package herdr

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

// Runtime 无状态；Stdout/Stderr 只用于透传。
type Runtime struct{ Stdout, Stderr io.Writer }

var _ runtime.Host = Runtime{}

type Result struct {
	Stdout, Stderr []byte
	Code           int // 0=成功；-1=无法执行
}

func (r Result) OK() bool { return r.Code == 0 }

func Bin() string {
	if b := os.Getenv("HERDR_BIN_PATH"); b != "" {
		return b
	}
	return "herdr"
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// Exec 与 ExecPass 供 Herdr 插件宿主专属的 plugin 子命令使用，不属于 runtime.Host。
func (r Runtime) Exec(args ...string) Result {
	var so, se bytes.Buffer
	c := exec.Command(Bin(), args...)
	c.Stdout, c.Stderr = &so, &se
	code := exitCode(c.Run()) // 先执行再取缓冲区
	return Result{so.Bytes(), se.Bytes(), code}
}

// Proc 是 pane 前台进程组里的一个进程。
type Proc struct {
	Argv []string `json:"argv"`
	Pid  int      `json:"pid"`
}

// Foreground 返回 pane 前台进程组里的全部进程（含 agent 拉起的子进程）；读不到时 ok=false。
func (r Runtime) Foreground(pane string) (procs []Proc, ok bool) {
	res := r.Exec("pane", "process-info", "--pane", pane)
	var v struct {
		Result struct {
			Info struct {
				Procs []Proc `json:"foreground_processes"`
			} `json:"process_info"`
		} `json:"result"`
	}
	if !res.OK() || json.Unmarshal(res.Stdout, &v) != nil {
		return nil, false
	}
	return v.Result.Info.Procs, true
}

// combined 合并 stdout/stderr（占用判定需要原始错误分类，无论输出落在哪个流）。
func (r Runtime) combined(args ...string) Result {
	var b bytes.Buffer
	c := exec.Command(Bin(), args...)
	c.Stdout, c.Stderr = &b, &b
	code := exitCode(c.Run())
	return Result{b.Bytes(), nil, code}
}

// ExecPass 的 stdout 直通用户终端，stderr 捕获后回显（调用方还要读错误码）。
func (r Runtime) ExecPass(args ...string) Result {
	var se bytes.Buffer
	c := exec.Command(Bin(), args...)
	c.Stdout, c.Stderr = r.Stdout, &se
	code := exitCode(c.Run())
	res := Result{nil, se.Bytes(), code}
	r.Stderr.Write(res.Stderr)
	return res
}

func errorCode(b []byte) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &e) != nil {
		return ""
	}
	return e.Error.Code
}

type agentJSON struct {
	Name         string `json:"name"`
	PaneID       string `json:"pane_id"`
	TerminalID   string `json:"terminal_id"`
	Agent        string `json:"agent"`
	AgentSession *struct {
		Value string `json:"value"`
	} `json:"agent_session"`
	AgentStatus string `json:"agent_status"`
}

func parseAgent(b []byte) (runtime.Agent, bool) {
	var r struct {
		Result struct {
			Agent *agentJSON `json:"agent"`
		} `json:"result"`
	}
	if json.Unmarshal(b, &r) != nil || r.Result.Agent == nil {
		return runtime.Agent{}, false
	}
	a := r.Result.Agent
	o := runtime.Agent{Name: a.Name, PaneID: a.PaneID, TerminalID: a.TerminalID, Kind: a.Agent, Status: a.AgentStatus}
	if a.AgentSession != nil {
		o.Session = a.AgentSession.Value
	}
	return o, true
}

func parsePane(b []byte) runtime.Pane {
	var r struct {
		Result struct {
			Pane struct {
				Scroll struct {
					Offset *int `json:"offset_from_bottom"`
				} `json:"scroll"`
				PaneID      string `json:"pane_id"`
				CWD         string `json:"cwd"`
				WorkspaceID string `json:"workspace_id"`
				TabID       string `json:"tab_id"`
				TerminalID  string `json:"terminal_id"`
			} `json:"pane"`
		} `json:"result"`
	}
	_ = json.Unmarshal(b, &r)
	p := r.Result.Pane
	return runtime.Pane{PaneID: p.PaneID, CWD: p.CWD, WorkspaceID: p.WorkspaceID, TabID: p.TabID, TerminalID: p.TerminalID, ScrollOffset: p.Scroll.Offset}
}

// 单次 agent get；失败（非零/无 agent 对象）返回 false。
func (h Runtime) Agent(target string) (runtime.Agent, bool) {
	r := h.Exec("agent", "get", target)
	if !r.OK() {
		return runtime.Agent{}, false
	}
	return parseAgent(r.Stdout)
}

// pane 占用三态：idle（确证 agent_not_found）/ occupied / unknown（get 失败、对象缺失或不完整）。
// code 保留原始分类（agent_not_found、server_unavailable、invalid_response、incomplete_object…）。
func (h Runtime) Occupancy(pane string) (state, code string) {
	r := h.combined("agent", "get", pane)
	if !r.OK() {
		code = errorCode(r.Stdout)
		if code == "" {
			code = "invalid_response"
		}
		if code == "agent_not_found" {
			return "idle", code
		}
		return "unknown", code
	}
	o, ok := parseAgent(r.Stdout)
	if !ok {
		return "unknown", "invalid_response"
	}
	if o.TerminalID == "" || o.PaneID == "" || o.Kind == "" {
		return "unknown", "incomplete_object"
	}
	return "occupied", ""
}

// 任务名归属：free（确证不存在）/ taken（返回占用 pane）/ unknown。
func (h Runtime) NameOwner(name string) (string, string) {
	r := h.combined("agent", "get", name)
	if !r.OK() {
		if errorCode(r.Stdout) == "agent_not_found" {
			return "", "free"
		}
		return "", "unknown"
	}
	o, ok := parseAgent(r.Stdout)
	if !ok {
		return "", "unknown"
	}
	return o.PaneID, "taken"
}

// ok 仅表示命令成功；响应字段不全时返回零值字段，由调用方判定。
func (h Runtime) Pane(id string) (runtime.Pane, bool) {
	r := h.Exec("pane", "get", id)
	return parsePane(r.Stdout), r.OK()
}

func (h Runtime) PaneGone(id string) bool {
	r := h.combined("pane", "get", id)
	return !r.OK() && errorCode(r.Stdout) == "pane_not_found"
}

func (h Runtime) CurrentPane() (runtime.Pane, bool) {
	r := h.Exec("pane", "current", "--current")
	return parsePane(r.Stdout), r.OK()
}

func (h Runtime) Screen(pane string, ansi bool) (string, bool) {
	format := "text"
	if ansi {
		format = "ansi"
	}
	r := h.Exec("pane", "read", pane, "--source", "visible", "--format", format)
	return string(r.Stdout), r.OK()
}

func (h Runtime) Split(base, dir, cwd string) (runtime.Pane, bool) {
	r := h.Exec("pane", "split", "--pane", base, "--direction", dir, "--cwd", cwd, "--no-focus")
	return parsePane(r.Stdout), r.OK()
}

func (h Runtime) Run(pane, command string) bool {
	return h.ExecPass("pane", "run", pane, command).OK()
}

func (h Runtime) Rename(pane, name string) bool {
	return h.ExecPass("agent", "rename", pane, name).OK()
}

// Label 用 pane 标签，与 agent 名字（Rename）互不影响。
func (h Runtime) Label(pane, label string) bool {
	return h.Exec("pane", "rename", pane, label).OK()
}

func (h Runtime) StartOnce(name, kind, pane string, extra []string) runtime.StartOutcome {
	r := h.ExecPass(append([]string{"agent", "start", name, "--kind", kind, "--pane", pane, "--"}, extra...)...)
	switch code := errorCode(r.Stderr); {
	// agent_not_ready 表示启动时卡在授权对话框：名字已保留，视为已启动。
	case r.OK() || code == "agent_not_ready":
		return runtime.StartStarted
	case code == "agent_pane_busy":
		return runtime.StartBusy
	}
	return runtime.StartFailed
}

func (h Runtime) Submit(name, text string, o runtime.SubmitOpts) runtime.SubmitOutcome {
	args := []string{"agent", "prompt", name, text}
	if o.Wait > 0 {
		args = append(args, "--wait", "--timeout", strconv.FormatInt(o.Wait.Milliseconds(), 10))
	}
	run := h.Exec
	if o.Passthrough {
		run = h.ExecPass
	}
	res := run(args...)
	code := errorCode(res.Stderr)
	switch {
	case res.OK():
		return runtime.SubmitOutcome{Kind: runtime.SubmitSent}
	case code == "agent_blocked":
		return runtime.SubmitOutcome{Kind: runtime.SubmitBlocked, Code: code}
	case code == "timeout":
		return runtime.SubmitOutcome{Kind: runtime.SubmitTimeout, Code: code}
	case code == "agent_prompt_stalled":
		return runtime.SubmitOutcome{Kind: runtime.SubmitStalled, Code: code}
	}
	return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: code}
}

// 等待状态变化或超时；ok=false 表示超时或命令失败（调用方自行按耗时区分）。
func (h Runtime) Wait(name string, timeout time.Duration, until ...string) bool {
	args := []string{"agent", "wait", name, "--timeout", strconv.FormatInt(max(timeout.Milliseconds(), 1), 10)}
	for _, s := range until {
		args = append(args, "--until", s)
	}
	return h.Exec(args...).OK()
}

// 触发 Herdr 刷新 agent 识别，结果不用。
func (h Runtime) Refresh() { h.Exec("agent", "list") }

func (h Runtime) recentArgs(name string, lines int) []string {
	return []string{"agent", "read", name, "--source", "recent-unwrapped", "--lines", strconv.Itoa(lines)}
}

func (h Runtime) Recent(name string, lines int, stdout, stderr io.Writer) {
	c := exec.Command(Bin(), h.recentArgs(name, lines)...)
	c.Stdout, c.Stderr = stdout, stderr
	_ = c.Run()
}

func (h Runtime) RecentCommand(name string, lines int) string {
	return strings.Join(h.recentArgs(name, lines), " ")
}
