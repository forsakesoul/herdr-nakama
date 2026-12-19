package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/forsakesoul/nakama/internal/runtime"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 编组变更（add / drop / swap / down）、[TEAM_UPDATE] 投递，以及任务目录的创建、列出与清理。
// 不变量：Owner 不可变更；Worker 1..4、Advisor 0..4 在册；被替换/移除的实例只记入 retired，
// 不关闭其 pane、不向其发送输入；实例号不复用。

// 取值参数可重复；开关参数出现即记为存在。help=true 表示已输出用法。
func (a *app) parseArgs(args []string, usage string, valued, switches []string) (vals map[string][]string, help bool, err error) {
	vals = map[string][]string{}
	in := func(list []string, s string) bool {
		for _, x := range list {
			if x == s {
				return true
			}
		}
		return false
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			a.outf("%s", usage)
			return nil, true, nil
		case in(switches, arg):
			vals[arg] = []string{""}
		case !in(valued, arg):
			return nil, false, a.fail(L("未知参数：%s"), arg)
		case i+1 >= len(args):
			return nil, false, a.fail(L("参数 %s 缺少取值"), arg)
		default:
			i++
			vals[arg] = append(vals[arg], args[i])
		}
	}
	return vals, false, nil
}

func first(v []string) string {
	if len(v) > 0 {
		return v[0]
	}
	return ""
}

// 变更前置：持 team 锁重读状态，无未确认副作用、无未完成 rebind，锚点仍是记录的那一个。
func (a *app) openChange(cliTeam, op string, needVersions bool) (*Team, *config, error) {
	id, err := a.resolveTeam(cliTeam, "", "")
	if err != nil {
		return nil, nil, err
	}
	if err := a.lock("team-"+id, op); err != nil {
		return nil, nil, err
	}
	t, err := a.st.load(id)
	if err != nil {
		return nil, nil, a.fail("%v", err)
	}
	if !a.pendingGuard(t) {
		return nil, nil, a.fail(L("编组 %s 有未确认副作用（UNKNOWN），不重发；请人工 get/read 核对。"), id)
	}
	if t.RebindPending != nil {
		return nil, nil, a.fail(L("编组 %s 有未完成的 rebind 计划；先完成或放弃后再变更。"), id)
	}
	cfg, err := loadConfig()
	if err != nil {
		return nil, nil, a.fail("%v", err)
	}
	a.piProvider, a.ccEnvFile, a.ccEnvFiles = cfg.piProvider(), cfg.ccEnvFile(), cfg.ccEnvFiles()
	if needVersions {
		// 新角色会收到完整初始化 prompt：protocol/context 漂移时零副作用拒绝。
		if err := a.checkVersions(t); err != nil {
			return nil, nil, err
		}
	}
	if err := a.checkAnchorServer(t); err != nil {
		return nil, nil, err
	}
	a.anchor = Anchor{PaneID: t.Anchor.PaneID, WorkspaceID: t.Anchor.WorkspaceID, TabID: t.Anchor.TabID, CWD: t.CWD}
	return t, cfg, nil
}

// retire 把成员移出在册表并记入停用记录；旧键直接删除（不置 null），pane 保留给用户处理。
func (t *Team) retire(key, op string) {
	r := t.role(key)
	t.Retired = append(t.Retired, RetiredRole{Role: kindOf(key), Name: r.Name, Pane: string(r.Pane), Engine: r.Engine, Instance: r.Instance, At: time.Now().UTC().Format(time.RFC3339), Op: op})
	delete(t.Roles, key)
}

// 编组发生变更：版本加一，在册且已初始化的成员待投递 [TEAM_UPDATE]。
func (t *Team) markUpdate() {
	t.TeamRev++
	for _, key := range t.members() {
		if r := t.role(key); r.Inited {
			r.TeamUpdate = true
		}
	}
}

// pickMember 选出被替换 / 移除的同类成员：同类只有一个时可省略 --instance，多个时必须指定实例号。
// 调用方须先确认 kind 至少有一个在册成员。
func (a *app) pickMember(t *Team, kind, instance string) (string, error) {
	keys := t.membersOf(kind)
	if instance == "" {
		if len(keys) > 1 {
			return "", a.fail(L("编组 %s 有 %d 个 %s，请用 --instance 指定实例（如 %s）。"), t.TeamID, len(keys), kind, strconv.Itoa(keyInstance(keys[0])))
		}
		return keys[0], nil
	}
	n, err := strconv.Atoi(instance)
	if err != nil || t.role(memberKey(kind, n)) == nil {
		return "", a.fail(L("编组 %s 没有在册的 %s 实例 %s。"), t.TeamID, kind, instance)
	}
	return memberKey(kind, n), nil
}

