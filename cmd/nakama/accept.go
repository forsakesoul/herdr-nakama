package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// accept 只读地把 Owner 交接包的 nakama-acceptance 索引与各回报的 nakama-evidence 证据对齐，逐项报告结果与有效性。
// 不写台账与任务目录、不执行 check、不投递。最终裁决由 Owner 作出，输出从不包含 ACCEPTED。

type snapFunc func(repo, base string, paths []string) (snapshot, error)

var (
	acceptVias    = map[string]bool{"local": true, "ci": true, "browser": true, "manual": true, "review": true}
	acceptResults = map[string]bool{"pass": true, "fail": true, "not_run": true, "blocked": true}
)

func (a *app) cmdAccept(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama accept --team <id> --task <task_id>\n"), []string{"--team", "--task"}, nil)
	if help || err != nil {
		return err
	}
	task := first(v["--task"])
	if task == "" {
		return a.fail(L("accept 需要 --task。"))
	}
	id, err := a.resolveTeam(first(v["--team"]), "", "")
	if err != nil {
		return err
	}
	t, err := a.st.load(id)
	if err != nil {
		return a.fail("%v", err)
	}
	sub, _, err := a.taskSubdir(t, task, false)
	if err != nil {
		return err
	}
	return a.runAccept(sub, task, takeSnapshot)
}

// ---- 块提取：围栏独占一行，内容按行解析 ----

type acceptLine struct {
	no   int // 文件内行号，从 1 起
	text string
}

type fencedBlock struct {
	kind   string // acceptance | evidence
	start  int
	lines  []acceptLine
	closed bool
}

func extractFenced(text string) []fencedBlock {
	src := strings.Split(text, "\n")
	var out []fencedBlock
	for i := 0; i < len(src); i++ {
		var kind string
		switch strings.TrimSpace(src[i]) {
		case "```nakama-acceptance":
			kind = "acceptance"
		case "```nakama-evidence":
			kind = "evidence"
		default:
			continue
		}
		b := fencedBlock{kind: kind, start: i + 1}
		j := i + 1
		for ; j < len(src); j++ {
			if strings.TrimSpace(src[j]) == "```" {
				b.closed = true
				break
			}
			b.lines = append(b.lines, acceptLine{no: j + 1, text: src[j]})
		}
		out = append(out, b)
		i = j
	}
	return out
}

func hasAcceptBlock(text string) bool {
	for _, b := range extractFenced(text) {
		if b.kind == "acceptance" {
			return true
		}
	}
	return false
}

// ---- 索引 ----

type indexItem struct {
	ID       string
	Required bool
	Via      string
	Repo     string
	Base     string
	All      bool
	Paths    []string // 规范化（排序、去重）后的集合
}

func (it indexItem) pathsArg() []string {
	if it.All {
		return nil
	}
	return it.Paths
}

// normalizePaths 把路径视为集合：排序、去重。
func normalizePaths(paths []string) []string {
	out := append([]string(nil), paths...)
	sort.Strings(out)
	return slices.Compact(out)
}

