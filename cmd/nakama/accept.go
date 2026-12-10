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
	s.Untracked = []snapFile{}
	for _, u := range *v.Untracked {
		if u.Path == nil || *u.Path == "" || u.Sha256 == nil || *u.Sha256 == "" {
			return snapshot{}, bad
		}
		s.Untracked = append(s.Untracked, snapFile{Path: *u.Path, Sha256: *u.Sha256})
	}
	return s, ""
}

// pathsKey 把快照或索引的范围归一为可比较的键：「*」或排序去重后的路径集合。
func pathsKey(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []string:
		return "list:" + strings.Join(normalizePaths(x), "\x00")
	}
	return fmt.Sprint(v)
}

func pathsMatch(raw any, it indexItem) bool {
	if it.All {
		s, ok := raw.(string)
		return ok && s == "*"
	}
	list, ok := raw.([]string)
	return ok && slices.Equal(normalizePaths(list), it.Paths)
}

// diffFields 返回两个快照身份中不同的项：解析后的 base、paths 集合、patch_sha256、untracked。head 不比较。
func diffFields(a, b snapshot) []string {
	var out []string
	if a.Base != b.Base {
		out = append(out, L("解析后的 base"))
	}
	if pathsKey(a.Paths) != pathsKey(b.Paths) {
		out = append(out, L("paths 集合"))
	}
	if a.PatchSha != b.PatchSha {
		out = append(out, "patch_sha256")
	}
	if !slices.Equal(a.Untracked, b.Untracked) {
		out = append(out, "untracked")
	}
	return out
}

// ---- 运行态：快照缓存。判定用第一次结果；判定后对每个键再取一次。 ----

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
		key = repo + "\x00" + base + "\x00" + "list:" + strings.Join(normalizePaths(paths), "\x00")
	}
	if res, ok := r.cache[key]; ok {
		return res.snap, res.err
	}
	s, err := r.snap(repo, base, paths)
	r.cache[key] = snapResult{s, err}
	r.calls = append(r.calls, snapCall{key, repo, base, paths})
	return s, err
}

// moved 对每个键再取一次快照，不在首个失败或差异处返回；返回全部原因。空结果表示未变化。
func (r *acceptRun) moved() []string {
	var out []string
	for _, c := range r.calls {
		name := c.repo + " " + pathsKey(c.paths)
		first := r.cache[c.key]
		if first.err != nil {
			out = append(out, fmt.Sprintf(L("首轮读取失败：%s：%v"), name, first.err))
		}
		s, err := r.snap(c.repo, c.base, c.paths)
		if err != nil {
			out = append(out, fmt.Sprintf(L("次轮读取失败：%s：%v"), name, err))
			continue
		}
		if first.err == nil {
			if d := diffFields(first.snap, s); len(d) > 0 {
				out = append(out, fmt.Sprintf(L("身份不同：%s（%s）"), name, strings.Join(d, ", ")))
			}
		}
	}
	return out
}

// checkSnapshot 比对证据快照与当前快照（3.4 第 2 步）。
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

// judge 按 3.4 判定有效性；缺 check 排在快照与产物失败之后。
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

// ---- 台账输入边界 ----

// readOwnedLedger 按原始行号读取台账。空 req、外任务 req、实例段不合法、实例与发送者不符、非成员键的行给出带行号的诊断，不参与核对；其余行交给 indexLedger。
func readOwnedLedger(path, task string) ([]message, []string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	var rows []message
	var diags []string
	for i, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m message
		if json.Unmarshal([]byte(line), &m) != nil {
			diags = append(diags, fmt.Sprintf("%s:%d %s", path, i+1, L("无法解析的台账行")))
			continue
		}
		if reason := ledgerRowFault(task, m); reason != "" {
			diags = append(diags, fmt.Sprintf("%s:%d %s", path, i+1, reason))
			continue
		}
		rows = append(rows, m)
	}
	return rows, diags
}

