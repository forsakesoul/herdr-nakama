package main

import (
	"io"
	"os"
	"regexp"
	"strconv"
	"time"
)

// hostRuntime 是协议层对宿主终端复用器的全部依赖：方法按协议需要的操作命名，不暴露宿主 CLI 参数。
// 实现必须无状态，不写任何文件；失败语义（ok=false、状态串）由方法注释约定。
type hostRuntime interface {
	// Agent：单次 agent get；失败或无 agent 对象返回 false。
	Agent(target string) (agentObj, bool)
	// Occupancy：pane 占用 idle/occupied/unknown，code 为原始分类。
	Occupancy(pane string) (state, code string)
	// NameOwner：任务名归属 free/taken/unknown；taken 时返回占用 pane。
	NameOwner(name string) (pane, state string)
	// Pane / CurrentPane：ok 仅表示命令成功，字段是否齐全由调用方判定。
	Pane(id string) (paneObj, bool)
	CurrentPane() (paneObj, bool)
	// Screen：当前可见屏幕；ansi 保留样式。ok=false 表示读不到。
	Screen(pane string, ansi bool) (string, bool)
	Split(base, dir, cwd string) (paneObj, bool)
	Run(pane, command string) bool
	Rename(pane, name string) bool
	StartOnce(name, kind, pane string, extra []string) startOutcome
	Submit(name, text string, o submitOpts) submitOutcome
	// Wait：等待 agent 状态变化（until 非空时等到其一）或超时；ok=false 为超时或命令失败。
	Wait(name string, timeout time.Duration, until ...string) bool
	Refresh()
	// Recent：把最近输出写入 stdout；RecentCommand 给出用户可手工运行的等价参数。
	Recent(name string, lines int, stdout, stderr io.Writer)
	RecentCommand(name string, lines int) string
}

type agentObj struct {
	Name         string `json:"name"`
	PaneID       string `json:"pane_id"`
	TerminalID   string `json:"terminal_id"`
	Agent        string `json:"agent"`
	AgentSession *struct {
		Value string `json:"value"`
	} `json:"agent_session"`
	AgentStatus string `json:"agent_status"`
}

func (o agentObj) ident() Ident {
	i := Ident{TerminalID: o.TerminalID, PaneID: o.PaneID, Kind: o.Agent}
	if o.AgentSession != nil {
		i.Session = o.AgentSession.Value
	}
	return i
}

type paneObj struct {
	Scroll struct {
		Offset *int `json:"offset_from_bottom"`
	} `json:"scroll"`
	PaneID      string `json:"pane_id"`
	CWD         string `json:"cwd"`
	WorkspaceID string `json:"workspace_id"`
	TabID       string `json:"tab_id"`
	TerminalID  string `json:"terminal_id"`
}

type startOutcome int

const (
	startStarted startOutcome = iota // 已启动，或名字已保留但卡在授权对话框
	startBusy                        // 目标 shell 暂不可用，可有界重试
	startFailed
)

type submitKind int

const (
	submitSent    submitKind = iota
	submitBlocked            // 在对话框前被拒，确证未发出任何输入
	submitTimeout            // 已提交，--wait 内未取得完成
	submitStalled            // 已提交，对端停滞
	submitFailed             // 其余错误：是否已送达不明
)

// submitOutcome.Code 是宿主给出的原始分类，只进入给人看的说明。
type submitOutcome struct {
	Kind submitKind
	Code string
}

type submitOpts struct {
	Wait        time.Duration // >0：同步等待完成的上限
	Passthrough bool          // 宿主标准输出直通用户终端
}

// 有界轮询：宿主识别手动启动的 agent 有延迟，次数由 NAKAMA_START_POLL_TRIES 控制（缺省 6）。
func (a *app) observeAgent(target string) (agentObj, bool) {
	tries := pollTries()
	for i := 0; i < tries; i++ {
		if o, ok := a.rt.Agent(target); ok {
			return o, true
		}
		if i < tries-1 {
			sleepFor(a.poll)
		}
	}
	return agentObj{}, false
}

// 手动启动器刚 pane run 时，宿主要等 CLI 起来才识别得到（Claude Code 冷启动可超过 6 秒）：给 5 倍窗口。
func (a *app) observeLaunch(target string) (agentObj, bool) {
	for i := 0; i < pollTries()*5 && !a.stop.Load(); i++ {
		if o, ok := a.rt.Agent(target); ok {
			return o, true
		}
		sleepFor(a.poll)
	}
	return agentObj{}, false
}

// Codex 和 Qoder 的启动选择框均可能报告 idle；按可见页脚识别，避免把初始化文本送进信任窗口。
var dialogFooter = regexp.MustCompile(`(?i)enter [a-z]+ · esc [a-z]+`)

// ok=false：屏幕读不到，不能当作“没有对话框”。
func (a *app) startupDialog(pane string) (dialog, ok bool) {
	screen, ok := a.rt.Screen(pane, false)
	return dialogFooter.MatchString(screen), ok
}

func pollTries() int {
	if n, err := strconv.Atoi(os.Getenv("NAKAMA_START_POLL_TRIES")); err == nil && n > 0 {
		return n
	}
	return 6
}
