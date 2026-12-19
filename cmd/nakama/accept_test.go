package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// acceptFixture 建一个真实 git 仓库（快照用）与一个空任务目录（台账与正文用）。
func acceptFixture(t *testing.T) (sub, repo, base string) {
	t.Helper()
	t.Setenv("NAKAMA_LANG", "zh")
	repo, base = snapRepo(t)
	return t.TempDir(), repo, base
}

func acceptRowsFile(t *testing.T, sub string, rows ...message) {
	t.Helper()
	var b strings.Builder
	for _, m := range rows {
		m.At = "2026-01-01T00:00:00Z"
		line, _ := json.Marshal(m)
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(sub, ledgerName), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func acceptBody(t *testing.T, sub, req, text string) {
	t.Helper()
	_, inst, _ := strings.Cut(req, "/")
	if err := os.WriteFile(filepath.Join(sub, inst+".md"), []byte("[header]\n"+text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func handoffRow(req, to, handoff string) message {
	return message{Req: req, From: "O1", To: to, Title: "交接", Delivery: "SENT", File: req,
		Fields: map[string]string{"handoff": handoff, "reply": "async"}}
}

func replyRow(req, from, responds, handoff string) message {
	return message{Req: req, From: from, To: "O1", Title: "完成", Delivery: "SENT", File: req,
		Fields: map[string]string{"status": "DONE", "responds_to": responds, "handoff": handoff}}
}

func indexLine(id, via, repo, base string) string {
	return `{"id":"` + id + `","required":true,"via":"` + via + `","scope":{"repo":"` + repo + `","base":"` + base + `","paths":"*"},"ref":"t"}`
}

func evidenceLine(t *testing.T, id, env string, snap any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"id": id, "result": "pass", "check": "go test", "env": env, "snapshot": snap})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func runAcceptOut(t *testing.T, sub string, snap snapFunc) string {
	t.Helper()
	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: &buf}
	if err := a.runAccept(sub, "t", snap); err != nil {
		t.Fatalf("runAccept: %v\n%s", err, buf.String())
	}
	return buf.String()
}

func TestAcceptNotEnabled(t *testing.T) {
	sub, _, _ := acceptFixture(t)
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "本任务未启用验收索引") || strings.Contains(out, "ACCEPTED") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestAcceptLocalEvidenceMatchesAndNeverAccepts(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n")
	snap, err := takeSnapshot(repo, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "gate", "local", snap)+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))

	out := runAcceptOut(t, sub, takeSnapshot)
	for _, want := range []string{"有效性 match", "必需项缺证据 0", "最终裁决由 Owner 作出"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "ACCEPTED") {
		t.Fatalf("must never print ACCEPTED:\n%s", out)
	}
	if again := runAcceptOut(t, sub, takeSnapshot); again != out {
		t.Fatalf("repeat run differs:\n%s\n---\n%s", out, again)
	}
}

func TestAcceptStaleWhenCodeChanges(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n")
	snap, _ := takeSnapshot(repo, base, nil)
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "gate", "local", snap)+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "有效性 stale") || !strings.Contains(out, "代码已变") {
		t.Fatalf("expected stale:\n%s", out)
	}
}

func TestAcceptViaMismatchDoesNotFillItem(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("ui", "browser", repo, base)+"\n```\n")
	snap, _ := takeSnapshot(repo, base, nil)
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "ui", "local", snap)+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "缺证据") {
		t.Fatalf("local evidence must not fill browser item:\n%s", out)
	}
	if !strings.Contains(out, "via 不符") {
		t.Fatalf("expected via mismatch history:\n%s", out)
	}
}

func TestAcceptPreheatEvidenceIsNotQualifying(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n")
	snap, _ := takeSnapshot(repo, base, nil)
	// 预热请求：无 handoff，不提供索引，其回报的证据不得填入索引。
	acceptBody(t, sub, "t/O1-000", "预热\n")
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "gate", "local", snap)+"\n```\n")
	acceptBody(t, sub, "t/W1-001", "无证据\n")
	acceptRowsFile(t, sub,
		message{Req: "t/O1-000", From: "O1", To: "W1", Title: "预热", Delivery: "SENT", File: "t/O1-000", Fields: map[string]string{"reply": "async"}},
		handoffRow("t/O1-001", "W1", "h1"),
		replyRow("t/W1-000", "W1", "t/O1-000", ""),
		replyRow("t/W1-001", "W1", "t/O1-001", "h1"))
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "缺证据") || !strings.Contains(out, "执行请求不是合格交接") {
		t.Fatalf("preheat evidence must not fill the index:\n%s", out)
	}
}

func TestAcceptIncompleteIndexKeepsOtherItems(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	body := "```nakama-acceptance\n" + indexLine("gate", "local", repo, base) + "\n{\"required\":true}\n```\n"
	acceptBody(t, sub, "t/O1-001", body)
	snap, _ := takeSnapshot(repo, base, nil)
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "gate", "local", snap)+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "（索引不完整）") || !strings.Contains(out, "O1-001.md:4 索引行缺少 id") {
		t.Fatalf("expected incomplete marker with file:line:\n%s", out)
	}
	if !strings.Contains(out, "有效性 match") {
		t.Fatalf("readable items must still be judged:\n%s", out)
	}
}

func TestAcceptUnclosedBlockIsReported(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"))
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "块未闭合") || !strings.Contains(out, "（索引不完整）") {
		t.Fatalf("unclosed block must mark index incomplete:\n%s", out)
	}
}

func TestAcceptSnapshotChangedDuringCheckIsUnknown(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n")
	snap, _ := takeSnapshot(repo, base, nil)
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "gate", "local", snap)+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	calls := 0
	drift := func(r, b string, p []string) (snapshot, error) {
		s, err := takeSnapshot(r, b, p)
		calls++
		if calls > 1 {
			s.PatchSha = "drifted"
		}
		return s, err
	}
	out := runAcceptOut(t, sub, drift)
	if !strings.HasPrefix(out, "核对期间代码变化") || !strings.Contains(out, "有效性 unknown") || !strings.Contains(out, "必需 1；已记录且快照匹配 0/1") {
		t.Fatalf("expected change marker and N=0:\n%s", out)
	}
}

func TestAcceptMissingLedgerReadsAsNotEnabled(t *testing.T) {
	sub, _, _ := acceptFixture(t)
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "本任务未启用验收索引") {
		t.Fatalf("empty ledger must read as not enabled:\n%s", out)
	}
}

func gateSnapJSON(t *testing.T, repo, base string, paths []string) json.RawMessage {
	t.Helper()
	s, err := takeSnapshot(repo, base, paths)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(s)
	return b
}

func TestAcceptBrowserDoesNotSwallowPass(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n")
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "gate", "local", gateSnapJSON(t, repo, base, nil))+"\n```\n")
	acceptBody(t, sub, "t/W1-001", "```nakama-evidence\n"+evidenceLine(t, "gate", "browser", nil)+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"),
		replyRow("t/W1-000", "W1", "t/O1-001", "h1"), replyRow("t/W1-001", "W1", "t/O1-001", "h1"))
	out := runAcceptOut(t, sub, takeSnapshot)
	for _, want := range []string{"有效性 match", "快照匹配 1/1", "必需项缺证据 0", "via 不符"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
}

func TestAcceptReplacedRequestIsStaleHistory(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n")
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "gate", "local", gateSnapJSON(t, repo, base, nil))+"\n```\n")
	acceptBody(t, sub, "t/O1-002", "替代交接\n")
	replacement := message{Req: "t/O1-002", From: "O1", To: "W1", Title: "替代", Delivery: "SENT",
		Fields: map[string]string{"handoff": "h2", "reply": "async", "replaces": "t/O1-001"}}
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replacement, replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	out := runAcceptOut(t, sub, takeSnapshot)
	for _, want := range []string{"结果 缺证据", "历史 gate 证据 t/W1-000：有效性 stale", "必需项缺证据 1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
}

func TestAcceptOwnerToAdvisorBlockIsNotIndex(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("w1item", "local", repo, base)+"\n```\n")
	acceptBody(t, sub, "t/O1-002", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"),
		message{Req: "t/O1-002", From: "O1", To: "A1", Title: "交接", Delivery: "SENT", Fields: map[string]string{"handoff": "h1", "reply": "async"}})
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "w1item") || strings.Contains(out, "gate（") || !strings.Contains(out, "不是 Owner→Worker 交接") {
		t.Fatalf("advisor block must not supply the index:\n%s", out)
	}
}

func TestAcceptWorkerReviewEnvRejected(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("rv", "review", repo, base)+"\n```\n")
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "rv", "review", nil)+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "review 只接受 Advisor") || !strings.Contains(out, "结果 缺证据") {
		t.Fatalf("worker review evidence must be rejected:\n%s", out)
	}
}

func TestAcceptCrossTaskReqIsNotUsed(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n")
	other := handoffRow("other/O1-001", "W1", "h1")
	acceptRowsFile(t, sub, other)
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "本任务未启用验收索引") {
		t.Fatalf("cross-task req must not provide an index:\n%s", out)
	}
}

