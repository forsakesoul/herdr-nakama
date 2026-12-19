package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/forsakesoul/nakama/internal/runtime"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

func (a *app) save(t *Team) error {
	if err := a.st.save(t); err != nil {
		return a.fail(L("状态写入失败：%v"), err)
	}
	return nil
}

// ---- 项目识别与命名 ----
// 项目短名 ≤8 + 时间戳/随机后缀，未匹配时使用 task。合法性统一在 validateNames 校验。
func (a *app) detectProject(cfg *config, cwd string) (project, error) {
	out, _ := exec.Command("git", "-C", cwd, "remote", "get-url", "origin").Output()
	repo := strings.TrimRight(string(out), "\n")
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		repo = repo[i+1:]
	}
	repo = strings.TrimSuffix(repo, ".git")
	if repo == "" {
		repo = baseName(cwd)
	}
	p, _ := cfg.project(repo)
	if p.contextFile != "" && !filepath.IsAbs(p.contextFile) {
		_, root, err := gitProject(cwd)
		if err != nil {
			root = realPath(cwd)
		}
		p.contextFile = filepath.Join(root, p.contextFile)
	}
	if p.short != "" && !prefixValid(p.short) {
		return p, a.fail(L("项目短名非法（须 ^[a-z][a-z0-9]{0,7}$）：%s"), p.short)
	}
	return p, nil
}

