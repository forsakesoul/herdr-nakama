package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// Herdr 下 rebind 接回的进程不一定是 Nakama 拉起的（重连、Herdr 恢复会话时会用自己的命令重启 agent），
// 启动时注入的模型与原生压缩比例可能已经丢失（#124）。这里按进程实际的 argv 与环境变量核对。
type launchObs struct {
	ok    bool   // 读到了进程
	pct   int    // 进程实际带的原生压缩比例；0 表示未注入
	model string // argv 里的 --model；空表示没带
}

// procEnv 返回 ps 输出的命令行加环境变量（macOS 上同一用户的进程可读）；读不到返回空串。
var procEnv = func(pid int) string {
	out, _ := exec.Command("ps", "eww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	return string(out)
}

// 各启动器实际运行的程序名（cc/ccenv 经包装脚本或别名启动 claude）。
var agentBinary = map[string]string{"cc": "claude", "ccenv": "claude", "codex": "codex", "agy": "agy", "pi": "pi", "qoder": "qodercli"}

var (
	claudePctEnv = regexp.MustCompile(`(?:^|\s)CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=(\d+)(?:\s|$)`)
	agyPctEnv    = regexp.MustCompile(`(?:^|\s)AGY_CLI_AUTO_COMPACT_OVERRIDE=(\d+)%(?:\s|$)`)
	codexLimit   = regexp.MustCompile(`^model_auto_compact_token_limit=(\d+)$`)
)

func (a *app) observeProcess(r *Role) launchObs {
	h, ok := a.rt.(herdr.Runtime)
	if !ok || r.Pane == "" {
		return launchObs{}
	}
	procs, ok := h.Foreground(string(r.Pane))
	if !ok {
		return launchObs{}
	}
	g, _ := parseEngine(r.Engine)
	// 前台进程组里还有 agent 拉起的 MCP 等子进程：只认程序名与引擎相符的那个，找不到不下结论。
	var argv []string
	pid := 0
	for _, p := range procs {
		for _, a := range p.Argv[:min(2, len(p.Argv))] {
			if filepath.Base(a) == agentBinary[g.launcher] && pid == 0 {
				argv, pid = p.Argv, p.Pid
			}
		}
	}
	if pid == 0 {
		return launchObs{}
	}
	o := launchObs{ok: true}
	for i, v := range argv {
		if v == "--model" && i+1 < len(argv) {
			o.model = argv[i+1]
		}
		if m := codexLimit.FindStringSubmatch(v); m != nil && g.launcher == "codex" {
			n, _ := strconv.Atoi(m[1])
			if w := engineWindow(r.Engine, g.model); w > 0 {
				o.pct = (n*100 + w - 1) / w
			}
		}
	}
	var re *regexp.Regexp
	switch g.launcher {
	case "cc", "ccenv":
		re = claudePctEnv
	case "agy":
		re = agyPctEnv
	}
	if re != nil {
		if m := re.FindStringSubmatch(procEnv(pid)); m != nil {
			o.pct, _ = strconv.Atoi(m[1])
		}
	}
	return o
}

// launchDrift 列出进程与编组记录的差异：模型不符、启动时本应注入的原生压缩缺失。
func launchDrift(r *Role, kind string, o launchObs) []string {
	if !o.ok {
		return nil
	}
	g, _ := parseEngine(r.Engine)
	var d []string
	if g.model != "" && o.model != g.model {
		got := o.model
		if got == "" {
			got = L("未带 --model")
		}
		d = append(d, fmt.Sprintf("model_mismatch(%s)", got))
	}
	if o.pct == 0 && g.injectedPct(launchCompactPct(thresholdKey(kind, r.Engine), r.Engine)) > 0 {
		d = append(d, "native_compact=not_injected")
	}
	return d
}

// launchedPct：重绑提交时记录的原生压缩比例。重启后的进程不一定带着原来的启动参数，所以按实际进程取值：
// Herdr 读进程的 argv 与环境变量；Rex 只认本次由 Nakama 自己接回的成员；读不到一律记 0（不再假定已注入）。
func (a *app) launchedPct(rn string, r *Role) int {
	if pct, ok := a.resumedPct[rn]; ok {
		return pct
	}
	return a.observeProcess(r).pct
}

// warnLaunchDrift：重绑只核对身份，不改变进程；进程丢了 Nakama 的启动参数时提示，由用户决定是否按原参数重启（不阻断重绑）。
func (a *app) warnLaunchDrift(t *Team, res rebindResult) {
	for _, s := range res.steps {
		r := t.role(s.Role)
		d := launchDrift(r, kindOf(s.Role), a.observeProcess(r))
		if len(d) == 0 {
			continue
		}
		a.warnf(L("%s 的进程与编组记录的启动参数不一致：%s（engine=%s）。重绑不会修正它。"), s.Role, strings.Join(d, " "), r.Engine)
		g, _ := parseEngine(r.Engine)
		if g.launcher == "pi" || g.launcher == "ccenv" || s.New.Session == "" {
			a.warnf(L("如需恢复，在该 pane 退出 agent，按 engine=%s 的原参数接回原会话后，再重跑 rebind。"), r.Engine)
			continue
		}
		pct := launchCompactPct(thresholdKey(kindOf(s.Role), r.Engine), r.Engine)
		a.warnf(L("如需恢复，在 pane %s 退出 agent 后运行下面的命令接回原会话，再重跑 rebind：\n  %s"), r.Pane, g.resumeCommand("", "", pct, s.New.Session))
	}
}
