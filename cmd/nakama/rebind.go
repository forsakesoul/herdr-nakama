package main

import (
	"fmt"
	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"os"
	"sort"
	"strings"
	"time"
)

// rebind：Herdr 或电脑重启后，由用户显式触发的重绑。
// 只把记录中的 terminal（以及需要时的任务名）更新为预检观测到的当前值，不改变 pane、kind 与记录的 session。
// 同 pane + 同 kind + 非空 session 只说明“用户显式接纳同一对话在新 terminal 恢复”，不是同进程或凭据证明。
// 不在 init/up 中自动发生；预检不满足时零 rename、零状态写入。

const rebindUsage = "用法：nakama rebind --team <id> [--preflight | --discard-pending] " +
	"[--confirm-session <成员键 O1|W1|A1|anchor>=<session>]... [--confirm-anchor <terminal>] [--retire <成员键 W2|A1>]...\n"

type rebindOpts struct {
	team          string
	confirm       map[string]string // 成员键或 anchor -> session（仅记录 session 为空时需要）；别名在加载 Team 后规范化
	confirmAnchor string            // 无 Identity 的 shell 锚点：本次观测到的新 terminal
	retire        []string          // 重启后无法找回的 Worker/Advisor：本次重绑中停用（pane 保留），其余成员照常重绑
	preflight     bool
	discard       bool
}

// checkRetire：只能停用在册的 Worker/Advisor，不能停用 Owner，停用后至少保留一个 Worker。
// 这与 drop 的约束一致；重启后锚点 terminal 已变，drop 无法单独执行，所以停用并入 rebind。
func checkRetire(t *Team, keys []string) error {
	seen := map[string]bool{}
	workers := len(t.membersOf("worker"))
	for _, k := range keys {
		r := t.role(k)
		if r == nil {
			return fmt.Errorf(L("--retire %s 不是编组在册成员"), k)
		}
		if seen[k] {
			return fmt.Errorf(L("--retire %s 重复"), k)
		}
		seen[k] = true
		switch kindOf(k) {
		case "owner":
			return fmt.Errorf("%s", L("--retire 不能停用 Owner；Owner 无法找回时只能新建编组。"))
		case "worker":
			workers--
		}
	}
	if workers < 1 {
		return fmt.Errorf("%s", L("--retire 后编组不再有 Worker；至少保留一个 Worker。"))
	}
	return nil
}

func retireSet(keys []string) map[string]bool {
	m := map[string]bool{}
	for _, k := range keys {
		m[k] = true
	}
	return m
}

// rebindKeyKnown 只做语法判断：成员键、anchor，或旧别名 owner|worker|advisor（别名须在加载 Team 后按数量解析）。
func rebindKeyKnown(k string) bool {
	switch k {
	case "owner", "worker", "advisor", "anchor":
		return true
	}
	return memberKeyRe.MatchString(k)
}

// normalizeConfirm 在加载 Team 之后、checkPlanConfirm 之前执行：旧别名仅在该类恰好一个成员时解析为其键，
// 否则要求用成员键；同一成员的别名与键同时给出且值冲突即拒，不依赖遍历顺序覆盖。
func normalizeConfirm(t *Team, o *rebindOpts) error {
	out := map[string]string{}
	for k, v := range o.confirm {
		key := k
		if k != "anchor" && !memberKeyRe.MatchString(k) {
			ms := t.membersOf(k)
			if len(ms) > 1 {
				return fmt.Errorf(L("--confirm-session %s 不唯一（编组中有 %d 个 %s），请用成员键（如 W2）"), k, len(ms), k)
			}
			if len(ms) == 1 {
				key = ms[0]
			}
		}
		if prev, dup := out[key]; dup && prev != v {
			return fmt.Errorf(L("--confirm-session %s 的别名与成员键取值冲突，拒绝"), key)
		}
		out[key] = v
	}
	o.confirm = out
	return nil
}

func parseRebindArgs(args []string) (rebindOpts, bool, error) {
	o := rebindOpts{confirm: map[string]string{}}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-h", "--help":
			return o, true, nil
		case "--preflight":
			o.preflight = true
			continue
		case "--discard-pending":
			o.discard = true
			continue
		}
		if i+1 >= len(args) {
			return o, false, fmt.Errorf(L("参数 %s 缺少取值"), arg)
		}
		i++
		v := args[i]
		switch arg {
		case "--team":
			if o.team != "" {
				return o, false, fmt.Errorf("%s", L("--team 重复指定"))
			}
			o.team = v
		case "--confirm-anchor":
			if o.confirmAnchor != "" {
				return o, false, fmt.Errorf("%s", L("--confirm-anchor 重复指定"))
			}
			o.confirmAnchor = v
		case "--confirm-session":
			key, sess, ok := strings.Cut(v, "=")
			if !ok || sess == "" {
				return o, false, fmt.Errorf("%s", L("--confirm-session 格式须为 <role>=<session>"))
			}
			if !rebindKeyKnown(key) {
				return o, false, fmt.Errorf(L("--confirm-session 指定了未知角色：%s"), key)
			}
			if _, dup := o.confirm[key]; dup {
				return o, false, fmt.Errorf(L("角色 %s 的 --confirm-session 重复"), key)
			}
			o.confirm[key] = sess
		case "--retire":
			if !memberKeyRe.MatchString(v) {
				return o, false, fmt.Errorf(L("--retire 须为成员键（如 W2、A1）：%s"), v)
			}
			o.retire = append(o.retire, v)
		default:
			return o, false, fmt.Errorf(L("未知参数：%s"), arg)
		}
	}
	if o.team == "" {
		return o, false, fmt.Errorf("%s", L("rebind 必须指定 --team <id>"))
	}
	if o.preflight && o.discard {
		return o, false, fmt.Errorf("%s", L("--preflight 与 --discard-pending 不能同时使用"))
	}
	if o.discard && len(o.retire) > 0 {
		return o, false, fmt.Errorf("%s", L("--retire 与 --discard-pending 不能同时使用"))
	}
	return o, false, nil
}