func (a *app) cmdAdd(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama add --team <id> [--role worker|advisor] [--engine E]\n"), []string{"--team", "--role", "--engine"}, nil)
	if help || err != nil {
		return err
	}
	kind := first(v["--role"])
	if kind == "" {
		kind = "advisor"
	}
	if kind != "worker" && kind != "advisor" {
		return a.fail(L("--role 只能是 worker 或 advisor（Owner 不可新增）。"))
	}
	t, cfg, err := a.openChange(first(v["--team"]), "add", true)
	if err != nil {
		return err
	}
	if t.Phase == "changing" {
		return a.finishPrevious(t)
	}
	if !t.changeAllowed() {
		return a.refuseChange(t)
	}
	if len(t.membersOf(kind)) >= maxPerRole {
		return a.fail(L("编组 %s 的 %s 已达上限（%d 个）；请先移除或替换。"), t.TeamID, kind, maxPerRole)
	}
	return a.changeRole(t, cfg, kind, first(v["--engine"]), "")
}

func (a *app) cmdSwap(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama swap --team <id> --role worker|advisor [--instance N] [--engine E]\n"), []string{"--team", "--role", "--instance", "--engine"}, nil)
	if help || err != nil {
		return err
	}
	kind := first(v["--role"])
	if kind != "worker" && kind != "advisor" {
		return a.fail(L("--role 只能是 worker 或 advisor（Owner 不可替换）。"))
	}
	t, cfg, err := a.openChange(first(v["--team"]), "swap", true)
	if err != nil {
		return err
	}
	if t.Phase == "changing" {
		return a.finishPrevious(t)
	}
	if !t.changeAllowed() {
		return a.refuseChange(t)
	}
	if len(t.membersOf(kind)) == 0 {
		return a.fail(L("编组 %s 没有独立 Advisor；请用 add。"), t.TeamID)
	}
	key, err := a.pickMember(t, kind, first(v["--instance"]))
	if err != nil {
		return err
	}
	return a.changeRole(t, cfg, kind, first(v["--engine"]), key)
}

// 新增（oldKey 为空）或替换（oldKey 为被替换的成员键）一个角色实例：全部校验通过后才写状态，随后 split + 启动；初始化仍由 init 完成。
func (a *app) changeRole(t *Team, cfg *config, kind, cliEngine, oldKey string) error {
	var old *Role
	raw := cliEngine
	if oldKey != "" {
		old = t.role(oldKey)
		if raw == "" {
			raw = old.Engine
		}
	}
	eng, err := cfg.pickEngine(kind, raw)
	if err != nil {
		return a.fail("%v", err)
	}
	if _, ok := parseEngine(eng); !ok || eng == "none" {
		return a.fail(L("无法识别 %s 引擎：%s"), kind, eng)
	}
	if !a.requireEngine(eng) {
		return a.fail(L("%s 引擎前置不满足，停止（未创建任何 pane）。"), kind)
	}
	inst := t.nextInstance(kind)
	name := roleName(t.Prefix, kind, inst)
	if !nameValid(name) {
		return a.fail(L("角色名不符合 Herdr NAME 规则（小写字母开头、[a-z0-9_-]、1-32 字符）：%s"), name)
	}
	if old != nil {
		a.warnf(L("旧 %s（%s，pane %s）已停用但未关闭：请确认它已停止写入后自行处理该 pane。"), oldKey, old.Name, old.Pane)
		t.retire(oldKey, "swap")
	}
	t.markUpdate()
	t.addRole(memberKey(kind, inst), &Role{Name: name, Engine: eng, Instance: inst})
	t.Phase = "changing"
	if err := a.save(t); err != nil {
		return err
	}
	if err := a.resumeChange(t); err != nil {
		return err
	}
	return a.autoInit(cfg, t, false)
}

// stale 无法靠 init 恢复，所以 launched 组的拒绝点名成员，不笼统提示先 init。
func (a *app) refuseChange(t *Team) error {
	if t.Phase == "launched" {
		if key := t.changeBlocker(); key != "" {
			if t.droppable(key) {
				return a.fail(L("编组有 stale 或身份缺失的成员 %s；先用 nakama status 核对，必要时 drop 该成员后再变更。"), key)
			}
			return a.fail(L("编组有 stale 或身份缺失的成员 %s，且它不能 drop；先用 nakama status 核对，必要时重新 up 新组。"), key)
		}
	}
	return a.fail(L("编组 %s 尚未完成初始化（phase=%s）；先 init 再变更。"), t.TeamID, t.Phase)
}

// 上一次 add / swap 中断：先补齐它，本次参数不执行，补齐后由用户重跑。
func (a *app) finishPrevious(t *Team) error {
	a.warnf(L("编组 %s 有未完成的变更，先补齐它；本次请求未执行，补齐后请重跑。"), t.TeamID)
	if err := a.resumeChange(t); err != nil {
		return err
	}
	return errExit
}

