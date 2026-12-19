package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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
	v, help, err := a.parseArgs(args, L("用法：nakama accept --team <id> --task <task_id> [--strict]\n"), []string{"--team", "--task"}, []string{"--strict"})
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
	if len(v["--strict"]) > 0 {
		return a.runAcceptStrict(sub, task, takeSnapshot, strictContext(t))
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
		case "```nakama-declaration":
			kind = "declaration"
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
	Reviewer string   // 仅 review 项：advisor|owner，缺省 advisor；其他 via 为空
	Waiver   string   // 仅 review 项：A|B|no-code，空表示无豁免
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

// optString 区分缺省（未出现，ok 且 present 为假）、字符串，以及 null 或非字符串（不 ok）。
func optString(raw json.RawMessage) (val string, present, ok bool) {
	if len(raw) == 0 {
		return "", false, true
	}
	if string(raw) == "null" || json.Unmarshal(raw, &val) != nil {
		return "", true, false
	}
	return val, true, true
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
			Reviewer     json.RawMessage `json:"reviewer"`
			Waiver       json.RawMessage `json:"waiver"`
			WaiverReason json.RawMessage `json:"waiver_reason"`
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
		// 缺省（未出现）与显式非法（null、非字符串）分开判定。
		reviewer, hasReviewer, revOK := optString(raw.Reviewer)
		waiver, hasWaiver, waiverOK := optString(raw.Waiver)
		waiverReason, hasWaiverReason, reasonOK := optString(raw.WaiverReason)
		if (hasReviewer || hasWaiver) && *raw.Via != "review" {
			fail(L("索引行 reviewer 与 waiver 只能用于 review 项"))
			continue
		}
		if hasReviewer && (!revOK || (reviewer != "advisor" && reviewer != "owner")) {
			fail(L("索引行 reviewer 取值非法"))
			continue
		}
		if hasWaiver {
			if !waiverOK || (waiver != "A" && waiver != "B" && waiver != "no-code") {
				fail(L("索引行 waiver 取值非法"))
				continue
			}
			if !hasWaiverReason || !reasonOK || strings.TrimSpace(waiverReason) == "" {
				fail(L("索引行带 waiver 时 waiver_reason 必须非空"))
				continue
			}
			it.Waiver = waiver
		}
		if it.Via == "review" {
			it.Reviewer = "advisor"
			if hasReviewer {
				it.Reviewer = reviewer
			}
		}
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
// readOwnedLedger 的第三个返回值只在台账存在但读取失败时非空（不存在与空台账都为空）。
func readOwnedLedger(path, task string) ([]message, []string, string) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, ""
		}
		return nil, nil, err.Error()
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
	return rows, diags, ""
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
	m        ledgerMessage
	items    []indexItem
	errs     []string
	hasBlock bool
	unread   bool
	eff      *acceptHandoff // 生效索引来源：自身带块则是自身，否则是此前最近的带块交接
}