func (a *app) cmdRebind(args []string) error {
	o, help, err := parseRebindArgs(args)
	if help {
		a.outf("%s", L(rebindUsage))
		return nil
	}
	if err != nil {
		return a.fail("%v", err)
	}
	if err := a.bindTeam(o.team); err != nil {
		return err
	}
	if !a.st.exists(o.team) {
		return a.fail("%v", a.st.notFound(o.team))
	}
	if a.isOrca() {
		return a.fail(L("Orca 编组不支持 rebind（Orca 重启后 handle 与终端实例都会变化）；请 down 后重新建组。"))
	}
	pre, err := a.st.load(o.team)
	if err != nil {
		return a.fail("%v", err)
	}
	// 锁序 anchor → team。预检只读，不取锁。
	if !o.preflight {
		if err := a.lock("anchor-"+pre.Anchor.PaneID, "rebind"); err != nil {
			return err
		}
		if err := a.lock("team-"+o.team, "rebind"); err != nil {
			return err
		}
	}
	t, err := a.st.load(o.team)
	if err != nil {
		return a.fail("%v", err)
	}
	if err := normalizeConfirm(t, &o); err != nil {
		return a.fail("%v", err)
	}
	if t.RebindPending == nil {
		if err := checkRetire(t, o.retire); err != nil {
			return a.fail("%v", err)
		}
	}
	if o.discard {
		return a.discardRebind(t)
	}
	// 预检只读；已有计划时成员已接回，直接对账。
	// 适用性先于恢复：只放过 rex_resume 这一项（浅拷贝清掉它后检查），其他 pending、阶段不符一律拒绝且不运行任何恢复命令。
	if a.isRex() && t.RebindPending == nil {
		if o.preflight {
			if p := t.Pending; p != nil && p.Step == "rex_resume" {
				a.outf(L("编组 %s 存在未决的 Rex 恢复（role=%s）：预检只读，不重新运行恢复命令。到该 block 核对后重跑 rebind。\n"), t.TeamID, p.Role)
				return nil
			}
		} else {
			probe := *t
			if probe.Pending != nil && probe.Pending.Step == "rex_resume" {
				probe.Pending = nil
			}
			if msg := rebindApplicable(&probe, retireSet(o.retire)); msg != "" {
				return a.fail("%s", msg)
			}
			if err := a.rexResume(t, o.retire); err != nil {
				return err
			}
		}
	}
	if t.RebindPending != nil {
		if err := validatePlanAgainstTeam(t, t.RebindPending); err != nil {
			return a.fail(L("编组 %s 的重绑计划与编组记录不一致（%v）：视为损坏，拒绝对账与提交，不补默认值。可人工核对后用 --discard-pending 放弃。"), t.TeamID, err)
		}
		if msg := checkPlanConfirm(t.RebindPending, o); msg != "" {
			return a.fail(L("编组 %s 存在未完成的重绑计划 %s：%s"), t.TeamID, t.RebindPending.OpID, msg)
		}
		if o.preflight {
			a.outf(L("编组 %s 存在未完成的重绑计划 %s（尚未提交）；只读预检不执行对账，直接执行 rebind --team %s 即可。\n"), t.TeamID, t.RebindPending.OpID, t.TeamID)
			return nil
		}
		return a.resumeRebind(t)
	}
	return a.planRebind(t, o)
}

// checkPlanConfirm：对账已有计划时，确认参数只能回显计划中已确认的值；不同即拒绝，不会把新值套用到旧计划上。
func checkPlanConfirm(p *RebindPlan, o rebindOpts) string {
	for key, sess := range o.confirm {
		if key == "anchor" {
			if p.AnchorIdentityNew == nil || p.AnchorIdentityNew.Session != sess {
				return L("--confirm-session anchor 与计划不一致，拒绝对账（可 --discard-pending 后重新 rebind）。")
			}
			continue
		}
		matched := false
		for _, s := range p.Steps {
			if s.Role == key && s.New.Session == sess {
				matched = true
			}
		}
		if !matched {
			return fmt.Sprintf(L("--confirm-session %s 与计划不一致，拒绝对账（可 --discard-pending 后重新 rebind）。"), key)
		}
	}
	if o.confirmAnchor != "" && o.confirmAnchor != p.AnchorNew {
		return L("--confirm-anchor 与计划不一致，拒绝对账（可 --discard-pending 后重新 rebind）。")
	}
	if len(o.retire) > 0 {
		want, got := retireSet(p.Retire), retireSet(o.retire)
		if len(want) != len(got) || len(o.retire) != len(got) {
			return L("--retire 与计划不一致，拒绝对账（可 --discard-pending 后重新 rebind）。")
		}
		for k := range got {
			if !want[k] {
				return L("--retire 与计划不一致，拒绝对账（可 --discard-pending 后重新 rebind）。")
			}
		}
	}
	return ""
}

// 适用范围：initialized，或 launched（add/swap 后或 TEAM_UPDATE 待投）的稳定组。changing 与其他 phase 拒绝。
// 旧 UNKNOWN、stale、半初始化一律拒绝，不清空、不补发 init/prompt；add/swap 新成员未 init 时由成员检查拒绝。
// 本函数不看 rebind_pending：计划执行前与恢复时都用它重新确认组仍是稳定组。skip 为本次停用的成员，不参与稳定性要求。
func rebindApplicable(t *Team, skip map[string]bool) string {
	if t.Phase == "changing" {
		return fmt.Sprintf(L("编组 phase=%s：rebind 只支持 initialized 或 launched 的稳定组；先重跑 add/swap 或 up 补齐再 init。"), t.Phase)
	}
	if t.Phase != "initialized" && t.Phase != "launched" {
		return fmt.Sprintf(L("编组 phase=%s：rebind 只支持 initialized 或 launched 的稳定组；先完成 init。"), t.Phase)
	}
	if t.Pending != nil {
		return L("存在未确认的副作用（pending），不做重绑；请先 herdr agent get/read 人工核对。")
	}
	if t.Anchor.PaneID == "" {
		return L("编组缺少锚点 pane 记录。")
	}
	for _, rn := range t.members() {
		if skip[rn] {
			continue
		}
		r := t.role(rn)
		if !r.deliverable() {
			if r.Inited && r.Identity != nil {
				return fmt.Sprintf(L("角色 %s 已标记 stale；rebind 不清除 stale，需人工处理。"), rn)
			}
			return fmt.Sprintf(L("角色 %s 未完成初始化或缺少冻结身份；rebind 不清空、不补发 init/prompt。"), rn)
		}
	}
	return ""
}