// 补齐变更中缺失的 split / 启动步骤；失败后重跑同一命令或 up 继续。Owner 不可变更，不在补齐范围。
func (a *app) resumeChange(t *Team) error {
	for _, key := range t.members() {
		if kindOf(key) == "owner" {
			continue
		}
		if r := t.role(key); r.Pane == "" || !r.Launched {
			if err := a.ensureRole(t, key); err != nil {
				a.errf(L("编组变更未完成；核对后重跑同一命令或 up 继续。"))
				return err
			}
		}
	}
	t.Phase = "launched"
	if err := a.save(t); err != nil {
		return err
	}
	a.outf(L("编组 %s 已变更（team_rev=%d）。\n"), t.TeamID, t.TeamRev)
	a.printNext(t)
	return nil
}

func (a *app) cmdDrop(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama drop --team <id> [--role worker|advisor] [--instance N]\n"), []string{"--team", "--role", "--instance"}, nil)
	if help || err != nil {
		return err
	}
	kind := first(v["--role"])
	if kind == "" {
		kind = "advisor"
	}
	if kind != "worker" && kind != "advisor" {
		return a.fail(L("--role 只能是 worker 或 advisor（Owner 不可移除）。"))
	}
	t, _, err := a.openChange(first(v["--team"]), "drop", false)
	if err != nil {
		return err
	}
	if t.Phase == "changing" {
		return a.fail(L("编组 %s 的变更尚未完成（phase=changing）；先重跑 add / swap 或 up 补齐，再 init。"), t.TeamID)
	}
	// 不用 changeAllowed：drop 不设成员稳定性门槛，launched 组里 init 失败的新成员或 stale 成员也要能移除。
	if t.Phase != "initialized" && t.Phase != "launched" {
		return a.fail(L("编组 %s 尚未完成初始化（phase=%s）；先 init 再变更。"), t.TeamID, t.Phase)
	}
	if len(t.membersOf(kind)) == 0 {
		return a.fail(L("编组 %s 没有独立 Advisor；请用 add。"), t.TeamID)
	}
	if kind == "worker" && len(t.membersOf("worker")) <= 1 {
		return a.fail(L("编组 %s 只剩一个 Worker，不可移除；请用 swap 替换。"), t.TeamID)
	}
	key, err := a.pickMember(t, kind, first(v["--instance"]))
	if err != nil {
		return err
	}
	// 停用成员前先核对留任成员会收到的规则，避免提交变更后才发现无法投递。
	var roles []string
	for _, member := range t.members() {
		if member != key && t.role(member).Inited {
			roles = append(roles, kindOf(member))
		}
	}
	if len(roles) > 0 {
		if _, err := a.rulesFor(t, roles...); err != nil {
			return a.fail("%v", err)
		}
	}

	old := t.role(key)
	a.warnf(L("旧 %s（%s，pane %s）已停用但未关闭：请确认它已停止写入后自行处理该 pane。"), key, old.Name, old.Pane)
	t.retire(key, "drop")
	t.markUpdate()
	if err := a.save(t); err != nil {
		return err
	}
	a.outf(L("编组 %s 已变更（team_rev=%d）。\n"), t.TeamID, t.TeamRev)
	if !a.deliverTeamUpdates(t) {
		return errExit
	}
	return nil
}

// resolve：用户人工核对后，告知一次结果不明的投递是否已送达。只处理“重发一次也安全、或可由 init 重做”的步骤；
// split / run 的不明结果涉及 pane 与进程归属，不在这里猜，用 down 解散重建。
var resolvable = map[string]bool{"prompt": true, "team_update": true, "rename": true, "handoff": true}

func (a *app) cmdResolve(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama resolve --team <id> --delivered | --not-delivered\n"), []string{"--team"}, []string{"--delivered", "--not-delivered"})
	if help || err != nil {
		return err
	}
	id := first(v["--team"])
	_, yes := v["--delivered"]
	_, no := v["--not-delivered"]
	if id == "" || yes == no {
		return a.fail(L("resolve 必须指定 --team <id>，并在 --delivered 与 --not-delivered 中选一个。"))
	}
	if err := a.bindTeam(id); err != nil {
		return err
	}
	if !a.st.exists(id) {
		return a.fail("%v", a.st.notFound(id))
	}
	if err := a.lock("team-"+id, "resolve"); err != nil {
		return err
	}
	t, err := a.st.load(id)
	if err != nil {
		return a.fail("%v", err)
	}
	p := t.Pending
	if p == nil {
		a.outf(L("编组 %s 没有待确认的副作用。\n"), id)
		return nil
	}
	if p.Step == "rex_resume" {
		return a.fail(L("step=rex_resume 的恢复不能用 resolve 处理：到该 block 核对；确认已恢复则重跑 nakama rebind 对账，未恢复则手工完成恢复后重跑。"))
	}
	r := t.role(p.Role)
	if !resolvable[p.Step] || r == nil {
		return a.fail(L("step=%s 的未确认副作用不能用 resolve 处理：人工核对后用 down 解散并重建。"), p.Step)
	}
	if yes && p.Step == "prompt" {
		// 记为已初始化前，冻结身份必须仍与观测一致。
		if r.Identity == nil {
			return a.fail(L("角色 %s 缺少冻结身份，不能记为已初始化。"), p.Role)
		}
		obj, msg := a.verifyIdentity(t, p.Role, r.Identity, false)
		if filled, ok := fillSession(*r.Identity, identOf(obj)); msg != "" && ok {
			r.Identity, msg = &filled, ""
		}
		if msg != "" {
			return a.fail("%s", msg)
		}
		r.Inited = true
	}
	// Codex/agy 收到首条输入后才有 session：记录为空而现在观测到了，就是已送达的证据，不接受“未送达”。
	if no && p.Step == "prompt" && r.Identity != nil {
		if o, ok := a.rt.Agent(string(r.Pane)); ok {
			if _, arrived := fillSession(*r.Identity, identOf(o)); arrived {
				return a.fail(L("%s 的 session 在这次投递后才出现，说明输入已送达；请核对其回复后用 --delivered。"), p.Role)
			}
		}
	}
	if yes && p.Step == "team_update" {
		r.TeamUpdate = false
	}
	// 人工确认已送达：先删标记再清 pending（与投递顺序一致）；确认未送达则保留标记，下次 init 重投。
	if yes && p.Step == "handoff" {
		if err := markHandoffDelivered(a.st, id); err != nil {
			return a.fail("%v", err)
		}
	}
	how := "--not-delivered"
	if yes {
		how = "--delivered"
	}
	t.Pending = nil
	if err := a.save(t); err != nil {
		return err
	}
	a.outf(L("已按人工核对结果处理 %s 的 %s（%s）；重跑 init 继续。\n"), p.Role, p.Step, how)
	return nil
}