type acceptCand struct {
	ev       evidence
	r        ledgerMessage // 回报
	q        ledgerMessage // 所答复的请求（其 reviews 列表供审查范围判定）
	validity string        // 仅严格模式填写
	reason   string
	snapUsed bool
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
	flagged                   bool // 全局段：id 不在任何有效索引中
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
			h.unread = true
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
			parts := make([]string, 0, len(outs))
			for _, o := range outs {
				why := o.reason
				if why == "" {
					why = L("id 不在该组的索引中")
				}
				if o.stale {
					why = fmt.Sprintf(L("%s，有效性 stale"), why)
				}
				parts = append(parts, o.g.recipient+": "+why)
			}
			globals = append(globals, acceptNote{id: e.ID, req: m.Req, reason: strings.Join(parts, "; "), flagged: !indexHas(groups, e.ID)})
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

// acceptView 是一次只读核对的结果，纯计算、不输出。普通 accept 与 #138 的严格判定共用。
type acceptView struct {
	indexed   bool
	ledgerErr string
	last      map[string]ledgerMessage // 每个请求号的最终台账行（含生效送达位置）
	dead      map[string]bool
	groups    map[string]*acceptGroup
	globals   []acceptNote
	errs      []string
	moved     []string
	decls     []acceptDecl // 每条声明带 state：valid | history | invalid
	declErrs  []acceptDeclErr
	delivered []ledgerMessage // 已生效送达的台账行（严格判定的请求状态）
}

// evalAccept 计算每组的当前证据、有效性与核对结果；每项的全部候选保留在 g.cands 中。
func evalAccept(sub, task string, snap snapFunc, strict bool) *acceptView {
	rows, errs, ledgerErr := readOwnedLedger(filepath.Join(sub, ledgerName), task)
	last, _, delivered := indexLedger(rows)
	dead := deadRequests(rows)
	groups, gerrs := buildGroups(sub, delivered)
	errs = append(errs, gerrs...)
	globals, rerrs := routeEvidence(sub, delivered, last, dead, groups)
	errs = append(errs, rerrs...)
	v := &acceptView{ledgerErr: ledgerErr, last: last, dead: dead, groups: groups, globals: globals, errs: errs, delivered: delivered}
	v.decls, v.declErrs = collectDeclarations(sub, delivered)
	v.classifyDecls()

	for _, g := range groups {
		if g.cur != nil || g.unreadReq != "" {
			v.indexed = true
		}
	}
	if !v.indexed {
		return v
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
	if strict {
		// 严格模式：每条已归属候选与 self_review/waiver 声明都按同一份快照判定（ACC-19 两轮之间完成）。
		for _, k := range sortedKeys(groups) {
			g := groups[k]
			if !g.displayable() {
				continue
			}
			for _, it := range g.cur.items {
				cands := g.cands[it.ID]
				for i := range cands {
					cands[i].validity, cands[i].reason, cands[i].snapUsed = run.judge(it, cands[i].ev)
				}
			}
		}
		for i := range v.decls {
			d := &v.decls[i]
			if d.state != "valid" || (d.kind != "self_review" && d.kind != "waiver") {
				continue
			}
			g := groups[d.msg.To]
			if g == nil || g.cur == nil {
				continue
			}
			if it := g.item(d.id); it != nil {
				d.snapValidity, d.snapWhy = run.checkSnapshot(*it, d.snapshot)
			}
		}
	}

	v.moved = run.moved()
	if len(v.moved) > 0 {
		for _, k := range sortedKeys(groups) {
			g := groups[k]
			for i := range g.rows {
				if g.rows[i].snapUsed {
					g.rows[i].validity, g.rows[i].reason = "unknown", L("核对期间代码变化")
				}
			}
			for _, cands := range g.cands {
				for i := range cands {
					if cands[i].snapUsed {
						cands[i].validity, cands[i].reason = "unknown", L("核对期间代码变化")
					}
				}
			}
		}
		for i := range v.decls {
			if v.decls[i].snapValidity != "" {
				v.decls[i].snapValidity, v.decls[i].snapWhy = "unknown", L("核对期间代码变化")
			}
		}
	}
	return v
}

func (a *app) runAccept(sub, task string, snap snapFunc) error {
	a.printAccept(evalAccept(sub, task, snap, false))
	return nil
}

func (a *app) printAccept(v *acceptView) {
	if !v.indexed {
		a.outf("%s\n", L("本任务未启用验收索引"))
		return
	}
	if len(v.moved) > 0 {
		a.outf("%s\n", L("核对期间代码变化"))
		for _, r := range v.moved {
			a.outf(L("  核对：%s\n"), r)
		}
	}
	for _, k := range sortedKeys(v.groups) {
		g := v.groups[k]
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
	if len(v.globals) > 0 {
		a.outf("%s\n", L("未归属证据："))
		for _, n := range v.globals {
			a.outf(L("  证据 %s（%s）：%s"), n.id, n.req, n.reason)
			if n.flagged {
				a.outf("%s", L("（未索引）"))
			}
			a.outf("\n")
		}
	}
	if len(v.errs) > 0 {
		a.outf("%s\n", L("错误行："))
		for _, e := range v.errs {
			a.outf("  %s\n", e)
		}
	}
	a.outf("%s\n", L("最终裁决由 Owner 作出"))
}

// ---- 声明块（nakama-declaration）：解析、通道归位与语义分类 ----

var declKinds = map[string]bool{"self_review": true, "waiver": true, "external": true, "ruling": true, "change": true}

// acceptDecl 是一条已解析的声明。state 由 classifyDecls 填写：valid 生效，history 进历史（不生效、不报错），invalid 不生效并给出原因。
type acceptDecl struct {
	kind, handoff, id, result, reason, evidence, target, auth string
	snapshot                                                  json.RawMessage
	msg                                                       ledgerMessage // 声明消息；交接内联时为所在交接
	inline                                                    bool
	state, why                                                string
	snapValidity, snapWhy                                     string // 仅 self_review、waiver 且严格模式：快照对组内当前索引项的核对
}

// acceptDeclErr 是声明的错误行。gap 为真表示解析失败（计入 declaration_malformed）；位置无效只作为错误行。
type acceptDeclErr struct {
	req, reason string
	gap         bool
}

// collectDeclarations 按来源通道提取声明：声明消息（Owner→Worker、无 handoff/reply/status、已送达）与合格交接正文内联（仅 change）。
func collectDeclarations(sub string, delivered []ledgerMessage) ([]acceptDecl, []acceptDeclErr) {
	var decls []acceptDecl
	var errs []acceptDeclErr
	for _, m := range delivered {
		text, err := readAcceptBody(sub, m.Req)
		if err != nil {
			continue
		}
		var blocks []fencedBlock
		for _, b := range extractFenced(text) {
			if b.kind == "declaration" {
				blocks = append(blocks, b)
			}
		}
		if len(blocks) == 0 {
			continue
		}
		file := acceptBodyPath(sub, m.Req)
		toWorker := kindOf(m.From) == "owner" && kindOf(m.To) == "worker"
		channel := toWorker && m.Delivery == "SENT" && m.Fields["handoff"] == "" && m.Fields["reply"] == "" && m.Fields["status"] == ""
		inline := toWorker && m.Delivery == "SENT" && m.Fields["handoff"] != "" && m.Fields["reply"] == "async"
		for _, b := range blocks {
			if channel || inline {
				ds, es := parseDeclBlock(b, file, m, inline)
				decls = append(decls, ds...)
				errs = append(errs, es...)
				continue
			}
			errs = append(errs, acceptDeclErr{req: m.Req, reason: fmt.Sprintf("%s:%d %s", file, b.start, L("声明位置无效：只接受 Owner 发给 Worker 的声明消息或合格交接正文内的 change 声明"))})
		}
	}
	return decls, errs
}

func parseDeclBlock(b fencedBlock, file string, m ledgerMessage, inline bool) ([]acceptDecl, []acceptDeclErr) {
	if !b.closed {
		return nil, []acceptDeclErr{{req: m.Req, reason: fmt.Sprintf("%s:%d %s", file, b.start, L("块未闭合：到正文末尾没有结束 ```")), gap: true}}
	}
	var out []acceptDecl
	var errs []acceptDeclErr
	for _, ln := range b.lines {
		s := strings.TrimSpace(ln.text)
		if s == "" {
			continue
		}
		bad := func(reason string, gap bool) {
			errs = append(errs, acceptDeclErr{req: m.Req, reason: fmt.Sprintf("%s:%d %s", file, ln.no, reason), gap: gap})
		}
		var raw struct {
			Kind     string          `json:"kind"`
			Handoff  string          `json:"handoff"`
			ID       string          `json:"id"`
			Result   string          `json:"result"`
			Reason   string          `json:"reason"`
			Snapshot json.RawMessage `json:"snapshot"`
			Evidence string          `json:"evidence"`
			Target   string          `json:"target"`
			Auth     string          `json:"auth"`
		}
		if err := json.Unmarshal([]byte(s), &raw); err != nil {
			bad(L("无法解析的声明行"), true)
			continue
		}
		if !declKinds[raw.Kind] {
			bad(L("声明 kind 取值非法"), true)
			continue
		}
		if inline && raw.Kind != "change" {
			bad(L("交接正文内只接受 change 声明"), false)
			continue
		}
		target := raw.Target
		if inline && raw.Kind == "change" {
			if blank(target) {
				target = m.Req
			} else if target != m.Req {
				bad(L("声明 target 与所在交接不符"), true)
				continue
			}
		}
		if why := checkDecl(raw.Kind, raw.Handoff, raw.ID, raw.Result, raw.Reason, raw.Evidence, target, raw.Auth, raw.Snapshot); why != "" {
			bad(why, true)
			continue
		}
		out = append(out, acceptDecl{kind: raw.Kind, handoff: raw.Handoff, id: raw.ID, result: raw.Result, reason: raw.Reason,
			evidence: raw.Evidence, target: target, auth: raw.Auth, snapshot: raw.Snapshot, msg: m, inline: inline})
	}
	return out, errs
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// checkDecl 返回字段层面的问题（空串表示通过）。依据类字段（reason、auth）按去空白后判空。
func checkDecl(kind, handoff, id, result, reason, evidence, target, auth string, snap json.RawMessage) string {
	switch {
	case blank(handoff):
		return L("声明缺少 handoff")
	case blank(id):
		return L("声明缺少 id")
	case blank(reason):
		return L("声明缺少 reason")
	}
	snapOK := func() string {
		if len(snap) == 0 || string(snap) == "null" {
			return L("声明缺少 snapshot")
		}
		if _, why := decodeSnapshot(snap); why != "" {
			return why
		}
		return ""
	}
	switch kind {
	case "self_review":
		if result != "pass" && result != "fail" {
			return L("声明 result 取值非法")
		}
		return snapOK()
	case "waiver":
		if result != "pass" {
			return L("声明 result 取值非法")
		}
		return snapOK()
	case "external":
		if result != "pass" {
			return L("声明 result 取值非法")
		}
		if blank(evidence) {
			return L("声明缺少 evidence")
		}
	case "change":
		if blank(auth) {
			return L("声明缺少 auth")
		}
		if blank(target) {
			return L("声明缺少 target")
		}
	}
	return ""
}

// classifyDecls 按 #137 h2 裁决给每条声明标记 valid / history / invalid。change 绑定早期来源，不受当前谱系限制。
func (v *acceptView) classifyDecls() {
	lineage := map[string]map[*acceptHandoff]*acceptHandoff{}
	for k, g := range v.groups {
		lineage[k] = g.execLineage()
	}
	for i := range v.decls {
		d := &v.decls[i]
		d.state, d.why = v.judgeDecl(d, lineage)
	}
}

// isSyncAnswer 报告台账行是否为对同步请求的实际同步答复（与 indexLedger 的 syncAnswer 判定一致）。
func (v *acceptView) isSyncAnswer(m ledgerMessage) bool {
	return m.Delivery == "SYNC" && m.Fields["status"] != "" && v.last[m.Fields["responds_to"]].Fields["reply"] == "sync"
}

func (v *acceptView) judgeDecl(d *acceptDecl, lineage map[string]map[*acceptHandoff]*acceptHandoff) (string, string) {
	g := v.groups[d.msg.To]
	if g == nil {
		return "invalid", L("声明收件人不是有合格交接的 Worker 组")
	}
	src := g.handoffFor(d.handoff)
	if src == nil {
		return "invalid", L("声明指向的交接不是该组的合格交接")
	}
	if !requestLiveWith(v.dead, d.msg.message) {
		return "invalid", L("声明消息已取消、替代或失效")
	}
	if v.dead[d.handoff] || !requestLiveWith(v.dead, src.m.message) {
		return "invalid", L("所指交接已取消、替代或失效")
	}
	if !src.isExec() {
		return "invalid", L("声明指向的交接必须是真实执行交接")
	}
	if d.target != "" {
		dst := g.handoffFor(d.target)
		if dst == nil || v.dead[d.target] || !requestLiveWith(v.dead, dst.m.message) {
			return "invalid", L("target 不是该组存活的合格交接")
		}
		if !dst.isExec() {
			return "invalid", L("target 必须是真实执行交接")
		}
	}
	if d.evidence != "" {
		ev, ok := v.last[d.evidence]
		delivered := ok && ev.deliveredFrom > 0 && (ev.Delivery == "SENT" || v.isSyncAnswer(ev))
		if !delivered || v.dead[d.evidence] || !requestLiveWith(v.dead, ev.message) {
			return "invalid", L("evidence 未送达或已失效")
		}
		if d.kind == "external" && (ev.Fields["status"] == "" || d.msg.deliveredFrom <= 0 || ev.deliveredFrom >= d.msg.deliveredFrom) {
			return "invalid", L("external 的 evidence 必须是已送达回报，且生效行早于声明")
		}
	}
	if d.kind == "change" {
		return "valid", ""
	}
	if lineage[d.msg.To][src] != g.execCur() {
		return "history", L("旧索引")
	}
	return "valid", ""
}

// ---- 要求谱系与缺口（#137） ----

type strictCtx struct {
	hadAdvisor bool // 编组曾有 Advisor（在册或已停用）
	hasAdvisor bool // 编组当前在册有 Advisor
}

// acceptGap 是 requirementGaps 的一条缺口。Code 为稳定英文标识，Detail 为本地化说明。
type acceptGap struct {
	Group, Req, ID, Code, Detail, Fix string
}

// requirementGaps 只读地判定要求谱系缺口。普通 accept 输出不依赖它。
func (v *acceptView) requirementGaps(ctx strictCtx) []acceptGap {
	var gaps []acceptGap
	add := func(group, req, id, code, detail string) {
		gaps = append(gaps, acceptGap{Group: group, Req: req, ID: id, Code: code, Detail: detail})
	}
	if v.ledgerErr != "" {
		add("", "", "", "ledger_unreadable", L("台账存在但无法读取"))
	}
	for _, e := range v.declErrs {
		if e.gap {
			add("", e.req, "", "declaration_malformed", e.reason)
		}
	}
	approved := v.approvedChanges()

	anyExec, anyIndex, firstExec := false, false, ""
	for _, k := range sortedKeys(v.groups) {
		g := v.groups[k]
		for _, h := range g.handoffs {
			if !h.isExec() && h.hasBlock && !h.unread {
				add(g.recipient, h.m.Req, "", "control_block", L("控制消息不得携带索引块"))
			}
		}
		if g.execCur() != nil {
			anyIndex = true
		}
		if ex := g.executions(); len(ex) > 0 {
			anyExec = true
			if firstExec == "" {
				firstExec = ex[0].m.Req
			}
		}
	}
	if anyExec && !anyIndex {
		add("", firstExec, "", "no_index", L("有真实执行交接，但没有任何索引块"))
	}
	for _, k := range sortedKeys(v.groups) {
		v.groupGaps(v.groups[k], ctx, approved, add)
	}
	v.mergedReviewGaps(add)
	return gaps
}

func changeKey(handoff, id, target string) string { return handoff + "\x00" + id + "\x00" + target }

// approvedChanges 返回 valid 的 change 声明绑定键 (handoff, id, target)。绑定是一次性的：只匹配这一次变更。
func (v *acceptView) approvedChanges() map[string]bool {
	out := map[string]bool{}
	for _, d := range v.decls {
		if d.kind == "change" && d.state == "valid" {
			out[changeKey(d.handoff, d.id, d.target)] = true
		}
	}
	return out
}

func (h *acceptHandoff) isExec() bool {
	return h.m.Fields["execution_request"] == "" && h.m.Fields["resumes"] == ""
}

// executions 返回真实执行交接（不带 execution_request 或 resumes），按生效送达顺序。
func (g *acceptGroup) executions() []*acceptHandoff {
	var out []*acceptHandoff
	for _, h := range g.handoffs {
		if h.isExec() {
			out = append(out, h)
		}
	}
	return out
}

// execCur 是真实执行交接中最后一个带块的交接：严格判定的索引来源，不受控制消息影响。
func (g *acceptGroup) execCur() *acceptHandoff {
	var cur *acceptHandoff
	for _, h := range g.executions() {
		if h.hasBlock {
			cur = h
		}
	}
	return cur
}

// execLineage 给每条真实执行交接标出其生效来源（ACC-10，只在真实执行交接上计算）。
func (g *acceptGroup) execLineage() map[*acceptHandoff]*acceptHandoff {
	out := map[*acceptHandoff]*acceptHandoff{}
	var cur *acceptHandoff
	for _, h := range g.executions() {
		if h.hasBlock {
			cur = h
		}
		out[h] = cur
	}
	return out
}

// weakens：H 相对 P 是否弱化。包括：非必需、via/仓库/基线变化、范围未覆盖原范围、新增或换档豁免，
// 以及 reviewer 由 advisor 改为 owner（任何编组都需要声明，#137 h2 裁决）。
func weakens(p, h indexItem) bool {
	switch {
	case !h.Required, p.Via != h.Via, p.Repo != h.Repo, p.Base != h.Base:
		return true
	case !(h.All || (!p.All && subsetOf(p.Paths, h.Paths))):
		return true
	case p.Reviewer == "advisor" && h.Reviewer == "owner":
		return true
	}
	return h.Waiver != "" && h.Waiver != p.Waiver
}

func subsetOf(a, b []string) bool {
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

func (v *acceptView) groupGaps(g *acceptGroup, ctx strictCtx, approved map[string]bool, add func(group, req, id, code, detail string)) {
	execs := g.executions()
	if len(execs) == 0 {
		return
	}
	idx := map[string]int{}
	for i, h := range execs {
		idx[h.m.Req] = i
	}

	// 补录：带块交接列出的同组更早无块执行交接。
	backfilled := map[string]bool{}
	for i, h := range execs {
		for _, p := range splitReqs(h.m.Fields["backfills"]) {
			j, ok := idx[p]
			if ok && !h.unread && h.hasBlock && j < i && !execs[j].hasBlock && !execs[j].unread {
				backfilled[p] = true
				continue
			}
			add(g.recipient, h.m.Req, p, "backfill_invalid", L("补录无效：只能由带块的交接补录同组更早的无块执行交接"))
		}
	}

	for _, h := range execs {
		switch {
		case h.unread:
			add(g.recipient, h.m.Req, "", "body_unreadable", L("交接正文无法读取"))
		case !h.hasBlock:
			if !backfilled[h.m.Req] {
				add(g.recipient, h.m.Req, "", "handoff_without_block", L("执行交接没有 nakama-acceptance 索引块"))
			}
		default:
			if len(h.items) == 0 {
				add(g.recipient, h.m.Req, "", "empty_block", L("索引块内没有有效项"))
			}
			if len(h.errs) > 0 {
				add(g.recipient, h.m.Req, "", "index_incomplete", L("索引块有错误行"))
			}
		}
	}

	// 要求谱系：只跟踪必需项。变更须有绑定 (源交接, id, 本交接) 的 valid change 声明；未获准的变更保留原要求，
	// 并按项记为待决（首次未获准的交接）。恢复为同等或更强、或获准后移除待决；所有交接处理完后输出剩余待决项。
	type reqEntry struct {
		item indexItem
		src  string
	}
	R := map[string]reqEntry{}
	pending := map[string]string{} // id -> 首次未获准的交接 req
	for _, h := range execs {
		if h.unread || !h.hasBlock {
			continue
		}
		cur := map[string]indexItem{}
		for _, it := range h.items {
			cur[it.ID] = it
		}
		prev := make(map[string]bool, len(R))
		for id := range R {
			prev[id] = true
		}
		for _, id := range sortedKeys(R) {
			P := R[id]
			H, ok := cur[id]
			if ok && H.Required && !weakens(P.item, H) {
				delete(pending, id)
				R[id] = reqEntry{H, h.m.Req}
				continue
			}
			if approved[changeKey(P.src, id, h.m.Req)] {
				delete(pending, id)
				if ok && H.Required {
					R[id] = reqEntry{H, h.m.Req}
				} else {
					delete(R, id)
				}
				continue
			}
			if _, seen := pending[id]; !seen {
				pending[id] = h.m.Req
			}
		}
		for _, id := range sortedKeys(cur) {
			H := cur[id]
			if prev[id] || !H.Required {
				continue
			}
			if ctx.hadAdvisor && H.Reviewer == "owner" && !approved[changeKey(h.m.Req, id, h.m.Req)] {
				add(g.recipient, h.m.Req, id, "reviewer_owner_unauthorized", L("编组曾有 Advisor，reviewer 首次为 owner 但没有绑定本交接的有效 change 声明"))
				continue
			}
			R[id] = reqEntry{H, h.m.Req}
		}
	}
	for _, id := range sortedKeys(pending) {
		add(g.recipient, pending[id], id, "undeclared_change", L("必需项被删除或弱化，且没有有效的 change 声明"))
	}
}

// mergedReviewGaps：同一 repo 下两个及以上 Worker 组（取真实执行的索引来源）含必需 review 项时，须共享一个 review id，
// 其 repo/base/paths 一致且覆盖各组索引路径并集。
func (v *acceptView) mergedReviewGaps(add func(group, req, id, code, detail string)) {
	byRepo := map[string][]*acceptHandoff{}
	for _, k := range sortedKeys(v.groups) {
		ec := v.groups[k].execCur()
		if ec == nil {
			continue
		}
		repos := map[string]bool{}
		for _, it := range ec.items {
			if it.Required && it.Via == "review" {
				repos[it.Repo] = true
			}
		}
		for _, r := range sortedKeys(repos) {
			byRepo[r] = append(byRepo[r], ec)
		}
	}
	for _, repo := range sortedKeys(byRepo) {
		if hs := byRepo[repo]; len(hs) >= 2 && !sharedReviewScope(hs, repo) {
			add(repo, "", "", "merged_review_scope", L("多个 Worker 组的必需 review 项没有共享的 id，或 repo/base/paths 不一致，或 paths 未覆盖各组索引路径的并集"))
		}
	}
}

func findReview(h *acceptHandoff, id, repo string) *indexItem {
	for i := range h.items {
		it := &h.items[i]
		if it.ID == id && it.Repo == repo && it.Required && it.Via == "review" {
			return it
		}
	}
	return nil
}

func sharedReviewScope(hs []*acceptHandoff, repo string) bool {
	unionAll := false
	var union []string
	for _, h := range hs {
		for _, it := range h.items {
			if it.Repo == repo {
				unionAll = unionAll || it.All
				union = append(union, it.Paths...)
			}
		}
	}
	union = normalizePaths(union)
	for _, ref := range hs[0].items {
		if ref.Repo != repo || !ref.Required || ref.Via != "review" {
			continue
		}
		shared := true
		for _, h := range hs[1:] {
			o := findReview(h, ref.ID, repo)
			if o == nil || o.Base != ref.Base || o.All != ref.All || !slices.Equal(o.Paths, ref.Paths) {
				shared = false
				break
			}
		}
		if shared && (ref.All || (!unionAll && subsetOf(union, ref.Paths))) {
			return true
		}
	}
	return false
}

// ---- 严格判定（#138 accept --strict）：在 requirementGaps 之上增加证据类缺口，只读，结果为结构化缺口 ----

// strictContext 从编组事实构造 strictCtx：在册 Advisor，或已停用实例中有 advisor。
func strictContext(t *Team) strictCtx {
	ctx := strictCtx{hadAdvisor: t.hasAdvisor(), hasAdvisor: t.hasAdvisor()}
	for _, x := range t.Retired {
		if x.Role == "advisor" {
			ctx.hadAdvisor = true
		}
	}
	return ctx
}

// strictGaps 返回严格缺口与信息行（不计缺口）。只能用于严格模式的 view（evalAccept(..., true)）。
func (v *acceptView) strictGaps(ctx strictCtx) ([]acceptGap, []string) {
	gaps := v.requirementGaps(ctx)
	var infos []string
	if len(v.errs) > 0 {
		gaps = append(gaps, acceptGap{Code: "record_errors", Detail: fmt.Sprintf(L("存在 %d 条无法核对的记录（台账归属、证据块或正文），不能确认其中不含失败"), len(v.errs))})
	}
	if len(v.moved) > 0 {
		gaps = append(gaps, acceptGap{Code: "moved_during_check", Detail: L("核对期间代码变化，快照相关判定不能沿用")})
	}
	if v.hasExecution() {
		gaps = append(gaps, v.strictItemGaps(ctx, &infos)...)
		gaps = append(gaps, v.strictRequestGaps()...)
		gaps = append(gaps, v.strictReviewAnswerGaps()...)
	} else if len(gaps) == 0 {
		infos = append(infos, L("无执行交接，严格检查通过"))
	}
	for i := range gaps {
		if gaps[i].Detail == "" {
			gaps[i].Detail = codeDetail(gaps[i].Code)
		}
		if gaps[i].Fix == "" {
			gaps[i].Fix = remedy(gaps[i].Code)
		}
	}
	return gaps, infos
}

func (v *acceptView) hasExecution() bool {
	for _, g := range v.groups {
		if len(g.executions()) > 0 {
			return true
		}
	}
	return false
}

// strictItemGaps 逐组检查真实执行的索引来源中的必需项（ACC-31 之外的证据判定）。
func (v *acceptView) strictItemGaps(ctx strictCtx, infos *[]string) []acceptGap {
	var out []acceptGap
	for _, k := range sortedKeys(v.groups) {
		g := v.groups[k]
		ec := g.execCur()
		if ec == nil {
			continue
		}
		for _, it := range ec.items {
			if !it.Required {
				continue
			}
			req := ec.m.Req
			code, reqs, info := "", []string(nil), ""
			switch {
			case it.Waiver != "":
				if !v.waiverConfirmed(g, it) {
					code = "waiver_unconfirmed"
				}
			case it.Via == "ci" || it.Via == "browser" || it.Via == "manual":
				code, reqs = v.externalCheck(g, it)
			case it.Via == "review" && it.Reviewer == "owner":
				code, reqs, info = v.ownerCheck(ctx, g, it)
			default:
				code, reqs = v.advisorCheck(g, it)
			}
			if info != "" {
				*infos = append(*infos, info)
			}
			if code == "" {
				continue
			}
			if len(reqs) > 0 {
				req = strings.Join(reqs, ",")
			}
			out = append(out, acceptGap{Group: g.recipient, Req: req, ID: it.ID, Code: code})
		}
	}
	return out
}

func (v *acceptView) waiverConfirmed(g *acceptGroup, it indexItem) bool {
	for _, d := range v.decls {
		if d.kind == "waiver" && d.state == "valid" && d.msg.To == g.recipient && d.id == it.ID && d.snapValidity == "match" {
			return true
		}
	}
	return false
}

// coverReqs 返回同仓所有含同 id 必需 review 项的 Worker 组的真实执行来源请求号；审查请求的 reviews 必须全部覆盖。
func (v *acceptView) coverReqs(it indexItem) []string {
	var out []string
	for _, k := range sortedKeys(v.groups) {
		ec := v.groups[k].execCur()
		if ec == nil {
			continue
		}
		for _, o := range ec.items {
			if o.ID == it.ID && o.Required && o.Via == "review" && o.Repo == it.Repo {
				out = append(out, ec.m.Req)
				break
			}
		}
	}
	return out
}

// advisorCheck 判定 local 项与 Advisor 审查的 review 项：任一有效候选 fail/blocked/not_run 即失败（与到达顺序无关）；
// 否则需要至少一条有效 pass，review 项的 pass 还须来自覆盖全部相关执行请求的审查。
func (v *acceptView) advisorCheck(g *acceptGroup, it indexItem) (string, []string) {
	need := []string(nil)
	if it.Via == "review" {
		need = v.coverReqs(it)
	}
	var fails []string
	pass, partial := false, false
	for _, c := range g.cands[it.ID] {
		if c.validity != "match" {
			continue
		}
		if c.ev.Result != "pass" {
			fails = append(fails, c.r.Req)
			continue
		}
		if it.Via == "review" && !coversAll(splitReqs(c.q.Fields["reviews"]), need) {
			partial = true
			continue
		}
		pass = true
	}
	switch {
	case len(fails) > 0:
		return "effective_failure", fails
	case pass:
		return "", nil
	case partial:
		return "merged_review_partial", nil
	}
	return "no_valid_pass", nil
}

// ownerCheck：reviewer=owner 先看 Advisor 证据；否则仅在编组无在册 Advisor 时允许有效 self_review 声明（单列为非独立）。
func (v *acceptView) ownerCheck(ctx strictCtx, g *acceptGroup, it indexItem) (string, []string, string) {
	code, reqs := v.advisorCheck(g, it)
	if code == "effective_failure" {
		return code, reqs, ""
	}
	if code == "" {
		return "", nil, ""
	}
	if ctx.hasAdvisor {
		return "owner_self_review_with_advisor", nil, ""
	}
	var fails, passes []string
	for _, d := range v.decls {
		if d.kind != "self_review" || d.state != "valid" || d.msg.To != g.recipient || d.id != it.ID || d.snapValidity != "match" {
			continue
		}
		if d.result == "fail" {
			fails = append(fails, d.msg.Req)
		} else {
			passes = append(passes, d.msg.Req)
		}
	}
	switch {
	case len(fails) > 0:
		return "effective_failure", fails, ""
	case len(passes) > 0:
		return "", nil, fmt.Sprintf(L("Owner 自审（非独立审查）：%s %s %s"), g.recipient, it.ID, passes[0])
	}
	return "no_valid_pass", nil, ""
}

// externalCheck：ci/browser/manual 项须当前候选为有效 pass 且被绑定的 external 声明确认；所有有效候选中的非 pass 结论都阻断。
func (v *acceptView) externalCheck(g *acceptGroup, it indexItem) (string, []string) {
	var fails []string
	for _, c := range g.cands[it.ID] {
		if (c.validity == "match" || c.validity == "external") && c.ev.Result != "pass" {
			fails = append(fails, c.r.Req)
		}
	}
	if len(fails) > 0 {
		return "effective_failure", fails
	}
	var row *acceptRow
	for i := range g.rows {
		if g.rows[i].item.ID == it.ID {
			row = &g.rows[i]
		}
	}
	if row == nil || row.cur == nil || row.cur.ev.Result != "pass" || row.validity != "external" {
		return "no_valid_pass", nil
	}
	for _, d := range v.decls {
		if d.kind == "external" && d.state == "valid" && d.msg.To == g.recipient && d.id == it.ID && d.evidence == row.cur.r.Req {
			return "", nil
		}
	}
	return "external_unconfirmed", nil
}

// openState 返回请求的未结状态（WAITING、PAUSED、BLOCKED），已结或未送达返回空串。
func (v *acceptView) openState(req string) string {
	m, ok := v.last[req]
	if !ok || m.Fields["reply"] == "" || m.Delivery == "NOT_SENT" || m.Delivery == "UNKNOWN" {
		return ""
	}
	switch st := replyState(req, v.last, v.delivered, "WAITING"); st {
	case "WAITING", "PAUSED", "BLOCKED":
		return st
	}
	return ""
}

// lineageReqs 返回各组真实执行谱系中（execCur 及其后、未被取消或替代）的执行请求号。
func (v *acceptView) lineageReqs() map[string]bool {
	out := map[string]bool{}
	for _, g := range v.groups {
		ec := g.execCur()
		if ec == nil {
			continue
		}
		seen := false
		for _, h := range g.executions() {
			seen = seen || h == ec
			if seen && !v.dead[h.m.Req] {
				out[h.m.Req] = true
			}
		}
	}
	return out
}

// strictRequestGaps：当前谱系中的执行交接，以及引用它们的 Owner→Advisor 审查请求，仍未结时单列。
func (v *acceptView) strictRequestGaps() []acceptGap {
	lineage := v.lineageReqs()
	var out []acceptGap
	for _, k := range sortedKeys(v.groups) {
		g := v.groups[k]
		for _, h := range g.executions() {
			if lineage[h.m.Req] && v.openState(h.m.Req) != "" {
				out = append(out, acceptGap{Group: g.recipient, Req: h.m.Req, Code: "request_open"})
			}
		}
	}
	for _, m := range v.delivered {
		if kindOf(m.From) != "owner" || kindOf(m.To) != "advisor" || v.dead[m.Req] {
			continue
		}
		for _, p := range splitReqs(m.Fields["reviews"]) {
			if lineage[p] && v.openState(m.Req) != "" {
				out = append(out, acceptGap{Req: m.Req, Code: "request_open"})
				break
			}
		}
	}
	return out
}

// strictReviewAnswerGaps：已答复（REPLIED）的 Owner→Advisor 审查请求，若没有为任何相关必需 review 项贡献有效候选，单列。
func (v *acceptView) strictReviewAnswerGaps() []acceptGap {
	lineage := v.lineageReqs()
	var out []acceptGap
	for _, m := range v.delivered {
		if kindOf(m.From) != "owner" || kindOf(m.To) != "advisor" || v.dead[m.Req] {
			continue
		}
		relevant := false
		for _, p := range splitReqs(m.Fields["reviews"]) {
			if lineage[p] && v.reviewsRequired(p) {
				relevant = true
			}
		}
		if !relevant || replyState(m.Req, v.last, v.delivered, "WAITING") != "REPLIED" || v.answersRequired(m.Req, splitReqs(m.Fields["reviews"])) {
			continue
		}
		out = append(out, acceptGap{Req: m.Req, Code: "review_no_valid_answer"})
	}
	return out
}

// codeDetail 是严格判定缺口的说明文案（需求编码的 Detail 由 requirementGaps 给出）。
func codeDetail(code string) string {
	switch code {
	case "effective_failure":
		return L("存在有效的失败、阻塞或未执行结论；较晚的通过不能覆盖它")
	case "no_valid_pass":
		return L("缺少有效的通过证据")
	case "merged_review_partial":
		return L("审查请求没有覆盖同仓全部相关 Worker 组的执行请求，局部通过不计入")
	case "waiver_unconfirmed":
		return L("豁免缺少有效的 waiver 声明，或快照与当前代码不符")
	case "owner_self_review_with_advisor":
		return L("编组有在册 Advisor，不能以 Owner 自审代替独立审查")
	case "external_unconfirmed":
		return L("外部证据缺少绑定当前候选回报的 external 确认")
	case "request_open":
		return L("相关请求仍在等待、暂停或阻塞")
	case "review_no_valid_answer":
		return L("审查请求已答复，但答复没有为任何相关必需 review 项贡献有效候选")
	}
	return code
}

// remedy 是每类缺口的补救建议（严格段输出）。
func remedy(code string) string {
	switch code {
	case "ledger_unreadable":
		return L("修复台账读取权限后重新核对")
	case "no_index":
		return L("向原 Worker 补发带 nakama-acceptance 索引块的交接")
	case "control_block":
		return L("移除控制消息中的索引块；控制消息不参与要求谱系")
	case "handoff_without_block":
		return L("补发带索引块的补录交接，并用 --set backfills=<旧 req> 关联")
	case "empty_block":
		return L("补发包含必需项的索引块")
	case "index_incomplete":
		return L("修正索引错误行后补发交接")
	case "body_unreadable":
		return L("恢复交接正文后重新核对")
	case "backfill_invalid":
		return L("补录目标须为同组更早的无块执行交接，并由带块交接发出")
	case "undeclared_change":
		return L("补发绑定来源交接、项与本交接的 change 声明，或恢复为原要求")
	case "reviewer_owner_unauthorized":
		return L("补发绑定本交接的 change 声明，或把 reviewer 改回 advisor")
	case "merged_review_scope":
		return L("统一同仓各组必需 review 项的 id、repo、base，并让 paths 覆盖各组路径并集")
	case "declaration_malformed":
		return L("修正声明行后重新发送声明消息")
	case "effective_failure":
		return L("修复后补派复审，让新的有效通过替换失败结论")
	case "no_valid_pass":
		return L("补派验证或审查，取得该项的有效通过证据")
	case "merged_review_partial":
		return L("补派审查，并在 reviews 中列全部相关执行 req")
	case "waiver_unconfirmed":
		return L("Owner 对当前代码重新发送 waiver 声明（快照需匹配）")
	case "owner_self_review_with_advisor":
		return L("改由 Advisor 独立审查")
	case "external_unconfirmed":
		return L("Owner 对当前候选的回报发送 external 声明确认")
	case "request_open":
		return L("等待、补读或处理该请求的回报后再判定")
	case "review_no_valid_answer":
		return L("补派审查或复审，取得有效的 review 候选")
	case "record_errors":
		return L("修复或清理无法核对的台账、证据或正文记录")
	case "moved_during_check":
		return L("代码在核对期间变化，重新运行 accept --strict")
	}
	return ""
}

// runAcceptStrict 先输出普通报告，再输出严格段；有缺口返回 errExit。
func (a *app) runAcceptStrict(sub, task string, snap snapFunc, ctx strictCtx) error {
	v := evalAccept(sub, task, snap, true)
	a.printAccept(v)
	gaps, infos := v.strictGaps(ctx)
	if len(gaps) == 0 {
		a.outf("%s\n", L("严格检查：满足"))
	} else {
		a.outf(L("严格检查：未满足（%d 项）\n"), len(gaps))
	}
	for _, in := range infos {
		a.outf("  %s\n", in)
	}
	for _, g := range gaps {
		a.outf(L("  [%s] %s %s %s：%s；补救：%s\n"), g.Code, g.Group, g.Req, g.ID, g.Detail, g.Fix)
	}
	if len(gaps) > 0 {
		return errExit
	}
	return nil
}

// coversAll 报告 have 是否包含 need 的全部请求号。
func coversAll(have, need []string) bool {
	for _, n := range need {
		if !slices.Contains(have, n) {
			return false
		}
	}
	return true
}

// reviewsRequired 报告某执行请求的真实执行交接中是否含必需 review 项。
func (v *acceptView) reviewsRequired(req string) bool {
	for _, g := range v.groups {
		if ec := g.execCur(); ec != nil && ec.m.Req == req {
			for _, it := range ec.items {
				if it.Required && it.Via == "review" {
					return true
				}
			}
		}
	}
	return false
}

// answersRequired 报告审查请求 req 是否为所引用组真实执行的必需 review 项归属了候选（不看快照是否放行）。
func (v *acceptView) answersRequired(req string, reviews []string) bool {
	for _, g := range v.groups {
		ec := g.execCur()
		if ec == nil || !slices.Contains(reviews, ec.m.Req) {
			continue
		}
		for _, it := range ec.items {
			if !it.Required || it.Via != "review" {
				continue
			}
			for _, c := range g.cands[it.ID] {
				if c.q.Req == req {
					return true
				}
			}
		}
	}
	return false
}