// rebindPaneCtx 只读核对 pane：pane get 必须完整，且 workspace/tab/cwd 与编组记录一致。
// 返回 pane get 的结果（含 terminal）；缺少任何一项记录即视为证据不足。
func (a *app) rebindPaneCtx(t *Team, pane string) (runtime.Pane, string) {
	p, ok := a.rt.Pane(pane)
	if !ok {
		return runtime.Pane{}, fmt.Sprintf(L("无法读取 pane %s"), pane)
	}
	if p.PaneID != pane || p.TerminalID == "" {
		return p, fmt.Sprintf(L("pane %s 响应不完整"), pane)
	}
	if t.Anchor.WorkspaceID == "" || t.Anchor.TabID == "" || t.Anchor.CWD == "" {
		return p, L("编组缺少 workspace/tab/cwd 记录，无法证明上下文，拒绝")
	}
	if p.WorkspaceID != t.Anchor.WorkspaceID || p.TabID != t.Anchor.TabID || realPath(p.CWD) != t.Anchor.CWD {
		return p, fmt.Sprintf(L("pane %s 的 workspace/tab/cwd 与编组记录不一致"), pane)
	}
	return p, ""
}

type rebindResult struct {
	steps          []RebindStep
	anchorOld      string
	anchorNew      string
	anchorIdent    *Ident // 观测到的新锚点 identity（仅锚点有 identity 时）
	anchorIdentOld *Ident
	anchorChanged  bool
	confirmed      []string
	evidenceHolds  []string
	problems       []string
	needNotes      []string
	needArgs       []string
	used           map[string]bool
	anchorUsed     bool
	retire         []string
	blocked        []string // 预检有问题的 Worker/Advisor：拒绝时提示可用 --retire 停用
}

func (r rebindResult) changed() bool {
	if r.anchorChanged || len(r.retire) > 0 {
		return true
	}
	for _, s := range r.steps {
		if s.Rename || s.New != s.Old {
			return true
		}
	}
	return false
}

// plan 固定完整快照：锚点无论是否变化都保存旧/新 terminal 与（有 identity 时的）完整身份，恢复时据此复核。
func (r rebindResult) plan(op string) *RebindPlan {
	return &RebindPlan{
		OpID: op, At: time.Now().UTC().Format(time.RFC3339), Steps: r.steps,
		AnchorOld: r.anchorOld, AnchorNew: r.anchorNew,
		AnchorIdentityOld: r.anchorIdentOld, AnchorIdentityNew: r.anchorIdent, Confirm: r.confirmed, Retire: r.retire,
	}
}

// 只读文件元数据。Herdr 未提供漂移发生时间，只能用首次观测到漂移之后的增长证明仍在写入。
func transcriptStat(kind, session string) (string, os.FileInfo, error) {
	path, _, why := sessionTranscript(kind, session)
	if why == "transcript_0" {
		return "", nil, os.ErrNotExist
	}
	if why == "" {
		info, err := os.Lstat(path)
		if err == nil && info.Mode().IsRegular() {
			return path, info, nil
		}
		if os.IsNotExist(err) {
			return "", nil, os.ErrNotExist
		}
	}
	return "", nil, os.ErrInvalid
}

func transcriptStatus(err error) string {
	switch err {
	case nil:
		return L("存在")
	case os.ErrNotExist:
		return L("未找到")
	default:
		return L("无法核实")
	}
}

func (a *app) reportSessionEvidence(key string, old, candidate Ident, path string, before os.FileInfo, frozen, native error) {
	a.outf(L("%s：候选 %s 的原生记录：%s；冻结 %s 的原生记录：%s。\n"), key, candidate.Session, transcriptStatus(native), old.Session, transcriptStatus(frozen))
	if before == nil {
		a.outf("%s", L("  冻结记录在漂移后是否写入：未知。\n"))
		return
	}
	sleepFor(a.poll)
	after, err := os.Lstat(path)
	if err == nil && os.SameFile(before, after) {
		if after.Size() > before.Size() {
			a.outf("%s", L("  观察到漂移后，冻结记录继续增长。\n"))
		} else {
			a.outf(L("  本次采样未观察到增长。冻结记录最后修改于 %s，请与首次发现漂移的时间对照。\n"), after.ModTime().Format(time.RFC3339Nano))
		}
	} else {
		a.outf("%s", L("  冻结记录在漂移后是否写入：未知。\n"))
	}
}

// A quiet sample cannot clear a previously observed drift. If the frozen transcript is
// available, require a verifiable candidate even when resuming an interrupted plan.
func (a *app) sessionEvidence(key string, old, candidate Ident, explain bool) string {
	if old.Session == "" || candidate.Session == "" || old.Session == candidate.Session {
		return ""
	}
	path, before, frozen := transcriptStat(old.Kind, old.Session)
	_, _, native := transcriptStat(candidate.Kind, candidate.Session)
	if explain {
		a.reportSessionEvidence(key, old, candidate, path, before, frozen, native)
	}
	if before == nil || native == nil || (old.Kind != "codex" && old.Kind != "claude") {
		return ""
	}
	if explain {
		a.outf("%s", L("  请勿直接按候选重绑。先核对前台会话 ID；若确为冻结 ID，在同一 Herdr 实例手动纠正后，回读 pane get 的 agent_session.value 并重跑预检。\n"))
		cli := posixQuote(herdr.Bin())
		a.outf("  %s pane report-agent-session %s --source herdr:%s --agent %s --agent-session-id %s --session-start-source resume --seq \"$(python3 -c 'import time; print(time.time_ns())')\"\n  %s pane get %s\n", cli, posixQuote(candidate.PaneID), old.Kind, old.Kind, posixQuote(old.Session), cli, posixQuote(candidate.PaneID))
	}
	return fmt.Sprintf(L("%s：无法核实候选 ID 的唯一原生记录，请先核对前台会话。"), key)
}