// down：解散编组。只把状态文件移入 archive/，让锚点 pane 可以重新建组；不关闭或改名任何 pane，也不向成员发送输入。
// 状态文件损坏时同样可用：损坏的文件仍会占住锚点，这里是唯一不用手删文件的出口。
func (a *app) cmdDown(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama down --team <id> [--yes]\n"), []string{"--team"}, []string{"--yes"})
	if help || err != nil {
		return err
	}
	id := first(v["--team"])
	if id == "" {
		return a.fail(L("down 必须指定 --team <id>"))
	}
	if err := a.bindTeam(id); err != nil {
		return err
	}
	if !a.st.exists(id) {
		return a.fail("%v", a.st.notFound(id))
	}
	// 锁序 anchor → team；状态读不出来就拿不到锚点，只取 team 锁。
	t, _ := a.st.load(id)
	if t != nil {
		if err := a.lock("anchor-"+t.Anchor.PaneID, "down"); err != nil {
			return err
		}
	}
	if err := a.lock("team-"+id, "down"); err != nil {
		return err
	}
	if t, _ = a.st.load(id); t == nil {
		a.warnf(L("编组 %s 的状态文件无法解析，按原样归档。"), id)
	}
	if _, yes := v["--yes"]; !yes {
		if !stdinIsTTY() {
			return a.fail(L("非交互环境需要 --yes 确认；未解散。"))
		}
		a.outf(L("将解散编组 %s：状态归档，不关闭 pane、不通知成员；之后不能再 init / send / rebind。确认？[y/N] "), id)
		ans, err := a.readLine()
		if l := strings.ToLower(ans); err != nil || (l != "y" && l != "yes") {
			a.outf("%s", L("已取消。\n"))
			return nil
		}
	}
	dest := filepath.Join(a.st.archiveDir(), safeName(id)+".json")
	if _, err := os.Lstat(dest); err == nil {
		return a.fail(L("归档位置已存在：%s；请人工核对。"), dest)
	}
	if err := mkdirSecure(a.st.archiveDir()); err != nil {
		return a.fail(L("归档失败：%v"), err)
	}
	if err := os.Rename(a.st.file(id), dest); err != nil {
		return a.fail(L("归档失败：%v"), err)
	}
	a.outf(L("编组 %s 已解散，状态归档到 %s。\n"), id, dest)
	if t == nil {
		return nil
	}
	for _, key := range t.members() {
		a.outf(L("  %s（%s）的 pane %s 未关闭，请自行处理。\n"), key, t.role(key).Name, t.role(key).Pane)
	}
	if t.TaskDir != "" && t.TaskDir == taskDirFor(t) && realDir(t.TaskDir) {
		// 非递归删除：只有空目录才会被删掉。
		if os.Remove(t.TaskDir) != nil {
			a.outf(L("任务目录保留：%s（不再需要时请自行删除）。\n"), t.TaskDir)
		}
	}
	return nil
}