func baseName(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// 唯一的名称生成点：未匹配项目时补 task 缺省。
func genPrefix(short string) (string, error) {
	if short == "" {
		short = "task"
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	// 混入创建时间，保留 12hex 格式以兼容 Bridge 的任务识别规则。
	hash := sha256.Sum256([]byte(fmt.Sprintf("%d:%x", time.Now().UnixNano(), b)))
	return short + "_" + hex.EncodeToString(hash[:6]), nil
}

// parseCount 解析 1..max（或 lo..max）的人数参数；空串返回 def。
func parseCount(raw string, def, lo, hi int, flag string) (int, error) {
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf(L("%s 须为 %d-%d 的整数：%s"), flag, lo, hi, raw)
	}
	return n, nil
}

// 在任何 split 之前校验全部角色名（Herdr NAME 规则 + ≤32）；失败零副作用。
func (a *app) validateNames(prefix string, nWorkers, nAdvisors int) error {
	names := []string{roleName(prefix, "owner", 1)}
	for i := 1; i <= nWorkers; i++ {
		names = append(names, roleName(prefix, "worker", i))
	}
	for i := 1; i <= nAdvisors; i++ {
		names = append(names, roleName(prefix, "advisor", i))
	}
	for _, n := range names {
		if !nameValid(n) {
			return a.fail(L("角色名不符合 Herdr NAME 规则（小写字母开头、[a-z0-9_-]、1-32 字符）：%s"), n)
		}
	}
	return nil
}

func (a *app) ccEnvFor(eng engine) string {
	if eng.envProfile == "" {
		return a.ccEnvFile
	}
	return asStr(a.ccEnvFiles[eng.envProfile])
}

// 引擎运行前置：pi 需 provider、ccenv 需可读普通 env 文件。
func (a *app) requireEngine(raw string) bool {
	eng, ok := parseEngine(raw)
	if !ok {
		return false
	}
	if a.isOrca() && !eng.orcaSupported() {
		a.errf(L("Orca 首版只支持 codex 与 cc/ccenv（claude）引擎：%s。"), raw)
		return false
	}
	switch eng.launcher {
	case "pi":
		if a.piProvider == "" {
			a.errf(L("pi 引擎缺少 provider：请在 config.local.json 的 default_profile.pi_provider 填写（私有，勿入库）。"))
			return false
		}
	case "ccenv":
		envFile := a.ccEnvFor(eng)
		if !readableFile(envFile) {
			if eng.envProfile != "" {
				a.errf(L("ccenv 的 env 文件（default_profile.cc_env_files.%s）不是普通可读文件：%s"), eng.envProfile, envFile)
			} else {
				a.errf(L("ccenv 的 env 文件（default_profile.cc_env_file）不是普通可读文件：%s"), envFile)
			}
			return false
		}
	}
	return true
}

// ---- 副作用：split / launch，均先写 pending ----
func (a *app) runSplit(t *Team, rn, base, dir string) (string, error) {
	if a.interrupted() {
		return "", errExit
	}
	// 新 pane 只能开在锚点当前 tab 内：split 前核对 base（零副作用拒绝），split 后再核对新 pane（UNKNOWN 停止）。
	if b, ok := a.rt.Pane(base); !ok {
		a.errf(L("无法读取 base pane %s 的 workspace/tab；拒绝 split。"), base)
		return "", errExit
	} else if msg := tabMismatch(t, b); msg != "" {
		a.errf("%s", msg)
		return "", errExit
	}
	t.setPending(rn, "split", "NOT_SENT")
	if err := a.save(t); err != nil {
		return "", err
	}
	unknown := func() error { t.Pending.Delivery = "UNKNOWN"; _ = a.save(t); return errExit }
	np, ok := a.rt.Split(base, dir, a.anchor.CWD)
	if !ok {
		return "", unknown()
	}
	pane := np.PaneID
	if pane == "" {
		return "", unknown()
	}
	// pane ID 已发生但尚未证实同 tab：保持 UNKNOWN 落盘，中断后的重跑由 pendingGuard 停止，不会把它当作已确认的 SENT。
	t.role(rn).Pane = NullStr(pane)
	t.Pending.Delivery = "UNKNOWN"
	if err := a.save(t); err != nil {
		return "", err
	}
	if a.hookAfterSplitPersist != nil && a.hookAfterSplitPersist(pane) {
		return "", errExit
	}
	// split 后记录该 pane 的 terminal_id，作为首次冻结的连续性证据，同时核对 tab。
	g, ok := a.rt.Pane(pane)
	if !ok {
		a.errf(L("split 后无法读取 pane %s 的 terminal_id"), pane)
		return "", unknown()
	}
	if msg := tabMismatch(t, g); msg != "" {
		a.errf("%s", msg)
		return "", unknown()
	}
	term := g.TerminalID
	if term == "" {
		a.errf(L("split 后 pane %s 缺少 terminal_id"), pane)
		return "", unknown()
	}
	t.role(rn).PaneTerminal = term
	t.Pending = nil
	// 标签只用于显示：建 pane 时标成成员键（O1/A1…/W1…），之后不再改，失败不影响编组。
	if !a.rt.Label(pane, rn) {
		a.warnf(L("无法把 pane %s 的标签设为 %s（只影响显示）。"), pane, rn)
	}
	return pane, a.save(t)
}

// tabMismatch：pane 必须与锚点记录处于同一 workspace/tab；记录缺失即拒绝（不因无记录而放行）。空串表示通过。
func tabMismatch(t *Team, p runtime.Pane) string {
	if t.Anchor.WorkspaceID == "" || t.Anchor.TabID == "" {
		return L("编组缺少锚点 workspace/tab 记录，无法证明新 pane 位于锚点 tab 内；拒绝。")
	}
	if p.WorkspaceID != t.Anchor.WorkspaceID || p.TabID != t.Anchor.TabID {
		return fmt.Sprintf(L("pane %s 不在锚点所在的 workspace/tab 内（记录 %s/%s，当前 %s/%s）；拒绝。"),
			p.PaneID, t.Anchor.WorkspaceID, t.Anchor.TabID, p.WorkspaceID, p.TabID)
	}
	return ""
}

// 仅「启动前 agent_pane_busy」可有界重试（最多 6 次）。
// agent_not_ready 表示启动时卡在授权对话框：名字已保留，视为已启动，由取证阶段的 authGate 等待。
func (a *app) startAgent(name, kind, pane string, extra []string) error {
	for attempt := 1; ; attempt++ {
		if attempt > 1 && a.interrupted() {
			return errExit
		}
		switch a.rt.StartOnce(name, kind, pane, extra) {
		case runtime.StartStarted:
			return nil
		case runtime.StartFailed:
			return errExit
		}
		if attempt >= 6 {
			return errExit
		}
		if attempt == 1 {
			fmt.Fprintln(a.stderr, L("目标 shell 暂不可用，最多等待重试 5 秒。"))
		}
		sleepFor(a.poll)
	}
}

// 启动后的授权等待上限（NAKAMA_START_WAIT_SECONDS，缺省 600 秒）。
func startWait() time.Duration {
	if n, err := strconv.Atoi(os.Getenv("NAKAMA_START_WAIT_SECONDS")); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return 600 * time.Second
}

// 返回实际注入的原生自动压缩比例（0 表示未注入）。
func (a *app) launch(raw, name, pane, kind string) (int, error) {
	eng, _ := parseEngine(raw)
	pct := launchCompactPct(thresholdKey(kind, raw), raw)
	if !a.manualLaunch(eng) {
		return eng.injectedPct(pct), a.startAgent(name, eng.kind(), pane, eng.startArgs(pct))
	}
	// env 文件路径会出现在 pane 命令文本中（不是密钥）；其内容绝不拼入命令/状态/prompt/日志。
	if !a.rt.Run(pane, eng.paneCommand(a.piProvider, a.ccEnvFor(eng), pct)) {
		return 0, errExit
	}
	return eng.injectedPct(pct), nil
}

func (a *app) runLaunch(t *Team, rn string) error {
	if a.interrupted() {
		return errExit
	}
	r := t.role(rn)
	t.setPending(rn, "run", "NOT_SENT")
	if err := a.save(t); err != nil {
		return err
	}
	unknown := func() error { t.Pending.Delivery = "UNKNOWN"; _ = a.save(t); return errExit }
	n, err := a.launch(r.Engine, r.Name, string(r.Pane), kindOf(rn))
	if err != nil {
		return unknown()
	}
	r.Launched, r.NativeCompactPct = true, n
	t.Pending.Step, t.Pending.Delivery = "identity", "NOT_SENT"
	if err := a.save(t); err != nil {
		return err
	}
	if !a.captureIdentity(t, rn) {
		// 取证失败：角色未冻结，标 UNKNOWN 并停止（不重发）。
		return unknown()
	}
	t.Pending = nil
	return a.save(t)
}

// pending 非空且 delivery != SENT → 无法确认副作用，标 UNKNOWN，停止不重发。返回 true=可继续。
func (a *app) pendingGuard(t *Team) bool {
	if t.Pending == nil || t.Pending.Step == "" {
		return true
	}
	if t.Pending.Delivery == "SENT" {
		t.Pending = nil
		return a.save(t) == nil
	}
	// 启动后的取证只读、不是副作用：上次没取到（识别慢、对话框超时）就再取一次，取到即可继续。
	if t.Pending.Step == "identity" && t.role(t.Pending.Role) != nil && a.captureIdentity(t, t.Pending.Role) {
		t.Pending = nil
		return a.save(t) == nil
	}
	if t.Pending.Step == "rex_resume" {
		a.warnf(L("角色 %s 的 Rex 恢复未确认（rex_resume）：不重发、不 init。到该 block 核对；确认已恢复则重跑 rebind 对账。"), t.Pending.Role)
		return false
	}
	d := t.Pending.Delivery
	if d == "" {
		d = "UNKNOWN"
	}
	a.warnf(L("检测到未确认的副作用：role=%s step=%s delivery=%s。不重发；请人工 get/read 核对后处理。"), t.Pending.Role, t.Pending.Step, d)
	t.Pending.Delivery = "UNKNOWN"
	_ = a.save(t)
	return false
}

func (a *app) printNext(t *Team) {
	a.outf("NEXT:\n")
	for _, key := range t.members() {
		r := t.role(key)
		pane := string(r.Pane)
		if pane == "" {
			pane = "?"
		}
		a.outf("- %s %s pane %s：%s\n", kindOf(key), key, pane, a.hint(r.Engine))
	}
	a.outf("%s", L("- 运行 nakama init 完成绑定与初始化\n"))
}

func (a *app) hint(raw string) string {
	if eng, ok := parseEngine(raw); ok {
		return eng.hint()
	}
	return ""
}

// ---- up ----
func (a *app) cmdUp(args []string, pickedScope *projectScope) error {
	var related bool
	var cliOwner, cliWorker, cliAdvisor, cliWorkers, cliAdvisors, cliPane, cliCwd, cliRoles, cliHandoff string
	// seen 记录参数是否出现（含空值）：显式空值与缺省必须区分，否则 --handoff '' 会退化成普通 up。
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		dst := map[string]*string{"--owner": &cliOwner, "--worker": &cliWorker, "--advisor": &cliAdvisor,
			"--workers": &cliWorkers, "--advisors": &cliAdvisors, "--pane": &cliPane, "--cwd": &cliCwd,
			"--roles": &cliRoles, "--handoff": &cliHandoff}[arg]
		switch {
		case arg == "-h" || arg == "--help":
			a.outf("%s", L("用法：nakama up [--related] [--owner E] [--worker E] [--workers N] [--advisor E|none] [--advisors N] [--roles ow|oaw|…] [--handoff FILE|-] [--pane P] [--cwd C]\n"))
			return nil
		case arg == "--related":
			related = true
		case dst == nil:
			return a.fail(L("未知参数：%s"), arg)
		case i+1 >= len(args):
			return a.fail(L("参数 %s 缺少取值"), arg)
		default:
			if (arg == "--roles" || arg == "--handoff") && seen[arg] {
				return a.fail(L("参数 %s 只能给一次"), arg)
			}
			seen[arg] = true
			i++
			*dst = args[i]
		}
	}
	// 交接与角色组合在任何锁、split 之前解析：参数或内容错误零副作用。
	roleA := 0
	if seen["--roles"] {
		w, adv, err := parseRoles(cliRoles)
		if err != nil {
			return a.fail("%v", err)
		}
		if seen["--workers"] || seen["--advisors"] {
			return a.fail(L("--roles 不能与 --workers / --advisors 同用。"))
		}
		if adv > 0 && cliAdvisor == "none" {
			return a.fail(L("--roles 含 a 时不能使用 --advisor none。"))
		}
		if adv == 0 && cliAdvisor != "" && cliAdvisor != "none" {
			return a.fail(L("--roles 不含 a 时不能指定 --advisor %s。"), cliAdvisor)
		}
		roleA = adv
		cliWorkers, cliAdvisors = strconv.Itoa(w), strconv.Itoa(adv)
	}
	// 只做纯校验；读取 stdin/文件放到确认没有已有组之后，已有组拒绝时不阻塞在输入上。
	handoffSet := seen["--handoff"]
	if handoffSet && cliHandoff == "" {
		return a.fail(L("交接内容为空，拒绝建组"))
	}
	var handoffRaw []byte
	cfg, err := loadConfig()
	if err != nil {
		return a.fail("%v", err)
	}
	if _, err := cfg.compactPct(); err != nil {
		return a.fail("%v", err)
	}
	if _, err := cfg.modelWindows(); err != nil {
		return a.fail("%v", err)
	}
	// pick 已在选择界面里选定运行时并核验锚点；Orca 不经 pick 建组。
	if pickedScope == nil {
		if err := a.selectHost(); err != nil {
			return err
		}
	}
	if err := a.normalizeAnchor(cliPane, cliCwd); err != nil {
		return err
	}
	a.piProvider, a.ccEnvFile, a.ccEnvFiles = cfg.piProvider(), cfg.ccEnvFile(), cfg.ccEnvFiles()

	reuse := func(existing string) error {
		if pickedScope != nil {
			return a.fail(L("该 pane 已有编组 %s，选择界面不恢复/不换模型。"), existing)
		}
		if seen["--roles"] || handoffSet {
			return a.fail(L("该 pane 已有编组 %s 或其半组；--roles / --handoff 不接收新任务。半组恢复请用不带新参数的 up。"), existing)
		}
		if related {
			a.outf("%s", L("--related 仅在新建编组时生效；已有组沿用建组时的范围。\n"))
		}
		return a.upExisting(existing)
	}
	if existing := a.st.findByAnchor(a.anchor.PaneID); existing != "" {
		if pickedScope == nil {
			stop := a.watchSignals()
			defer stop()
			defer a.unlockAll() // 先于 stop 执行：锁释放之前信号仍被接管
		}
		return reuse(existing)
	}
	// 输入阶段（交互询问、--handoff - 读 stdin）保持默认信号处理：中断即零副作用退出；--handoff - 时不再交互。
	if seen["--roles"] && !(handoffSet && cliHandoff == "-") && stdinIsTTY() {
		if err := a.askRoleEngines(cfg, roleA > 0, &cliOwner, &cliWorker, &cliAdvisor); err != nil {
			return err
		}
	}
	if handoffSet {
		raw, err := readHandoffSource(cliHandoff, os.Stdin)
		if err != nil {
			return a.fail("%v", err)
		}
		handoffRaw = raw
	}
	// 执行期：从这里起接管信号直到命令结束（含 autoInit 重取的锁）。pick 的 guarded 已自行接管。
	if pickedScope == nil {
		stop := a.watchSignals()
		defer stop()
		defer a.unlockAll() // 先于 stop 执行
	}
	proj, err := a.detectProject(cfg, a.anchor.CWD)
	if err != nil {
		return err
	}
	scope := pickedScope
	if scope == nil {
		found, err := lookupProject(a.anchor.CWD)
		if err != nil {
			return a.fail("%v", err)
		}
		scope = &found
		fmt.Fprint(a.stderr, scope.hint())
	}
	projectText, err := scope.contextText(a, cfg, proj, related)
	if err != nil {
		return err
	}
	// 声明了上下文文件却读不到：在任何 split/run 之前拒绝，不留下注定 init 失败的半成品组。
	if projectText == nil && proj.contextFile != "" && !readableFile(proj.contextFile) {
		return a.fail(L("声明的上下文文件不可读：%s；停止（未创建任何 pane）。"), proj.contextFile)
	}
	// 锁序统一 anchor → team：新建组也必须在发布可发现状态前持有 team 锁。
	if err := a.lock("anchor-"+a.anchor.PaneID, "up"); err != nil {
		return err
	}
	if existing := a.st.findByAnchor(a.anchor.PaneID); existing != "" {
		return reuse(existing)
	}

	if ids := a.st.findByPane(a.anchor.PaneID); len(ids) > 0 {
		return a.fail(L("该 pane 是编组 %s 的成员。请在空闲 pane 新建编组。"), strings.Join(ids, ", "))
	}
	ownerEng, err := cfg.pickEngine("owner", cliOwner)
	if err != nil {
		return a.fail("%v", err)
	}
	workerEng, err := cfg.pickEngine("worker", cliWorker)
	if err != nil {
		return a.fail("%v", err)
	}
	if _, ok := parseEngine(ownerEng); !ok {
		return a.fail(L("无法识别 Owner 引擎：%s"), ownerEng)
	}
	if _, ok := parseEngine(workerEng); !ok {
		return a.fail(L("无法识别 Worker 引擎：%s"), workerEng)
	}
	nWorkers, err := parseCount(cliWorkers, 1, 1, maxPerRole, "--workers")
	if err != nil {
		return a.fail("%v", err)
	}
	// 数量解析先于 advisor 引擎：--advisors 0 与 --advisor none 都不解析 advisor 引擎。
	nAdvisors, err := parseCount(cliAdvisors, -1, 0, maxPerRole, "--advisors")
	if err != nil {
		return a.fail("%v", err)
	}
	if cliAdvisor == "none" && nAdvisors > 0 {
		return a.fail(L("--advisor none 与 --advisors %d 不能同时使用。"), nAdvisors)
	}
	advisorEng := ""
	if cliAdvisor != "none" && nAdvisors != 0 {
		if advisorEng, err = cfg.pickEngine("advisor", cliAdvisor); err != nil {
			return a.fail("%v", err)
		}
		if advisorEng == "none" {
			advisorEng = ""
		}
		if _, ok := parseEngine(advisorEng); advisorEng != "" && !ok {
			return a.fail(L("无法识别 Advisor 引擎：%s"), advisorEng)
		}
	}
	if nAdvisors < 0 {
		// 未指定时：advisor 引擎非 none 缺省 1 个，否则 0 个。
		nAdvisors = 0
		if advisorEng != "" {
			nAdvisors = 1
		}
	}
	if nAdvisors > 0 && advisorEng == "" {
		return a.fail(L("--advisors %d 需要 Advisor 引擎：请用 --advisor 指定，或在 config.local.json 配置 default_profile.advisor。"), nAdvisors)
	}

	// 名称先行：唯一生成点 + 任何 split 之前的 NAME 校验（失败零副作用）。
	prefix, err := genPrefix(proj.short)
	// 编组 id 在两个 store 间也必须唯一，否则 --team 无法定位（bindTeam 对同名拒绝）。
	for i := 0; err == nil && a.st.anyExists(prefix); i++ {
		if i >= 5 {
			err = errExit
			break
		}
		prefix, err = genPrefix(proj.short)
	}
	if err != nil {
		return a.fail(L("无法生成 run id。"))
	}
	if err := a.validateNames(prefix, nWorkers, nAdvisors); err != nil {
		return err
	}
	for _, c := range []struct{ label, eng string }{{"Owner", ownerEng}, {"Worker", workerEng}, {"Advisor", advisorEng}} {
		if c.eng != "" && !a.requireEngine(c.eng) {
			return a.fail(L("%s 引擎前置不满足，停止（未创建任何 pane）。"), c.label)
		}
	}
	if err := a.lock("team-"+prefix, "up"); err != nil {
		return err
	}

	files, err := readRuleFiles(filepath.Dir(a.protocolPath()), ruleNames...)
	if err == nil {
		files, err = renderRules(a.st.runtime, filepath.Dir(a.protocolPath()), files)
	}
	if err != nil {
		return a.fail("%v", err)
	}
	t := &Team{
		TeamID: prefix, Prefix: prefix,
		Anchor: Anchor{PaneID: a.anchor.PaneID, WorkspaceID: a.anchor.WorkspaceID, TabID: a.anchor.TabID, CWD: a.anchor.CWD},
		CWD:    a.anchor.CWD, TeamRev: 1, ProtocolVersion: files.protocolSHA(), RulesSHA256: files.digest(), Phase: "starting",
		Runtime: a.st.runtime,
	}
	t.addRole(ownerKey, &Role{Name: roleName(prefix, "owner", 1), Engine: ownerEng, Instance: 1})
	for i := 1; i <= nWorkers; i++ {
		t.addRole(memberKey("worker", i), &Role{Name: roleName(prefix, "worker", i), Engine: workerEng, Instance: i})
	}
	for i := 1; i <= nAdvisors; i++ {
		t.addRole(memberKey("advisor", i), &Role{Name: roleName(prefix, "advisor", i), Engine: advisorEng, Instance: i})
	}
	if projectText != nil {
		t.Context, err = a.st.projectSnapshot(prefix, projectText, proj.trigger)
		if err != nil {
			return a.fail("%v", err)
		}
	} else if proj.contextFile != "" {
		ctxSha := ""
		if readableFile(proj.contextFile) {
			ctxSha, _ = sha256File(proj.contextFile)
		}
		t.Context = &Context{File: proj.contextFile, Trigger: proj.trigger, Sha256: ctxSha}
	}
	// 同 id 的旧组可能遗留标记、凭据与快照（down 后 id 可复用）：新组先清掉，再按需写入本次交接。
	if err := a.clearHandoffFiles(prefix); err != nil {
		return a.fail("%v", err)
	}
	if handoffRaw != nil {
		if err := a.stageHandoff(prefix, handoffRaw, t.TeamRev); err != nil {
			return a.fail(L("交接快照写入失败：%v"), err)
		}
	}
	if err := a.st.saveRules(prefix, files); err != nil {
		_ = a.clearHandoffFiles(prefix)
		if projectText != nil {
			os.Remove(t.Context.File)
		}
		return a.fail("%v", err)
	}
	if err := a.save(t); err != nil {
		os.Remove(a.st.ruleFile(prefix))
		if projectText != nil {
			os.Remove(t.Context.File)
		}
		_ = a.clearHandoffFiles(prefix)
		return err
	}
	if err := a.captureAnchorIdentity(t); err != nil {
		return err
	}
	if err := a.createTaskDir(t); err != nil {
		return err
	}

	adv := advisorEng
	if adv == "" {
		adv = L("无")
	}
	a.outf("== Team: owner=%s worker=%s advisor=%s ==\n", ownerEng, workerEng, adv)

	if _, err := a.runSplit(t, ownerKey, a.anchor.PaneID, "right"); err != nil {
		return a.fail(L("Owner pane 创建失败。核对后重跑 up。"))
	}
	for _, key := range t.membersOf("worker") {
		if err := a.splitMember(t, key); err != nil {
			return a.fail(L("Worker pane 创建失败。核对后重跑 up。"))
		}
	}
	for _, key := range t.membersOf("advisor") {
		if err := a.splitMember(t, key); err != nil {
			return a.fail(L("Advisor pane 创建失败。核对后重跑 up。"))
		}
	}
	t.Phase = "panes_ready"
	if err := a.save(t); err != nil {
		return err
	}

	if err := a.runLaunch(t, ownerKey); err != nil {
		return a.fail(L("Owner 启动失败。核对 get/read 后重跑 up 继续。"))
	}
	for _, key := range t.membersOf("advisor") {
		if err := a.runLaunch(t, key); err != nil {
			return a.fail(L("Advisor 启动失败。核对 get/read 后重跑 up 继续。"))
		}
	}
	for _, key := range t.membersOf("worker") {
		if err := a.runLaunch(t, key); err != nil {
			return a.fail(L("Worker 启动失败。核对 get/read 后重跑 up 继续。"))
		}
	}
	t.Phase = "launched"
	if err := a.save(t); err != nil {
		return err
	}

	a.outf("\nNEXT:\n")
	for _, key := range t.members() {
		a.outf("- %s %s pane %s：%s\n", kindOf(key), key, t.role(key).Pane, a.hint(t.role(key).Engine))
	}
	switch {
	case a.isOrca():
		// init 的身份观测要求该终端出现在 orca agent list 中（runtime/orca Agent）。
		a.outf("%s", L("- 等各角色 agent 出现在 Orca 的 agent list（orca agent list）后运行 nakama init\n"))
	case a.isRex():
		// init 的身份观测要求该 block 上有引擎上报的状态（runtime/rex Agent）。
		a.outf("%s", L("- 等各角色 agent 在 Rex 中上报状态（rex block call <block> program_status）后运行 nakama init\n"))
	default:
		a.outf("%s", L("- cc/ccenv/pi 需等 Herdr 识别（herdr agent list）后运行 nakama init\n"))
	}
	return a.autoInit(cfg, t, handoffSet)
}