// checkRebindSession：记录 session 与观测相等时只检查确认参数是否为回显；记录为空或与观测不同时，
// 都必须有与本次观测相等的 --confirm-session。非空漂移只在 stable（原 terminal 不变且任务名仍为原角色名）时可确认，
// 否则证据不足直接拒绝：terminal 与会话同时变化无法区分是重启还是换人，须改用 swap/up。
func (a *app) checkRebindSession(key string, old, candidate Ident, stable bool, confirm map[string]string, res *rebindResult) {
	recorded, observed := old.Session, candidate.Session
	c, given := confirm[key]
	if given {
		res.used[key] = true
	}
	if stable {
		if msg := a.sessionEvidence(key, old, candidate, true); msg != "" {
			res.evidenceHolds = append(res.evidenceHolds, msg)
			return
		}
	}
	switch {
	case observed == "":
		res.problems = append(res.problems, fmt.Sprintf(L("%s：观测 session 为空或缺字段，拒绝。"), key))
	case recorded != "" && observed == recorded:
		// 与记录一致的确认只是回显（例如提交后的重跑）；与观测不同的确认则拒绝。
		if given && c != observed {
			res.problems = append(res.problems, fmt.Sprintf(L("%s：--confirm-session 与记录/观测的 session 不一致，拒绝。"), key))
		}
	case recorded != "" && !stable:
		res.problems = append(res.problems, fmt.Sprintf(L("%s：session 漂移且 terminal 或任务名同时变化，证据不足，拒绝；请用 swap/up 重建该成员。"), key))
	case !given && recorded != "":
		res.needNotes = append(res.needNotes, fmt.Sprintf(L("%s 记录 session=%s，观测到 session=%s（请以引擎的前台会话 ID 核对候选）"), key, recorded, observed))
		res.needArgs = append(res.needArgs, fmt.Sprintf("--confirm-session %s=%s", key, observed))
	case !given:
		res.needNotes = append(res.needNotes, fmt.Sprintf(L("%s 的记录 session 为空，观测到 session=%s"), key, observed))
		res.needArgs = append(res.needArgs, fmt.Sprintf("--confirm-session %s=%s", key, observed))
	case c != observed:
		res.problems = append(res.problems, fmt.Sprintf(L("%s：--confirm-session 的值与本次观测的 session 不一致，拒绝。"), key))
	default:
		res.confirmed = append(res.confirmed, key+":session")
	}
}

func (a *app) observeRebindRole(t *Team, rn string, confirm map[string]string, res *rebindResult) {
	before := len(res.problems)
	defer func() {
		if len(res.problems) > before && kindOf(rn) != "owner" {
			res.blocked = append(res.blocked, rn)
		}
	}()
	r := t.role(rn)
	old := *r.Identity
	pane := string(r.Pane)
	p, msg := a.rebindPaneCtx(t, pane)
	if msg != "" {
		res.problems = append(res.problems, fmt.Sprintf(L("角色 %s：%s"), rn, msg))
		return
	}
	obj, ok := a.observeAgent(pane)
	if !ok {
		res.problems = append(res.problems, fmt.Sprintf(L("角色 %s：agent get 失败，无法观测。"), rn))
		return
	}
	nid := identOf(obj)
	switch {
	case !nid.complete() || nid.PaneID != pane:
		res.problems = append(res.problems, fmt.Sprintf(L("角色 %s：身份字段缺失或 pane 不一致。"), rn))
		return
	case nid.TerminalID != p.TerminalID:
		res.problems = append(res.problems, fmt.Sprintf(L("角色 %s：pane get 与 agent get 的 terminal 不一致（观测不稳定），拒绝。"), rn))
		return
	case nid.Kind != old.Kind:
		res.problems = append(res.problems, fmt.Sprintf(L("角色 %s：kind 变化（记录 %s，观测 %s），拒绝。"), rn, old.Kind, nid.Kind))
		return
	}
	// 没有 agent 名字的运行时（Rex）按 block 寻址：名字不参与连续性判断，也不改名（label 保持成员键）。
	nameOK := !a.named() || obj.Name == r.Name
	a.checkRebindSession(rn, old, nid, old.TerminalID == nid.TerminalID && nameOK, confirm, res)
	cur := obj.Name
	step := RebindStep{Role: rn, Pane: pane, Name: r.Name, Current: cur, Old: old, New: nid}
	switch {
	case cur == r.Name || !a.named():
	case cur == "" || cur == bridgeAutoName(t.CWD, nid.TerminalID):
		step.Rename = true
		owner, st := a.rt.NameOwner(r.Name)
		switch {
		case st == "unknown":
			res.problems = append(res.problems, fmt.Sprintf(L("角色 %s：无法确认任务名 %s 是否被占用，拒绝。"), rn, r.Name))
		case st == "taken" && owner != pane:
			res.problems = append(res.problems, fmt.Sprintf(L("角色 %s：目标任务名 %s 已被其它 pane 占用，拒绝（零 rename）。"), rn, r.Name))
		}
	default:
		res.problems = append(res.problems, fmt.Sprintf(L("角色 %s：当前名称 %q 既不是空也不是 Bridge 自动名（可能是他人占用），拒绝。"), rn, cur))
	}
	res.steps = append(res.steps, step)
}