// 向待通知的在册角色各投递一次 [TEAM_UPDATE]。只投给身份核验通过且 idle/done 的角色；
// 其余保留标记，由下一次 init 再投。返回 false 表示仍有未投递项。
func (a *app) deliverTeamUpdates(t *Team) bool {
	all := true
	for _, rn := range t.initOrder() {
		r := t.role(rn)
		if !r.TeamUpdate {
			continue
		}
		if !r.Inited || r.Stale || r.Identity == nil {
			all = false
			continue
		}
		obj, msg := a.verifyIdentity(t, rn, r.Identity, false)
		if msg != "" {
			if filled, ok := fillSession(*r.Identity, identOf(obj)); ok {
				r.Identity, msg = &filled, ""
			}
		}
		if msg == "" && obj.Status != "idle" && obj.Status != "done" {
			msg = fmt.Sprintf(L("%s 当前状态为 %s"), r.Name, obj.Status)
		}
		if msg != "" {
			all = false
			a.errf(L("%s；[TEAM_UPDATE] 未投递，待其空闲后重跑 %s init --team %s。"), msg, a.cliPrefix(), t.TeamID)
			if h := a.selfDeliveryHint(t, r); h != "" {
				a.errf("%s", h)
			}
			continue
		}
		prompt, err := a.teamUpdatePrompt(t, rn)
		if err != nil || a.interrupted() {
			return false
		}
		t.setPending(rn, "team_update", "NOT_SENT")
		if a.save(t) != nil {
			return false
		}
		var res runtime.SubmitOutcome
		if why := a.withComposerGate(*r.Identity, func() { res = a.rt.Submit(a.addr(r), prompt, runtime.SubmitOpts{Passthrough: true}) }); why != "" {
			// 门内未提交：清 pending、保留标记，下次 init 补发。
			t.Pending = nil
			if a.save(t) != nil {
				return false
			}
			all = false
			a.errf(L("%s；[TEAM_UPDATE] 未投递，待其空闲后重跑 %s init --team %s。"), fmt.Sprintf(L("%s 当前状态为 %s"), r.Name, why), a.cliPrefix(), t.TeamID)
			if h := a.selfDeliveryHint(t, r); h != "" {
				a.errf("%s", h)
			}
			continue
		}
		if res.Kind != runtime.SubmitSent {
			if res.Kind == runtime.SubmitBlocked {
				// 对话框前被拒，输入未发出：清 pending，保留标记。
				t.Pending = nil
				if a.save(t) != nil {
					return false
				}
				all = false
				note := fmt.Sprintf(L("%s 当前状态为 %s"), r.Name, "blocked")
				if res.Code == "agent_working" {
					note = fmt.Sprintf(L("%s 仍在处理上一轮，输入未发出"), r.Name)
				}
				a.errf(L("%s；[TEAM_UPDATE] 未投递，待其空闲后重跑 %s init --team %s。"), note, a.cliPrefix(), t.TeamID)
				continue
			}
			t.Pending.Delivery = "UNKNOWN"
			_ = a.save(t)
			return false
		}
		r.TeamUpdate, t.Pending = false, nil
		if a.save(t) != nil {
			return false
		}
		a.outf(L("已向 %s 投递 [TEAM_UPDATE]（team_rev=%d）。\n"), r.Name, t.TeamRev)
	}
	return all
}

// ---- 任务目录 ----
// <cwd>/.nakama/<team_id>/<task_id>/：编组层由插件创建并记录在状态里，任务层由 Owner 创建。
// 非 Herdr 编组用 <cwd>/.nakama-<runtime>/<team_id>，使同一 cwd 下不同运行时的 team_id 即使相同也不会互相覆盖或误删。
// 任务目录的父目录里写 .gitignore "*"，整个目录不进 git status / diff。

func taskDirFor(t *Team) string {
	if t.Runtime != "" {
		return filepath.Join(t.CWD, ".nakama-"+t.Runtime, t.TeamID)
	}
	return filepath.Join(t.CWD, ".nakama", t.TeamID)
}

// 只认状态里记录、且等于 taskDirFor(t) 的真实目录；路径上任何一级是符号链接都不可用。send 与 listTasks 共用。
func taskDirUsable(t *Team) bool {
	return t.TaskDir != "" && t.TaskDir == taskDirFor(t) && realDir(filepath.Dir(t.TaskDir)) && realDir(t.TaskDir)
}

// taskDirState 对已记录但不可用的任务目录给出原因：missing=路径（或父目录）已不存在，可由 init 重建；
// not_dir=存在但不是真实目录或与 taskDirFor 不符，不自动处理。可用或未记录返回 ""。
func taskDirState(t *Team) string {
	if t.TaskDir == "" || taskDirUsable(t) {
		return ""
	}
	// cwd 不在时 MkdirAll 会重建整条项目路径，不算可恢复的 missing。
	if t.TaskDir == taskDirFor(t) && realDir(t.CWD) {
		parent := filepath.Dir(t.TaskDir)
		if _, err := os.Lstat(parent); errors.Is(err, os.ErrNotExist) {
			return "missing"
		}
		if realDir(parent) {
			if _, err := os.Lstat(t.TaskDir); errors.Is(err, os.ErrNotExist) {
				return "missing"
			}
		}
	}
	return "not_dir"
}