// auto_init 打开时接着初始化；带 --handoff 时强制初始化（交接只能在 READY 后投递）。
// init 自己取 team 锁，而本插件的锁不可重入，所以先放掉建组 / 变更持有的锁。
func (a *app) autoInit(cfg *config, t *Team, force bool) error {
	if !force && !cfg.autoInit() {
		return nil
	}
	a.unlockAll()
	return a.cmdInit([]string{"--team", t.TeamID})
}

// 已存在编组：在 team 锁内重读状态后再决策。
func (a *app) upExisting(id string) error {
	if err := a.lock("team-"+id, "up"); err != nil {
		return err
	}
	t, err := a.st.load(id)
	if err != nil {
		return a.fail("%v", err)
	}
	if err := a.checkAnchorServer(t); err != nil {
		return err
	}
	if !a.pendingGuard(t) {
		return a.fail(L("编组 %s 有未确认副作用（UNKNOWN），停止；请人工 get/read 核对，不重发。"), id)
	}
	if t.Phase == "starting" || t.Phase == "panes_ready" {
		// 恢复会产生新的 split/启动，先核对冻结的 protocol/context hash，漂移则零副作用拒绝。
		if err := a.checkVersions(t); err != nil {
			return err
		}
		return a.resumeHalf(t)
	}
	if t.Phase == "changing" {
		if err := a.checkVersions(t); err != nil {
			return err
		}
		return a.resumeChange(t)
	}
	a.outf(L("已存在本 anchor 的编组 %s（phase=%s）；不重复创建。\n"), id, t.Phase)
	a.printNext(t)
	return nil
}

