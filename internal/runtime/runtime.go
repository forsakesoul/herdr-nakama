// Package runtime 定义协议层对宿主终端复用器的全部依赖：方法按协议需要的操作命名，不暴露宿主 CLI 参数。
// 实现必须无状态，不写任何文件。
package runtime

import (
	"io"
	"time"
)

type Host interface {
	// Agent：单次 agent get；失败或无 agent 对象返回 false。
	Agent(target string) (Agent, bool)
	// Occupancy：pane 占用 idle/occupied/unknown，code 为原始分类。
	Occupancy(pane string) (state, code string)
	// NameOwner：任务名归属 free/taken/unknown；taken 时返回占用 pane。
	NameOwner(name string) (pane, state string)
	// Pane / CurrentPane：ok 仅表示命令成功，字段是否齐全由调用方判定。
	Pane(id string) (Pane, bool)
	// PaneGone：宿主明确报告 pane 不存在才为 true；其他失败（含无法判断）一律 false。
	PaneGone(id string) bool
	CurrentPane() (Pane, bool)
	// Screen：当前可见屏幕；ansi 保留样式。ok=false 表示读不到。
	Screen(pane string, ansi bool) (string, bool)
	Split(base, dir, cwd string) (Pane, bool)
	Run(pane, command string) bool
	Rename(pane, name string) bool
	// Label：pane 的显示标签，Nakama 不读它；宿主没有标签概念时视为成功。
	Label(pane, label string) bool
	StartOnce(name, kind, pane string, extra []string) StartOutcome
	Submit(name, text string, o SubmitOpts) SubmitOutcome
	// Wait：等待 agent 状态变化（until 非空时等到其一）或超时；ok=false 为超时或命令失败。
	Wait(name string, timeout time.Duration, until ...string) bool
	Refresh()
	// Recent：把最近输出写入 stdout；RecentCommand 给出用户可手工运行的等价参数。
	Recent(name string, lines int, stdout, stderr io.Writer)
	RecentCommand(name string, lines int) string
}

// Agent 是宿主对一个 agent 的观测；Session 为空表示宿主尚未上报。
type Agent struct {
	Name, PaneID, TerminalID string
	Kind, Session, Status    string
}

// Pane 是宿主对一个 pane 的观测；ScrollOffset 为 nil 表示宿主未给出滚动位置。
type Pane struct {
	PaneID, CWD, WorkspaceID, TabID, TerminalID string
	ScrollOffset                                *int
}

type StartOutcome int

const (
	StartStarted StartOutcome = iota // 已启动，或名字已保留但卡在授权对话框
	StartBusy                        // 目标 shell 暂不可用，可有界重试
	StartFailed
)

type SubmitKind int

const (
	SubmitSent    SubmitKind = iota
	SubmitBlocked            // 在对话框前被拒，确证未发出任何输入
	SubmitTimeout            // 已提交，--wait 内未取得完成
	SubmitStalled            // 已提交，对端停滞
	SubmitFailed             // 其余错误：是否已送达不明
)

// SubmitOutcome.Code 是宿主给出的原始分类，只进入给人看的说明。
type SubmitOutcome struct {
	Kind SubmitKind
	Code string
}

type SubmitOpts struct {
	Wait        time.Duration // >0：同步等待完成的上限
	Passthrough bool          // 宿主标准输出直通用户终端
}
