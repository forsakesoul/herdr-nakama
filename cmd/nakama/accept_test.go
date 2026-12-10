package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
