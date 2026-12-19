package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// 后台等待的上限：收件人忙时由独立进程等待，超时即保留 NOT_SENT / 待投标记，不再重试。
const backgroundWait = "30m"

// spawnDetached 以独立会话启动本程序的子命令：stdio 接 /dev/null，父进程不等待子进程结束。
func spawnDetached(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer null.Close()
	cmd := exec.Command(exe, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = null, null, null
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// tryWaiter 非阻塞取后台等待者互斥锁：同一请求或编组只留一个等待进程，取不到即返回 false。进程退出时内核释放。
func (a *app) tryWaiter(key string) (func(), bool) {
	dir := filepath.Join(a.st.dir, "waiters")
	if os.MkdirAll(dir, 0o700) != nil {
		return nil, false
	}
	f, err := os.OpenFile(filepath.Join(dir, safeName(key)+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false
	}
	if !flockWithin(f, 0) {
		f.Close()
		return nil, false
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, true
}

// 只有真忙态才可后台等待；pane 不可读、身份失败等不是对端忙，不派生。
func waitableVeto(reason string) bool {
	switch reason {
	case "awaiting_user", "codex_active", "input_draft_or_unknown":
		return true
	}
	return false
}

// 收件人忙导致的 NOT_SENT 才派生后台补投；引擎空闲不可靠、跨编组、失败类原因一律不派生，保留人工提示。
// 派生前释放本进程的尝试锁，子进程的 autoResend 据此取锁；重复等待者由 tryWaiter 拦下。
func (a *app) spawnResend(t *Team, from string, m *message, sync bool, release func()) bool {
	if a.spawn == nil || sync || !m.waitable || m.Delivery != "NOT_SENT" || isCross(m.To) {
		return false
	}
	r := t.role(m.To)
	if r == nil {
		return false
	}
	if g, ok := parseEngine(r.Engine); !ok || !g.caps().idle {
		return false
	}
	rel, ok := a.tryWaiter("resend-" + m.Req)
	if !ok {
		return false
	}
	rel()
	release()
	return a.spawn([]string{"send", "--team", t.TeamID, "--resend", m.Req, "--wait-idle", backgroundWait, "--from", from, "--background"}) == nil
}

// TEAM_UPDATE 只因对端忙而延后、且待投成员引擎空闲可靠时，派生 init --wait-idle 等它们空闲后重跑。调用前编组锁须已释放。
func (a *app) spawnTeamUpdateRetry(t *Team) bool {
	if a.spawn == nil || t.Pending != nil {
		return false
	}
	pending := false
	for _, rn := range t.initOrder() {
		r := t.role(rn)
		if !r.TeamUpdate {
			continue
		}
		if g, ok := parseEngine(r.Engine); !ok || !g.caps().idle {
			return false
		}
		pending = true
	}
	if !pending {
		return false
	}
	rel, ok := a.tryWaiter("team-update-" + t.TeamID)
	if !ok {
		return false
	}
	rel()
	a.unlockAll()
	return a.spawn([]string{"init", "--team", t.TeamID, "--wait-idle", backgroundWait}) == nil
}

// waitTeamUpdates 在编组锁外等待待投 TEAM_UPDATE 的成员空闲（只读状态）。
// UNKNOWN、未初始化、stale、引擎不可靠一律立即返回原因，不等待也不重试；超时同样返回。
func (a *app) waitTeamUpdates(id string, d time.Duration) string {
	t, err := a.st.load(id)
	if err != nil {
		return "state_unreadable"
	}
	if t.RebindPending != nil {
		return "rebind_pending"
	}
	if t.Pending != nil {
		return "pending"
	}
	ws := &waitState{deadline: time.Now().Add(d)}
	for _, rn := range t.initOrder() {
		r := t.role(rn)
		if !r.TeamUpdate {
			continue
		}
		if !r.Inited || r.Stale || r.Identity == nil {
			return "member_not_ready"
		}
		if g, ok := parseEngine(r.Engine); !ok || !g.caps().idle {
			return "engine_unreliable"
		}
		if why := a.waitRecipient(r, *r.Identity, ws); why != "" {
			return why
		}
	}
	return ""
}