func (a *app) observeRebindAnchor(t *Team, o rebindOpts, res *rebindResult) {
	an := t.Anchor
	p, msg := a.rebindPaneCtx(t, an.PaneID)
	switch {
	case msg != "" && a.rt.PaneGone(an.PaneID) && (an.Identity != nil || an.TerminalID != ""):
		// 锚点已关闭：没有可核对的对象。计划快照新=旧，提交时锚点记录原样保留，只重绑成员。
		if an.Identity != nil {
			old, nw := *an.Identity, *an.Identity
			res.anchorOld, res.anchorNew, res.anchorIdent, res.anchorIdentOld = old.TerminalID, nw.TerminalID, &nw, &old
		} else {
			res.anchorOld, res.anchorNew = an.TerminalID, an.TerminalID
		}
		a.outf(L("  锚点 pane %s 已关闭：不核对锚点，锚点记录保持不变。\n"), an.PaneID)
		return
	case msg != "":
		res.problems = append(res.problems, L("锚点：")+msg)
		return
	}
	if an.Identity != nil {
		obj, ok := a.observeAgent(an.PaneID)
		if !ok {
			res.problems = append(res.problems, L("锚点：agent get 失败，无法观测。"))
			return
		}
		nid := identOf(obj)
		switch {
		case !nid.complete() || nid.PaneID != an.PaneID:
			res.problems = append(res.problems, L("锚点：身份字段缺失或 pane 不一致。"))
			return
		case nid.TerminalID != p.TerminalID:
			res.problems = append(res.problems, L("锚点：pane get 与 agent get 的 terminal 不一致（观测不稳定），拒绝。"))
			return
		case nid.Kind != an.Identity.Kind:
			res.problems = append(res.problems, L("锚点：kind 变化，拒绝。"))
			return
		}
		a.checkRebindSession("anchor", *an.Identity, nid, an.Identity.TerminalID == nid.TerminalID, o.confirm, res)
		ident, old := nid, *an.Identity
		res.anchorChanged = nid != old
		res.anchorOld, res.anchorNew, res.anchorIdent, res.anchorIdentOld = old.TerminalID, nid.TerminalID, &ident, &old
		return
	}
	// shell 锚点没有 identity，只能靠 terminal 连续性；记录缺失即证据不足，拒绝。
	if an.TerminalID == "" {
		res.problems = append(res.problems, L("锚点：记录缺少 terminal，无法证明连续性，拒绝（宁可新建组）。"))
		return
	}
	res.anchorOld, res.anchorNew = an.TerminalID, p.TerminalID
	if p.TerminalID == an.TerminalID {
		// 未变化时确认参数只能是当前值的回显；不同即为错误确认。
		if o.confirmAnchor != "" {
			res.anchorUsed = true
			if o.confirmAnchor != p.TerminalID {
				res.problems = append(res.problems, L("锚点：--confirm-anchor 与当前观测的 terminal 不一致，拒绝。"))
			}
		}
		return
	}
	res.anchorChanged = true
	if o.confirmAnchor == "" {
		res.needNotes = append(res.needNotes, fmt.Sprintf(L("锚点 terminal 已变化（记录 %s，观测 %s）"), an.TerminalID, p.TerminalID))
		res.needArgs = append(res.needArgs, "--confirm-anchor "+p.TerminalID)
		return
	}
	res.anchorUsed = true
	if o.confirmAnchor != p.TerminalID {
		res.problems = append(res.problems, L("锚点：--confirm-anchor 与本次观测的新 terminal 不一致，拒绝。"))
		return
	}
	res.confirmed = append(res.confirmed, "anchor:terminal")
}

// observeRebind 只读：逐角色、锚点观测，汇总问题、需要的确认与待改名步骤。
func (a *app) observeRebind(t *Team, o rebindOpts) rebindResult {
	a.outf(L("== rebind 预检：编组 %s ==\n"), t.TeamID)
	res := rebindResult{used: map[string]bool{}, retire: o.retire}
	skip := retireSet(o.retire)
	for _, rn := range t.members() {
		if skip[rn] {
			continue // 停用的成员不观测：它的 pane 可能已不存在
		}
		a.observeRebindRole(t, rn, o.confirm, &res)
	}
	a.observeRebindAnchor(t, o, &res)
	var unused []string
	for k := range o.confirm {
		if !res.used[k] {
			unused = append(unused, k)
		}
	}
	sort.Strings(unused)
	for _, k := range unused {
		res.problems = append(res.problems, fmt.Sprintf(L("--confirm-session %s 未被使用（角色不存在，或该记录不需要确认）。"), k))
	}
	if o.confirmAnchor != "" && !res.anchorUsed {
		res.problems = append(res.problems, L("--confirm-anchor 未被使用（锚点不需要 terminal 确认）。"))
	}
	res.problems = append(res.problems, res.evidenceHolds...)
	return res
}

// retireHint：预检因 Worker/Advisor 失败时，提示可用 --retire 停用它们（只提示，不自动停用）。
func (a *app) retireHint(res rebindResult) {
	if len(res.blocked) == 0 {
		return
	}
	args := ""
	for _, k := range res.blocked {
		args += " --retire " + k
	}
	a.errf(L("若这些成员已无法找回（pane 已关闭或会话已换），可在本次重绑中停用它们（pane 保留），其余成员照常重绑：追加%s"), args)
}

func (a *app) outRebindDiff(res rebindResult) {
	for _, s := range res.steps {
		extra := ""
		if s.Rename {
			extra = fmt.Sprintf(L("  任务名 %q → %s（改名）"), s.Current, s.Name)
		}
		sess := s.New.Session
		if sess == "" {
			sess = L("(空)")
		}
		a.outf("  %-7s pane=%s terminal %s → %s session=%s%s\n", s.Role, s.Pane, s.Old.TerminalID, s.New.TerminalID, sess, extra)
	}
	if res.anchorChanged {
		a.outf("  anchor  terminal %s → %s\n", res.anchorOld, res.anchorNew)
	}
	for _, k := range res.retire {
		a.outf(L("  %-7s 停用（--retire，pane 保留）\n"), k)
	}
}

// planRebind：预检 → 候选/确认提示 → 落盘完整计划 → 执行。预检失败与待确认时零 rename、零状态写入。
func (a *app) planRebind(t *Team, o rebindOpts) error {
	if msg := rebindApplicable(t, retireSet(o.retire)); msg != "" {
		return a.fail("%s", msg)
	}
	res := a.observeRebind(t, o)
	a.outRebindDiff(res)
	a.warnLaunchDrift(t, res)
	if len(res.problems) > 0 {
		for _, p := range res.problems {
			a.errf("%s", p)
		}
		a.retireHint(res)
		return a.fail(L("拒绝重绑：预检不满足，零 rename、零状态写入。"))
	}
	if len(res.needArgs) > 0 {
		a.outf("%s", L("需要显式确认（零 rename、零状态写入）：\n"))
		for _, n := range res.needNotes {
			a.outf("  - %s\n", n)
		}
		for _, k := range o.retire {
			res.needArgs = append(res.needArgs, "--retire "+k)
		}
		a.outf(L("确认后重新执行：\n  nakama rebind --team %s %s\n"), t.TeamID, strings.Join(res.needArgs, " "))
		return errExit
	}
	if o.preflight {
		a.outf("%s", L("预检通过（只读，未写入）。\n"))
		return nil
	}
	if !res.changed() {
		a.outf("%s", L("无需重绑：记录身份与名称已与 Herdr 当前观测一致（未写入）。\n"))
		return nil
	}
	plan := res.plan(fmt.Sprint(time.Now().UnixNano()))
	t.RebindPending = plan
	if err := a.save(t); err != nil {
		return err
	}
	a.outf(L("重绑计划 %s 已落盘，开始执行。\n"), plan.OpID)
	return a.executeRebind(t)
}