// 已建且已启动的角色身份核验；任一失败返回 false。
func (a *app) verifyBuiltRoles(t *Team) bool {
	ok := true
	for _, rn := range t.members() {
		r := t.role(rn)
		if r.Pane == "" || !r.Launched {
			continue
		}
		eng, _ := parseEngine(r.Engine)
		var msg string
		if a.manualLaunch(eng) {
			msg = a.verifyFirstFreeze(t, rn)
		} else {
			_, msg = a.verifyIdentity(t, rn, r.Identity, false)
		}
		if msg != "" {
			a.errf("%s", msg)
			ok = false
		}
	}
	return ok
}

// 半组恢复（phase=starting）：已建角色身份核验通过 → 只补缺失步骤；否则拒绝。
// 仅确证 agent_not_found 才视 idle；occupied/unknown 在 run/start 前拒绝并保留原始分类。
func (a *app) resumeHalf(t *Team) error {
	if !a.verifyBuiltRoles(t) {
		return a.fail(L("半组状态不安全（已建角色身份核验失败）。人工核验步骤：对每个角色执行 herdr agent get/read，确认 pane/实例后重建或重新 up；不自动继续。"))
	}
	for _, key := range t.members() {
		if err := a.ensureRole(t, key); err != nil {
			return err
		}
	}
	t.Phase = "launched"
	if err := a.save(t); err != nil {
		return err
	}
	a.outf("%s", L("半组恢复完成（继续缺失步骤，不重复已建角色）。\n"))
	a.printNext(t)
	return nil
}

// 补齐单个角色的缺失步骤（split / 启动）；半组恢复与编组变更（add / swap）共用。
// splitMember 为 Worker / Advisor 成员创建 pane。布局：Worker 从锚点（或同类中键序在其之前、最后一个已有 pane 的成员）向下；
// Advisor 从 Owner（或同类前一个已有 pane 的成员）向下。Owner 固定从锚点右侧创建。
func (a *app) splitMember(t *Team, key string) error {
	kind := kindOf(key)
	base := a.anchor.PaneID
	// 锚点已关闭时，Worker 若没有前序同类成员，改从 Owner 向下。
	if kind == "advisor" || (kind == "worker" && a.anchorGone) {
		if base = string(t.owner().Pane); base == "" {
			return a.fail(L("半组恢复失败：%s 需要先有 owner pane。人工核验后重建。"), key)
		}
	}
	for _, k := range t.membersOf(kind) {
		if keyInstance(k) >= keyInstance(key) {
			break
		}
		if p := string(t.role(k).Pane); p != "" {
			base = p
		}
	}
	if !a.requireEngine(t.role(key).Engine) {
		return a.fail(L("半组恢复失败：%s 引擎前置不满足。"), key)
	}
	dir := "down"
	if kind == "owner" {
		dir = "right"
	}
	_, err := a.runSplit(t, key, base, dir)
	return err
}

// 补齐单个成员的缺失步骤（split / 启动）；半组恢复与编组变更（add / swap）共用。key 为成员键。
func (a *app) ensureRole(t *Team, key string) error {
	r := t.role(key)
	created := false
	if r.Pane == "" {
		if err := a.splitMember(t, key); err != nil {
			return a.fail(L("半组恢复：%s split 失败。核对后重跑 up。"), key)
		}
		created = true
	}
	if !r.Launched {
		if !created {
			if state, code := a.rt.Occupancy(string(r.Pane)); state != "idle" {
				if code == "" {
					code = "n/a"
				}
				return a.fail(L("半组恢复：%s pane %s 占用状态=%s（原始分类 %s）；拒绝启动，请人工核对。"), key, r.Pane, state, code)
			}
		}
		if !a.requireEngine(r.Engine) {
			return a.fail(L("半组恢复失败：%s 引擎前置不满足。"), key)
		}
		if err := a.runLaunch(t, key); err != nil {
			return a.fail(L("半组恢复：%s 启动失败。核对 get/read 后重跑 up。"), key)
		}
	}
	return nil
}

