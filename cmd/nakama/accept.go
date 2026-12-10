package main

import (
	"bytes"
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

// accept：只读地把交接包的 nakama-acceptance 索引与各回报的 nakama-evidence 证据对齐，逐项报告结果与有效性。
// 不写台账与任务目录、不执行索引中的 check、不投递。最终裁决由 Owner 作出，本命令从不输出 ACCEPTED。

type snapFunc func(repo, base string, paths []string) (snapshot, error)

var (
	acceptVias    = map[string]bool{"local": true, "ci": true, "browser": true, "manual": true, "review": true}
	acceptResults = map[string]bool{"pass": true, "fail": true, "not_run": true, "blocked": true}
	snapshotKeys  = []string{"repo", "base", "head", "paths", "patch_sha256", "untracked"}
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
	if _, err := os.Stat(sub); err != nil {
		return a.fail(L("任务 %s 没有任务目录。"), task)
	}
	return a.runAccept(sub, takeSnapshot)
}

// ---- 块提取（按行；围栏必须独占一行） ----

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

// ---- 索引 ----

type indexItem struct {
	ID       string
	Required bool
	Via      string
	Repo     string
	Base     string
	All      bool
	Paths    []string
	Ref      string
	Src      string
}

func (it indexItem) pathsArg() []string {
	if it.All {
		return nil
	}
	return it.Paths
}

func parseIndexBlock(b fencedBlock, file, src string, seen map[string]bool) ([]indexItem, []string) {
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
			Ref string `json:"ref"`
		}
		if err := json.Unmarshal([]byte(s), &raw); err != nil {
			fail(L("无法解析的索引行"))
			continue
		}
		if raw.ID == nil || *raw.ID == "" {
			fail(L("索引行缺少 id"))
			continue
		}
		if raw.Required == nil {
			fail(L("索引行缺少 required"))
			continue
		}
		if raw.Via == nil || !acceptVias[*raw.Via] {
			fail(L("索引行 via 取值非法"))
			continue
		}
		if raw.Scope == nil || raw.Scope.Repo == nil || *raw.Scope.Repo == "" || !filepath.IsAbs(*raw.Scope.Repo) {
			fail(L("索引行 scope.repo 须为绝对路径"))
			continue
		}
		if raw.Scope.Base == nil || *raw.Scope.Base == "" {
			fail(L("索引行缺少 scope.base"))
			continue
		}
		it := indexItem{ID: *raw.ID, Required: *raw.Required, Via: *raw.Via, Repo: *raw.Scope.Repo, Base: *raw.Scope.Base, Ref: raw.Ref, Src: src}
		var star string
		if json.Unmarshal(raw.Scope.Paths, &star) == nil && star == "*" {
			it.All = true
		} else {
			var list []string
			if json.Unmarshal(raw.Scope.Paths, &list) != nil || len(list) == 0 || slices.Contains(list, "") {
				fail(L("索引行 scope.paths 须为非空字符串数组或 \"*\""))
				continue
			}
			it.Paths = list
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
	File                                               string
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
		if raw.ID == nil || *raw.ID == "" {
			fail(L("证据行缺少 id"))
			continue
		}
		if raw.Result == nil || !acceptResults[*raw.Result] {
			fail(L("证据行 result 取值非法"))
			continue
		}
		if raw.Env == nil {
			fail(L("证据行缺少 env"))
			continue
		}
		via, ok := evidenceVia(*raw.Env)
		if !ok {
			fail(L("证据行 env 取值非法"))
			continue
		}
		out = append(out, evidence{ID: *raw.ID, Result: *raw.Result, Check: raw.Check, Env: *raw.Env, Via: via,
			Artifact: raw.Artifact, ArtifactSHA: raw.ArtifactSHA, Snapshot: raw.Snapshot, File: file, Line: ln.no})
	}
	return out, errs
}

// ---- 快照比对 ----

func decodeSnapshot(raw json.RawMessage) (snapshot, string) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return snapshot{}, L("快照不是 JSON 对象")
	}
	for _, k := range snapshotKeys {
		if _, ok := m[k]; !ok {
			return snapshot{}, fmt.Sprintf(L("快照缺少 %s"), k)
		}
	}
	if u := bytes.TrimSpace(m["untracked"]); len(u) == 0 || u[0] != '[' {
		return snapshot{}, L("untracked 必须是数组")
	}
	var s snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return snapshot{}, L("快照字段类型不合法")
	}
	return s, ""
}