// resumeRebind：存在未完成计划时先整组复核，再继续。已完成的改名不重发；任何漂移即停止。
func (a *app) resumeRebind(t *Team) error {
	a.outf(L("存在未完成的重绑计划 %s：先整组复核，已完成的改名不重发。\n"), t.RebindPending.OpID)
	return a.executeRebind(t)
}

// validatePlanAgainstTeam：持久化计划与编组记录的跨字段一致性。不通过即视为损坏，不补默认值，不执行、不提交。
// 规则：每个存在的角色恰好一步，无额外或重复角色；name/pane/old identity 与记录一致；session 的补全或漂移
// 都须有对应确认；kind 与 pane 不变；锚点旧/新快照与记录一致；确认项必须对应真实的变化。
func validatePlanAgainstTeam(t *Team, p *RebindPlan) error {
	if p == nil {
		return fmt.Errorf("%s", L("计划为空"))
	}
	if p.OpID == "" || p.AnchorOld == "" || p.AnchorNew == "" {
		return fmt.Errorf("%s", L("计划缺少操作 id 或锚点快照"))
	}
	confirmed := func(k string) bool {
		for _, c := range p.Confirm {
			if c == k {
				return true
			}
		}
		return false
	}
	if err := checkRetire(t, p.Retire); err != nil {
		return err
	}
	retired := retireSet(p.Retire)
	justified := map[string]bool{}
	seen := map[string]bool{}
	for _, s := range p.Steps {
		if seen[s.Role] {
			return fmt.Errorf(L("角色 %s 重复出现"), s.Role)
		}
		if retired[s.Role] {
			return fmt.Errorf(L("角色 %s 同时被停用与重绑"), s.Role)
		}
		seen[s.Role] = true
		r := t.role(s.Role)
		if r == nil || r.Identity == nil {
			return fmt.Errorf(L("计划包含编组中不存在或未冻结的角色 %s"), s.Role)
		}
		if s.Name != r.Name || s.Pane != string(r.Pane) {
			return fmt.Errorf(L("角色 %s 的任务名或 pane 与记录不一致"), s.Role)
		}
		if s.Old != *r.Identity {
			return fmt.Errorf(L("角色 %s 的旧身份与记录不一致"), s.Role)
		}
		if s.New.PaneID != s.Pane || s.New.Kind != s.Old.Kind {
			return fmt.Errorf(L("角色 %s 的新身份改变了 pane 或 kind"), s.Role)
		}
		if s.New.Session == "" {
			return fmt.Errorf(L("角色 %s 的新 session 为空"), s.Role)
		}
		if s.Old.Session != "" && s.New.Session != s.Old.Session {
			// 没有 agent 名字的运行时（Rex）不以名字作连续性证据。
			if s.Old.TerminalID != s.New.TerminalID || (t.Runtime == "" && s.Current != s.Name) {
				return fmt.Errorf(L("角色 %s 的 session 漂移伴随 terminal 或任务名变化，证据不足"), s.Role)
			}
			if !confirmed(s.Role + ":session") {
				return fmt.Errorf(L("角色 %s 的已记录 session 被改变"), s.Role)
			}
			justified[s.Role+":session"] = true
		}
		if s.Old.Session == "" && s.New.Session != "" {
			if !confirmed(s.Role + ":session") {
				return fmt.Errorf(L("角色 %s 的 session 补全缺少确认"), s.Role)
			}
			justified[s.Role+":session"] = true
		}
	}
	for _, rn := range t.members() {
		if !seen[rn] && !retired[rn] {
			return fmt.Errorf(L("计划缺少角色 %s"), rn)
		}
	}
	an := t.Anchor
	if an.Identity != nil {
		if p.AnchorIdentityOld == nil || p.AnchorIdentityNew == nil {
			return fmt.Errorf("%s", L("锚点有 identity 但计划缺少锚点身份快照"))
		}
		old, nw := *p.AnchorIdentityOld, *p.AnchorIdentityNew
		if old != *an.Identity || p.AnchorOld != an.Identity.TerminalID {
			return fmt.Errorf("%s", L("锚点旧身份与记录不一致"))
		}
		if nw.PaneID != an.PaneID || nw.Kind != an.Identity.Kind || p.AnchorNew != nw.TerminalID {
			return fmt.Errorf("%s", L("锚点新身份与计划快照不一致"))
		}
		if nw.Session == "" && nw != old { // 新=旧（锚点已关闭）时提交不改锚点，不要求 session
			return fmt.Errorf("%s", L("锚点新 session 为空"))
		}
		if an.Identity.Session != "" && nw.Session != an.Identity.Session {
			if an.Identity.TerminalID != nw.TerminalID {
				return fmt.Errorf("%s", L("锚点 session 漂移伴随 terminal 变化，证据不足"))
			}
			if !confirmed("anchor:session") {
				return fmt.Errorf("%s", L("锚点已记录 session 被改变"))
			}
			justified["anchor:session"] = true
		}
		if an.Identity.Session == "" && nw.Session != "" {
			if !confirmed("anchor:session") {
				return fmt.Errorf("%s", L("锚点 session 补全缺少确认"))
			}
			justified["anchor:session"] = true
		}
	} else {
		if p.AnchorIdentityOld != nil || p.AnchorIdentityNew != nil {
			return fmt.Errorf("%s", L("锚点无 identity 但计划带有锚点身份快照"))
		}
		if p.AnchorOld != an.TerminalID {
			return fmt.Errorf("%s", L("锚点旧 terminal 与记录不一致"))
		}
		if p.AnchorNew != p.AnchorOld {
			if !confirmed("anchor:terminal") {
				return fmt.Errorf("%s", L("锚点 terminal 变化缺少确认"))
			}
			justified["anchor:terminal"] = true
		}
	}
	for _, c := range p.Confirm {
		if !justified[c] {
			return fmt.Errorf(L("确认项 %s 不对应计划中的真实变化"), c)
		}
	}
	return nil
}

