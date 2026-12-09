package main

import (
	"os"
	"regexp"
	"strconv"

	"github.com/forsakesoul/herdr-nakama/internal/runtime"
)

func identOf(o runtime.Agent) Ident {
	return Ident{TerminalID: o.TerminalID, PaneID: o.PaneID, Kind: o.Kind, Session: o.Session}
}

// 有界轮询：宿主识别手动启动的 agent 有延迟，次数由 NAKAMA_START_POLL_TRIES 控制（缺省 6）。
func (a *app) observeAgent(target string) (runtime.Agent, bool) {
	tries := pollTries()
	for i := 0; i < tries; i++ {
		if o, ok := a.rt.Agent(target); ok {
			return o, true
		}
		if i < tries-1 {
			sleepFor(a.poll)
		}
	}
	return runtime.Agent{}, false
}

// 手动启动器刚 pane run 时，宿主要等 CLI 起来才识别得到（Claude Code 冷启动可超过 6 秒）：给 5 倍窗口。
func (a *app) observeLaunch(target string) (runtime.Agent, bool) {
	for i := 0; i < pollTries()*5 && !a.stop.Load(); i++ {
		if o, ok := a.rt.Agent(target); ok {
			return o, true
		}
		sleepFor(a.poll)
	}
	return runtime.Agent{}, false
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