func parseIndexBlock(b fencedBlock, file string, seen map[string]bool) ([]indexItem, []string) {
	if !b.closed {
		return nil, []string{fmt.Sprintf("%s:%d %s", file, b.start, L("块未闭合：到正文末尾没有结束 ```"))}
	}
	var items []indexItem
	var errs []string
	for _, ln := range b.lines {
		s := strings.TrimSpace(ln.text)
		if s == "" {
			continue
		}
		fail := func(reason string) { errs = append(errs, fmt.Sprintf("%s:%d %s", file, ln.no, reason)) }
		var raw struct {
			ID       *string `json:"id"`
			Required *bool   `json:"required"`
			Via      *string `json:"via"`
			Scope    *struct {
				Repo  *string         `json:"repo"`
				Base  *string         `json:"base"`
				Paths json.RawMessage `json:"paths"`
			} `json:"scope"`
		}
		if err := json.Unmarshal([]byte(s), &raw); err != nil {
			fail(L("无法解析的索引行"))
			continue
		}
		switch {
		case raw.ID == nil || *raw.ID == "":
			fail(L("索引行缺少 id"))
			continue
		case raw.Required == nil:
			fail(L("索引行缺少 required"))
			continue
		case raw.Via == nil || !acceptVias[*raw.Via]:
			fail(L("索引行 via 取值非法"))
			continue
		case raw.Scope == nil || raw.Scope.Repo == nil || *raw.Scope.Repo == "" || !filepath.IsAbs(*raw.Scope.Repo):
			fail(L("索引行 scope.repo 须为绝对路径"))
			continue
		case raw.Scope.Base == nil || *raw.Scope.Base == "":
			fail(L("索引行缺少 scope.base"))
			continue
		}
		it := indexItem{ID: *raw.ID, Required: *raw.Required, Via: *raw.Via, Repo: *raw.Scope.Repo, Base: *raw.Scope.Base}
		var star string
		if json.Unmarshal(raw.Scope.Paths, &star) == nil && star == "*" {
			it.All = true
		} else {
			var list []string
			if json.Unmarshal(raw.Scope.Paths, &list) != nil || len(list) == 0 || slices.Contains(list, "") {
				fail(L("索引行 scope.paths 须为非空字符串数组或 \"*\""))
				continue
			}
			it.Paths = normalizePaths(list)
		}
		if seen[it.ID] {
			fail(L("索引行 id 重复"))
			continue
		}
		seen[it.ID] = true
		items = append(items, it)
	}
	return items, errs
}

// ---- 证据 ----

type evidence struct {
	ID, Result, Check, Env, Via, Artifact, ArtifactSHA string
	Snapshot                                           json.RawMessage
	Line                                               int
}

func evidenceVia(env string) (string, bool) {
	via, rest, colon := strings.Cut(env, ":")
	switch via {
	case "local":
		return via, !colon
	case "ci":
		return via, colon && rest != ""
	case "browser", "manual", "review":
		return via, !colon || rest != ""
	}
	return "", false
}

func parseEvidenceBlock(b fencedBlock, file string) ([]evidence, []string) {
	if !b.closed {
		return nil, []string{fmt.Sprintf("%s:%d %s", file, b.start, L("块未闭合：到正文末尾没有结束 ```"))}
	}
	var out []evidence
	var errs []string
	for _, ln := range b.lines {
		s := strings.TrimSpace(ln.text)
		if s == "" {
			continue
		}
		fail := func(reason string) { errs = append(errs, fmt.Sprintf("%s:%d %s", file, ln.no, reason)) }
		var raw struct {
			ID          *string         `json:"id"`
			Result      *string         `json:"result"`
			Check       string          `json:"check"`
			Env         *string         `json:"env"`
			Artifact    string          `json:"artifact"`
			ArtifactSHA string          `json:"artifact_sha256"`
			Snapshot    json.RawMessage `json:"snapshot"`
		}
		if err := json.Unmarshal([]byte(s), &raw); err != nil {
			fail(L("无法解析的证据行"))
			continue
		}
		switch {
		case raw.ID == nil || *raw.ID == "":
			fail(L("证据行缺少 id"))
			continue
		case raw.Result == nil || !acceptResults[*raw.Result]:
			fail(L("证据行 result 取值非法"))
			continue
		case raw.Env == nil:
			fail(L("证据行缺少 env"))
			continue
		}
		via, ok := evidenceVia(*raw.Env)
		if !ok {
			fail(L("证据行 env 取值非法"))
			continue
		}
		out = append(out, evidence{ID: *raw.ID, Result: *raw.Result, Check: raw.Check, Env: *raw.Env, Via: via,
			Artifact: raw.Artifact, ArtifactSHA: raw.ArtifactSHA, Snapshot: raw.Snapshot, Line: ln.no})
	}
	return out, errs
}

// ---- 快照 ----