// revalidatePlan：计划执行前与提交前的整组复核。每一步都检查（包括已 done 的步骤），锚点无论变化与否都检查。
// 当前观测必须等于计划固定的 new identity；仍为 old 时拒绝（不放行、不吸收、不把已改名的部分结果当成功）。
// final=true 为提交前复核：所有步骤的名称必须已等于计划名。
func (a *app) revalidatePlan(t *Team, final bool) error {
	p := t.RebindPending
	if msg := rebindApplicable(t, retireSet(p.Retire)); msg != "" {
		return a.fail(L("%s 计划保留，零新增 rename。"), msg)
	}
	if err := validatePlanAgainstTeam(t, p); err != nil {
		return a.fail(L("重绑计划与编组记录不一致（%v）：视为损坏，拒绝执行，不补默认值。"), err)
	}
	for i := range p.Steps {
		s := p.Steps[i]
		if _, msg := a.rebindPaneCtx(t, s.Pane); msg != "" {
			return a.fail(L("角色 %s 上下文漂移（%s）：计划保留，零新增 rename。"), s.Role, msg)
		}
		obj, ok := a.observeAgent(s.Pane)
		if !ok {
			return a.fail(L("角色 %s 无法观测：计划保留，零新增 rename。"), s.Role)
		}
		// 任何执行或恢复开始前，当前身份都必须等于计划的新身份；仍为旧身份不放行（不吸收、不视为成功）。
		if cur := identOf(obj); cur != s.New {
			if cur == s.Old {
				return a.fail(L("角色 %s 仍为旧身份（与计划新身份不同）：需重新预检或等待；计划保留，零新增 rename。"), s.Role)
			}
			return a.fail(L("角色 %s 身份与计划不符（漂移）：计划保留，零新增 rename。"), s.Role)
		}
		if msg := a.sessionEvidence(s.Role, s.Old, s.New, false); msg != "" {
			return a.fail("%s", msg)
		}
		changeable := obj.Name == "" || obj.Name == bridgeAutoName(t.CWD, s.New.TerminalID)
		switch {
		case obj.Name == s.Name || !a.named():
		case s.Result == "done" || final || !s.Rename || !changeable:
			return a.fail(L("角色 %s 任务名 %q 与计划不符（漂移）：计划保留，零新增 rename。"), s.Role, obj.Name)
		}
	}
	anchorPane, msg := a.rebindPaneCtx(t, t.Anchor.PaneID)
	if msg != "" {
		// 锚点已关闭且计划不改锚点：无可核对对象，也无可写入的变化。
		unchanged := p.AnchorNew == p.AnchorOld && (p.AnchorIdentityNew == nil || *p.AnchorIdentityNew == *p.AnchorIdentityOld)
		if unchanged && a.rt.PaneGone(t.Anchor.PaneID) {
			return nil
		}
		return a.fail(L("锚点上下文漂移（%s）：计划保留，零新增 rename。"), msg)
	}
	if t.Anchor.Identity == nil {
		if anchorPane.TerminalID != p.AnchorNew {
			return a.fail(L("锚点 terminal 与计划不符（漂移）：计划保留，不提交。"))
		}
	} else {
		obj, ok := a.observeAgent(t.Anchor.PaneID)
		if !ok || identOf(obj) != *p.AnchorIdentityNew {
			return a.fail(L("锚点身份与计划不符（漂移）：计划保留，不提交。"))
		}
		if msg := a.sessionEvidence("anchor", *p.AnchorIdentityOld, *p.AnchorIdentityNew, false); msg != "" {
			return a.fail("%s", msg)
		}
	}
	return nil
}

func (a *app) executeRebind(t *Team) error {
	if err := a.revalidatePlan(t, false); err != nil {
		return err
	}
	plan := t.RebindPending
	for i := range plan.Steps {
		s := &plan.Steps[i]
		if s.Result == "done" {
			continue
		}
		if err := a.rebindStep(t, s); err != nil {
			return err
		}
	}
	if a.hookBeforeCommit != nil {
		a.hookBeforeCommit()
	}
	if a.interrupted() {
		return errExit
	}
	if err := a.revalidatePlan(t, true); err != nil {
		return err
	}
	return a.commitRebind(t)
}

// rebindStep：改名前重读、改名、按 pane 与任务名两向复核；每一步结果落盘。
func (a *app) rebindStep(t *Team, s *RebindStep) error {
	obj, ok := a.observeAgent(s.Pane)
	if !ok || identOf(obj) != s.New {
		return a.fail(L("角色 %s 执行前身份漂移（计划与观测不同）；停止，计划保留，不重发。可人工核对后用 --discard-pending 放弃计划。"), s.Role)
	}
	if obj.Name == s.Name || !a.named() {
		// 名称已是目标（或运行时没有 agent 名字）：同一身份即视为已完成，不重发 rename。
		s.Result = "done"
		return a.save(t)
	}
	if !s.Rename {
		return a.fail(L("角色 %s 名称在计划外变为 %q；停止，计划保留。"), s.Role, obj.Name)
	}
	if obj.Name != "" && obj.Name != bridgeAutoName(t.CWD, s.New.TerminalID) {
		return a.fail(L("角色 %s 当前名称 %q 不是可改回的名称；停止，计划保留。"), s.Role, obj.Name)
	}
	if owner, st := a.rt.NameOwner(s.Name); st == "unknown" || (st == "taken" && owner != s.Pane) {
		return a.fail(L("角色 %s 的目标任务名 %s 当前不可用（%s）；零 rename，计划保留。"), s.Role, s.Name, st)
	}
	if a.hookBeforeRename != nil {
		a.hookBeforeRename(s.Role)
	}
	if a.interrupted() {
		return errExit
	}
	s.Result = "started"
	if err := a.save(t); err != nil {
		return err
	}
	if !a.rt.Rename(s.Pane, s.Name) {
		return a.fail(L("角色 %s rename 失败；计划保留（started），重新执行 rebind 对账。"), s.Role)
	}
	if a.hookAfterRename != nil {
		a.hookAfterRename(s.Role)
	}
	// rename 后两向复核：pane 上的身份与名称，以及任务名反查到同一 pane。
	o2, ok := a.observeAgent(s.Pane)
	if !ok || identOf(o2) != s.New || o2.Name != s.Name {
		return a.fail(L("角色 %s rename 后复核失败（身份或名称不同）；计划保留，不提交。"), s.Role)
	}
	if owner, st := a.rt.NameOwner(s.Name); st != "taken" || owner != s.Pane {
		return a.fail(L("角色 %s rename 后任务名未指向同一 pane；计划保留，不提交。"), s.Role)
	}
	s.Result = "done"
	return a.save(t)
}