func pathsMatch(raw any, it indexItem) bool {
	if it.All {
		s, ok := raw.(string)
		return ok && s == "*"
	}
	list, ok := raw.([]any)
	if !ok {
		return false
	}
	got := make([]string, 0, len(list))
	for _, x := range list {
		s, ok := x.(string)
		if !ok {
			return false
		}
		got = append(got, s)
	}
	want := append([]string(nil), it.Paths...)
	sort.Strings(got)
	sort.Strings(want)
	return slices.Equal(got, want)
}

func sameSnapshot(a, b snapshot) bool {
	if a.PatchSha != b.PatchSha || len(a.Untracked) != len(b.Untracked) {
		return false
	}
	for i := range a.Untracked {
		if a.Untracked[i] != b.Untracked[i] {
			return false
		}
	}
	return true
}

// ---- 运行态：快照缓存（判定用第一次结果；全部判定后重算一次核对） ----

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

func pathKey(paths []string) string {
	if paths == nil {
		return "*"
	}
	return "list:" + strings.Join(paths, "\x00")
}

func (r *acceptRun) snapshotOf(repo, base string, paths []string) (snapshot, error) {
	key := repo + "\x00" + base + "\x00" + pathKey(paths)
	if res, ok := r.cache[key]; ok {
		return res.snap, res.err
	}
	s, err := r.snap(repo, base, paths)
	r.cache[key] = snapResult{s, err}
	r.calls = append(r.calls, snapCall{key, repo, base, paths})
	return s, err
}