func TestAcceptHeadNullIsUnknown(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n")
	var m map[string]any
	if err := json.Unmarshal(gateSnapJSON(t, repo, base, nil), &m); err != nil {
		t.Fatal(err)
	}
	m["head"] = nil
	snap, _ := json.Marshal(m)
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "gate", "local", json.RawMessage(snap))+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "有效性 unknown") || !strings.Contains(out, "快照字段为空") {
		t.Fatalf("null head must be unknown:\n%s", out)
	}
}

func TestAcceptDuplicatePathsAreASet(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	idx := `{"id":"gate","required":true,"via":"local","scope":{"repo":"` + repo + `","base":"` + base + `","paths":["a.txt","a.txt","b.txt"]}}`
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+idx+"\n```\n")
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "gate", "local", gateSnapJSON(t, repo, base, []string{"a.txt", "b.txt"}))+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "有效性 match") {
		t.Fatalf("duplicate scope paths must be a set:\n%s", out)
	}
}

func TestAcceptSecondScopeDriftIsDetected(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	idx := "{\"id\":\"gate\",\"required\":true,\"via\":\"local\",\"scope\":{\"repo\":\"" + repo + "\",\"base\":\"" + base + "\",\"paths\":\"*\"}}\n" +
		"{\"id\":\"second\",\"required\":true,\"via\":\"local\",\"scope\":{\"repo\":\"" + repo + "\",\"base\":\"" + base + "\",\"paths\":[\"b.txt\"]}}"
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+idx+"\n```\n")
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "gate", "local", gateSnapJSON(t, repo, base, nil))+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	calls := map[string]int{}
	drift := func(r, b string, p []string) (snapshot, error) {
		s, err := takeSnapshot(r, b, p)
		key := strings.Join(p, ",")
		calls[key]++
		if p != nil && calls[key] > 1 {
			s.PatchSha = "drifted"
		}
		return s, err
	}
	out := runAcceptOut(t, sub, drift)
	if !strings.HasPrefix(out, "核对期间代码变化") || !strings.Contains(out, "有效性 unknown") {
		t.Fatalf("second scope drift must be detected:\n%s", out)
	}
}

func TestAcceptBaseOnlyChangeIsDetected(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n")
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+evidenceLine(t, "gate", "local", gateSnapJSON(t, repo, base, nil))+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	calls := 0
	moved := func(r, b string, p []string) (snapshot, error) {
		s, err := takeSnapshot(r, b, p)
		calls++
		if calls > 1 {
			s.Base = strings.Repeat("0", len(s.Base))
		}
		return s, err
	}
	out := runAcceptOut(t, sub, moved)
	if !strings.HasPrefix(out, "核对期间代码变化") || !strings.Contains(out, "快照匹配 0/1") {
		t.Fatalf("base-only change must be detected:\n%s", out)
	}
}

func TestAcceptReviewWithMissingTargetKeepsReason(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n")
	acceptBody(t, sub, "t/O1-002", "审查请求\n")
	acceptBody(t, sub, "t/A1-000", "```nakama-evidence\n"+evidenceLine(t, "gate", "review", nil)+"\n```\n")
	review := message{Req: "t/O1-002", From: "O1", To: "A1", Title: "审查", Delivery: "SENT",
		Fields: map[string]string{"reviews": "t/W1-099", "reply": "async"}}
	reply := message{Req: "t/A1-000", From: "A1", To: "O1", Title: "完成", Delivery: "SENT",
		Fields: map[string]string{"status": "DONE", "responds_to": "t/O1-002"}}
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), review, reply)
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "未归属证据") || !strings.Contains(out, "审查引用的执行请求不存在或不合格") {
		t.Fatalf("missing-target review must keep its reason:\n%s", out)
	}
}