func (a *app) createTaskDir(t *Team) error {
	dir := taskDirFor(t)
	// 仓库里可能预置 .nakama 符号链接：跟随会把目录和 .gitignore 建到项目外，且之后 clean 也删不了。
	for _, p := range []string{filepath.Dir(dir), dir} {
		if _, err := os.Lstat(p); err == nil && !realDir(p) {
			a.warnf(L("%s 不是真实目录（可能是符号链接）；本编组不使用任务目录，正文仍内联在消息里。"), p)
			return nil
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return a.fail(L("无法创建任务目录 %s：%v"), dir, err)
	}
	gi := filepath.Join(filepath.Dir(dir), ".gitignore")
	if _, err := os.Lstat(gi); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(gi, []byte("*\n"), 0o600); err != nil {
			return a.fail(L("无法创建任务目录 %s：%v"), dir, err)
		}
	}
	t.TaskDir = dir
	return a.save(t)
}

type taskInfo struct {
	name  string
	files int
	size  int64
	mod   time.Time
}

var taskNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// 是真实目录（符号链接不算）。
func realDir(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.IsDir()
}

// listTasks 只列出状态里记录、且等于 taskDirFor(t) 的目录；路径上任何一级是符号链接都不列出。
func (a *app) listTasks(t *Team) []taskInfo {
	out, _ := a.listTasksChecked(t)
	return out
}

// listTasksChecked 返回已读到的任务目录，并连同实际的枚举错误一起返回；任务目录不可用于记录外的路径时只报错。
func (a *app) listTasksChecked(t *Team) ([]taskInfo, error) {
	if !taskDirUsable(t) {
		return nil, taskDirStatErr(t)
	}
	ents, err := readDir(t.TaskDir)
	var out []taskInfo
	for _, e := range ents {
		if !e.IsDir() || !taskNameRe.MatchString(e.Name()) {
			continue
		}
		k := taskInfo{name: e.Name()}
		_ = filepath.WalkDir(filepath.Join(t.TaskDir, e.Name()), func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if fi, err := d.Info(); err == nil {
				if fi.ModTime().After(k.mod) {
					k.mod = fi.ModTime()
				}
				if fi.Mode().IsRegular() {
					k.files++
					k.size += fi.Size()
				}
			}
			return nil
		})
		out = append(out, k)
	}
	return out, err
}