// decodeSnapshot 逐项校验快照：必需字段非空，paths 为 "*" 或非空字符串数组，untracked 每条含非空 path 与 sha256。
func decodeSnapshot(raw json.RawMessage) (snapshot, string) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return snapshot{}, L("快照不是 JSON 对象")
	}
	for _, k := range []string{"repo", "base", "head", "paths", "patch_sha256", "untracked"} {
		if _, ok := m[k]; !ok {
			return snapshot{}, fmt.Sprintf(L("快照缺少 %s"), k)
		}
	}
	var v struct {
		Repo      *string         `json:"repo"`
		Base      *string         `json:"base"`
		Head      *string         `json:"head"`
		Paths     json.RawMessage `json:"paths"`
		Patch     *string         `json:"patch_sha256"`
		Untracked *[]struct {
			Path   *string `json:"path"`
			Sha256 *string `json:"sha256"`
		} `json:"untracked"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return snapshot{}, L("快照字段类型不合法")
	}
	bad := L("快照字段为空或类型不合法")
	if v.Repo == nil || *v.Repo == "" || v.Base == nil || *v.Base == "" || v.Head == nil || *v.Head == "" || v.Patch == nil || *v.Patch == "" {
		return snapshot{}, bad
	}
	var s snapshot
	s.Repo, s.Base, s.Head, s.PatchSha = *v.Repo, *v.Base, *v.Head, *v.Patch
	var star string
	if json.Unmarshal(v.Paths, &star) == nil {
		if star != "*" {
			return snapshot{}, bad
		}
		s.Paths = "*"
	} else {
		var list []string
		if json.Unmarshal(v.Paths, &list) != nil || len(list) == 0 || slices.Contains(list, "") {
			return snapshot{}, bad
		}
		s.Paths = list
	}
	if v.Untracked == nil {
		return snapshot{}, bad
	}
	for _, u := range *v.Untracked {
		if u.Path == nil || *u.Path == "" || u.Sha256 == nil || *u.Sha256 == "" {
			return snapshot{}, bad
		}
		s.Untracked = append(s.Untracked, snapFile{Path: *u.Path, Sha256: *u.Sha256})
	}
	if s.Untracked == nil {
		s.Untracked = []snapFile{}
	}
	return s, ""
}

func pathsMatch(raw any, it indexItem) bool {
	if it.All {
		s, ok := raw.(string)
		return ok && s == "*"
	}
	list, ok := raw.([]string)
	if !ok {
		return false
	}
	return slices.Equal(normalizePaths(list), it.Paths)
}

// sameSnapshot 比较快照身份：解析后的 base、patch 与 untracked。head 不比较（提交不改变内容）。
func sameSnapshot(a, b snapshot) bool {
	if a.Base != b.Base || a.PatchSha != b.PatchSha || len(a.Untracked) != len(b.Untracked) {
		return false
	}
	for i := range a.Untracked {
		if a.Untracked[i] != b.Untracked[i] {
			return false
		}
	}
	return true
}

// ---- 运行态：快照缓存。判定用第一次结果；判定后整体重算核对。 ----

type snapResult struct {
	snap snapshot
	err  error
}

type snapCall struct {
	key, repo, base string
	paths           []string
}

type acceptRun struct {
	snap  snapFunc
	cache map[string]snapResult
	calls []snapCall
}

func (r *acceptRun) snapshotOf(repo, base string, paths []string) (snapshot, error) {
	key := repo + "\x00" + base + "\x00" + "*"
	if paths != nil {
		key = repo + "\x00" + base + "\x00" + "list:" + strings.Join(paths, "\x00")
	}
	if res, ok := r.cache[key]; ok {
		return res.snap, res.err
	}
	s, err := r.snap(repo, base, paths)
	r.cache[key] = snapResult{s, err}
	r.calls = append(r.calls, snapCall{key, repo, base, paths})
	return s, err
}

// changed 对每个已取过的快照重算一次；任一失败或不同即为核对期间变化。
func (r *acceptRun) changed() bool {
	for _, c := range r.calls {
		first := r.cache[c.key]
		if first.err != nil {
			continue
		}
		s, err := r.snap(c.repo, c.base, c.paths)
		if err != nil || !sameSnapshot(first.snap, s) {
			return true
		}
	}
	return false
}

// checkSnapshot 比对证据快照与当前快照（3.4 第 5 步）。
func (r *acceptRun) checkSnapshot(it indexItem, raw json.RawMessage) (string, string) {
	if raw == nil {
		return "unknown", L("快照缺失")
	}
	s, why := decodeSnapshot(raw)
	if why != "" {
		return "unknown", fmt.Sprintf(L("快照不完整：%s"), why)
	}
	si, err1 := os.Stat(s.Repo)
	ri, err2 := os.Stat(it.Repo)
	if err1 != nil || err2 != nil {
		return "unknown", L("无法核对仓库")
	}
	if !os.SameFile(si, ri) {
		return "stale", L("仓库不符")
	}
	cur, err := r.snapshotOf(it.Repo, it.Base, it.pathsArg())
	if err != nil {
		return "unknown", fmt.Sprintf(L("重算快照失败：%v"), err)
	}
	if cur.Base != s.Base {
		return "stale", L("base 不符")
	}
	if !pathsMatch(s.Paths, it) {
		return "unknown", L("范围不符")
	}
	if cur.PatchSha != s.PatchSha || !slices.Equal(cur.Untracked, s.Untracked) {
		return "stale", L("代码已变")
	}
	return "match", ""
}

func artifactCheck(it indexItem, ev evidence) (string, string) {
	if ev.ArtifactSHA == "" {
		return "unknown", L("产物缺少 artifact_sha256")
	}
	p := ev.Artifact
	if !filepath.IsAbs(p) {
		p = filepath.Join(it.Repo, p)
	}
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return "unknown", L("产物不是可读的普通文件")
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "unknown", L("产物不可读")
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != strings.ToLower(ev.ArtifactSHA) {
		return "stale", L("产物已改写")
	}
	return "", ""
}

// judge 按 3.4 判定有效性。via 与选取在调用方完成；缺 check 排在快照与产物失败之后。
func (r *acceptRun) judge(it indexItem, ev evidence) (validity, reason string, snapUsed bool) {
	if ev.Artifact != "" {
		if v, why := artifactCheck(it, ev); v != "" {
			return v, why, false
		}
	}
	note := ""
	if it.Via == "local" || it.Via == "review" || ev.Snapshot != nil {
		snapUsed = true
		v, why := r.checkSnapshot(it, ev.Snapshot)
		if v != "match" {
			return v, why, true
		}
		note = L("代码未变")
	}
	if ev.Result == "pass" && strings.TrimSpace(ev.Check) == "" {
		return "unknown", L("pass 证据缺少 check"), snapUsed
	}
	if it.Via == "local" || it.Via == "review" {
		return "match", "", snapUsed
	}
	return "external", note, snapUsed
}

// ---- 分组、归属与输出 ----

type acceptHandoff struct {
	m        ledgerMessage
	hasBlock bool
	items    []indexItem
	errs     []string
	eff      *acceptHandoff // 生效索引来源：自身带块则是自身，否则是此前最近的带块交接
}

type acceptCand struct {
	ev     evidence
	r, q   ledgerMessage
	ok     bool
	reason string
}

type acceptRow struct {
	item     indexItem
	cur      *acceptCand
	validity string
	reason   string
	snapUsed bool
}

type acceptNote struct {
	id, req, validity, reason string
}

type acceptGroup struct {
	recipient string
	handoffs  []*acceptHandoff
	cur       *acceptHandoff
	unreadReq string
	cands     map[string][]acceptCand
	rows      []acceptRow
	history   []acceptNote
	unindexed []acceptNote
}

func (g *acceptGroup) handoffFor(req string) *acceptHandoff {
	for _, h := range g.handoffs {
		if h.m.Req == req {
			return h
		}
	}
	return nil
}

func splitReqs(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// rowOwned：台账行的 req 必须属于本任务，实例段合法，且实例与发送者一致。否则该行不参与。
func rowOwned(task string, m message) bool {
	t, inst, ok := strings.Cut(m.Req, "/")
	if !ok || t != task || !msgIDRe.MatchString(inst) {
		return false
	}
	return inst[:strings.LastIndex(inst, "-")] == m.From
}

func acceptBodyPath(sub, req string) string {
	_, inst, _ := strings.Cut(req, "/")
	return filepath.Join(sub, inst+".md")
}

func readAcceptBody(sub, req string) (string, error) {
	p := acceptBodyPath(sub, req)
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s", L("消息正文不是普通文件"))
	}
	b, err := os.ReadFile(p)
	return string(b), err
}

// attributable：回报 rep 对请求 q 的证据能否填入收件人 g 的索引项 it（rep 已通过答复关系校验）。
func (r *acceptRun) attributable(g *acceptGroup, rep, q ledgerMessage, it indexItem) (bool, string) {
	switch kindOf(rep.From) {
	case "worker":
		if it.Via == "review" {
			return false, L("review 只接受 Advisor")
		}
		h := g.handoffFor(q.Req)
		if h == nil {
			return false, L("执行请求不是合格交接")
		}
		if h.eff != g.cur {
			return false, L("旧索引")
		}
		return true, ""
	case "advisor":
		if it.Via != "review" {
			return false, L("Advisor 只能填 review 项")
		}
		if kindOf(q.From) != "owner" {
			return false, L("审查请求不是 Owner 发出")
		}
		reviews := splitReqs(q.Fields["reviews"])
		if len(reviews) == 0 {
			return false, L("审查未引用执行请求")
		}
		old := false
		for _, p := range reviews {
			h := g.handoffFor(p)
			if h == nil {
				continue
			}
			if h.eff == g.cur {
				return true, ""
			}
			old = true
		}
		if old {
			return false, L("旧索引")
		}
		return false, L("审查引用的执行请求不存在或不合格")
	}
	return false, L("回报方不是执行者或审查方")
}

// answerReason：回报不答复请求时的原因（与 send.go answers 的判定一一对应）。
func answerReason(rep, q ledgerMessage) string {
	versionOK := q.Fields["handoff"] == "" || rep.Fields["handoff"] == q.Fields["handoff"] ||
		(rep.Fields["handoff"] == "" && rep.Fields["status"] == "DONE")
	switch {
	case rep.From != q.To || rep.To != q.From:
		return L("回报方向不符")
	case !versionOK:
		return L("版本不符")
	case rep.deliveredFrom < q.deliveredFrom:
		return L("回报早于请求生效")
	}
	return L("回报未送达")
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (a *app) runAccept(sub, task string, snap snapFunc) error {
	var rows []message
	var errs []string // 形如 file:line 或「台账第 N 条」的错误
	for i, m := range readLedger(sub) {
		if rowOwned(task, m) {
			rows = append(rows, m)
		} else {
			errs = append(errs, fmt.Sprintf(L("台账第 %d 条 req 不属于本任务或发送实例不符，不参与核对：%s"), i+1, m.Req))
		}
	}
	last, _, delivered := indexLedger(rows)
	dead := deadRequests(rows)
	run := &acceptRun{snap: snap, cache: map[string]snapResult{}}
	groups := map[string]*acceptGroup{}
	group := func(k string) *acceptGroup {
		g := groups[k]
		if g == nil {
			g = &acceptGroup{recipient: k, cands: map[string][]acceptCand{}}
			groups[k] = g
		}
		return g
	}

	// 1. 索引来源：只认 Owner→Worker 的合格交接。
	for _, m := range delivered {
		if m.Delivery != "SENT" || kindOf(m.From) != "owner" || m.Fields["handoff"] == "" || m.Fields["reply"] != "async" {
			continue
		}
		text, err := readAcceptBody(sub, m.Req)
		if kindOf(m.To) != "worker" {
			if err == nil && hasAcceptBlock(text) {
				errs = append(errs, fmt.Sprintf(L("%s 不是 Owner→Worker 交接，索引块不生效"), m.Req))
			}
			continue
		}
		g := group(m.To)
		h := &acceptHandoff{m: m}
		g.handoffs = append(g.handoffs, h)
		if err != nil {
			if g.unreadReq == "" {
				g.unreadReq = m.Req
			}
			continue
		}
		seen := map[string]bool{}
		file := acceptBodyPath(sub, m.Req)
		for _, b := range extractFenced(text) {
			if b.kind != "acceptance" {
				continue
			}
			h.hasBlock = true
			items, es := parseIndexBlock(b, file, seen)
			h.items = append(h.items, items...)
			h.errs = append(h.errs, es...)
		}
		if h.hasBlock {
			h.eff = h
			g.cur = h
		} else {
			h.eff = g.cur
		}
	}

	// 2. 证据归属：每条证据行归入候选，或记录拒绝原因（进历史、未索引或全任务未归属段）。
	var globals []acceptNote
	for _, m := range delivered {
		if (m.Delivery != "SENT" && m.Delivery != "SYNC") || m.Fields["status"] == "" {
			continue
		}
		text, err := readAcceptBody(sub, m.Req)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s %s", acceptBodyPath(sub, m.Req), L("正文无法读取，未计入证据")))
			continue
		}
		var evs []evidence
		for _, b := range extractFenced(text) {
			if b.kind != "evidence" {
				continue
			}
			es, ee := parseEvidenceBlock(b, acceptBodyPath(sub, m.Req))
			evs = append(evs, es...)
			errs = append(errs, ee...)
		}
		if len(evs) == 0 {
			continue
		}
		q, found := last[m.Fields["responds_to"]]
		reject := ""
		switch {
		case !found:
			reject = L("回报指向的请求不存在")
		case q.Delivery != "SENT" && q.Delivery != "SYNC":
			reject = L("回报指向的请求未送达")
		case !m.answers(q.message, false):
			reject = answerReason(m, q)
		case m.deliveredFrom < q.deliveredFrom:
			reject = L("回报早于请求生效")
		}
		var targets []string
		if found && m.From == q.To && groups[q.To] != nil {
			targets = append(targets, q.To)
		}
		if found && kindOf(m.From) == "advisor" {
			for _, p := range splitReqs(q.Fields["reviews"]) {
				if pm, ok := last[p]; ok && groups[pm.To] != nil && !slices.Contains(targets, pm.To) {
					targets = append(targets, pm.To)
				}
			}
		}
		slices.Sort(targets)
		if len(targets) == 0 {
			why := reject
			if why == "" {
				switch {
				case kindOf(m.From) != "advisor":
					why = L("执行请求不是合格交接")
				case len(splitReqs(q.Fields["reviews"])) == 0:
					why = L("审查未引用执行请求")
				default:
					why = L("审查引用的执行请求不存在或不合格")
				}
			}
			for _, e := range evs {
				globals = append(globals, acceptNote{id: e.ID, req: m.Req, reason: why})
			}
			continue
		}
		for _, x := range targets {
			g := groups[x]
			if g.unreadReq != "" || g.cur == nil {
				continue
			}
			for _, e := range evs {
				var it *indexItem
				for i := range g.cur.items {
					if g.cur.items[i].ID == e.ID {
						it = &g.cur.items[i]
					}
				}
				if it == nil {
					g.unindexed = append(g.unindexed, acceptNote{id: e.ID, req: m.Req})
					continue
				}
				ok, why := false, reject
				if reject == "" {
					ok, why = run.attributable(g, m, q, *it)
				}
				if ok && e.Via != it.Via {
					ok, why = false, L("via 不符")
				}
				g.cands[e.ID] = append(g.cands[e.ID], acceptCand{ev: e, r: m, q: q, ok: ok, reason: why})
			}
		}
	}

	// 3. 选取当前证据：先分流（不合格、via 不符、失效）全部入历史，只在剩余合格候选中取最后一条。
	indexed := false
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		if g.unreadReq != "" {
			indexed = true
			continue
		}
		if g.cur == nil {
			continue
		}
		indexed = true
		for _, it := range g.cur.items {
			cands := g.cands[it.ID]
			sort.SliceStable(cands, func(i, j int) bool {
				if cands[i].r.registered != cands[j].r.registered {
					return cands[i].r.registered < cands[j].r.registered
				}
				return cands[i].ev.Line < cands[j].ev.Line
			})
			var pool []acceptCand
			for _, c := range cands {
				switch {
				case !c.ok:
					g.history = append(g.history, acceptNote{id: it.ID, req: c.r.Req, validity: "-", reason: c.reason})
				case !requestLiveWith(dead, c.r.message) || !requestLiveWith(dead, c.q.message):
					g.history = append(g.history, acceptNote{id: it.ID, req: c.r.Req, validity: "stale", reason: L("已有替代/取消记录（可能尚未送达），待核对")})
				default:
					pool = append(pool, c)
				}
			}
			row := acceptRow{item: it}
			if len(pool) > 0 {
				c := pool[len(pool)-1]
				for _, o := range pool[:len(pool)-1] {
					g.history = append(g.history, acceptNote{id: it.ID, req: o.r.Req, validity: "-", reason: L("被较新证据取代")})
				}
				row.cur = &c
			}
			g.rows = append(g.rows, row)
		}
	}
	if !indexed {
		a.outf("%s\n", L("本任务未启用验收索引"))
		return nil
	}

	// 4. 判定前一次性取齐当前索引全部不同的 scope 快照；判定只用这份。
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		if g.cur == nil || g.unreadReq != "" {
			continue
		}
		for _, it := range g.cur.items {
			_, _ = run.snapshotOf(it.Repo, it.Base, it.pathsArg())
		}
	}
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		for i := range g.rows {
			row := &g.rows[i]
			if row.cur != nil {
				row.validity, row.reason, row.snapUsed = run.judge(row.item, row.cur.ev)
			}
		}
	}

	// 5. 判定后整体重算；任一不同则所有快照相关项为 unknown。
	moved := run.changed()
	if moved {
		a.outf("%s\n", L("核对期间代码变化"))
		for _, g := range groups {
			for i := range g.rows {
				if g.rows[i].snapUsed {
					g.rows[i].validity, g.rows[i].reason = "unknown", L("核对期间代码变化")
				}
			}
		}
	}

	// 6. 输出。
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		if g.unreadReq != "" {
			a.outf(L("== 收件人 %s ==\n  索引来源 %s 正文无法读取：unknown\n"), g.recipient, g.unreadReq)
			continue
		}
		if g.cur == nil {
			continue
		}
		incomplete := ""
		if len(g.cur.errs) > 0 {
			incomplete = L("（索引不完整）")
		}
		a.outf(L("== 收件人 %s：索引来源 %s%s ==\n"), g.recipient, g.cur.m.Req, incomplete)
		for _, e := range g.cur.errs {
			a.outf("  %s\n", e)
		}
		var M, N, K, X int
		for _, row := range g.rows {
			req, res := "-", L("缺证据")
			if row.cur != nil {
				req, res = row.cur.r.Req, row.cur.ev.Result
			}
			kind := L("可选")
			if row.item.Required {
				kind = L("必需")
				M++
				if row.cur == nil {
					X++
				} else if res == "pass" && row.validity == "match" {
					N++
				}
			}
			if row.cur != nil && row.validity == "external" {
				K++
			}
			val := row.validity
			if val == "" {
				val = "-"
			}
			if row.reason != "" {
				a.outf(L("  %s（%s）：结果 %s，有效性 %s，证据 %s，%s\n"), row.item.ID, kind, res, val, req, row.reason)
			} else {
				a.outf(L("  %s（%s）：结果 %s，有效性 %s，证据 %s\n"), row.item.ID, kind, res, val, req)
			}
		}
		for _, h := range g.history {
			a.outf(L("  历史 %s 证据 %s：有效性 %s，%s\n"), h.id, h.req, h.validity, h.reason)
		}
		for _, u := range g.unindexed {
			a.outf(L("  未索引 %s 证据 %s\n"), u.id, u.req)
		}
		a.outf(L("  汇总：必需 %d；已记录且快照匹配 %d/%d；外部证据 %d 项需人工核对；必需项缺证据 %d%s\n"), M, N, M, K, X, incomplete)
	}
	if len(globals) > 0 {
		a.outf("%s\n", L("未归属证据："))
		for _, n := range globals {
			a.outf(L("  证据 %s（%s）：%s\n"), n.id, n.req, n.reason)
		}
	}
	if len(errs) > 0 {
		a.outf("%s\n", L("错误行："))
		for _, e := range errs {
			a.outf("  %s\n", e)
		}
	}
	a.outf("%s\n", L("最终裁决由 Owner 作出"))
	return nil
}
