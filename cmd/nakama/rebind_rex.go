package main

import (
	"fmt"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

// rexResume：Rex server 重启后 session、block ID 与 label 都保留，block 里的引擎换成了 shell。
// 对仍空着（只有空闲 shell）的成员 block，用该引擎的恢复命令接回冻结的会话；之后的预检、确认与提交沿用通用 rebind
// （pane 不变、terminal 变化、session 不变）。已有引擎在跑的 block（含 Rex 按自身规则自动恢复的）只核验、不重复启动。
// 不是空闲 shell 的 block 一律不输入：重复运行本步骤是安全的。本次 --retire 停用的成员不查询、不接回。
// 运行恢复命令前先持久化 pending（rex_resume，UNKNOWN）：只有观测到冻结会话才清除；否则保留，重跑只对账、绝不再次运行。
func (a *app) rexResume(t *Team, retire []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return a.fail("%v", err)
	}
	a.piProvider, a.ccEnvFile, a.ccEnvFiles = cfg.piProvider(), cfg.ccEnvFile(), cfg.ccEnvFiles()
	retired := retireSet(retire)
	// 已对账的角色本轮不再运行：对账成功后 agent 若随即退出，block 回到空闲 shell，也不能被当作候选再次输入。
	reconciled := ""
	if p := t.Pending; p != nil && p.Step == "rex_resume" {
		if retired[p.Role] {
			return a.fail(L("角色 %s 的 Rex 恢复尚未确认，不能用 --retire 跳过；先到该 block 核对。"), p.Role)
		}
		if msg := a.reconcileRexResume(t, p.Role); msg != "" {
			return a.fail("%s", msg)
		}
		reconciled = p.Role
	}
	type candidate struct {
		rn, pane string
		r        *Role
		eng      engine
	}
	var cands []candidate
	for _, rn := range t.members() {
		r := t.role(rn)
		if retired[rn] || rn == reconciled {
			continue
		}
		if r.Identity == nil || r.Identity.Session == "" {
			continue // 未初始化或没有会话可接回：留给通用预检报告
		}
		pane := string(r.Pane)
		if _, ok := a.rt.Agent(pane); ok {
			continue
		}
		if state, code := a.rt.Occupancy(pane); state != "idle" {
			a.warnf(L("%s 的 block %s 不是空闲 shell（%s %s），不接回会话。"), rn, pane, state, code)
			continue
		}
		eng, ok := parseEngine(r.Engine)
		if !ok || !a.requireEngine(r.Engine) {
			return a.fail(L("角色 %s 引擎种类未知：%s"), rn, r.Engine)
		}
		cands = append(cands, candidate{rn, pane, r, eng})
	}
	if len(cands) == 0 {
		return nil
	}
	// 任何输入之前，先核对锚点与全部将接回的 block 的 workspace/tab/cwd；任一不一致即零输入。
	if _, msg := a.rebindPaneCtx(t, t.Anchor.PaneID); msg != "" {
		return a.fail("%s", msg)
	}
	for _, c := range cands {
		if _, msg := a.rebindPaneCtx(t, c.pane); msg != "" {
			return a.fail("%s", msg)
		}
	}
	for _, c := range cands {
		if a.interrupted() {
			return errExit
		}
		// 紧挨 Run 前复核本 block：上下文不变，且仍是空闲 shell（批量收集时的证据可能已过期）。
		if _, msg := a.rebindPaneCtx(t, c.pane); msg != "" {
			return a.fail("%s", msg)
		}
		if _, ok := a.rt.Agent(c.pane); ok || !a.idleShell(c.pane) {
			a.warnf(L("%s 的 block %s 在核验后已不是空闲 shell，不接回会话。"), c.rn, c.pane)
			continue
		}
		a.outf(L("  %s：在 block %s 接回会话 %s\n"), c.rn, c.pane, c.r.Identity.Session)
		pct := launchCompactPct(thresholdKey(kindOf(c.rn), c.r.Engine), c.r.Engine)
		t.setPending(c.rn, "rex_resume", "UNKNOWN")
		if a.save(t) != nil {
			return errExit
		}
		if !a.rt.Run(c.pane, c.eng.resumeCommand(a.piProvider, a.ccEnvFor(c.eng), pct, c.r.Identity.Session)) {
			return a.fail(L("无法在 block %s 运行 %s 的恢复命令；未确认，rex_resume 保留，核对该 block 后重跑 rebind。"), c.pane, c.rn)
		}
		if !a.awaitRexLaunch(c.rn, c.pane, c.r.Identity) {
			return a.fail(L("%s 的恢复命令已运行，但 block %s 上未观测到冻结会话；rex_resume 保留，不会重发。到该 block 查看后重跑 rebind。"), c.rn, c.pane)
		}
		if msg := a.clearRexResume(t); msg != "" {
			return a.fail("%s", msg)
		}
		if a.resumedPct == nil {
			a.resumedPct = map[string]int{}
		}
		a.resumedPct[c.rn] = c.eng.injectedPct(pct)
	}
	return nil
}

// reconcileRexResume 对账上次未确认的恢复：上下文核验通过且 block 上的 agent 与冻结身份一致才清除 pending；绝不再次运行。
func (a *app) reconcileRexResume(t *Team, rn string) string {
	r := t.role(rn)
	if r == nil || r.Identity == nil || r.Identity.Session == "" {
		return fmt.Sprintf(L("角色 %s 缺少冻结会话，无法核对上次的 Rex 恢复；rex_resume 保留，不重发。"), rn)
	}
	pane := string(r.Pane)
	if _, msg := a.rebindPaneCtx(t, pane); msg != "" {
		return msg
	}
	if !a.awaitRexLaunch(rn, pane, r.Identity) {
		return fmt.Sprintf(L("角色 %s 的 block %s 上未观测到冻结会话 %s，上次恢复未确认；rex_resume 保留，不重发。到该 block 核对，确认已恢复则重跑 rebind。"), rn, pane, r.Identity.Session)
	}
	return a.clearRexResume(t)
}

func (a *app) clearRexResume(t *Team) string {
	t.Pending = nil
	if a.save(t) != nil {
		return L("Rex 恢复已确认，但状态保存失败；未继续。")
	}
	return ""
}

// rexLaunchMatches：agent 的 pane 与 kind 同冻结身份，且 session 非空并等于冻结会话（terminal 允许变化）。
func rexLaunchMatches(obj runtime.Agent, id *Ident) bool {
	return obj.PaneID == id.PaneID && obj.Kind == id.Kind && obj.Session != "" && obj.Session == id.Session
}

// awaitRexLaunch 与首次恢复共用就绪判定：观测到 agent，经授权/启动等待到就绪，且 pane、kind、冻结会话都相符。
func (a *app) awaitRexLaunch(rn, pane string, id *Ident) bool {
	gate := &authGate{a: a, rn: rn, pane: pane, deadline: time.Now().Add(startWait())}
	obj, ok := a.observeLaunch(pane)
	if ok {
		obj, ok = gate.settle(obj)
	}
	return ok && rexLaunchMatches(obj, id)
}

func (a *app) idleShell(pane string) bool {
	state, _ := a.rt.Occupancy(pane)
	return state == "idle"
}
