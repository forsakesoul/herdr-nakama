package main

import "time"

// rexResume：Rex server 重启后 session、block ID 与 label 都保留，block 里的引擎换成了 shell。
// 对仍空着（只有空闲 shell）的成员 block，用该引擎的恢复命令接回冻结的会话；之后的预检、确认与提交沿用通用 rebind
// （pane 不变、terminal 变化、session 不变）。已有引擎在跑的 block（含 Rex 按自身规则自动恢复的）只核验、不重复启动。
// 不是空闲 shell 的 block 一律不输入：重复运行本步骤是安全的。本次 --retire 停用的成员不查询、不接回。
func (a *app) rexResume(t *Team, retire []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return a.fail("%v", err)
	}
	a.piProvider, a.ccEnvFile, a.ccEnvFiles = cfg.piProvider(), cfg.ccEnvFile(), cfg.ccEnvFiles()
	retired := retireSet(retire)
	for _, rn := range t.members() {
		r := t.role(rn)
		if retired[rn] {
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
		if a.interrupted() {
			return errExit
		}
		a.outf(L("  %s：在 block %s 接回会话 %s\n"), rn, pane, r.Identity.Session)
		pct := launchCompactPct(thresholdKey(kindOf(rn), r.Engine), r.Engine)
		if !a.rt.Run(pane, eng.resumeCommand(a.piProvider, a.ccEnvFor(eng), pct, r.Identity.Session)) {
			return a.fail(L("无法在 block %s 运行 %s 的恢复命令；未改动编组记录。"), pane, rn)
		}
		gate := &authGate{a: a, rn: rn, pane: pane, deadline: time.Now().Add(startWait())}
		obj, ok := a.observeLaunch(pane)
		if ok {
			_, ok = gate.settle(obj)
		}
		if !ok {
			return a.fail(L("%s 的恢复命令已运行，但 block %s 上未观测到引擎；请到该 block 查看后重跑 rebind。"), rn, pane)
		}
	}
	return nil
}
