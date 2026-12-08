package main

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
)

// herdrRuntime 是 hostRuntime 的 Herdr 实现：所有调用走 HERDR_BIN_PATH（缺省 herdr），argv 逐参数直传，不经 shell。
// 它无状态、不写任何文件；只借用 app 的 stdout/stderr 做透传。
type herdrRuntime struct{ a *app }

type result struct {
	stdout, stderr []byte
	code           int // 0=成功；-1=无法执行
}

func (r result) ok() bool { return r.code == 0 }

func herdrBin() string {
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

func (h herdrRuntime) run(args ...string) result {
	var so, se bytes.Buffer
	c := exec.Command(herdrBin(), args...)
	c.Stdout, c.Stderr = &so, &se
	code := exitCode(c.Run()) // 先执行再取缓冲区
	return result{so.Bytes(), se.Bytes(), code}
}

// combined 合并 stdout/stderr（占用判定需要原始错误分类，无论输出落在哪个流）。
func (h herdrRuntime) combined(args ...string) result {
	var b bytes.Buffer
	c := exec.Command(herdrBin(), args...)
	c.Stdout, c.Stderr = &b, &b
	code := exitCode(c.Run())
	return result{b.Bytes(), nil, code}
}

// pass 的 stdout 直通用户终端，stderr 捕获后回显（调用方还要读错误码）。
func (h herdrRuntime) pass(args ...string) result {
	var se bytes.Buffer
	c := exec.Command(herdrBin(), args...)
	c.Stdout, c.Stderr = h.a.stdout, &se
	code := exitCode(c.Run())
	r := result{nil, se.Bytes(), code}
	h.a.stderr.Write(r.stderr)
	return r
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

func parseAgent(b []byte) (agentObj, bool) {
	var r struct {
		Result struct {
			Agent *agentObj `json:"agent"`
		} `json:"result"`
	}
	if json.Unmarshal(b, &r) != nil || r.Result.Agent == nil {
		return agentObj{}, false
	}
	return *r.Result.Agent, true
}

func parsePane(b []byte) paneObj {
	var r struct {
		Result struct {
			Pane paneObj `json:"pane"`
		} `json:"result"`
	}
	_ = json.Unmarshal(b, &r)
	return r.Result.Pane
}

// 单次 agent get；失败（非零/无 agent 对象）返回 false。
func (h herdrRuntime) Agent(target string) (agentObj, bool) {
	r := h.run("agent", "get", target)
	if !r.ok() {
		return agentObj{}, false
	}
	return parseAgent(r.stdout)
}

// pane 占用三态：idle（确证 agent_not_found）/ occupied / unknown（get 失败、对象缺失或不完整）。
// code 保留原始分类（agent_not_found、server_unavailable、invalid_response、incomplete_object…）。
func (h herdrRuntime) Occupancy(pane string) (state, code string) {
	r := h.combined("agent", "get", pane)
	if !r.ok() {
		code = errorCode(r.stdout)
		if code == "" {
			code = "invalid_response"
		}
		if code == "agent_not_found" {
			return "idle", code
		}
		return "unknown", code
	}
	o, ok := parseAgent(r.stdout)
	if !ok {
		return "unknown", "invalid_response"
	}
	if !o.ident().complete() {
		return "unknown", "incomplete_object"
	}
	return "occupied", ""
}

// 任务名归属：free（确证不存在）/ taken（返回占用 pane）/ unknown。
func (h herdrRuntime) NameOwner(name string) (string, string) {
	r := h.combined("agent", "get", name)
	if !r.ok() {
		if errorCode(r.stdout) == "agent_not_found" {
			return "", "free"
		}
		return "", "unknown"
	}
	o, ok := parseAgent(r.stdout)
	if !ok {
		return "", "unknown"
	}
	return o.PaneID, "taken"
}

// ok 仅表示命令成功；响应字段不全时返回零值字段，由调用方判定。
func (h herdrRuntime) Pane(id string) (paneObj, bool) {
	r := h.run("pane", "get", id)
	return parsePane(r.stdout), r.ok()
}

func (h herdrRuntime) CurrentPane() (paneObj, bool) {
	r := h.run("pane", "current", "--current")
	return parsePane(r.stdout), r.ok()
}

func (h herdrRuntime) Screen(pane string, ansi bool) (string, bool) {
	format := "text"
	if ansi {
		format = "ansi"
	}
	r := h.run("pane", "read", pane, "--source", "visible", "--format", format)
	return string(r.stdout), r.ok()
}

func (h herdrRuntime) Split(base, dir, cwd string) (paneObj, bool) {
	r := h.run("pane", "split", "--pane", base, "--direction", dir, "--cwd", cwd, "--no-focus")
	return parsePane(r.stdout), r.ok()
}

func (h herdrRuntime) Run(pane, command string) bool {
	return h.pass("pane", "run", pane, command).ok()
}

func (h herdrRuntime) Rename(pane, name string) bool {
	return h.pass("agent", "rename", pane, name).ok()
}

func (h herdrRuntime) StartOnce(name, kind, pane string, extra []string) startOutcome {
	r := h.pass(append([]string{"agent", "start", name, "--kind", kind, "--pane", pane, "--"}, extra...)...)
	switch code := errorCode(r.stderr); {
	// agent_not_ready 表示启动时卡在授权对话框：名字已保留，视为已启动。
	case r.ok() || code == "agent_not_ready":
		return startStarted
	case code == "agent_pane_busy":
		return startBusy
	}
	return startFailed
}

func (h herdrRuntime) Submit(name, text string, o submitOpts) submitOutcome {
	args := []string{"agent", "prompt", name, text}
	if o.Wait > 0 {
		args = append(args, "--wait", "--timeout", strconv.FormatInt(o.Wait.Milliseconds(), 10))
	}
	run := h.run
	if o.Passthrough {
		run = h.pass
	}
	res := run(args...)
	code := errorCode(res.stderr)
	switch {
	case res.ok():
		return submitOutcome{Kind: submitSent}
	case code == "agent_blocked":
		return submitOutcome{Kind: submitBlocked, Code: code}
	case code == "timeout":
		return submitOutcome{Kind: submitTimeout, Code: code}
	case code == "agent_prompt_stalled":
		return submitOutcome{Kind: submitStalled, Code: code}
	}
	return submitOutcome{Kind: submitFailed, Code: code}
}

// 等待状态变化或超时；ok=false 表示超时或命令失败（调用方自行按耗时区分）。
func (h herdrRuntime) Wait(name string, timeout time.Duration, until ...string) bool {
	args := []string{"agent", "wait", name, "--timeout", strconv.FormatInt(max(timeout.Milliseconds(), 1), 10)}
	for _, s := range until {
		args = append(args, "--until", s)
	}
	return h.run(args...).ok()
}

// 触发 Herdr 刷新 agent 识别，结果不用。
func (h herdrRuntime) Refresh() { h.run("agent", "list") }

func (h herdrRuntime) recentArgs(name string, lines int) []string {
	return []string{"agent", "read", name, "--source", "recent-unwrapped", "--lines", strconv.Itoa(lines)}
}

func (h herdrRuntime) Recent(name string, lines int, stdout, stderr io.Writer) {
	c := exec.Command(herdrBin(), h.recentArgs(name, lines)...)
	c.Stdout, c.Stderr = stdout, stderr
	_ = c.Run()
}

func (h herdrRuntime) RecentCommand(name string, lines int) string {
	return strings.Join(h.recentArgs(name, lines), " ")
}

// plugin 子命令是 Herdr 插件宿主专属，不属于 hostRuntime 契约，picker/update 直接使用。
func (a *app) herdr(args ...string) result     { return herdrRuntime{a}.run(args...) }
func (a *app) herdrPass(args ...string) result { return herdrRuntime{a}.pass(args...) }