func ledgerRowFault(task string, m message) string {
	if m.Req == "" {
		return L("req 为空")
	}
	t, inst, ok := strings.Cut(m.Req, "/")
	if !ok || t != task {
		return L("req 不属于本任务")
	}
	if !msgIDRe.MatchString(inst) {
		return L("req 实例段不合法")
	}
	if inst[:strings.LastIndex(inst, "-")] != m.From {
		return L("req 实例与发送者不符")
	}
	if !memberKeyRe.MatchString(m.From) {
		return L("发送者不是成员键")
	}
	if !memberKeyRe.MatchString(m.To) {
		return L("收件人不是成员键")
	}
	return ""
}

// ---- 分组、归属与输出 ----

type acceptHandoff struct {
	m     ledgerMessage
	items []indexItem
	errs  []string
	eff   *acceptHandoff // 生效索引来源：自身带块则是自身，否则是此前最近的带块交接
}

type acceptCand struct {
	ev   evidence
	r, q ledgerMessage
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
	flagged                   bool   // 全局段：id 不在任何有效索引中
	groups                    string // 全局段：被引用但都未采纳的收件人组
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

func (g *acceptGroup) displayable() bool { return g.cur != nil && g.unreadReq == "" }

func (g *acceptGroup) handoffFor(req string) *acceptHandoff {
	for _, h := range g.handoffs {
		if h.m.Req == req {
			return h
		}
	}
	return nil
}

func (g *acceptGroup) item(id string) *indexItem {
	for i := range g.cur.items {
		if g.cur.items[i].ID == id {
			return &g.cur.items[i]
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

// buildGroups 把 Owner→Worker 的合格交接按收件人分组，并取生效索引来源。
func buildGroups(sub string, delivered []ledgerMessage) (map[string]*acceptGroup, []string) {
	groups := map[string]*acceptGroup{}
	var errs []string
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
		g := groups[m.To]
		if g == nil {
			g = &acceptGroup{recipient: m.To, cands: map[string][]acceptCand{}}
			groups[m.To] = g
		}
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
		hasBlock := false
		for _, b := range extractFenced(text) {
			if b.kind != "acceptance" {
				continue
			}
			hasBlock = true
			items, es := parseIndexBlock(b, file, seen)
			h.items = append(h.items, items...)
			h.errs = append(h.errs, es...)
		}
		if hasBlock {
			h.eff = h
			g.cur = h
		} else {
			h.eff = g.cur
		}
	}
	return groups, errs
}

// attributable：回报 rep 对请求 q 的证据能否填入组 g 的索引项（回报方向与版本已由调用方核对）。
func attributable(g *acceptGroup, rep, q ledgerMessage) (bool, string) {
	if kindOf(rep.From) == "advisor" {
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
	h := g.handoffFor(q.Req)
	if h == nil {
		return false, L("执行请求不是合格交接")
	}
	if h.eff != g.cur {
		return false, L("旧索引")
	}
	return true, ""
}

// roleReason：按回报方角色与证据行的 env 判定（先于与索引项 via 的比较）。
func roleReason(rep ledgerMessage, e evidence) string {
	switch kindOf(rep.From) {
	case "worker":
		if e.Via == "review" {
			return L("review 只接受 Advisor")
		}
	case "advisor":
		if e.Via != "review" {
			return L("Advisor 只能填 review 项")
		}
	}
	return ""
}

// answerReason：与 send.go answers(q,false) 的严格规则一一对应，给出拒绝原因。
func answerReason(rep, q ledgerMessage) string {
	switch {
	case rep.From != q.To || rep.To != q.From:
		return L("回报方向不符")
	case q.Fields["handoff"] != "" && rep.Fields["handoff"] != q.Fields["handoff"]:
		return L("版本不符")
	case rep.Delivery != "SENT" && rep.Delivery != "SYNC":
		return L("回报未送达")
	case rep.deliveredFrom < q.deliveredFrom:
		return L("回报早于请求生效")
	}
	return L("回报与请求不匹配")
}

// routeEvidence 把每条回报的证据行归入组（候选或历史），无法归入可展示组的进入全局段。
func routeEvidence(sub string, delivered []ledgerMessage, last map[string]ledgerMessage, dead map[string]bool, groups map[string]*acceptGroup) ([]acceptNote, []string) {
	var globals []acceptNote
	var errs []string
	for _, m := range delivered {
		if (m.Delivery != "SENT" && m.Delivery != "SYNC") || m.Fields["status"] == "" {
			continue
		}
		file := acceptBodyPath(sub, m.Req)
		text, err := readAcceptBody(sub, m.Req)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s %s", file, L("正文无法读取，未计入证据")))
			continue
		}
		var evs []evidence
		for _, b := range extractFenced(text) {
			if b.kind != "evidence" {
				continue
			}
			es, ee := parseEvidenceBlock(b, file)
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
		// 目标组：按被引用的交接（Worker）或 reviews 引用的交接（Advisor）定位，不要求回报者等于收件人。
		var targets []*acceptGroup
		add := func(k string) {
			if g := groups[k]; g != nil && g.displayable() && !slices.Contains(targets, g) {
				targets = append(targets, g)
			}
		}
		if found {
			add(q.To)
			if kindOf(m.From) == "advisor" {
				for _, p := range splitReqs(q.Fields["reviews"]) {
					if pm, ok := last[p]; ok {
						add(pm.To)
					}
				}
			}
		}
		slices.SortFunc(targets, func(a, b *acceptGroup) int { return strings.Compare(a.recipient, b.recipient) })
		if len(targets) == 0 {
			why := reject
			if why == "" {
				switch {
				case kindOf(m.From) == "advisor" && found && len(splitReqs(q.Fields["reviews"])) > 0:
					why = L("审查引用的执行请求不存在或不合格")
				case kindOf(m.From) == "advisor":
					why = L("审查未引用执行请求")
				case !found || groups[q.To] == nil:
					why = L("执行请求不是合格交接")
				default:
					why = L("收件人没有可展示的索引")
				}
			}
			for _, e := range evs {
				globals = append(globals, acceptNote{id: e.ID, req: m.Req, reason: why, flagged: !indexHas(groups, e.ID)})
			}
			continue
		}
		for _, e := range evs {
			type outcome struct {
				g         *acceptGroup
				unindexed bool
				stale     bool
				reason    string
			}
			var outs []outcome
			accepted := false
			for _, g := range targets {
				why := reject
				if why == "" {
					why = roleReason(m, e)
				}
				ok := false
				if why == "" {
					ok, why = attributable(g, m, q)
				}
				it := g.item(e.ID)
				switch {
				case it == nil:
					outs = append(outs, outcome{g: g, unindexed: true, reason: why})
				case ok && e.Via != it.Via:
					outs = append(outs, outcome{g: g, reason: L("via 不符")})
				case ok && (!requestLiveWith(dead, m.message) || !requestLiveWith(dead, q.message)):
					outs = append(outs, outcome{g: g, stale: true, reason: L("已有替代/取消记录（可能尚未送达），待核对")})
				case ok:
					g.cands[e.ID] = append(g.cands[e.ID], acceptCand{ev: e, r: m, q: q})
					accepted = true
				default:
					outs = append(outs, outcome{g: g, reason: why})
				}
			}
			if accepted {
				continue
			}
			if len(outs) == 1 {
				o := outs[0]
				if o.unindexed {
					o.g.unindexed = append(o.g.unindexed, acceptNote{id: e.ID, req: m.Req, reason: o.reason})
				} else {
					validity := "-"
					if o.stale {
						validity = "stale"
					}
					o.g.history = append(o.g.history, acceptNote{id: e.ID, req: m.Req, validity: validity, reason: o.reason})
				}
				continue
			}
			names, why, stale := make([]string, 0, len(outs)), "", false
			for _, o := range outs {
				names = append(names, o.g.recipient)
				stale = stale || o.stale
				if why == "" {
					why = o.reason
				}
			}
			if why == "" {
				why = L("id 不在涉及组的索引中")
			}
			globals = append(globals, acceptNote{id: e.ID, req: m.Req, reason: why, flagged: !indexHas(groups, e.ID), groups: strings.Join(names, ","), validity: map[bool]string{true: "stale"}[stale]})
		}
	}
	return globals, errs
}

// indexHas 报告 id 是否出现在任一可展示组的当前索引中。
func indexHas(groups map[string]*acceptGroup, id string) bool {
	for _, g := range groups {
		if g.displayable() && g.item(id) != nil {
			return true
		}
	}
	return false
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
	rows, errs := readOwnedLedger(filepath.Join(sub, ledgerName), task)
	last, _, delivered := indexLedger(rows)
	dead := deadRequests(rows)
	groups, gerrs := buildGroups(sub, delivered)
	errs = append(errs, gerrs...)
	globals, rerrs := routeEvidence(sub, delivered, last, dead, groups)
	errs = append(errs, rerrs...)

	indexed := false
	for _, g := range groups {
		if g.cur != nil || g.unreadReq != "" {
			indexed = true
		}
	}
	if !indexed {
		a.outf("%s\n", L("本任务未启用验收索引"))
		return nil
	}

	// 选取当前证据：可展示组内，失效候选入历史（stale），只在剩余候选中取最后一条。
	run := &acceptRun{snap: snap, cache: map[string]snapResult{}}
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		if !g.displayable() {
			continue
		}
		for _, it := range g.cur.items {
			cands := g.cands[it.ID]
			sort.SliceStable(cands, func(i, j int) bool {
				if cands[i].r.registered != cands[j].r.registered {
					return cands[i].r.registered < cands[j].r.registered
				}
				return cands[i].ev.Line < cands[j].ev.Line
			})
			pool := cands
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

	// 判定前一次性取齐当前索引全部不同的 scope 快照（含首轮失败）；判定只用这份。
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		if !g.displayable() {
			continue
		}
		for _, it := range g.cur.items {
			_, _ = run.snapshotOf(it.Repo, it.Base, it.pathsArg())
		}
	}
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		for i := range g.rows {
			if row := &g.rows[i]; row.cur != nil {
				row.validity, row.reason, row.snapUsed = run.judge(row.item, row.cur.ev)
			}
		}
	}

	// 判定后对每个键再取一次；任一失败或不同，所有快照相关项为 unknown。
	if reasons := run.moved(); len(reasons) > 0 {
		a.outf("%s\n", L("核对期间代码变化"))
		for _, r := range reasons {
			a.outf(L("  核对：%s\n"), r)
		}
		for _, k := range sortedKeys(groups) {
			g := groups[k]
			for i := range g.rows {
				if g.rows[i].snapUsed {
					g.rows[i].validity, g.rows[i].reason = "unknown", L("核对期间代码变化")
				}
			}
		}
	}

	for _, k := range sortedKeys(groups) {
		g := groups[k]
		if g.unreadReq != "" {
			a.outf(L("== 收件人 %s ==\n  索引来源 %s 正文无法读取：unknown\n"), g.recipient, g.unreadReq)
			continue
		}
		if !g.displayable() {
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
			if u.reason != "" {
				a.outf(L("  未索引 %s 证据 %s：%s\n"), u.id, u.req, u.reason)
			} else {
				a.outf(L("  未索引 %s 证据 %s\n"), u.id, u.req)
			}
		}
		a.outf(L("  汇总：必需 %d；已记录且快照匹配 %d/%d；外部证据 %d 项需人工核对；必需项缺证据 %d%s\n"), M, N, M, K, X, incomplete)
	}
	if len(globals) > 0 {
		a.outf("%s\n", L("未归属证据："))
		for _, n := range globals {
			a.outf(L("  证据 %s（%s）：%s"), n.id, n.req, n.reason)
			if n.validity == "stale" {
				a.outf("%s", L("（有效性 stale）"))
			}
			if n.groups != "" {
				a.outf(L("（涉及组 %s）"), n.groups)
			}
			if n.flagged {
				a.outf("%s", L("（未索引）"))
			}
			a.outf("\n")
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