// ---- 版本核对（init 前）：protocol 与 context 的 sha256 必须等于记录值；不自动改 hash ----
func (a *app) checkVersions(t *Team) error { return a.checkVersionsFor(t, false) }

// rules 失败时提醒当前成员停写，保留具体原因与恢复命令。
func (a *app) checkVersionsFor(t *Team, rules bool) error {
	drift := func(err error) error {
		if rules {
			return a.fail(L("编组的规则与已安装插件或上下文文件不一致或不可读：本会话应停止写入并报告用户。%v"), err)
		}
		return a.fail("%v", err)
	}
	if _, err := a.rulesFor(t); err != nil {
		return drift(err)
	}
	for _, ctx := range t.contextFiles() {
		if _, err := ctx.verifiedBody(); err != nil {
			return drift(err)
		}
	}
	return nil
}

// ---- init ----
func (a *app) cmdInit(args []string) error {
	var cliTeam, cliPane, cliCwd, cliWaitIdle string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		dst := map[string]*string{"--team": &cliTeam, "--pane": &cliPane, "--cwd": &cliCwd, "--wait-idle": &cliWaitIdle}[arg]
		switch {
		case arg == "-h" || arg == "--help":
			a.outf("%s", L("用法：nakama init --team <id> [--pane P] [--cwd C]\n"))
			return nil
		case dst == nil:
			return a.fail(L("未知参数：%s"), arg)
		case i+1 >= len(args):
			return a.fail(L("参数 %s 缺少取值"), arg)
		default:
			i++
			*dst = args[i]
		}
	}
	id, err := a.resolveTeam(cliTeam, cliPane, cliCwd)
	if err != nil {
		return err
	}
	// 后台补投的子进程：锁外等待待投成员空闲，再走正常 init（取锁、重读、身份与门禁不变）。
	if cliWaitIdle != "" {
		d, perr := time.ParseDuration(cliWaitIdle)
		if perr != nil || d <= 0 || d > maxWaitIdle {
			return a.fail(L("--wait-idle 时长须为 1s–60m，如 30m：%s"), cliWaitIdle)
		}
		rel, ok := a.tryWaiter("team-update-" + id)
		if !ok {
			// 已有等待者持有该编组的锁，本进程静默退出。
			a.outf("%s\n", fmt.Sprintf(L("编组 %s 已有后台补投等待者，不重复等待。"), id))
			return nil
		}
		defer rel()
		if why := a.waitTeamUpdates(id, d); why != "" {
			return a.fail(L("[TEAM_UPDATE] 后台等待未完成（%s）：未投递，待人工核对后重跑 init。"), why)
		}
	}
	if err := a.lock("team-"+id, "init"); err != nil {
		return err
	}
	t, err := a.st.load(id)
	if err != nil {
		return a.fail("%v", err)
	}
	if t.RebindPending != nil {
		return a.fail(L("编组 %s 有未完成的 rebind 计划；先重跑 rebind 对账，或 rebind --discard-pending 放弃后再 init。"), id)
	}
	if !a.pendingGuard(t) {
		return a.fail(L("编组 %s 有未确认副作用（UNKNOWN），不重发；请人工 get/read 核对。"), id)
	}
	if t.Phase == "changing" {
		return a.fail(L("编组 %s 的变更尚未完成（phase=changing）；先重跑 add / swap 或 up 补齐，再 init。"), id)
	}
	if err := a.checkVersions(t); err != nil {
		return err
	}
	if err := a.checkAnchorServer(t); err != nil {
		if a.rebindAnchorBinding(t) == "candidate" {
			a.errf(L("锚点 terminal 已变化（同 workspace/tab/cwd，可能是 Herdr 重启后）；候选（不保证可重绑）：可能需要显式 rebind --team %s，请先 --preflight 核对。未写入状态。"), id)
		}
		return err
	}
	// 从角色 pane 自动选组时，先证明调用者仍是该组的对应角色实例；任何角色的 rename/prompt 之前只读拒绝。
	if cliTeam == "" && t.Anchor.PaneID != a.anchor.PaneID {
		if msg := a.verifyCallerRole(t, a.anchor.PaneID); msg != "" {
			return a.fail("%s", msg)
		}
	}
	a.rt.Refresh()

	overall := true
	membersOK := true // 角色循环里的失败（stale、candidate、身份不一致）阻止 READY；任务目录与 TEAM_UPDATE 只影响退出码
	switch taskDirState(t) {
	case "missing":
		// 目录丢了就没有台账可核对：重建空目录并出声，不假装旧 req 还在。
		if err := a.createTaskDir(t); err != nil {
			return err
		}
		a.outf(L("已重建任务目录 %s（原有台账与正文已丢失）。\n"), t.TaskDir)
	case "not_dir":
		a.errf(L("任务目录 %s 存在但不是真实目录（可能是符号链接）；不处理，请人工核对。"), t.TaskDir)
		overall = false
	}
	for _, rn := range t.initOrder() {
		r := t.role(rn)
		if r.Inited {
			// 已 inited 角色跳过投递前先做只读身份复核；不一致标 stale，不重发。
			// stale 只在此置位、从不自动清除：身份碰巧再次匹配也不能证明中间没被替换过。
			if r.Stale {
				overall, membersOK = false, false
				a.errf(L("%s 已标记 stale；不重发，请人工核对（重新 up 新组）。"), rn)
				continue
			}
			obj, msg := a.verifyIdentity(t, rn, r.Identity, false)
			if msg != "" {
				if filled, ok := fillSession(*r.Identity, identOf(obj)); ok {
					r.Identity, msg = &filled, ""
				}
			}
			if msg != "" {
				// 重启后的候选只提示、不标 stale：stale 会阻断 rebind，且 stale 从不自动清除。
				if label, _ := a.rebindRoleBinding(r); label == "candidate" {
					overall, membersOK = false, false
					a.errf(L("%s 的 pane 与 kind 仍匹配，但 terminal、任务名或 session 已变化（可能是 Herdr 重启或 Agent 换会话后）；候选（不保证可重绑）：可能需要显式 rebind --team %s，请先 --preflight 核对。未写入状态，不重发。"), rn, id)
					continue
				}
				overall, membersOK = false, false
				r.Stale = true
				a.errf(L("%s 已初始化但身份复核不一致（stale）；不重发，请人工核对。"), rn)
			}
			if err := a.save(t); err != nil {
				return err
			}
			continue
		}
		// 首个未初始化角色失败即中止：不对其余角色继续投递（与旧 set -e 行为一致）。
		switch a.initRole(t, rn) {
		case 0:
		case 1:
			return a.fail(L("%s 初始化已投递未确认（UNKNOWN）。核对后处理，不重复初始化。"), rn)
		default:
			return errExit
		}
	}

	// 新角色就绪后才通知其余角色；未能投递的保留标记，下次 init 再投。
	// 仅因对端忙而延后（deferred）不影响退出码，但保留交接待投，待标记投完再交接。
	updatesDeferred, updatesFailed := a.deliverTeamUpdates(t)
	if updatesFailed {
		overall = false
	}
	updatesPending := updatesDeferred || updatesFailed
	// 只因对端忙而延后时才后台等待重跑；子进程自身不再派生，避免循环。派生放在函数末尾，编组锁仍由本进程持有直到全部完成。
	retryDeferred := updatesDeferred && !updatesFailed && cliWaitIdle == ""

	// TEAM_UPDATE 通知待投不影响 phase：成员均稳定即 initialized，待投项由标记保留、下次 init 再投。
	ready := membersOK && t.membersStable()
	waiting, _ := a.handoffExists(id)
	if ready {
		t.Phase = "initialized"
		if err := a.save(t); err != nil {
			return err
		}
		if waiting {
			// 交接仍待投：不邀请手工开始，投递结果见下方。
			a.outf("%s", L("\nREADY: 编组初始化完成；首个任务交接待投，结果见下方。\n"))
		} else {
			a.outf("%s", L("\nREADY: 编组初始化完成。点击 Owner pane 开始任务。\n"))
		}
		if updatesPending && !a.interrupted() {
			a.teamUpdateHint(t)
		}
		// 交接只在 READY、无待确认副作用且 TEAM_UPDATE 已全部投出时投递；未投递则标记保留，由下次 init 重试。
		if overall && !updatesPending && t.Pending == nil && !a.interrupted() {
			if !a.deliverHandoff(t) {
				overall = false
			}
		} else if waiting {
			a.warnf(L("交接保留待投，修复上述问题后重跑 nakama init --team %s。"), id)
		}
	} else {
		a.outf("%s", L("\nPARTIAL: 仍有角色未确认初始化或身份不一致；见上方提示或 nakama status。\n"))
		if waiting {
			a.errf(L("交接保留待投，修复上述问题后重跑 nakama init --team %s。"), id)
		}
	}
	if retryDeferred && a.spawnTeamUpdateRetry(t) {
		a.warnf("%s", L("[TEAM_UPDATE] 已在后台等待成员空闲后补投（最长 30m），结果见 status。"))
	}
	if !overall {
		return errExit
	}
	return nil
}