// taskDirStatErr：任务目录不可用时，只有父目录或目录本身无法检查（非不存在）才是错误。
func taskDirStatErr(t *Team) error {
	if t.TaskDir == "" || t.TaskDir != taskDirFor(t) {
		return nil
	}
	if _, err := os.Lstat(filepath.Dir(t.TaskDir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if _, err := os.Lstat(t.TaskDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fK", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}

// clean：列出任务目录并按选择删除。只删 listTasks 列出的条目；不按时间自动清理。
func (a *app) cmdClean(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama clean [--team <id>] [--task <task_id>]... [--all] [--yes] [--force]\n  删除前对每个任务执行 accept --strict 的同一严格判定；有缺口则保留并返回非零。\n  --force 先输出缺口再删除，同时跳过成员空闲检查；仍需确认、加锁、查真实目录并复核台账。\n  强制删除不代表验收通过。\n"),
		[]string{"--team", "--task"}, []string{"--all", "--yes", "--force"})
	if help || err != nil {
		return err
	}
	_, all := v["--all"]
	_, yes := v["--yes"]
	_, force := v["--force"]
	if id := first(v["--team"]); id != "" {
		if err := a.bindTeam(id); err != nil {
			return err
		}
	}
	teamArg := first(v["--team"])
	if teamArg != "" {
		if !a.st.exists(teamArg) {
			return a.fail("%v", a.st.notFound(teamArg))
		}
	} else if len(v["--task"]) > 0 {
		return a.fail(L("--task 需要同时指定 --team。"))
	}

	// rt 记录该行所属运行时：同名编组可分居多个 store，之后的锁、读写与存活检查都要回到各自的运行时。
	type row struct {
		team, task, rt string
	}
	var rows []row
	collectFailed := false // 收集阶段读取失败：不得因零行或其余成功而退出 0
	// 未删除即返回的路径（取消、未选择）同样不得掩盖收集失败。
	exitNoDelete := func() error {
		if collectFailed {
			return errExit
		}
		return nil
	}
	collect := func(ids []string) {
		for _, id := range ids {
			t, err := a.st.load(id)
			if err != nil {
				collectFailed = true
				a.errf(L("无法读取编组 %s（运行时 %s）：%v"), id, a.runtimeName(), err)
				continue
			}
			tasks, err := a.listTasksChecked(t)
			if err != nil {
				collectFailed = true
				a.errf(L("无法读取编组 %s 的任务目录（运行时 %s）：%v"), id, a.runtimeName(), err)
			}
			for _, k := range tasks {
				rows = append(rows, row{id, k.name, a.runtimeName()})
				tag := ""
				if !a.named() {
					tag = " runtime=" + a.runtimeName()
				}
				a.outf("%3d  %s/%s  files=%d size=%s modified=%s%s\n", len(rows), id, k.name, k.files, humanSize(k.size), k.mod.Format("2006-01-02 15:04"), tag)
			}
		}
	}
	if teamArg != "" {
		collect([]string{teamArg})
	} else if err := a.forEachRuntimeStrict(func() error {
		ids, err := a.st.listChecked()
		if err != nil {
			collectFailed = true
			a.errf(L("无法读取编组目录（运行时 %s）：%v"), a.runtimeName(), err)
		}
		collect(ids)
		return nil
	}); err != nil {
		return err
	}
	if len(rows) == 0 {
		if collectFailed {
			return errExit
		}
		if len(v["--task"]) > 0 {
			return a.fail(L("任务目录不存在：%s"), v["--task"][0])
		}
		a.outf("%s", L("（没有可清理的任务目录）\n"))
		return nil
	}

	var picked []row
	switch {
	case len(v["--task"]) > 0:
		for _, name := range v["--task"] {
			found := false
			for _, r := range rows {
				if r.task == name {
					picked, found = append(picked, r), true
				}
			}
			if !found {
				return a.fail(L("任务目录不存在：%s"), name)
			}
		}
	case all:
		picked = rows
	case !stdinIsTTY():
		a.outf("%s", L("未删除任何内容：用 --team <id> --task <task_id> 或 --all 选择，并加 --yes 确认。\n"))
		return exitNoDelete()
	default:
		a.outf("%s", L("输入要清理的编号（空格分隔，all 为全部，回车取消）: "))
		in, err := a.readLine()
		if err != nil || in == "" {
			a.outf("%s", L("已取消。\n"))
			return exitNoDelete()
		}
		if in == "all" {
			picked = rows
			break
		}
		for _, f := range strings.Fields(strings.ReplaceAll(in, ",", " ")) {
			n, err := strconv.Atoi(f)
			if err != nil || n < 1 || n > len(rows) {
				return a.fail(L("未知选项：%s"), f)
			}
			picked = append(picked, rows[n-1])
		}
	}

	if !yes {
		if !stdinIsTTY() {
			return a.fail(L("非交互环境需要 --yes 确认；未删除任何内容。"))
		}
		for _, r := range picked {
			a.outf("  %s/%s\n", r.team, r.task)
		}
		a.outf("%s", L("将永久删除以上任务目录，确认？[y/N] "))
		ans, err := a.readLine()
		if l := strings.ToLower(ans); err != nil || (l != "y" && l != "yes") {
			a.outf("%s", L("已取消。\n"))
			return exitNoDelete()
		}
	}

	failed := collectFailed
	origSt, origRt := a.st, a.rt
	locked := map[row]*Team{}
	done := map[row]bool{}
	for _, r := range picked {
		if done[r] {
			continue
		}
		done[r] = true
		switch {
		case r.rt == a.runtimeName():
		case r.rt == "herdr" && origSt.runtime == "":
			a.st, a.rt = origSt, origRt
		default:
			a.useRuntime(r.rt)
		}
		key := row{team: r.team, rt: r.rt}
		t, seen := locked[key]
		if !seen {
			// 锁内重读：与正在 init / 变更的进程互斥；Worker / Advisor 仍在执行时目录是恢复依据，默认不删。
			if a.lock("team-"+r.team, "clean") == nil {
				if t, err = a.st.load(r.team); err != nil {
					a.errf("%v", err)
					t = nil
				}
			}
			if t != nil && !force && !a.tasksIdle(t) {
				t = nil
			}
			locked[key] = t
		}
		if t == nil {
			failed = true
			a.outf(L("未清理 %s/%s：编组未能锁定、读取或成员忙碌，见上方诊断\n"), r.team, r.task)
			continue
		}
		tasks, err := a.listTasksChecked(t)
		if err != nil {
			failed = true
			a.outf(L("未清理 %s/%s：无法读取任务目录：%v\n"), r.team, r.task, err)
			continue
		}
		ok := false
		for _, k := range tasks {
			ok = ok || k.name == r.task
		}
		p := filepath.Join(t.TaskDir, r.task)
		if !ok || !realDir(p) {
			a.outf(L("未清理 %s/%s：任务目录不存在或不是真实目录\n"), r.team, r.task)
			failed = true
			continue
		}
		// 删除前逐任务核对：台账指纹在判定前记录，判定后、删除前比对（tasksIdle 之后、RemoveAll 之前）。
		sum := cleanLedgerSum(p)
		gaps := a.cleanGaps(t, r.task)
		if len(gaps) > 0 && !force {
			for _, g := range gaps {
				a.errf("[%s] %s %s %s: %s", g.Code, g.Group, g.Req, g.ID, g.Detail)
			}
			a.outf(L("保留 %s/%s：验收缺口 %d 项；先补录或修复后重跑 accept --strict，确需删除加 --force。\n"), r.team, r.task, len(gaps))
			failed = true
			continue
		}
		for _, g := range gaps {
			a.warnf("[%s] %s %s %s: %s", g.Code, g.Group, g.Req, g.ID, g.Detail)
		}
		if !force && !a.tasksIdle(t) {
			a.outf(L("保留 %s/%s：成员仍在执行或状态未知\n"), r.team, r.task)
			failed = true
			continue
		}
		if cleanLedgerSum(p) != sum {
			a.outf(L("保留 %s/%s：检查期间台账变化，请重新核对后再清理\n"), r.team, r.task)
			failed = true
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			a.outf(L("未清理 %s/%s：删除失败：%v\n"), r.team, r.task, err)
			failed = true
			continue
		}
		if len(gaps) > 0 {
			a.outf(L("已强制删除 %s（验收缺口 %d 项，强制删除不代表验收通过）\n"), p, len(gaps))
		} else {
			a.outf(L("已删除 %s\n"), p)
		}
	}
	if failed {
		return errExit
	}
	return nil
}

// 任务目录的写入者（在册与已停用的 Worker / Advisor）都不在执行才可清理。在册角色状态查不到（Herdr 不可用、
// 改名丢失）按忙碌处理；已停用实例的 pane 查不到时，Herdr、Orca 视为已停止（它们的 pane 可能已被用户关闭）。
// Rex 的 block 不因停用消失且查询失败无法区分“已关闭”与“Rex 不可达”，所以只有 block 确证不存在或是空闲 shell 才放行。
// Owner 正是执行 clean 的一方，不检查。
func (a *app) tasksIdle(t *Team) bool {
	type w struct {
		name, addr string
		retired    bool
	}
	var ws []w
	for _, key := range append(t.membersOf("worker"), t.membersOf("advisor")...) {
		ws = append(ws, w{t.role(key).Name, a.addr(t.role(key)), false})
	}
	for _, x := range t.Retired {
		addr := x.Name
		if !a.named() {
			addr = string(x.Pane)
		}
		ws = append(ws, w{x.Name, addr, true})
	}
	for _, x := range ws {
		o, ok := a.rt.Agent(x.addr)
		switch {
		case !ok && !x.retired:
			a.errf(L("无法确认 %s 的状态；任务目录仍可能在使用，未清理编组 %s（确需清理加 --force）。"), x.name, t.TeamID)
			return false
		// Orca 只能确证 done；其余（含 working）都报 unknown，按忙碌处理。
		case ok && (o.Status == "working" || o.Status == "blocked" || (a.isOrca() && o.Status != "done" && o.Status != "idle")):
			a.errf(L("%s 当前状态为 %s；任务目录仍可能在使用，未清理编组 %s（确需清理加 --force）。"), x.name, o.Status, t.TeamID)
			return false
		case !ok && x.retired && a.isRex() && !a.rexRetiredStopped(x.addr):
			a.errf(L("无法确认 %s 的状态；任务目录仍可能在使用，未清理编组 %s（确需清理加 --force）。"), x.name, t.TeamID)
			return false
		}
	}
	return true
}

// rexRetiredStopped：已停用成员的 Rex block 读不到时，只有 block 确证已关闭或仍是空闲 shell 才视为停止。
func (a *app) rexRetiredStopped(addr string) bool {
	if a.rt.PaneGone(addr) {
		return true
	}
	state, _ := a.rt.Occupancy(addr)
	return state == "idle"
}

// cleanSnap 只为测试注入快照函数；生产为 takeSnapshot。
var cleanSnap snapFunc = takeSnapshot

// cleanLedgerSum 返回任务台账字节的 sha256；缺失记为 missing，读取失败记为 unreadable。
func cleanLedgerSum(taskDir string) string {
	b, err := os.ReadFile(filepath.Join(taskDir, ledgerName))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "missing"
	case err != nil:
		return "unreadable"
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// cleanGaps 对任务重新执行严格判定（不复用先前结果）；只有旧编组的无索引任务可按例外视为无缺口。
func (a *app) cleanGaps(t *Team, task string) []acceptGap {
	v := evalAccept(filepath.Join(t.TaskDir, task), task, cleanSnap, true)
	gaps, _ := v.strictGaps(strictContext(t))
	if len(gaps) > 0 && a.legacyNoIndex(t, v, gaps) {
		a.warnf(L("旧编组无索引任务，按原行为清理：%s/%s"), t.TeamID, task)
		return nil
	}
	return gaps
}

// legacyNoIndex：台账可读、无错误，缺口只来自无索引，且所有真实执行交接都无索引块，
// 编组规则快照可读且不含 --strict（旧编组）时才豁免。新编组漏索引、快照不可读一律不豁免。
func (a *app) legacyNoIndex(t *Team, v *acceptView, gaps []acceptGap) bool {
	if v.ledgerErr != "" || len(v.errs) > 0 {
		return false
	}
	for _, g := range gaps {
		if g.Code != "no_index" && g.Code != "handoff_without_block" {
			return false
		}
	}
	for _, g := range v.groups {
		for _, h := range g.executions() {
			if h.hasBlock {
				return false
			}
		}
	}
	files, err := a.st.readRules(t)
	if err != nil {
		return false
	}
	return files == nil || !strings.Contains(files["owner"], "--strict")
}