// commitRebind：只提交已通过跨字段校验的完整计划；清除计划、team_rev+1、追加审计。
func (a *app) commitRebind(t *Team) error {
	plan := t.RebindPending
	if err := validatePlanAgainstTeam(t, plan); err != nil {
		return a.fail(L("重绑计划与编组记录不一致（%v）：拒绝提交。"), err)
	}
	for _, s := range plan.Steps {
		r := t.role(s.Role)
		id := s.New
		r.Identity = &id
		r.NativeCompactPct = a.launchedPct(s.Role, r)
		if r.PaneTerminal != "" {
			r.PaneTerminal = id.TerminalID
		}
	}
	t.Anchor.TerminalID = plan.AnchorNew
	if plan.AnchorIdentityNew != nil {
		id := *plan.AnchorIdentityNew
		t.Anchor.Identity = &id
	}
	t.Rebinds = append(t.Rebinds, rebindRecord(plan, "committed"))
	t.RebindPending = nil
	if len(plan.Retire) == 0 {
		t.TeamRev++
	} else {
		for _, k := range plan.Retire {
			r := t.role(k)
			a.warnf(L("旧 %s（%s，pane %s）已停用但未关闭：请确认它已停止写入后自行处理该 pane。"), k, r.Name, r.Pane)
			t.retire(k, "rebind")
		}
		t.markUpdate() // team_rev+1，并让在册成员待收 [TEAM_UPDATE]
	}
	if err := a.save(t); err != nil {
		return err
	}
	a.outf(L("重绑完成：编组 %s team_rev=%d，审计 %s。运行 nakama status 核对。\n"), t.TeamID, t.TeamRev, plan.OpID)
	for _, rn := range t.members() {
		if t.role(rn).TeamUpdate {
			a.outf(L("成员已变更：运行 nakama init --team %s 向在册成员投递 [TEAM_UPDATE]。\n"), t.TeamID)
			break
		}
	}
	return nil
}

// rebindRecord 把计划快照原样写入审计（不写输出片段）。
func rebindRecord(p *RebindPlan, result string) RebindRecord {
	return RebindRecord{
		OpID: p.OpID, At: p.At, Result: result, Confirm: p.Confirm, Steps: p.Steps, Retire: p.Retire,
		AnchorOld: p.AnchorOld, AnchorNew: p.AnchorNew,
		AnchorOldIdentity: p.AnchorIdentityOld, AnchorNewIdentity: p.AnchorIdentityNew,
	}
}

// discardRebind：放弃未提交的计划。只丢弃计划，不改身份记录；已完成的改名保留在 Herdr 中。
func (a *app) discardRebind(t *Team) error {
	p := t.RebindPending
	if p == nil {
		return a.fail(L("编组 %s 没有待放弃的重绑计划。"), t.TeamID)
	}
	t.Rebinds = append(t.Rebinds, rebindRecord(p, "discarded"))
	t.RebindPending = nil
	if err := a.save(t); err != nil {
		return err
	}
	a.outf(L("已放弃重绑计划 %s；身份记录未改动。重新执行 rebind 会按当前观测重新预检。\n"), p.OpID)
	return nil
}

// rebindRoleBinding 只读（status/init 共用）：
// bound = 与记录 identity 完全一致且当前任务名等于记录角色名；
// candidate = 同 pane 与 kind，且 terminal、任务名或 session 有变化；观测 session 非空，或记录 session 本就为空
// （候选，不保证 rebind 可通过预检；session 漂移也归此类，init 据此提示而非标 stale）；
// unverified = 其余（包括 identity 一致但任务名不是本角色名，以及观测 session 为空却记录非空）。
func (a *app) rebindRoleBinding(r *Role) (string, runtime.Agent) {
	if r.Identity == nil {
		return "unverified", runtime.Agent{}
	}
	pane := string(r.Pane)
	o, ok := a.rt.Agent(pane)
	if !ok {
		return "unverified", runtime.Agent{}
	}
	id, old := identOf(o), *r.Identity
	switch {
	case !id.complete() || id.PaneID != pane:
		return "unverified", o
	// Orca 没有任务名，身份完全一致即 bound。
	case id == old && (!a.named() || o.Name == r.Name):
		return "bound", o
	case id == old:
		return "unverified", o
	case id.Kind == old.Kind && (id.Session != "" || old.Session == ""):
		return "candidate", o
	}
	return "unverified", o
}

// rebindAnchorBinding 只读：锚点 pane 的 workspace/tab/cwd 仍一致时，terminal 不同即 candidate；宿主确证 pane 不存在为 closed。
func (a *app) rebindAnchorBinding(t *Team) string {
	p, msg := a.rebindPaneCtx(t, t.Anchor.PaneID)
	switch {
	case msg != "" && a.rt.PaneGone(t.Anchor.PaneID):
		return "closed"
	case msg != "":
		return "unverified"
	case p.TerminalID == t.Anchor.TerminalID:
		return "bound"
	}
	return "candidate"
}