// teamUpdateHint：UNKNOWN 不能靠重跑 init 解决，须人工核对后 resolve；否则只是对端忙，等空闲重跑。
func (a *app) teamUpdateHint(t *Team) {
	if t.Pending != nil {
		a.outf(L("[TEAM_UPDATE] 投递结果未确认（UNKNOWN）：先 herdr agent get/read 人工核对，再运行 nakama resolve --team %s --delivered|--not-delivered。\n"), t.TeamID)
		return
	}
	for _, rn := range t.members() {
		if t.role(rn).TeamUpdate {
			a.outf(L("仍有 [TEAM_UPDATE] 待投递，等其空闲后重跑 %s init --team %s。\n"), a.cliPrefix(), t.TeamID)
			return
		}
	}
}

// --team 优先；否则按锚点或角色 pane 定位，多个命中须用 --team 消歧，避免误选。
func (a *app) resolveTeam(cliTeam, cliPane, cliCwd string) (string, error) {
	id := cliTeam
	if id != "" {
		if err := a.bindTeam(id); err != nil {
			return "", err
		}
	} else {
		if err := a.selectHost(); err != nil {
			return "", err
		}
		if err := a.normalizeAnchor(cliPane, cliCwd); err != nil {
			return "", err
		}
		ids := a.st.findByPane(a.anchor.PaneID)
		switch {
		case len(ids) == 0:
			return "", a.fail(L("未指定 --team，且当前 pane 不属于任何编组。"))
		case len(ids) > 1:
			return "", a.fail(L("当前 pane 同时属于多个编组（%s），请用 --team 指定。"), strings.Join(ids, ", "))
		}
		id = ids[0]
	}
	if !a.st.exists(id) {
		return "", a.fail("%v", a.st.notFound(id))
	}
	return id, nil
}

// 角色 pane 自动选组的调用者核验（只读）：已冻结角色沿用 verifyIdentity（inited 且 session 为空时允许 fillSession 补全），
// 未冻结的手动角色沿用 verifyFirstFreeze，其余拒绝。返回非空表示拒绝。
func (a *app) verifyCallerRole(t *Team, pane string) string {
	rn := ""
	for _, n := range t.members() {
		if string(t.role(n).Pane) == pane {
			rn = n
			break
		}
	}
	if rn == "" {
		return fmt.Sprintf(L("当前 pane %s 不再是编组 %s 的角色 pane；拒绝自动定位，请用 --team 明确选择。"), pane, t.TeamID)
	}
	r := t.role(rn)
	eng, _ := parseEngine(r.Engine)
	var msg string
	switch {
	case r.Identity != nil:
		obj, m := a.verifyIdentity(t, rn, r.Identity, false)
		if m != "" && r.Inited {
			if _, ok := fillSession(*r.Identity, identOf(obj)); ok {
				m = ""
			}
		}
		msg = m
	case a.manualLaunch(eng):
		msg = a.verifyFirstFreeze(t, rn)
	default:
		msg = fmt.Sprintf(L("角色 %s 缺少冻结身份（native）"), rn)
	}
	if msg != "" {
		return fmt.Sprintf(L("%s；调用者 pane 属于该组的角色 %s，拒绝自动定位，请人工核对或使用 --team 明确选择。"), msg, rn)
	}
	return ""
}

// selfDeliveryHint：调用者 pane 就是投递目标时，前台运行 nakama 期间该 pane 不会空闲，投递必被拒；
// 追加在原拒绝提示之后，给出可行出路。非自 pane 返回空串。
func (a *app) selfDeliveryHint(t *Team, r *Role) string {
	if a.callerPane() == "" || a.callerPane() != string(r.Pane) {
		return ""
	}
	if !a.named() {
		return fmt.Sprintf(L("%s 就是调用者所在的 pane；在本 pane 前台运行 nakama 时它不会空闲，无法给自己投递。请在其他 pane 运行 %s init --team %s。"), r.Name, a.cliPrefix(), t.TeamID)
	}
	return fmt.Sprintf(L("%s 就是调用者所在的 pane；在本 pane 前台运行 nakama（`!` 或 agent 的 shell 工具）时它不会空闲，无法给自己投递。请在其他 pane 运行 %s init --team %s，或在本 pane 以后台任务运行：herdr agent wait %s --until idle --until done && %s init --team %s"),
		r.Name, a.cliPrefix(), t.TeamID, a.addr(r), a.cliPrefix(), t.TeamID)
}

// initComposerWait 是 init 等待输入框变空的上限；测试可改小。
var initComposerWait = 30 * time.Second