func TestAcceptPassWithoutCheckDoesNotHideStale(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", "```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n")
	if err := os.WriteFile(filepath.Join(repo, "art.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ev := map[string]any{"id": "gate", "result": "pass", "env": "local", "artifact": "art.txt",
		"artifact_sha256": "0000", "snapshot": json.RawMessage(gateSnapJSON(t, repo, base, nil))}
	line, _ := json.Marshal(ev)
	acceptBody(t, sub, "t/W1-000", "```nakama-evidence\n"+string(line)+"\n```\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	out := runAcceptOut(t, sub, takeSnapshot)
	if !strings.Contains(out, "有效性 stale") || !strings.Contains(out, "产物已改写") || strings.Contains(out, "缺 check") {
		t.Fatalf("stale must win over missing check:\n%s", out)
	}
}

// evidenceLineResult 生成证据行；snap 为 nil 时不带快照。
func evidenceLineResult(t *testing.T, id, env, result string, snap any) string {
	t.Helper()
	m := map[string]any{"id": id, "result": result, "check": "go test", "env": env}
	if snap != nil {
		m["snapshot"] = snap
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ---- O1-006 表驱动补测：a–l 与第 1–4 条 ----

func scopeLine(id, via string, required bool, repo, base, paths string) string {
	return fmt.Sprintf(`{"id":"%s","required":%t,"via":"%s","scope":{"repo":"%s","base":"%s","paths":%s},"ref":"t"}`,
		id, required, via, repo, base, paths)
}

func indexBody(t *testing.T, sub, req string, lines ...string) {
	t.Helper()
	acceptBody(t, sub, req, "```nakama-acceptance\n"+strings.Join(lines, "\n")+"\n```\n")
}

func evBody(t *testing.T, sub, req string, lines ...string) {
	t.Helper()
	acceptBody(t, sub, req, "```nakama-evidence\n"+strings.Join(lines, "\n")+"\n```\n")
}

func evLine(t *testing.T, id, result, env string, snap any, extra map[string]any) string {
	t.Helper()
	m := map[string]any{"id": id, "result": result, "check": "go test", "env": env, "snapshot": snap}
	for k, v := range extra {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// oneLocal：单个必需 local 项（scope 为 paths，nil 表示全树），证据快照在 mutate 之前取得。
func oneLocal(t *testing.T, paths []string, mutate func(repo string)) string {
	t.Helper()
	sub, repo, base := acceptFixture(t)
	p := `"*"`
	if paths != nil {
		b, _ := json.Marshal(paths)
		p = string(b)
	}
	indexBody(t, sub, "t/O1-001", scopeLine("gate", "local", true, repo, base, p))
	evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, paths), nil))
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	if mutate != nil {
		mutate(repo)
	}
	return runAcceptOut(t, sub, takeSnapshot)
}

func writeRepoFile(t *testing.T, repo, rel, content string) {
	t.Helper()
	p := filepath.Join(repo, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// twoScopeFixture：两个必需 local 项，scope 分别为全树与 ["a.txt"]，证据各一条，均在 W1-000。
func twoScopeFixture(t *testing.T) (sub, repo, base string) {
	t.Helper()
	sub, repo, base = acceptFixture(t)
	indexBody(t, sub, "t/O1-001",
		scopeLine("gate1", "local", true, repo, base, `"*"`),
		scopeLine("gate2", "local", true, repo, base, `["a.txt"]`))
	evBody(t, sub, "t/W1-000",
		evLine(t, "gate1", "pass", "local", gateSnapJSON(t, repo, base, nil), nil),
		evLine(t, "gate2", "pass", "local", gateSnapJSON(t, repo, base, []string{"a.txt"}), nil))
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	return sub, repo, base
}

// acceptState 记录任务目录文件与指定文件的内容哈希及 mtime，用于只读断言。
func acceptState(t *testing.T, sub string, files ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	record := func(p string) {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		out[p] = hex.EncodeToString(sum[:]) + " " + fi.ModTime().UTC().Format(time.RFC3339Nano)
	}
	err := filepath.WalkDir(sub, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			record(p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		record(f)
	}
	return out
}

func TestAcceptTable(t *testing.T) {
	type acceptCase struct {
		name    string
		run     func(t *testing.T) string
		want    []string
		notWant []string
	}
	cases := []acceptCase{
		{name: "a-四态与缺证据及可选缺证据", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001",
				scopeLine("p", "local", true, repo, base, `"*"`),
				scopeLine("f", "local", true, repo, base, `"*"`),
				scopeLine("n", "local", true, repo, base, `"*"`),
				scopeLine("b", "local", true, repo, base, `"*"`),
				scopeLine("m", "local", true, repo, base, `"*"`),
				scopeLine("o", "local", false, repo, base, `"*"`))
			snap := gateSnapJSON(t, repo, base, nil)
			evBody(t, sub, "t/W1-000",
				evLine(t, "p", "pass", "local", snap, nil),
				evLine(t, "f", "fail", "local", snap, nil),
				evLine(t, "n", "not_run", "local", snap, nil),
				evLine(t, "b", "blocked", "local", snap, nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
			return runAcceptOut(t, sub, takeSnapshot)
		},
			want: []string{"p（必需）：结果 pass，有效性 match", "f（必需）：结果 fail，有效性 match",
				"n（必需）：结果 not_run", "b（必需）：结果 blocked", "m（必需）：结果 缺证据",
				"o（可选）：结果 缺证据", "必需 5；已记录且快照匹配 1/5", "必需项缺证据 1"},
			notWant: []string{"o（必需）", "ACCEPTED"}},

		{name: "b-W2无块交接同id不填W1索引", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			acceptBody(t, sub, "t/O1-002", "W2 交接，无索引块\n")
			evBody(t, sub, "t/W2-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W2", "h2"),
				replyRow("t/W2-000", "W2", "t/O1-002", "h2"))
			out := runAcceptOut(t, sub, takeSnapshot)
			w1 := groupSection(out, "W1")
			if !strings.Contains(w1, "gate（必需）：结果 缺证据") || !strings.Contains(w1, "必需 1；已记录且快照匹配 0/1") || !strings.Contains(w1, "必需项缺证据 1") {
				t.Errorf("W1 组应缺证据 0/1：\n%s", out)
			}
			return out
		},
			want:    []string{"未归属证据", "证据 gate（t/W2-000）：收件人没有可展示的索引"},
			notWant: []string{"有效性 match", "（未索引）"}},

		{name: "b-W2有块交接同id各自生效", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			indexBody(t, sub, "t/O1-002", indexLine("gate", "local", repo, base))
			evBody(t, sub, "t/W2-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W2", "h2"),
				replyRow("t/W2-000", "W2", "t/O1-002", "h2"))
			out := runAcceptOut(t, sub, takeSnapshot)
			w1, w2 := groupSection(out, "W1"), groupSection(out, "W2")
			if !strings.Contains(w1, "结果 缺证据") || !strings.Contains(w1, "已记录且快照匹配 0/1") || !strings.Contains(w1, "必需项缺证据 1") {
				t.Errorf("W1 组应缺证据 0/1：\n%s", out)
			}
			if !strings.Contains(w2, "结果 pass，有效性 match，证据 t/W2-000") || !strings.Contains(w2, "已记录且快照匹配 1/1") || !strings.Contains(w2, "必需项缺证据 0") {
				t.Errorf("W2 组应 1/1：\n%s", out)
			}
			return out
		},
			notWant: []string{"未归属证据"}},

		{name: "c-Advisor审查正例", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", scopeLine("review", "review", true, repo, base, `"*"`))
			acceptBody(t, sub, "t/O1-003", "审查请求\n")
			evBody(t, sub, "t/A1-000", evLine(t, "review", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"),
				message{Req: "t/O1-003", From: "O1", To: "A1", Title: "审查", Delivery: "SENT", File: "t/O1-003",
					Fields: map[string]string{"reviews": "t/O1-001", "reply": "async"}},
				replyRow("t/A1-000", "A1", "t/O1-003", ""))
			return runAcceptOut(t, sub, takeSnapshot)
		},
			want: []string{"review（必需）：结果 pass，有效性 match，证据 t/A1-000", "必需 1；已记录且快照匹配 1/1；外部证据 0 项需人工核对；必需项缺证据 0"}},

		{name: "d-产物为符号链接为unknown", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			if err := os.Symlink(filepath.Join(repo, "a.txt"), filepath.Join(repo, "link.txt")); err != nil {
				t.Fatal(err)
			}
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil),
				map[string]any{"artifact": "link.txt", "artifact_sha256": strings.Repeat("0", 64)}))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
			return runAcceptOut(t, sub, takeSnapshot)
		},
			want: []string{"有效性 unknown", "产物不是可读的普通文件", "必需 1；已记录且快照匹配 0/1；外部证据 0 项需人工核对；必需项缺证据 0"}},

		{name: "e-快照仓库为另一目录为stale", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			other, obase := snapRepo(t)
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, other, obase, nil), nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
			return runAcceptOut(t, sub, takeSnapshot)
		},
			want: []string{"有效性 stale", "仓库不符", "必需 1；已记录且快照匹配 0/1；外部证据 0 项需人工核对；必需项缺证据 0"}},

		{name: "f-快照base与scope不同为stale", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			writeRepoFile(t, repo, "a.txt", "a2\n")
			snapGit(t, repo, "add", "a.txt")
			snapGit(t, repo, "commit", "-qm", "second")
			newBase := strings.TrimSpace(snapGit(t, repo, "rev-parse", "HEAD"))
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, newBase, nil), nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
			return runAcceptOut(t, sub, takeSnapshot)
		},
			want: []string{"有效性 stale", "base 不符", "必需 1；已记录且快照匹配 0/1；外部证据 0 项需人工核对；必需项缺证据 0"}},

		{name: "g-暂存改动为stale", run: func(t *testing.T) string {
			return oneLocal(t, nil, func(repo string) {
				writeRepoFile(t, repo, "a.txt", "staged\n")
				snapGit(t, repo, "add", "a.txt")
			})
		}, want: []string{"有效性 stale", "代码已变", "必需 1；已记录且快照匹配 0/1；外部证据 0 项需人工核对；必需项缺证据 0"}},

		{name: "g-未暂存改动为stale", run: func(t *testing.T) string {
			return oneLocal(t, nil, func(repo string) {
				writeRepoFile(t, repo, "a.txt", "unstaged\n")
			})
		}, want: []string{"有效性 stale", "代码已变", "必需 1；已记录且快照匹配 0/1；外部证据 0 项需人工核对；必需项缺证据 0"}},

		{name: "g-未跟踪文件为stale", run: func(t *testing.T) string {
			return oneLocal(t, nil, func(repo string) {
				writeRepoFile(t, repo, "new.txt", "new\n")
			})
		}, want: []string{"有效性 stale", "代码已变", "必需 1；已记录且快照匹配 0/1；外部证据 0 项需人工核对；必需项缺证据 0"}},

		{name: "h-定向范围外改动仍match", run: func(t *testing.T) string {
			return oneLocal(t, []string{"a.txt"}, func(repo string) {
				writeRepoFile(t, repo, "b.txt", "changed outside scope\n")
			})
		}, want: []string{"有效性 match", "必需 1；已记录且快照匹配 1/1；外部证据 0 项需人工核对；必需项缺证据 0"}, notWant: []string{"代码已变"}},

		{name: "i-全树范围下任一改动为stale", run: func(t *testing.T) string {
			return oneLocal(t, nil, func(repo string) {
				writeRepoFile(t, repo, "b.txt", "changed\n")
			})
		}, want: []string{"有效性 stale", "代码已变", "必需 1；已记录且快照匹配 0/1；外部证据 0 项需人工核对；必需项缺证据 0"}},

		{name: "j-写入仓库.nakama目录仍match", run: func(t *testing.T) string {
			return oneLocal(t, nil, func(repo string) {
				writeRepoFile(t, repo, ".nakama/x.txt", "task file\n")
			})
		}, want: []string{"有效性 match", "必需 1；已记录且快照匹配 1/1；外部证据 0 项需人工核对；必需项缺证据 0"}, notWant: []string{"代码已变"}},

		{name: "k-运行前后台账任务目录与index不变", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
			gitIndex := filepath.Join(repo, ".git", "index")
			before := acceptState(t, sub, gitIndex)
			out := runAcceptOut(t, sub, takeSnapshot)
			after := acceptState(t, sub, gitIndex)
			if fmt.Sprint(before) != fmt.Sprint(after) {
				t.Errorf("accept 改写了文件状态：\nbefore=%v\nafter=%v", before, after)
			}
			return out
		}, want: []string{"有效性 match", "必需 1；已记录且快照匹配 1/1；外部证据 0 项需人工核对；必需项缺证据 0"}},

		{name: "l-replaces且替代请求NOT_SENT", run: func(t *testing.T) string { return replacedCase(t, "replaces", "NOT_SENT") },
			want: []string{"历史 gate 证据 t/W1-000：有效性 stale", "必需项缺证据 1"}},
		{name: "l-replaces且替代请求SENT", run: func(t *testing.T) string { return replacedCase(t, "replaces", "SENT") },
			want: []string{"历史 gate 证据 t/W1-000：有效性 stale", "必需项缺证据 1"}},
		{name: "l-cancels且取消请求NOT_SENT", run: func(t *testing.T) string { return replacedCase(t, "cancels", "NOT_SENT") },
			want: []string{"历史 gate 证据 t/W1-000：有效性 stale", "必需项缺证据 1"}},
		{name: "l-cancels且取消请求SENT", run: func(t *testing.T) string { return replacedCase(t, "cancels", "SENT") },
			want: []string{"历史 gate 证据 t/W1-000：有效性 stale", "必需项缺证据 1"}},

		{name: "h4-1-回报早于请求生效不合格", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
			h := handoffRow("t/O1-001", "W1", "h1")
			notSent := h
			notSent.Delivery = "NOT_SENT"
			acceptRowsFile(t, sub, notSent, replyRow("t/W1-000", "W1", "t/O1-001", "h1"), h)
			return runAcceptOut(t, sub, takeSnapshot)
		}, want: []string{"回报早于请求生效", "gate（必需）：结果 缺证据", "必需项缺证据 1"}},

		{name: "h4-1-in-flight后送达的快速回报仍计入", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
			h := handoffRow("t/O1-001", "W1", "h1")
			inflight := h
			inflight.Delivery, inflight.Note = "UNKNOWN", "in-flight"
			acceptRowsFile(t, sub, inflight, replyRow("t/W1-000", "W1", "t/O1-001", "h1"), h)
			return runAcceptOut(t, sub, takeSnapshot)
		}, want: []string{"gate（必需）：结果 pass，有效性 match", "已记录且快照匹配 1/1"}, notWant: []string{"回报早于请求生效"}},

		{name: "h4-2-W2错答W1交接进W1组历史", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			evBody(t, sub, "t/W2-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W2-000", "W2", "t/O1-001", "h1"))
			out := runAcceptOut(t, sub, takeSnapshot)
			if w1 := groupSection(out, "W1"); !strings.Contains(w1, "历史 gate 证据 t/W2-000：有效性 -，回报方向不符") {
				t.Errorf("方向不符应在 W1 组历史：\n%s", out)
			}
			return out
		}, notWant: []string{"未归属证据"}},

		{name: "h4-2-被新索引删除的id同时显示旧索引与未索引", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", indexLine("old", "local", repo, base), indexLine("gate", "local", repo, base))
			indexBody(t, sub, "t/O1-002", indexLine("gate", "local", repo, base))
			evBody(t, sub, "t/W1-000", evLine(t, "old", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W1", "h2"),
				replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
			return runAcceptOut(t, sub, takeSnapshot)
		}, want: []string{"未索引 old 证据 t/W1-000：旧索引"}},

		{name: "h5-审查请求被cancels后两组只列一次", run: func(t *testing.T) string { return deadReviewCase(t, "cancels") },
			want: []string{"W1: 已有替代/取消记录（可能尚未送达），待核对，有效性 stale; W2: 已有替代/取消记录（可能尚未送达），待核对，有效性 stale"}},
		{name: "h5-审查请求被replaces后两组只列一次", run: func(t *testing.T) string { return deadReviewCase(t, "replaces") },
			want: []string{"W1: 已有替代/取消记录（可能尚未送达），待核对，有效性 stale; W2: 已有替代/取消记录（可能尚未送达），待核对，有效性 stale"}},

		{name: "h6-混合原因逐组列出-W1via不符W2失效", run: func(t *testing.T) string { return mixedDeadReviewCase(t, "local", "review") },
			want: []string{"W1: via 不符; W2: 已有替代/取消记录（可能尚未送达），待核对，有效性 stale"}},
		{name: "h6-混合原因逐组列出-对调via", run: func(t *testing.T) string { return mixedDeadReviewCase(t, "review", "local") },
			want: []string{"W1: 已有替代/取消记录（可能尚未送达），待核对，有效性 stale; W2: via 不符"}},

		{name: "h4-2-多组引用被拒的Advisor证据只在全局输出一次", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", scopeLine("review", "review", true, repo, base, `"*"`))
			indexBody(t, sub, "t/O1-002", scopeLine("review", "review", true, repo, base, `"*"`))
			acceptBody(t, sub, "t/O1-003", "审查请求\n")
			evBody(t, sub, "t/A1-000", evLine(t, "review", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W2", "h2"),
				message{Req: "t/O1-003", From: "O1", To: "A1", Title: "审查", Delivery: "SENT", File: "t/O1-003",
					Fields: map[string]string{"reviews": "t/O1-001,t/O1-002", "reply": "async"}},
				replyRow("t/A1-000", "A1", "t/O1-003", ""))
			out := runAcceptOut(t, sub, takeSnapshot)
			if n := strings.Count(out, "t/A1-000"); n != 1 {
				t.Errorf("被拒行应只出现一次，实际 %d：\n%s", n, out)
			}
			return out
		}, want: []string{"Advisor 只能填 review 项", "W1: Advisor 只能填 review 项; W2: Advisor 只能填 review 项"}},

		{name: "1-第二scope首轮读取失败保留原因并全部unknown", run: func(t *testing.T) string {
			sub, _, _ := twoScopeFixture(t)
			failed := false
			snap := func(r, b string, paths []string) (snapshot, error) {
				if paths != nil && !failed {
					failed = true
					return snapshot{}, fmt.Errorf("模拟读取失败")
				}
				return takeSnapshot(r, b, paths)
			}
			return runAcceptOut(t, sub, snap)
		}, want: []string{"首轮读取失败", "模拟读取失败", "核对期间代码变化", "gate1（必需）：结果 pass，有效性 unknown",
			"gate2（必需）：结果 pass，有效性 unknown", "已记录且快照匹配 0/2"}},

		{name: "1-仅paths不同为身份不同并unknown", run: func(t *testing.T) string {
			sub, _, _ := twoScopeFixture(t)
			calls := 0
			snap := func(r, b string, paths []string) (snapshot, error) {
				s, err := takeSnapshot(r, b, paths)
				if paths != nil {
					calls++
					if calls == 2 {
						s.Paths = []string{"a.txt", "b.txt"}
					}
				}
				return s, err
			}
			return runAcceptOut(t, sub, snap)
		}, want: []string{"身份不同", "paths 集合", "核对期间代码变化", "已记录且快照匹配 0/2"}},

		{name: "2-W2丢行改为可见原因", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			acceptBody(t, sub, "t/O1-002", "无索引\n")
			evBody(t, sub, "t/W2-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W2", "h2"),
				replyRow("t/W2-000", "W2", "t/O1-002", "h2"))
			return runAcceptOut(t, sub, takeSnapshot)
		}, want: []string{"t/W2-000", "收件人没有可展示的索引", "必需 1；已记录且快照匹配 0/1；外部证据 0 项需人工核对；必需项缺证据 1"}},

		{name: "3-漏handoff为版本不符而非未送达", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
			rep := replyRow("t/W1-000", "W1", "t/O1-001", "")
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), rep)
			return runAcceptOut(t, sub, takeSnapshot)
		}, want: []string{"版本不符", "必需 1；已记录且快照匹配 0/1；外部证据 0 项需人工核对；必需项缺证据 1"}, notWant: []string{"回报未送达"}},

		{name: "3-Worker env=review填local项原因", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
			return runAcceptOut(t, sub, takeSnapshot)
		}, want: []string{"review 只接受 Advisor", "gate（必需）：结果 缺证据", "必需 1；已记录且快照匹配 0/1；外部证据 0 项需人工核对；必需项缺证据 1"}, notWant: []string{"via 不符"}},

		{name: "4-台账空req外任务req与To非成员诊断", run: func(t *testing.T) string {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			indexBody(t, sub, "t/O1-005", indexLine("ghost", "local", repo, base))
			acceptBody(t, sub, "t/W1-003", "实例不符\n")
			evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
			acceptRowsFile(t, sub,
				handoffRow("", "W1", "h0"),
				handoffRow("other/O1-009", "W1", "h9"),
				handoffRow("t/O1-001", "W1", "h1"),
				handoffRow("t/O1-005", "Wrong", "h5"),
				message{Req: "t/W1-003", From: "O1", To: "W1", Title: "x", Delivery: "SENT", Fields: map[string]string{"handoff": "h3", "reply": "async"}},
				replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
			out := runAcceptOut(t, sub, takeSnapshot)
			for _, want := range []string{":1 req 为空", ":2 req 不属于本任务", ":4 收件人不是成员键", ":5 req 实例与发送者不符"} {
				if !strings.Contains(out, want) {
					t.Errorf("缺少诊断 %q:\n%s", want, out)
				}
			}
			return out
		}, want: []string{"gate（必需）：结果 pass，有效性 match", "必需 1；已记录且快照匹配 1/1；外部证据 0 项需人工核对；必需项缺证据 0"}, notWant: []string{"收件人 Wrong", "ghost"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := c.run(t)
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Errorf("missing %q:\n%s", w, out)
				}
			}
			for _, w := range c.notWant {
				if strings.Contains(out, w) {
					t.Errorf("unexpected %q:\n%s", w, out)
				}
			}
		})
	}
}

// replacedCase：W1 的 O1-001 证据，随后 O1-002 以 field（replaces 或 cancels）使 O1-001 失效，该行的投递状态由参数给出。
func replacedCase(t *testing.T, field, delivery string) string {
	t.Helper()
	sub, repo, base := acceptFixture(t)
	indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
	evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
	acceptBody(t, sub, "t/O1-002", "替代或取消\n")
	m := message{Req: "t/O1-002", From: "O1", To: "W1", Title: "替代", Delivery: delivery,
		Fields: map[string]string{"reply": "async", field: "t/O1-001"}}
	if field == "replaces" {
		m.Fields["handoff"] = "h2"
	}
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), m, replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	return runAcceptOut(t, sub, takeSnapshot)
}

// groupSection 截取某收件人组的输出（到下一个 "== " 标题、未归属或错误段为止）。
func groupSection(out, recipient string) string {
	_, rest, ok := strings.Cut(out, "== 收件人 "+recipient)
	if !ok {
		return ""
	}
	end := len(rest)
	for _, mark := range []string{"\n== ", "\n未归属证据", "\n错误行", "\n最终裁决"} {
		if i := strings.Index(rest, mark); i >= 0 && i < end {
			end = i
		}
	}
	return rest[:end]
}

// deadReviewCase：审查请求 O1-003 同时引用 W1、W2 的有效交接且两组索引同一 review 项，随后被 field（cancels 或 replaces）失效。
func deadReviewCase(t *testing.T, field string) string {
	t.Helper()
	sub, repo, base := acceptFixture(t)
	indexBody(t, sub, "t/O1-001", scopeLine("review", "review", true, repo, base, `"*"`))
	indexBody(t, sub, "t/O1-002", scopeLine("review", "review", true, repo, base, `"*"`))
	acceptBody(t, sub, "t/O1-003", "审查请求\n")
	acceptBody(t, sub, "t/O1-004", "失效\n")
	evBody(t, sub, "t/A1-000", evLine(t, "review", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W2", "h2"),
		message{Req: "t/O1-003", From: "O1", To: "A1", Title: "审查", Delivery: "SENT", File: "t/O1-003",
			Fields: map[string]string{"reviews": "t/O1-001,t/O1-002", "reply": "async"}},
		replyRow("t/A1-000", "A1", "t/O1-003", ""),
		message{Req: "t/O1-004", From: "O1", To: "A1", Title: "失效", Delivery: "SENT", File: "t/O1-004",
			Fields: map[string]string{field: "t/O1-003", "reply": "async"}})
	out := runAcceptOut(t, sub, takeSnapshot)
	if n := strings.Count(out, "t/A1-000"); n != 1 {
		t.Errorf("同一被拒行应只出现一次，实际 %d：\n%s", n, out)
	}
	for _, g := range []string{"W1", "W2"} {
		sec := groupSection(out, g)
		if !strings.Contains(sec, "已记录且快照匹配 0/1") || !strings.Contains(sec, "必需项缺证据 1") {
			t.Errorf("%s 组应 0/1 缺证据 1：\n%s", g, out)
		}
	}
	return out
}

// mixedDeadReviewCase：两组的 x 项 via 分别为 v1、v2，一条 Advisor review 回报引用两组，随后审查请求被取消。
func mixedDeadReviewCase(t *testing.T, v1, v2 string) string {
	t.Helper()
	sub, repo, base := acceptFixture(t)
	indexBody(t, sub, "t/O1-001", scopeLine("x", v1, true, repo, base, `"*"`))
	indexBody(t, sub, "t/O1-002", scopeLine("x", v2, true, repo, base, `"*"`))
	acceptBody(t, sub, "t/O1-003", "审查请求\n")
	acceptBody(t, sub, "t/O1-004", "取消\n")
	evBody(t, sub, "t/A1-000", evLine(t, "x", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W2", "h2"),
		message{Req: "t/O1-003", From: "O1", To: "A1", Title: "审查", Delivery: "SENT", File: "t/O1-003",
			Fields: map[string]string{"reviews": "t/O1-001,t/O1-002", "reply": "async"}},
		replyRow("t/A1-000", "A1", "t/O1-003", ""),
		message{Req: "t/O1-004", From: "O1", To: "A1", Title: "取消", Delivery: "SENT", File: "t/O1-004",
			Fields: map[string]string{"cancels": "t/O1-003", "reply": "async"}})
	out := runAcceptOut(t, sub, takeSnapshot)
	if n := strings.Count(out, "t/A1-000"); n != 1 {
		t.Errorf("全局拒绝行应只有一行，实际 %d：\n%s", n, out)
	}
	return out
}

// ---- requirementGaps（#137 §3：要求谱系、声明与缺口）----

type gapEnv struct {
	t               *testing.T
	sub, repo, base string
}

func newGapEnv(t *testing.T) *gapEnv {
	sub, repo, base := acceptFixture(t)
	return &gapEnv{t: t, sub: sub, repo: repo, base: base}
}

// item 生成一行索引；extra 为追加的字段（以逗号开头），paths 为 JSON 值（"*" 或数组）。
func (e *gapEnv) item(id string, required bool, via, paths, extra string) string {
	return fmt.Sprintf(`{"id":%q,"required":%t,"via":%q,"scope":{"repo":%q,"base":%q,"paths":%s}%s}`, id, required, via, e.repo, e.base, paths, extra)
}

func blockOf(lines ...string) string {
	return "```nakama-acceptance\n" + strings.Join(lines, "\n") + "\n```\n"
}

func declOf(lines ...string) string {
	return "```nakama-declaration\n" + strings.Join(lines, "\n") + "\n```\n"
}

// channelDecl 是声明消息（Owner→Worker、无 handoff/reply/status、已送达）的台账行；正文由调用方写入。
func channelDecl(req, to string) message {
	return message{Req: req, From: "O1", To: to, Title: "声明", Delivery: "SENT", File: req}
}

func (e *gapEnv) run(rows []message, bodies map[string]string, ctx strictCtx) []acceptGap {
	e.t.Helper()
	acceptRowsFile(e.t, e.sub, rows...)
	for req, text := range bodies {
		acceptBody(e.t, e.sub, req, text)
	}
	return evalAccept(e.sub, "t", takeSnapshot, false).requirementGaps(ctx)
}

func wantGap(t *testing.T, gs []acceptGap, code, req string) {
	t.Helper()
	for _, g := range gs {
		if g.Code == code && (req == "" || g.Req == req) {
			return
		}
	}
	t.Errorf("want gap %s@%s, got %+v", code, req, gs)
}

func noGapAt(t *testing.T, gs []acceptGap, code, req string) {
	t.Helper()
	for _, g := range gs {
		if g.Code == code && (req == "" || g.Req == req) {
			t.Errorf("unexpected gap %s@%s: %+v", code, g.Req, g)
		}
	}
}

func TestGapNoIndexAndMissingBlock(t *testing.T) {
	e := newGapEnv(t)
	gs := e.run([]message{handoffRow("t/O1-001", "W1", "h1")}, map[string]string{"t/O1-001": "no block"}, strictCtx{})
	wantGap(t, gs, "no_index", "")
	wantGap(t, gs, "handoff_without_block", "t/O1-001")
}

func TestGapSecondWorkerMissingIndex(t *testing.T) {
	e := newGapEnv(t)
	gs := e.run([]message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W2", "h1"),
	}, map[string]string{
		"t/O1-001": blockOf(e.item("gate", true, "local", `"*"`, "")),
		"t/O1-002": "no block",
	}, strictCtx{})
	wantGap(t, gs, "handoff_without_block", "t/O1-002")
	noGapAt(t, gs, "no_index", "")
}

func TestGapAddedThenRemovedNeedsDeclaration(t *testing.T) {
	e := newGapEnv(t)
	gate := e.item("gate", true, "local", `"*"`, "")
	ui := e.item("ui", true, "local", `"*"`, "")
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
		handoffRow("t/O1-003", "W1", "h1"),
		handoffRow("t/O1-004", "W1", "h1"),
	}
	bodies := map[string]string{
		"t/O1-001": blockOf(gate),
		"t/O1-002": blockOf(gate, ui),
		"t/O1-003": blockOf(gate),
		"t/O1-004": blockOf(gate),
	}
	gs := e.run(rows, bodies, strictCtx{})
	// 待决项只报首次未获准的交接；之后仍缩小不再重复报。
	wantGap(t, gs, "undeclared_change", "t/O1-003")
	noGapAt(t, gs, "undeclared_change", "t/O1-004")

	// 绑定 (t/O1-002, ui, t/O1-003) 的声明获准该次删除，待决项消失。
	rows = append(rows, channelDecl("t/O1-005", "W1"))
	bodies["t/O1-005"] = declOf(`{"kind":"change","handoff":"t/O1-002","id":"ui","target":"t/O1-003","reason":"收窄","auth":"owner"}`)
	gs = e.run(rows, bodies, strictCtx{})
	noGapAt(t, gs, "undeclared_change", "")
}

func TestGapDowngradeResentStillGap(t *testing.T) {
	e := newGapEnv(t)
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
		handoffRow("t/O1-003", "W1", "h1"),
	}
	gs := e.run(rows, map[string]string{
		"t/O1-001": blockOf(e.item("gate", true, "local", `["a","b"]`, "")),
		"t/O1-002": blockOf(e.item("gate", true, "local", `["a"]`, "")),
		"t/O1-003": blockOf(e.item("gate", true, "local", `["a"]`, "")),
	}, strictCtx{})
	wantGap(t, gs, "undeclared_change", "t/O1-002")
	noGapAt(t, gs, "undeclared_change", "t/O1-003")
}

// 未获准缩小后，之后恢复为原要求（同等）时待决项移除。
func TestGapPendingRestoredByEqualRequirement(t *testing.T) {
	e := newGapEnv(t)
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
		handoffRow("t/O1-003", "W1", "h1"),
	}
	gs := e.run(rows, map[string]string{
		"t/O1-001": blockOf(e.item("gate", true, "local", `["a","b"]`, "")),
		"t/O1-002": blockOf(e.item("gate", true, "local", `["a"]`, "")),
		"t/O1-003": blockOf(e.item("gate", true, "local", `["a","b"]`, "")),
	}, strictCtx{})
	noGapAt(t, gs, "undeclared_change", "")
}

// 两项独立：一项恢复，另一项仍待决，待决项各自报首次未获准的交接。
func TestGapPendingIsPerItem(t *testing.T) {
	e := newGapEnv(t)
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
		handoffRow("t/O1-003", "W1", "h1"),
	}
	gs := e.run(rows, map[string]string{
		"t/O1-001": blockOf(e.item("gate", true, "local", `["a","b"]`, ""), e.item("ui", true, "local", `["a","b"]`, "")),
		"t/O1-002": blockOf(e.item("gate", true, "local", `["a"]`, ""), e.item("ui", true, "local", `["a","b"]`, "")),
		"t/O1-003": blockOf(e.item("gate", true, "local", `["a","b"]`, ""), e.item("ui", true, "local", `["a"]`, "")),
	}, strictCtx{})
	wantGapID(t, gs, "undeclared_change", "t/O1-003", "ui")
	for _, g := range gs {
		if g.ID == "gate" {
			t.Errorf("gate restored at O1-003, got gap %+v", g)
		}
	}
}

func wantGapID(t *testing.T, gs []acceptGap, code, req, id string) {
	t.Helper()
	for _, g := range gs {
		if g.Code == code && g.Req == req && g.ID == id {
			return
		}
	}
	t.Errorf("want gap %s@%s id=%s, got %+v", code, req, id, gs)
}

func TestGapInlineChangeBindsOnlyItsTransition(t *testing.T) {
	e := newGapEnv(t)
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
		handoffRow("t/O1-003", "W1", "h1"),
	}
	gs := e.run(rows, map[string]string{
		"t/O1-001": blockOf(e.item("gate", true, "local", `["a","b"]`, "")),
		"t/O1-002": blockOf(e.item("gate", true, "local", `["a"]`, "")) +
			declOf(`{"kind":"change","handoff":"t/O1-001","id":"gate","reason":"收窄","auth":"owner"}`),
		"t/O1-003": blockOf(e.item("gate", true, "local", `["c"]`, "")),
	}, strictCtx{})
	noGapAt(t, gs, "undeclared_change", "t/O1-002")
	// 同一声明不能解除第二次变更。
	wantGap(t, gs, "undeclared_change", "t/O1-003")
}

func TestGapBaseChangeAndNewWaiverNeedDeclaration(t *testing.T) {
	e := newGapEnv(t)
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
		handoffRow("t/O1-003", "W1", "h1"),
	}
	gs := e.run(rows, map[string]string{
		"t/O1-001": blockOf(e.item("gate", true, "local", `"*"`, ""), e.item("rev", true, "review", `"*"`, "")),
		"t/O1-002": blockOf(strings.Replace(e.item("gate", true, "local", `"*"`, ""), e.base, "deadbeef", 1), e.item("rev", true, "review", `"*"`, "")),
		"t/O1-003": blockOf(e.item("gate", true, "local", `"*"`, ""),
			e.item("rev", true, "review", `"*"`, `,"waiver":"A","waiver_reason":"临时豁免"`)),
	}, strictCtx{})
	// gate 在 O1-003 恢复为原 base，待决移除；rev 新增 waiver 未获准。
	wantGapID(t, gs, "undeclared_change", "t/O1-003", "rev")
	for _, g := range gs {
		if g.ID == "gate" {
			t.Errorf("gate restored at O1-003, got gap %+v", g)
		}
	}
}

func TestGapAdvisorToOwnerReviewer(t *testing.T) {
	e := newGapEnv(t)
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
	}
	bodies := map[string]string{
		"t/O1-001": blockOf(e.item("rev", true, "review", `"*"`, `,"reviewer":"advisor"`)),
		"t/O1-002": blockOf(e.item("rev", true, "review", `"*"`, `,"reviewer":"owner"`)),
	}
	// advisor→owner 在任何编组都是变更，无论是否曾有 Advisor。
	for _, ctx := range []strictCtx{{hadAdvisor: true}, {}} {
		wantGap(t, e.run(rows, bodies, ctx), "undeclared_change", "t/O1-002")
	}

	// 绑定 (源交接, id, 目标交接) 的声明获准整套新要求。
	rows = append(rows, channelDecl("t/O1-003", "W1"))
	bodies["t/O1-003"] = declOf(`{"kind":"change","handoff":"t/O1-001","id":"rev","target":"t/O1-002","reason":"改为 owner 自审","auth":"owner"}`)
	for _, ctx := range []strictCtx{{hadAdvisor: true}, {}} {
		noGapAt(t, e.run(rows, bodies, ctx), "undeclared_change", "")
	}
}

// 首次以 owner 出现的必需项：编组曾有 Advisor 时须绑定 (X, id, X)，否则合法。
func TestGapFirstOwnerReviewerNeedsSelfDeclaration(t *testing.T) {
	e := newGapEnv(t)
	rows := []message{handoffRow("t/O1-001", "W1", "h1")}
	bodies := map[string]string{"t/O1-001": blockOf(e.item("rev", true, "review", `"*"`, `,"reviewer":"owner"`))}
	wantGap(t, e.run(rows, bodies, strictCtx{hadAdvisor: true}), "reviewer_owner_unauthorized", "t/O1-001")
	noGapAt(t, e.run(rows, bodies, strictCtx{}), "reviewer_owner_unauthorized", "")

	rows = append(rows, channelDecl("t/O1-002", "W1"))
	bodies["t/O1-002"] = declOf(`{"kind":"change","handoff":"t/O1-001","id":"rev","target":"t/O1-001","reason":"无 Advisor 历史的首次 owner","auth":"owner"}`)
	noGapAt(t, e.run(rows, bodies, strictCtx{hadAdvisor: true}), "reviewer_owner_unauthorized", "")
}

// 未获准的 advisor→owner 不改变 R：下一轮回到 advisor 要求时缺口消失。
func TestGapUnapprovedOwnerKeepsAdvisorRequirement(t *testing.T) {
	e := newGapEnv(t)
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
		handoffRow("t/O1-003", "W1", "h1"),
	}
	gs := e.run(rows, map[string]string{
		"t/O1-001": blockOf(e.item("rev", true, "review", `"*"`, `,"reviewer":"advisor"`)),
		"t/O1-002": blockOf(e.item("rev", true, "review", `"*"`, `,"reviewer":"owner"`)),
		"t/O1-003": blockOf(e.item("rev", true, "review", `"*"`, `,"reviewer":"advisor"`)),
	}, strictCtx{})
	noGapAt(t, gs, "undeclared_change", "")
}

// 单条声明覆盖同一次变更的整套新要求（base 与 reviewer 同时变化）。
func TestGapOneDeclarationApprovesWholeRequirement(t *testing.T) {
	e := newGapEnv(t)
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
	}
	bodies := map[string]string{
		"t/O1-001": blockOf(e.item("rev", true, "review", `"*"`, `,"reviewer":"advisor"`)),
		"t/O1-002": blockOf(strings.Replace(e.item("rev", true, "review", `"*"`, `,"reviewer":"owner"`), e.base, "deadbeef", 1)),
	}
	rows = append(rows, channelDecl("t/O1-003", "W1"))
	bodies["t/O1-003"] = declOf(`{"kind":"change","handoff":"t/O1-001","id":"rev","target":"t/O1-002","reason":"base 与 owner 同改","auth":"owner"}`)
	noGapAt(t, e.run(rows, bodies, strictCtx{hadAdvisor: true}), "undeclared_change", "")
}

func TestGapBackfill(t *testing.T) {
	e := newGapEnv(t)
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
		handoffRow("t/O1-003", "W2", "h1"),
		handoffRow("t/O1-004", "W1", "h1"),
	}
	bodies := map[string]string{
		"t/O1-001": "旧交接，无块",
		"t/O1-002": blockOf(e.item("gate", true, "local", `"*"`, "")),
		"t/O1-003": blockOf(e.item("gate", true, "local", `"*"`, "")),
		"t/O1-004": "无块",
	}
	rows[1].Fields["backfills"] = "t/O1-001"
	rows[2].Fields["backfills"] = "t/O1-001" // 错组
	gs := e.run(rows, bodies, strictCtx{})
	noGapAt(t, gs, "handoff_without_block", "t/O1-001")
	wantGap(t, gs, "backfill_invalid", "t/O1-003")
	wantGap(t, gs, "handoff_without_block", "t/O1-004")

}

// 补录更晚的交接无效：同组真实存在的较晚无块交接 O1-003 不得被 O1-002 补录。
func TestGapBackfillLaterHandoffIsInvalid(t *testing.T) {
	e := newGapEnv(t)
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
		handoffRow("t/O1-003", "W1", "h1"),
	}
	rows[1].Fields["backfills"] = "t/O1-003"
	gs := e.run(rows, map[string]string{
		"t/O1-001": "无块",
		"t/O1-002": blockOf(e.item("gate", true, "local", `"*"`, "")),
		"t/O1-003": "无块",
	}, strictCtx{})
	wantGap(t, gs, "backfill_invalid", "t/O1-002")
	wantGap(t, gs, "handoff_without_block", "t/O1-003")
}

// 声明消息自身被取消：其变更不获准，降级仍阻断。
func TestGapCancelledChangeDeclarationStillBlocks(t *testing.T) {
	e := newGapEnv(t)
	cancel := message{Req: "t/O1-004", From: "O1", To: "W1", Title: "取消", Delivery: "SENT", File: "t/O1-004",
		Fields: map[string]string{"cancels": "t/O1-003"}}
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
		channelDecl("t/O1-003", "W1"),
		cancel,
	}
	gs := e.run(rows, map[string]string{
		"t/O1-001": blockOf(e.item("gate", true, "local", `["a","b"]`, "")),
		"t/O1-002": blockOf(e.item("gate", true, "local", `["a"]`, "")),
		"t/O1-003": declOf(`{"kind":"change","handoff":"t/O1-001","id":"gate","target":"t/O1-002","reason":"收窄","auth":"owner"}`),
	}, strictCtx{})
	wantGap(t, gs, "undeclared_change", "t/O1-002")
}

// external 的 evidence：无对应同步请求的 SYNC 行无效；实际同步答复有效。
func TestDeclExternalEvidenceSyncRules(t *testing.T) {
	e := newGapEnv(t)
	snap := gateSnapJSON(t, e.repo, e.base, nil)
	ev := "```nakama-evidence\n" + evidenceLine(t, "gate", "local", snap) + "\n```\n"
	ext := declOf(`{"kind":"external","handoff":"t/O1-001","id":"gate","result":"pass","evidence":"t/W1-000","reason":"外部确认"}`)
	handoff := handoffRow("t/O1-001", "W1", "h1")
	syncReq := message{Req: "t/O1-002", From: "O1", To: "W1", Title: "同步", Delivery: "SENT", File: "t/O1-002",
		Fields: map[string]string{"reply": "sync"}}
	noReq := func(req, status string) message {
		return message{Req: req, From: "W1", To: "O1", Title: "答复", Delivery: "SYNC", File: req,
			Fields: map[string]string{"status": status, "responds_to": "t/O1-001"}}
	}
	cases := []struct {
		name  string
		rows  []message
		valid bool
	}{
		{"sync without matching sync request", []message{handoff, noReq("t/W1-000", "DONE"), channelDecl("t/O1-003", "W1")}, false},
		{"real sync answer", []message{handoff, syncReq, {Req: "t/W1-000", From: "W1", To: "O1", Title: "答复", Delivery: "SYNC", File: "t/W1-000",
			Fields: map[string]string{"status": "DONE", "responds_to": "t/O1-002"}}, channelDecl("t/O1-003", "W1")}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sub := t.TempDir()
			bodies := map[string]string{"t/O1-001": blockOf(e.item("gate", true, "local", `"*"`, "")), "t/W1-000": ev, "t/O1-003": ext}
			acceptRowsFile(t, sub, c.rows...)
			for req, text := range bodies {
				acceptBody(t, sub, req, text)
			}
			v := evalAccept(sub, "t", takeSnapshot, false)
			state := ""
			for _, d := range v.decls {
				if d.kind == "external" {
					state = d.state
				}
			}
			if (state == "valid") != c.valid {
				t.Errorf("external state = %q, want valid=%v (decls=%+v)", state, c.valid, v.decls)
			}
		})
	}
}

// change 的来源或目标是控制交接时无效（ACC-28）。
func TestDeclChangeRequiresRealExecutionEndpoints(t *testing.T) {
	e := newGapEnv(t)
	control := handoffRow("t/O1-002", "W1", "h1")
	control.Fields["resumes"] = "t/O1-001"
	rows := []message{handoffRow("t/O1-001", "W1", "h1"), control, handoffRow("t/O1-003", "W1", "h1"), channelDecl("t/O1-004", "W1"), channelDecl("t/O1-005", "W1")}
	bodies := map[string]string{
		"t/O1-001": blockOf(e.item("gate", true, "local", `["a","b"]`, "")),
		"t/O1-002": "control",
		"t/O1-003": blockOf(e.item("gate", true, "local", `["a"]`, "")),
		"t/O1-004": declOf(`{"kind":"change","handoff":"t/O1-002","id":"gate","target":"t/O1-003","reason":"控制来源","auth":"owner"}`),
		"t/O1-005": declOf(`{"kind":"change","handoff":"t/O1-001","id":"gate","target":"t/O1-002","reason":"控制目标","auth":"owner"}`),
	}
	acceptRowsFile(t, e.sub, rows...)
	for req, text := range bodies {
		acceptBody(t, e.sub, req, text)
	}
	v := evalAccept(e.sub, "t", takeSnapshot, false)
	for _, d := range v.decls {
		if d.state != "invalid" {
			t.Errorf("decl %s with control endpoint: state %q, want invalid", d.msg.Req, d.state)
		}
	}
	wantGap(t, v.requirementGaps(strictCtx{}), "undeclared_change", "t/O1-003")
}

func TestGapControlMessageNeedsNoBlock(t *testing.T) {
	e := newGapEnv(t)
	resume := handoffRow("t/O1-002", "W1", "h1")
	resume.Fields["resumes"] = "t/O1-001"
	gs := e.run([]message{handoffRow("t/O1-001", "W1", "h1"), resume},
		map[string]string{"t/O1-001": blockOf(e.item("gate", true, "local", `"*"`, "")), "t/O1-002": "control"}, strictCtx{})
	noGapAt(t, gs, "handoff_without_block", "t/O1-002")
	if len(gs) != 0 {
		t.Errorf("want no gaps, got %+v", gs)
	}
}

func TestGapEmptyAndIncompleteBlock(t *testing.T) {
	e := newGapEnv(t)
	gs := e.run([]message{handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W2", "h1")}, map[string]string{
		"t/O1-001": "```nakama-acceptance\n```\n",
		"t/O1-002": blockOf(e.item("gate", true, "local", `"*"`, ""), `{"id":"x"}`),
	}, strictCtx{})
	wantGap(t, gs, "empty_block", "t/O1-001")
	wantGap(t, gs, "index_incomplete", "t/O1-002")
	noGapAt(t, gs, "empty_block", "t/O1-002")
}

func TestGapForgedAndUndeliveredDeclarationsDoNotApprove(t *testing.T) {
	e := newGapEnv(t)
	forged := message{Req: "t/W1-001", From: "W1", To: "O1", Title: "伪造", Delivery: "SENT", File: "t/W1-001",
		Fields: map[string]string{"status": "DONE", "responds_to": "t/O1-001", "handoff": "h1"}}
	unsent := channelDecl("t/O1-004", "W1")
	unsent.Delivery = "NOT_SENT"
	claim := `{"kind":"change","handoff":"t/O1-001","id":"gate","target":"t/O1-002","reason":"伪造","auth":"owner"}`
	gs := e.run([]message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
		forged,
		unsent,
	}, map[string]string{
		"t/O1-001": blockOf(e.item("gate", true, "local", `["a","b"]`, "")),
		"t/O1-002": blockOf(e.item("gate", true, "local", `["a"]`, "")),
		"t/W1-001": declOf(claim),
		"t/O1-004": declOf(claim),
	}, strictCtx{})
	wantGap(t, gs, "undeclared_change", "t/O1-002")
}

func TestGapMalformedDeclaration(t *testing.T) {
	e := newGapEnv(t)
	gs := e.run([]message{handoffRow("t/O1-001", "W1", "h1"), channelDecl("t/O1-002", "W1")}, map[string]string{
		"t/O1-001": blockOf(e.item("gate", true, "local", `"*"`, "")),
		"t/O1-002": declOf(`{"kind":"change","handoff":"t/O1-001"`),
	}, strictCtx{})
	wantGap(t, gs, "declaration_malformed", "t/O1-002")
}

func TestGapMergedReviewScope(t *testing.T) {
	e := newGapEnv(t)
	build := func(w2paths string) []acceptGap {
		return e.run([]message{handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W2", "h1")}, map[string]string{
			"t/O1-001": blockOf(e.item("rev", true, "review", `["a"]`, `,"reviewer":"advisor"`)),
			"t/O1-002": blockOf(e.item("rev", true, "review", w2paths, `,"reviewer":"advisor"`)),
		}, strictCtx{})
	}
	noGapAt(t, build(`["a"]`), "merged_review_scope", "")
	wantGap(t, build(`["a","b"]`), "merged_review_scope", "")
}

func TestGapLedgerUnreadableKeepsNormalOutput(t *testing.T) {
	e := newGapEnv(t)
	if err := os.Mkdir(filepath.Join(e.sub, ledgerName), 0o700); err != nil {
		t.Fatal(err)
	}
	wantGap(t, evalAccept(e.sub, "t", takeSnapshot, false).requirementGaps(strictCtx{}), "ledger_unreadable", "")
	if out := runAcceptOut(t, e.sub, takeSnapshot); !strings.Contains(out, "未启用验收索引") {
		t.Errorf("normal output changed: %s", out)
	}
}

func TestGapBodyUnreadable(t *testing.T) {
	e := newGapEnv(t)
	gs := e.run([]message{handoffRow("t/O1-001", "W1", "h1")}, nil, strictCtx{})
	wantGap(t, gs, "body_unreadable", "t/O1-001")
}

func TestGapReviewerAndWaiverOnlyOnReviewItems(t *testing.T) {
	e := newGapEnv(t)
	gs := e.run([]message{handoffRow("t/O1-001", "W1", "h1")}, map[string]string{
		"t/O1-001": blockOf(e.item("gate", true, "local", `"*"`, `,"reviewer":"owner"`)),
	}, strictCtx{})
	wantGap(t, gs, "index_incomplete", "t/O1-001")
}

// 控制消息夹带索引块不得改变严格判定的来源：no_index 与 merged_review_scope 仍成立。
func TestGapControlBlockDoesNotMaskStrictGaps(t *testing.T) {
	e := newGapEnv(t)
	resume := func(req, to string) message {
		m := handoffRow(req, to, "h1")
		m.Fields["resumes"] = "t/O1-001"
		return m
	}
	gs := e.run([]message{handoffRow("t/O1-001", "W1", "h1"), resume("t/O1-002", "W1")}, map[string]string{
		"t/O1-001": "no block",
		"t/O1-002": blockOf(e.item("gate", true, "local", `"*"`, "")),
	}, strictCtx{})
	wantGap(t, gs, "no_index", "")
	wantGap(t, gs, "control_block", "t/O1-002")

	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W2", "h1"),
		resume("t/O1-003", "W2"),
	}
	gs = e.run(rows, map[string]string{
		"t/O1-001": blockOf(e.item("rev", true, "review", `["a"]`, "")),
		"t/O1-002": blockOf(e.item("rev", true, "review", `["a","b"]`, "")),
		"t/O1-003": blockOf(e.item("rev", true, "review", `["a"]`, "")),
	}, strictCtx{})
	wantGap(t, gs, "merged_review_scope", "")
}

// 显式 null 与空白依据不得被当作缺省或合法依据。
func TestGapNullAndBlankValuesAreRejected(t *testing.T) {
	e := newGapEnv(t)
	cases := map[string]string{
		"reviewer null":       e.item("rev", true, "review", `"*"`, `,"reviewer":null`),
		"waiver null":         e.item("rev", true, "review", `"*"`, `,"waiver":null`),
		"waiver_reason blank": e.item("rev", true, "review", `"*"`, `,"waiver":"A","waiver_reason":"   "`),
		"waiver_reason null":  e.item("rev", true, "review", `"*"`, `,"waiver":"A","waiver_reason":null`),
		"reviewer on local":   e.item("gate", true, "local", `"*"`, `,"reviewer":"owner"`),
	}
	for _, line := range cases {
		gs := e.run([]message{handoffRow("t/O1-001", "W1", "h1")}, map[string]string{"t/O1-001": blockOf(line)}, strictCtx{})
		wantGap(t, gs, "index_incomplete", "t/O1-001")
		e = newGapEnv(t)
	}

	e2 := newGapEnv(t)
	gs := e2.run([]message{handoffRow("t/O1-001", "W1", "h1"), channelDecl("t/O1-002", "W1")}, map[string]string{
		"t/O1-001": blockOf(e2.item("gate", true, "local", `"*"`, "")),
		"t/O1-002": declOf(`{"kind":"change","handoff":"t/O1-001","id":"gate","target":"t/O1-001","reason":"  ","auth":"owner"}`),
	}, strictCtx{})
	wantGap(t, gs, "declaration_malformed", "t/O1-002")
}

// 声明分类：旧谱系 history；已取消、错组、external 时序不对 invalid；change 绑定早期来源 valid。
func TestDeclarationClassification(t *testing.T) {
	e := newGapEnv(t)
	gate := blockOf(e.item("gate", true, "local", `"*"`, ""))
	snap := string(gateSnapJSON(t, e.repo, e.base, nil))
	cancel := message{Req: "t/O1-009", From: "O1", To: "W1", Title: "取消", Delivery: "SENT", File: "t/O1-009",
		Fields: map[string]string{"cancels": "t/O1-005"}}
	report := message{Req: "t/W1-000", From: "W1", To: "O1", Title: "完成", Delivery: "SENT", File: "t/W1-000",
		Fields: map[string]string{"status": "DONE", "responds_to": "t/O1-004", "handoff": "h1"}}
	rows := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		handoffRow("t/O1-002", "W1", "h1"),
		handoffRow("t/O1-003", "W2", "h1"),
		handoffRow("t/O1-004", "W1", "h1"),
		handoffRow("t/O1-005", "W1", "h1"),
		cancel,
		channelDecl("t/O1-006", "W1"), // 旧谱系
		channelDecl("t/O1-007", "W2"), // 错组
		channelDecl("t/O1-008", "W1"), // 指向已取消交接
		channelDecl("t/O1-010", "W1"), // change 绑定早期来源
		channelDecl("t/O1-011", "W1"), // external：evidence 在声明之后才送达
		report,
	}
	bodies := map[string]string{
		"t/O1-001": gate, "t/O1-002": gate, "t/O1-003": gate, "t/O1-004": gate, "t/O1-005": gate,
		"t/O1-006": declOf(`{"kind":"self_review","handoff":"t/O1-001","id":"gate","result":"pass","reason":"自审","snapshot":` + snap + `}`),
		"t/O1-007": declOf(`{"kind":"ruling","handoff":"t/O1-001","id":"gate","reason":"裁决"}`),
		"t/O1-008": declOf(`{"kind":"ruling","handoff":"t/O1-005","id":"gate","reason":"裁决"}`),
		"t/O1-010": declOf(`{"kind":"change","handoff":"t/O1-001","id":"gate","target":"t/O1-004","reason":"收窄","auth":"owner"}`),
		"t/O1-011": declOf(`{"kind":"external","handoff":"t/O1-004","id":"gate","result":"pass","evidence":"t/W1-000","reason":"外部确认"}`),
		"t/W1-000": "report",
	}
	acceptRowsFile(t, e.sub, rows...)
	for req, text := range bodies {
		acceptBody(t, e.sub, req, text)
	}
	v := evalAccept(e.sub, "t", takeSnapshot, false)
	want := map[string]string{
		"t/O1-006": "history",
		"t/O1-007": "invalid",
		"t/O1-008": "invalid",
		"t/O1-010": "valid",
		"t/O1-011": "invalid",
	}
	got := map[string]string{}
	for _, d := range v.decls {
		got[d.msg.Req] = d.state
	}
	for req, state := range want {
		if got[req] != state {
			t.Errorf("decl %s: want %s, got %q (all: %v)", req, state, got[req], got)
		}
	}
	if v.decls == nil || len(got) != len(want) {
		t.Errorf("want %d classified declarations, got %v", len(want), got)
	}
}

// 声明不换代：有声明与没有声明时普通输出完全相同（ACC-10 证据不转历史）。
func TestDeclarationDoesNotChangeEvidenceLineage(t *testing.T) {
	e := newGapEnv(t)
	gate := blockOf(e.item("gate", true, "local", `"*"`, ""))
	ev := "```nakama-evidence\n" + evidenceLine(t, "gate", "local", gateSnapJSON(t, e.repo, e.base, nil)) + "\n```\n"
	base := []message{
		handoffRow("t/O1-001", "W1", "h1"),
		{Req: "t/W1-000", From: "W1", To: "O1", Title: "完成", Delivery: "SENT", File: "t/W1-000",
			Fields: map[string]string{"status": "DONE", "responds_to": "t/O1-001", "handoff": "h1"}},
	}
	bodies := map[string]string{"t/O1-001": gate, "t/W1-000": ev}
	acceptRowsFile(t, e.sub, base...)
	for req, text := range bodies {
		acceptBody(t, e.sub, req, text)
	}
	without := runAcceptOut(t, e.sub, takeSnapshot)

	sub2 := t.TempDir()
	withDecl := append(append([]message{}, base...), channelDecl("t/O1-002", "W1"))
	acceptRowsFile(t, sub2, withDecl...)
	for req, text := range bodies {
		acceptBody(t, sub2, req, text)
	}
	acceptBody(t, sub2, "t/O1-002", declOf(`{"kind":"self_review","handoff":"t/O1-001","id":"gate","result":"pass","reason":"自审","snapshot":`+string(gateSnapJSON(t, e.repo, e.base, nil))+`}`))
	if with := runAcceptOut(t, sub2, takeSnapshot); with != without {
		t.Errorf("declaration changed accept output:\nwithout:\n%s\nwith:\n%s", without, with)
	}
}

// 合并审查：同范围但未覆盖 local 路径并集 → 缺口；路径覆盖并集且一致 → 无缺口。
func TestGapMergedReviewScopeUnion(t *testing.T) {
	e := newGapEnv(t)
	build := func(w1Rev, w2Rev string) []acceptGap {
		return e.run([]message{handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W2", "h1")}, map[string]string{
			"t/O1-001": blockOf(e.item("rev", true, "review", w1Rev, ""), e.item("gate", true, "local", `["p"]`, "")),
			"t/O1-002": blockOf(e.item("rev", true, "review", w2Rev, "")),
		}, strictCtx{})
	}
	wantGap(t, build(`["a"]`, `["a"]`), "merged_review_scope", "")
	noGapAt(t, build(`["a","p"]`, `["a","p"]`), "merged_review_scope", "")
}