// changed：对每个已用于判定的快照再算一次；任一失败或不同即视为核对期间代码变化。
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
	if !sameSnapshot(cur, s) {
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

// judge 按 3.4 的顺序给出有效性；先命中先定。via 与当前证据的选择在调用方完成。
func (r *acceptRun) judge(it indexItem, ev evidence) (validity, reason string, snapUsed bool) {
	if ev.Result == "pass" && strings.TrimSpace(ev.Check) == "" {
		return "unknown", L("pass 证据缺少 check"), false
	}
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
	if it.Via == "local" || it.Via == "review" {
		return "match", "", snapUsed
	}
	return "external", note, snapUsed
}

// ---- 分组、归属与输出 ----

type acceptHandoff struct {
	m          ledgerMessage
	hasBlock   bool
	items      []indexItem
	errs       []string
	eff        *acceptHandoff // 生效索引来源（自身带块则是自身）
	unreadable bool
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

type acceptGroup struct {
	recipient string
	handoffs  []*acceptHandoff
	cur       *acceptHandoff
	unreadReq string
	cands     map[string][]acceptCand
	rows      []acceptRow
	unindexed []string
	history   []string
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

// attributable：回报 rep 对请求 q 的证据能否填入收件人 g 的索引项 it。
func (r *acceptRun) attributable(g *acceptGroup, rep, q ledgerMessage, it indexItem) (bool, string) {
	if rep.From == g.recipient {
		h := g.handoffFor(q.Req)
		if h == nil {
			return false, L("执行请求不是合格交接")
		}
		if h.eff != g.cur {
			return false, L("旧索引")
		}
		return true, ""
	}
	if kindOf(rep.From) == "advisor" && kindOf(q.From) == "owner" && it.Via == "review" {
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
		return false, L("审查未引用执行请求")
	}
	return false, L("回报方不是该索引的执行者或审查方")
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (a *app) runAccept(sub string, snap snapFunc) error {
	rows := readLedger(sub)
	last, _, delivered := indexLedger(rows)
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

	// 1. 合格交接按收件人分组，取生效索引来源（带块的最后一条）。
	for _, m := range delivered {
		if m.Delivery != "SENT" || kindOf(m.From) != "owner" || m.Fields["handoff"] == "" || m.Fields["reply"] != "async" {
			continue
		}
		g := group(m.To)
		h := &acceptHandoff{m: m}
		g.handoffs = append(g.handoffs, h)
		text, err := readAcceptBody(sub, m.Req)
		if err != nil {
			h.unreadable = true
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
			items, errs := parseIndexBlock(b, file, m.Req, seen)
			h.items = append(h.items, items...)
			h.errs = append(h.errs, errs...)
		}
		if h.hasBlock {
			h.eff = h
			g.cur = h
		} else {
			h.eff = g.cur
		}
	}

	// 2. 证据归属（只有合格回报会进入候选；其余记为历史或未索引）。
	var evErrs []string
	for _, m := range delivered {
		if (m.Delivery != "SENT" && m.Delivery != "SYNC") || m.Fields["status"] == "" {
			continue
		}
		text, err := readAcceptBody(sub, m.Req)
		if err != nil {
			evErrs = append(evErrs, fmt.Sprintf("%s %s", acceptBodyPath(sub, m.Req), L("正文无法读取，未计入证据")))
			continue
		}
		var evs []evidence
		for _, b := range extractFenced(text) {
			if b.kind != "evidence" {
				continue
			}
			es, errs := parseEvidenceBlock(b, acceptBodyPath(sub, m.Req))
			evs = append(evs, es...)
			evErrs = append(evErrs, errs...)
		}
		if len(evs) == 0 {
			continue
		}
		q, ok := last[m.Fields["responds_to"]]
		if !ok || q.Delivery != "SENT" || !m.answers(q.message, false) || m.deliveredFrom < q.deliveredFrom {
			continue
		}
		related := map[string]bool{}
		if _, ok := groups[q.To]; ok && q.To == m.From {
			related[q.To] = true
		}
		if kindOf(m.From) == "advisor" {
			reviews := splitReqs(q.Fields["reviews"])
			if len(reviews) == 0 {
				for k := range groups {
					related[k] = true
				}
			}
			for _, p := range reviews {
				if pm, ok := last[p]; ok {
					if _, ok := groups[pm.To]; ok {
						related[pm.To] = true
					}
				}
			}
		}
		for _, x := range sortedKeys(related) {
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
					g.unindexed = append(g.unindexed, fmt.Sprintf("%s %s", e.ID, m.Req))
					continue
				}
				ok, why := run.attributable(g, m, q, *it)
				g.cands[e.ID] = append(g.cands[e.ID], acceptCand{ev: e, r: m, q: q, ok: ok, reason: why})
			}
		}
	}

	// 3. 每项选当前证据并判定。
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		if g.unreadReq != "" || g.cur == nil {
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
			var live, all []acceptCand
			for _, c := range cands {
				if !c.ok {
					g.history = append(g.history, fmt.Sprintf(L("%s（%s）：%s"), it.ID, c.r.Req, c.reason))
					continue
				}
				all = append(all, c)
				if requestLive(rows, c.r.message) && requestLive(rows, c.q.message) {
					live = append(live, c)
				}
			}
			var pick *acceptCand
			dead := false
			switch {
			case len(live) > 0:
				p := live[len(live)-1]
				pick = &p
			case len(all) > 0:
				p := all[len(all)-1]
				pick, dead = &p, true
			}
			for _, c := range all {
				if pick != nil && c.r.Req == pick.r.Req && c.ev.Line == pick.ev.Line {
					continue
				}
				why := L("被较新证据取代")
				if !requestLive(rows, c.r.message) || !requestLive(rows, c.q.message) {
					why = L("失效（已有替代或取消记录，可能尚未送达）")
				}
				g.history = append(g.history, fmt.Sprintf(L("%s（%s）：%s"), it.ID, c.r.Req, why))
			}
			row := acceptRow{item: it}
			if pick != nil && pick.ev.Via != it.Via {
				g.history = append(g.history, fmt.Sprintf(L("%s（%s）：%s"), it.ID, pick.r.Req, L("via 不符")))
				pick = nil
			}
			if pick != nil {
				row.cur = pick
				if dead {
					row.validity, row.reason = "stale", L("已有替代/取消记录（可能尚未送达），待核对")
				} else {
					row.validity, row.reason, row.snapUsed = run.judge(it, pick.ev)
				}
			}
			g.rows = append(g.rows, row)
		}
	}

	// 4. 核对期间代码变化：所有快照相关项改为 unknown。
	moved := run.changed()
	if moved {
		for _, g := range groups {
			for i := range g.rows {
				if g.rows[i].snapUsed {
					g.rows[i].validity, g.rows[i].reason = "unknown", L("核对期间代码变化")
				}
			}
		}
		a.outf("%s\n", L("核对期间代码变化"))
	}

	// 5. 输出。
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
			a.outf(L("  %s（%s）：结果 %s，有效性 %s，证据 %s %s\n"), row.item.ID, kind, res, val, req, row.reason)
		}
		for _, h := range g.history {
			a.outf(L("  历史 %s\n"), h)
		}
		for _, u := range g.unindexed {
			a.outf(L("  未索引 %s\n"), u)
		}
		a.outf(L("  汇总：必需 %d；已记录且快照匹配 %d/%d；外部证据 %d 项需人工核对；必需项缺证据 %d%s\n"), M, N, M, K, X, incomplete)
	}
	if len(evErrs) > 0 {
		a.outf("%s\n", L("错误行："))
		for _, e := range evErrs {
			a.outf("  %s\n", e)
		}
	}
	a.outf("%s\n", L("最终裁决由 Owner 作出"))
	return nil
}