// init 单角色：pane 占用者复核 → rename（如需）→ 身份复核/落盘 → prompt。0=成功，1=UNKNOWN，2=失败。
func (a *app) initRole(t *Team, rn string) int {
	r := t.role(rn)
	eng, _ := parseEngine(r.Engine)
	// expected：所有后续核验共用的同一基准（已冻结 identity，或首次冻结时的启动观测）。
	var expected Ident
	firstFreeze := false
	switch {
	case r.Identity != nil:
		expected = *r.Identity
	case !a.manualLaunch(eng):
		a.errf(L("角色 %s 缺少冻结身份（native）；拒绝认领当前实例，请人工核对后处理。"), rn)
		return 2
	case r.LaunchIdentity == nil:
		a.errf(L("角色 %s 缺少启动观测（launch_identity），无法核对 rename 后指纹；拒绝 rename，停止。"), rn)
		return 2
	default:
		// 首次冻结：先证明实例属于本次启动，再 rename。
		if msg := a.verifyFirstFreeze(t, rn); msg != "" {
			a.errf("%s", msg)
			return 2
		}
		expected, firstFreeze = *r.LaunchIdentity, true
		// Orca、Rex 没有 agent 名字：verifyFirstFreeze 已核实的 handle/block 本身就是可再次寻址的稳定 ref
		// （Rex 的 block label 在 split 时已设为成员键，这里不改）。
		taken := !a.named()
		if !taken {
			_, taken = a.rt.Agent(r.Name)
		}
		if !taken {
			if a.interrupted() {
				return 2
			}
			t.setPending(rn, "rename", "NOT_SENT")
			if a.save(t) != nil {
				return 2
			}
			if !a.rt.Rename(string(r.Pane), r.Name) {
				t.Pending.Delivery = "UNKNOWN"
				_ = a.save(t)
				return 2
			}
			t.Pending = nil
			if a.save(t) != nil {
				return 2
			}
		}
	}

	// rename 之后（或名称原已绑定）再核一次完整指纹，通过才冻结并允许 prompt。
	obj, msg := a.verifyIdentity(t, rn, &expected, firstFreeze)
	if msg != "" {
		a.errf("%s", msg)
		return 2
	}
	frozen := identOf(obj)
	r.Identity = &frozen
	if a.save(t) != nil {
		return 2
	}

	dialog, readOK := a.startupDialog(string(r.Pane))
	if !readOK {
		a.errf(L("无法读取 %s 的 pane %s 屏幕，不能确认没有启动对话框；停止，未发送输入。"), rn, string(r.Pane))
		return 2
	}
	if dialog {
		a.errf(L("%s 的 pane %s 停在启动对话框（输入会被对话框吞掉）；先到该 pane 处理，再重跑 init。"), rn, string(r.Pane))
		return 2
	}
	a.outf("== Init %s (%s) ==\n", rn, r.Engine)
	prompt, err := a.assemblePrompt(t, rn)
	if err != nil {
		return 2
	}
	if eng.launcher == "qoder" {
		prompt = fmt.Sprintf(L("运行以下命令，读取完整输出并按其中的角色指令初始化：%s rules --team %s --initial"), a.cliPrefix(), t.TeamID)
	}
	if a.interrupted() {
		return 2
	}
	t.setPending(rn, "prompt", "NOT_SENT")
	if a.save(t) != nil {
		return 2
	}
	// 与 long-task 共用输入门：发送资格仍是上面的启动身份与对话框检查，门只负责与"开始压缩"互斥。
	// Wait 必须远大于 herdr 的 5s stall 窗口：超时才能证明输入已被接受（stall 会先于超时报出）。
	// 输入框可能只是启动期的瞬时草稿，值得有界等待；重试前复核身份与对话框，避免向已变化的 pane 投递。
	selfPane := a.callerPane() != "" && a.callerPane() == string(r.Pane)
	deadline := time.Now().Add(initComposerWait)
	var res runtime.SubmitOutcome
	var why string
	submitted, expired := false, false
	for {
		why = a.withComposerGate(*r.Identity, func() {
			if a.interrupted() {
				return
			}
			if time.Now().After(deadline) {
				expired = true
				return
			}
			submitted = true
			res = a.rt.Submit(a.addr(r), prompt, runtime.SubmitOpts{Wait: 60 * time.Second, Passthrough: true})
		})
		if submitted || why != "input_draft_or_unknown" || selfPane || !time.Now().Before(deadline) {
			break
		}
		sleepFor(min(max(2*a.poll, 100*time.Millisecond), time.Until(deadline)))
		if a.interrupted() {
			t.Pending = nil
			_ = a.save(t)
			return 2 // interrupted() 已报告
		}
		if !time.Now().Before(deadline) {
			break
		}
		if _, msg := a.verifyIdentity(t, rn, r.Identity, false); msg != "" {
			t.Pending = nil
			_ = a.save(t)
			a.errf("%s", msg)
			return 2
		}
		dialog, readOK := a.startupDialog(string(r.Pane))
		if !readOK || dialog {
			t.Pending = nil
			_ = a.save(t)
			if !readOK {
				a.errf(L("无法读取 %s 的 pane %s 屏幕，不能确认没有启动对话框；停止，未发送输入。"), rn, string(r.Pane))
			} else {
				a.errf(L("%s 的 pane %s 停在启动对话框（输入会被对话框吞掉）；先到该 pane 处理，再重跑 init。"), rn, string(r.Pane))
			}
			return 2
		}
	}
	if !submitted {
		t.Pending = nil
		_ = a.save(t)
		if why == "" && expired {
			why = "input_draft_or_unknown"
		}
		if why == "" {
			return 2 // 中断：interrupted() 已报告
		}
		a.errf(L("%s 暂不能接收初始化输入（%s），未发送；稍后重跑 init。"), rn, why)
		if h := a.selfDeliveryHint(t, r); h != "" {
			a.errf("%s", h)
		}
		return 2
	}
	// Qoder 的 rules --initial 只在 pending 仍在时可读；超时后不能证明它已读取，所以不能记为已初始化，
	// 停在 UNKNOWN 等人工核实（resolve --delivered 会记 Inited 并清 pending）。其他引擎的超时仍视为已送达。
	if res.Kind == runtime.SubmitTimeout && eng.launcher != "qoder" {
		// 已越过 stall 窗口仍在处理：输入已送达，按已发送收尾。
		a.outf("%s\n", fmt.Sprintf(L("%s 初始化已送达，对端仍在处理（%s）；不重发。"), r.Name, res.Code))
	} else if res.Kind != runtime.SubmitSent {
		switch res.Kind {
		case runtime.SubmitStalled:
			// 提交后停滞：视为已投递未确认，不重发。
			a.warnf(L("%s 初始化已提交但未确认完成（%s）；不要重发，read 核对其回复。"), r.Name, res.Code)
			t.Pending.Delivery = "UNKNOWN"
			_ = a.save(t)
			return 1
		case runtime.SubmitTimeout:
			a.warnf(L("%s 初始化已提交但超时未确认（%s）；不要重发。核实其已读取初始化规则后运行 %s resolve --team %s --delivered。"), r.Name, res.Code, a.cliPrefix(), t.TeamID)
			t.Pending.Delivery = "UNKNOWN"
			_ = a.save(t)
			return 1
		case runtime.SubmitBlocked:
			// 宿主在对话框前拒绝且未发送任何输入：确证未送达，清掉 pending，处理对话框后可重试。
			t.Pending = nil
			if a.save(t) != nil {
				return 2
			}
			if res.Code == "agent_working" {
				a.errf(L("%s 在 pane %s 仍在处理上一轮，输入未发出。等它空闲后重跑 init。"), r.Name, string(r.Pane))
				return 2
			}
			a.errf(L("%s 在 pane %s 仍在等待授权或确认，输入未发出。处理后重按 prefix+i（或 init）。"), r.Name, string(r.Pane))
			return 2
		}
		return 2
	}
	// codex/agy 收到首条输入后才上报 session：趁还持有编组锁把它固定为身份基准。
	// send / rules 不取锁、不写状态，留空的话之后任何会话都能补全通过核验。
	if r.Identity.Session == "" {
		if o, ok := a.rt.Agent(string(r.Pane)); ok {
			if filled, ok := fillSession(*r.Identity, identOf(o)); ok {
				r.Identity = &filled
			}
		}
	}
	r.Inited = true
	t.Pending = nil
	if a.save(t) != nil {
		return 2
	}
	a.rt.Recent(a.addr(r), 120, io.Discard, io.Discard)
	return 0
}

// ---- status（只读，不取锁；单个 agent get 失败按 unknown 继续）----
func (a *app) cmdStatus(args []string) error {
	var cliTeam string
	repo := false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-h" || args[i] == "--help":
			a.outf("%s", L("用法：nakama status [--team <id>] [--repo]\n"))
			return nil
		case args[i] == "--team" && i+1 < len(args):
			i++
			cliTeam = args[i]
		case args[i] == "--repo":
			repo = true
		default:
			return a.fail(L("未知参数：%s"), args[i])
		}
	}
	if cliTeam != "" {
		if err := a.bindTeam(cliTeam); err != nil {
			return err
		}
	}
	var repoKey string
	if repo {
		// 不带 --team：先用既有的宿主选择规则定下一个运行时（显式 NAKAMA_RUNTIME 优先），只在该 store 内取基准与枚举。
		if cliTeam == "" {
			if err := a.selectHost(); err != nil {
				return err
			}
		}
		var err error
		if repoKey, err = a.repoBase(cliTeam); err != nil {
			return err
		}
	}
	any := false
	list := func() error {
		ids := a.st.list()
		// --repo 的 --team 只决定同仓基准，列表仍遍历同一运行时的全部编组。
		if cliTeam != "" && !repo {
			ids = []string{cliTeam}
		}
		for _, id := range ids {
			if !a.st.exists(id) {
				a.errf("%v", a.st.notFound(id))
				continue
			}
			// 单个状态文件损坏只报该项，其余编组照常列出；指定 --team 时它就是唯一对象，直接失败。
			t, err := a.st.load(id)
			if err != nil {
				if id == cliTeam {
					return a.fail("%v", err)
				}
				a.errf("%v", err)
				continue
			}
			if repo {
				if k, _, err := gitProject(t.CWD); err != nil || k != repoKey {
					continue
				}
				any = true
				a.statusRepoLine(t)
				continue
			}
			any = true
			a.statusTeam(t)
		}
		return nil
	}
	var err error
	switch {
	case cliTeam != "" || repo:
		err = list()
	default:
		err = a.forEachRuntime(list)
	}
	if err != nil {
		return err
	}
	if !any {
		a.outf("%s", L("（暂无编组）\n"))
	}
	return nil
}

// repoBase 取 --repo 的同仓 key：--team 指定时基准是它的 cwd；否则基准是调用方 pane 所在编组的 cwd，
// 定位不到用进程 cwd。调用前运行时已选定（a.st），这里只在该 store 内查找。key 取不到即失败。
func (a *app) repoBase(cliTeam string) (string, error) {
	dir := ""
	if cliTeam != "" {
		t, err := a.st.load(cliTeam)
		if err != nil {
			return "", a.fail("%v", err)
		}
		dir = t.CWD
	} else if pane := a.callerPane(); pane != "" {
		for _, id := range a.st.findByPane(pane) {
			if t, err := a.st.load(id); err == nil {
				dir = t.CWD
				break
			}
		}
	}
	if dir == "" {
		dir, _ = os.Getwd()
	}
	key, _, err := gitProject(dir)
	if err != nil {
		return "", a.fail(L("无法确定本仓（%s）：%v；请用 --team 指定编组。"), dir, err)
	}
	return key, nil
}

// statusRepoLine 输出一个同仓编组的摘要行。只读；近似字段在行内标明，放在行尾。
func (a *app) statusRepoLine(t *Team) {
	owner, pane, st := "-", "?", "unknown"
	if r := t.role(ownerKey); r != nil {
		owner, pane = r.Name, string(r.Pane)
		if _, o := a.rebindRoleBinding(r); o.Status != "" {
			st = o.Status
		}
	}
	latest, request := "-", "?"
	tasks := a.listTasks(t)
	if len(tasks) > 0 {
		sort.SliceStable(tasks, func(i, j int) bool { return tasks[i].mod.After(tasks[j].mod) })
		latest = tasks[0].name
		for _, row := range readLedger(filepath.Join(t.TaskDir, latest)) {
			if row.From == ownerKey && row.Fields["reply"] != "" {
				request = row.Title
			}
		}
	}
	open := 0
	for _, r := range a.taskReports(t) {
		open += r.open
	}
	inbox, _ := a.inboxSummary(t)
	a.outf("repo team=%s phase=%s o1=%s pane=%s status=%s task=%s open=%d inbound=%d inbound_open=%d inbound_unreconciled=%d last_request=%s(approx)\n",
		t.TeamID, t.Phase, owner, pane, st, latest, open, inbox.inbound, len(inbox.open), len(inbox.unreconciled), request)
}

func (a *app) statusTeam(t *Team) {
	phase := t.Phase
	if !a.named() {
		phase += " runtime=" + a.runtimeName()
	}
	a.outf(L("== 编组 %s（phase=%s）==\n"), t.TeamID, phase)
	a.outf("anchor=%s cwd=%s binding=%s\n", t.Anchor.PaneID, t.Anchor.CWD, a.rebindAnchorBinding(t))
	a.outf("protocol_sha256=%s\n", t.ProtocolVersion)
	if line := a.handoffStatus(t); line != "" {
		a.outf("%s\n", line)
	}
	// status 只读：生命周期 status 取自记录 pane 的观测；binding 说明记录身份是否仍有效（bound/candidate/unverified）。
	candidate := a.rebindAnchorBinding(t) == "candidate"
	for _, rn := range t.members() {
		r := t.role(rn)
		pane := string(r.Pane)
		if pane == "" {
			pane = "?"
		}
		st := "unknown"
		label, o := a.rebindRoleBinding(r)
		if o.Status != "" {
			st = o.Status
		}
		candidate = candidate || label == "candidate"
		upd := ""
		if r.TeamUpdate {
			upd = " team_update=pending"
		}
		if label == "bound" {
			for _, d := range launchDrift(r, kindOf(rn), a.observeProcess(r)) {
				upd += " " + d
			}
		}
		kind, reading := kindOf(rn), a.contextUsage(r, o)
		over := reading.overAt(roleThreshold(r, kind)) // 只读一次配置：stdout 的 OVER 与 stderr 的 WARN 不会因中途改阈值而不一致
		// 本角色终端：调用方 pane 即记录 pane，且该 pane 上仍是冻结身份（防 pane 被另一会话复用）。
		own := label == "bound" && string(r.Pane) == a.callerPane()
		ac, ltDirs := autoCompactState(r, kind, t.CWD, a.runtimeName(), own)
		if a.isOrca() {
			// Orca 首版不宣告自动压缩：读不到原生 transcript，也不执行 long-task contract 探测。
			ac, ltDirs = "", nil
			if kind == "owner" || kind == "advisor" {
				ac = " auto_compact=disabled(orca_unsupported)"
			}
		}
		ctx := reading.format(over)
		if kind == "worker" && reading.nativeCompactions >= 2 {
			ctx += fmt.Sprintf(" native_compactions_seen=%d", reading.nativeCompactions)
		}
		mark := a.compactionMark(r)
		if mark == "" && r.Identity != nil && (st == "idle" || st == "done") {
			ctx += reading.idleSuffix(r.Identity.Kind, time.Now()) // 压缩中、工作中的记录 mtime 不代表闲置
		}
		a.outf("  %-7s %-3s name=%s pane=%s engine=%s inited=%t stale=%t status=%s binding=%s%s %s%s%s\n", kind, rn, r.Name, pane, r.Engine, r.Inited, r.Stale, st, label, upd, ctx, mark, ac)
		if len(ltDirs) > 0 {
			a.outf("          long_task=%s\n", strings.Join(ltDirs, ","))
		}
		// 调用方自己的 OVER 另写到 stderr：Owner/Advisor 常用 grep 过滤 stdout，会把本角色行一起滤掉（#42）。
		if over && kind != "worker" && own {
			a.warnf(L("本角色 %s 已到整理阈值（%s%s）：到安全停点按协议整理上下文。"), rn, ctx, ac)
		}
	}
	for _, x := range t.Retired {
		a.outf("  retired %s%d name=%s pane=%s engine=%s op=%s\n", strings.ToUpper(x.Role[:1]), x.Instance, x.Name, x.Pane, x.Engine, x.Op)
	}
	if st := taskDirState(t); st != "" {
		a.outf("  task_dir=%s %s\n", t.TaskDir, st)
		if st == "missing" {
			a.warnf(L("任务目录 %s 已丢失：台账与消息正文无法恢复，send 不可用；运行 `%s init --team %s` 重建空目录后用新的 task_id 继续。任何活跃编组的任务目录都不要直接 rm，只经 clean 命令。"), t.TaskDir, a.cliPrefix(), t.TeamID)
		} else {
			a.warnf(L("任务目录 %s 存在但不是真实目录（或其项目目录已不在），send 不可用；请人工核对。任何活跃编组的任务目录都不要直接 rm，只经 clean 命令。"), t.TaskDir)
		}
	} else if t.TaskDir != "" {
		tasks := a.listTasks(t)
		var files int
		var size int64
		for _, k := range tasks {
			files, size = files+k.files, size+k.size
		}
		a.outf("  task_dir=%s tasks=%d files=%d size=%s\n", t.TaskDir, len(tasks), files, humanSize(size))
		a.statusTasks(t)
	}
	if candidate {
		a.outf(L("  提示：存在 candidate（同 pane/kind 的候选，不保证可重绑）：可能需要显式 rebind --team %s，请先 --preflight 核对；status 不改动状态。\n"), t.TeamID)
	}
	if p := t.Pending; p != nil {
		a.outf("  pending: step=%s delivery=%s\n", p.Step, p.Delivery)
		if p.Step == "rex_resume" {
			a.warnf(L("存在未确认的 Rex 恢复（role=%s）：不重发。"), p.Role)
			a.outf(L("  到该 block 核对；确认已恢复则重跑 nakama rebind --team %s 对账，未恢复则手工完成恢复后重跑。\n"), t.TeamID)
		} else if p.Delivery == "UNKNOWN" || p.Delivery == "NOT_SENT" {
			role := p.Role
			if role == "" {
				role = "?"
			}
			a.warnf(L("存在未确认副作用（role=%s step=%s delivery=%s）：先 herdr agent get/read 人工核对，不重发。"), role, p.Step, p.Delivery)
			if resolvable[p.Step] {
				a.outf(L("  人工核对后用 nakama resolve --team %s --delivered 或 --not-delivered 处理。\n"), t.TeamID)
			}
		}
	}
}
