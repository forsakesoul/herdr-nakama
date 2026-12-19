package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// crossSetup：同仓两个已初始化编组 a、b（同一 cwd），锚点 pane 不同。
func crossSetup(t *testing.T) (e *tenv, a, b string, body string) {
	t.Helper()
	e, a, body = sendSetup(t, false)
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p99")
	e.mustRun("up")
	b = newStore().findByAnchor("w0:p99")
	e.mustRun("init", "--team", b)
	return e, a, b, body
}

func ownerPane(t *testing.T, team string) string {
	t.Helper()
	tm, err := newStore().load(team)
	if err != nil {
		t.Fatal(err)
	}
	return string(tm.role("O1").Pane)
}

func TestStatusRepoListsSameRepoTeamsAndReportsBrokenState(t *testing.T) {
	e, a, b, _ := crossSetup(t)
	other := filepath.Join(e.root, "other-repo")
	os.MkdirAll(other, 0o755)
	if out, err := exec.Command("git", "-C", other, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	t.Setenv("FAKE_ANCHOR_CWD", other)
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p98")
	e.mustRun("up")
	c := newStore().findByAnchor("w0:p98")

	out := e.mustRun("status", "--repo", "--team", a)
	has(t, out, "repo team="+a+" ", "同仓编组列出（基准）")
	has(t, out, "repo team="+b+" ", "同仓编组列出")
	hasNot(t, out, "repo team="+c+" ", "异仓编组不列出")

	// 损坏的状态文件只报该项，其余编组照常列出。
	if err := os.WriteFile(newStore().file(b), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	ok, out2 := e.run("status", "--repo", "--team", a)
	if !ok {
		t.Fatalf("损坏单个编组不应整体失败：\n%s", out2)
	}
	has(t, out2, "repo team="+a+" ", "其余编组照常列出")
	has(t, out2, "ERROR:", "损坏项写入 stderr")
}

func TestCrossTeamSendReplyAndInbox(t *testing.T) {
	e, a, b, body := crossSetup(t)
	bOwner := mustLoad(t, b).role("O1").Name

	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	out := e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：进度", "--file", body)
	has(t, out, "req=op/O1-000 delivery=SENT to="+b+":O1", "跨编组请求投递")

	p := e.lastPrompt(bOwner)
	has(t, p, "from_team="+a+" to_team="+b, "消息头带编组")
	has(t, p, "--to-team "+a+" --responds-to op/O1-000", "收件方回复指引")

	// 发件方台账记限定键；收件方收件箱有入站行与正文副本。
	aSub := filepath.Join(mustLoad(t, a).TaskDir, "op")
	rows := readLedger(aSub)
	if last := lastRow(aSub, "op/O1-000"); last == nil || last.To != b+":O1" || last.Delivery != "SENT" {
		t.Fatalf("发件台账末行：%+v", rows)
	}
	inbox := filepath.Join(mustLoad(t, b).TaskDir, ".inbox")
	in := inboxLatest(readLedger(inbox))
	if len(in) != 1 || in[0].From != a+":O1" || in[0].To != "O1" || in[0].Req != "op/O1-000" || in[0].Delivery != "SENT" {
		t.Fatalf("收件箱入站行：%+v", in)
	}
	if _, err := os.Stat(filepath.Join(inbox, a+"__op__O1-000.md")); err != nil {
		t.Fatalf("缺少正文副本：%v", err)
	}
	has(t, e.mustRun("status", "--team", a), "WAITING  op/O1-000 O1→"+b+":O1 同步：进度", "发件方看到出站等待")

	// 拒绝路径：不留文件、不留台账行、不投递。
	before, prompts := len(rows), e.count("agent", "prompt")
	t.Setenv("HERDR_PANE_ID", string(mustLoad(t, a).role("W1").Pane))
	has(t, e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--title", "x", "--file", body), "只允许 Owner", "Worker 不能跨编组")
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	has(t, e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--from", "O1", "--title", "x", "--file", body), "不支持 --from", "拒绝 --from")
	has(t, e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--to", "W1", "--title", "x", "--file", body), "不支持 --to", "拒绝 --to")
	has(t, e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--reply", "sync", "--title", "x", "--file", body), "async", "拒绝同步")
	e.mustFail("send", "--team", a, "--task", "op", "--to-team", a, "--title", "x", "--file", body)
	e.mustFail("send", "--team", a, "--task", "op", "--to-team", "no-such-team", "--title", "x", "--file", body)
	e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--responds-to", "op/O1-999", "--status", "DONE", "--title", "x", "--file", body)
	if n := len(readLedger(aSub)); n != before {
		t.Fatalf("拒绝路径不应写台账：%d → %d", before, n)
	}
	if e.count("agent", "prompt") != prompts {
		t.Fatal("拒绝路径不应投递")
	}

	// 回复：B 回 DONE，A 结清原请求；B 的收件箱入站行随之结清。
	t.Setenv("HERDR_PANE_ID", ownerPane(t, b))
	out = e.mustRun("send", "--team", b, "--task", "tb", "--to-team", a, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "完成：同步", "--file", body)
	has(t, out, "delivery=SENT to="+a+":O1", "回复投递")
	has(t, e.mustRun("status", "--team", a), "task op: messages=1 open=0", "回复结清出站请求")
	has(t, e.mustRun("status", "--team", b), "inbox: inbound=1 open=0", "回复后入站待答为 0")
}

func TestCrossTeamInboxWriteFailureDoesNotSubmit(t *testing.T) {
	e, a, b, body := crossSetup(t)
	bOwner := mustLoad(t, b).role("O1").Name
	// 收件箱被预置为普通文件：不得 Submit，发件方记 NOT_SENT。
	if err := os.WriteFile(filepath.Join(mustLoad(t, b).TaskDir, ".inbox"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	prompts := len(e.prompts(bOwner))
	has(t, e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body), "delivery=NOT_SENT", "收件箱写失败记 NOT_SENT")
	if len(e.prompts(bOwner)) != prompts {
		t.Fatal("收件箱写失败时不得投递")
	}
}

func mustLoad(t *testing.T, team string) *Team {
	t.Helper()
	tm, err := newStore().load(team)
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

// setTeamField 直接改写状态文件中的一个顶层字段（测试用，模拟 down 或改仓库这类登记后的变化）。
func setTeamField(t *testing.T, team, key string, val any) {
	t.Helper()
	p := newStore().file(team)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m[key] = val
	out, _ := json.Marshal(m)
	if err := os.WriteFile(p, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStatusRepoSkipsDownTeams(t *testing.T) {
	e, a, b, _ := crossSetup(t)
	e.mustRun("down", "--team", b, "--yes")
	out := e.mustRun("status", "--repo", "--team", a)
	has(t, out, "repo team="+a+" ", "未 down 的基准编组仍列出")
	hasNot(t, out, "repo team="+b+" ", "down 编组不列出")
}

func TestCrossTeamRefusalsLeaveNoTrace(t *testing.T) {
	cases := []struct {
		name  string
		setup func(e *tenv, b string)
		args  []string
		want  string
	}{
		// 编组 down 会归档状态文件（phase 本身不是可存储的取值）：发送首发即按“编组不存在”拒绝。
		{"recipient-down", func(e *tenv, b string) { e.mustRun("down", "--team", b, "--yes") }, nil, "编组不存在"},
		{"other-repo", func(e *tenv, b string) {
			other := filepath.Join(e.root, "other")
			os.MkdirAll(other, 0o755)
			exec.Command("git", "-C", other, "init", "-q").Run()
			setTeamField(t, b, "cwd", other)
		}, nil, "不在同一仓库"},
		{"taskdir-missing", func(e *tenv, b string) { os.RemoveAll(mustLoad(t, b).TaskDir) }, nil, "没有可用的任务目录"},
		{"set", func(e *tenv, b string) {}, []string{"--set", "handoff=h9"}, "不支持 --set"},
		{"no-deliver", func(e *tenv, b string) {}, []string{"--no-deliver"}, "不支持 --no-deliver"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, a, b, body := crossSetup(t)
			bDir := mustLoad(t, b).TaskDir // 编组 down 后状态文件已归档，先记下路径
			c.setup(e, b)
			t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
			aSub := filepath.Join(mustLoad(t, a).TaskDir, "op")
			before := len(readLedger(aSub))
			args := append([]string{"send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body}, c.args...)
			has(t, e.mustFail(args...), c.want, "拒绝原因")
			if n := len(readLedger(aSub)); n != before {
				t.Fatalf("拒绝路径写了台账：%d → %d", before, n)
			}
			if ents, _ := os.ReadDir(aSub); len(ents) != 0 && before == 0 {
				t.Fatalf("拒绝路径留下文件：%v", ents)
			}
			if _, err := os.Stat(filepath.Join(bDir, ".inbox")); err == nil && c.name != "taskdir-missing" {
				t.Fatal("拒绝路径不应建立收件箱")
			}
		})
	}
}

func TestCrossTeamRecipientDownAfterRegistrationRefusesResend(t *testing.T) {
	e, a, b, body := crossSetup(t)
	bOwner := mustLoad(t, b).role("O1").Name
	bDir := mustLoad(t, b).TaskDir
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	has(t, e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body), "delivery=NOT_SENT", "收件人忙记 NOT_SENT")
	e.mustRun("down", "--team", b, "--yes")
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	prompts := len(e.prompts(bOwner))
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	has(t, e.mustFail("send", "--team", a, "--resend", "op/O1-000"), "不可读取", "重投被拒")
	if len(e.prompts(bOwner)) != prompts {
		t.Fatal("拒绝的重投不得投递")
	}
	if _, err := os.Stat(filepath.Join(bDir, ".inbox")); err == nil {
		t.Fatal("拒绝的重投不得写收件箱")
	}
}

func TestCrossTeamBusyRecipientResendDedupesInbox(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	has(t, e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body), "delivery=NOT_SENT", "收件人忙记 NOT_SENT")
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	has(t, e.mustRun("send", "--team", a, "--resend", "op/O1-000", "--wait-idle", "1m"), "delivery=SENT", "后台补投成功")
	inbox := filepath.Join(mustLoad(t, b).TaskDir, ".inbox")
	if latest := inboxLatest(readLedger(inbox)); len(latest) != 1 || latest[0].Delivery != "SENT" {
		t.Fatalf("收件箱应按 (From,Req) 去重后只有一条已送达入站请求：%+v", latest)
	}
}

func TestCrossTeamBlockedThenDoneSettlesRequest(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, b))
	e.mustRun("send", "--team", b, "--task", "tb", "--to-team", a, "--responds-to", "op/O1-000", "--status", "BLOCKED", "--title", "阻塞：x", "--file", body)
	has(t, e.mustRun("status", "--team", a), "BLOCKED  op/O1-000", "BLOCKED 回复显示为阻塞")
	e.mustRun("send", "--team", b, "--task", "tb", "--to-team", a, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "完成：x", "--file", body)
	has(t, e.mustRun("status", "--team", a), "task op: messages=1 open=0", "之后的 DONE 结清")
}

func TestCrossTeamSameTaskIDDoesNotCollide(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：来自A", "--file", body)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, b))
	e.mustRun("send", "--team", b, "--task", "op", "--to-team", a, "--title", "同步：来自B", "--file", body)
	aFile, _ := os.ReadFile(filepath.Join(mustLoad(t, a).TaskDir, "op", "O1-000.md"))
	bFile, _ := os.ReadFile(filepath.Join(mustLoad(t, b).TaskDir, "op", "O1-000.md"))
	has(t, string(aFile), "同步：来自A", "A 的 O1-000 未被覆盖")
	has(t, string(bFile), "同步：来自B", "B 的 O1-000 未被覆盖")
	has(t, e.mustRun("status", "--team", a), "WAITING  op/O1-000 O1→"+b+":O1 同步：来自A", "A 的出站请求状态正确")
	has(t, e.mustRun("status", "--team", b), "WAITING  op/O1-000 O1→"+a+":O1 同步：来自B", "B 的出站请求状态正确")
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "完成：回 B", "--file", body)
	has(t, e.mustRun("status", "--team", b), "task op: messages=1 open=0", "B 的请求被 A 的回复结清")
	has(t, e.mustRun("status", "--team", a), "WAITING  op/O1-000 O1→"+b+":O1 同步：来自A", "A 的请求仍等待 B 回复")
}

func TestCrossTeamCleanTaskKeepsInbox(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body)
	taskDir := mustLoad(t, b).TaskDir
	inbox := filepath.Join(taskDir, ".inbox")
	// 目标任务目录必须真实存在（点名不存在的任务应报错）；这里只让 op 存在，收件箱不得随之删除。
	os.MkdirAll(filepath.Join(taskDir, "op"), 0o700)
	os.WriteFile(filepath.Join(taskDir, "op", "W1-000.md"), []byte("done"), 0o600)
	e.mustRun("clean", "--team", b, "--task", "op", "--yes")
	if _, err := os.Stat(inbox); err != nil {
		t.Fatalf("clean --task 不应删除收件箱：%v", err)
	}
	if _, err := os.Stat(filepath.Join(taskDir, "op")); err == nil {
		t.Fatal("被点名的任务目录应已删除")
	}
}

// setRoleIdentityTerminal 改写状态文件中某成员的 identity 字段（模拟等待期间的重绑）。
func setRoleIdentityTerminal(t *testing.T, team, key, terminal string) {
	t.Helper()
	p := newStore().file(team)
	raw, _ := os.ReadFile(p)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	roles := m["roles"].(map[string]any)
	role := roles[key].(map[string]any)
	ident := role["identity"].(map[string]any)
	ident["terminal_id"] = terminal
	out, _ := json.Marshal(m)
	if err := os.WriteFile(p, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// B1：回复不计入入站请求；回复不附回复指引。
func TestCrossTeamReplyIsNotARequest(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, b))
	e.mustRun("send", "--team", b, "--task", "tb", "--to-team", a, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "完成：x", "--file", body)
	aOwner := mustLoad(t, a).role("O1").Name
	hasNot(t, e.lastPrompt(aOwner), "跨编组回复：", "回复不附回复指引")
	has(t, e.mustRun("status", "--team", a), "inbox: inbound=0 open=0 unreconciled=0", "回复不计入 A 的入站待答")
}

// B2：跨编组重投只能由原发件 O1 的实际 pane 发起；显式 --from、--to、无 pane、W 发起、后台路径均被拒。
func TestCrossTeamResendRequiresOriginalSenderPane(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body)
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	bOwner := mustLoad(t, b).role("O1").Name
	prompts := len(e.prompts(bOwner))
	wPane := string(mustLoad(t, a).role("W1").Pane)

	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	has(t, e.mustFail("send", "--team", a, "--from", "O1", "--resend", "op/O1-000"), "不接受 --from", "显式 --from 被拒")
	has(t, e.mustFail("send", "--team", a, "--to", "W1", "--resend", "op/O1-000"), "不能改投", "--to 改投被拒")
	t.Setenv("HERDR_PANE_ID", "")
	e.mustFail("send", "--team", a, "--resend", "op/O1-000")
	t.Setenv("HERDR_PANE_ID", wPane)
	has(t, e.mustFail("send", "--team", a, "--resend", "op/O1-000"), "只能由原发件人", "W 发起被拒")
	has(t, e.mustFail("send", "--team", a, "--resend", "op/O1-000", "--wait-idle", "1m"), "只能由原发件人", "后台路径 W 发起被拒")
	if len(e.prompts(bOwner)) != prompts {
		t.Fatal("被拒的重投不得投递")
	}
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	has(t, e.mustRun("send", "--team", a, "--resend", "op/O1-000"), "delivery=SENT", "原发件 O1 的 pane 可以重投")
}

// B3：等待期间收件人身份变化，后台补投停止且不 Submit。
func TestCrossTeamIdentityChangeStopsResend(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body)
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	bOwner := mustLoad(t, b).role("O1").Name
	prompts := len(e.prompts(bOwner))
	setRoleIdentityTerminal(t, b, "O1", "term_rebound")
	out := e.mustFail("send", "--team", a, "--resend", "op/O1-000", "--wait-idle", "1m")
	if !strings.Contains(out, "身份") && !strings.Contains(out, "已变化") {
		t.Fatalf("应报告身份变化：\n%s", out)
	}
	if len(e.prompts(bOwner)) != prompts {
		t.Fatal("身份变化后不得 Submit")
	}
}

// B3：--to-team 写成映射到本编组或非规范的变体时被拒。
func TestCrossTeamToTeamMustBeCanonical(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	variant := strings.Replace(b, "_", "/", -1)
	e.mustFail("send", "--team", a, "--task", "op", "--to-team", variant, "--title", "x", "--file", body)
	self := strings.Replace(a, "_", "/", -1)
	e.mustFail("send", "--team", a, "--task", "op", "--to-team", self, "--title", "x", "--file", body)
	if _, err := os.Stat(filepath.Join(mustLoad(t, a).TaskDir, "op")); err == nil {
		ents, _ := os.ReadDir(filepath.Join(mustLoad(t, a).TaskDir, "op"))
		if len(ents) != 0 {
			t.Fatalf("拒绝路径留下文件：%v", ents)
		}
	}
}

// B4：正文副本安全：符号链接不被截断、最大正文完整复制、副本重复投递复用。
func TestCrossBodyCopySafety(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.md")
	body := bytes.Repeat([]byte("x"), maxBody)
	header := []byte("[O1-000｜t]\ntask=op req=op/O1-000 from=O1 to=O1\n\n")
	if err := os.WriteFile(src, append(header, body...), 0o600); err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(dir, "copy.md")
	if err := ensureBodyCopy(copyPath, src); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(copyPath)
	want, _ := os.ReadFile(src)
	if !bytes.Equal(got, want) {
		t.Fatal("最大长度正文未完整复制")
	}
	if err := ensureBodyCopy(copyPath, src); err != nil {
		t.Fatalf("重复投递应复用副本：%v", err)
	}
	victim := filepath.Join(dir, "victim.txt")
	os.WriteFile(victim, []byte("keep"), 0o600)
	link := filepath.Join(dir, "link.md")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := ensureBodyCopy(link, src); err == nil {
		t.Fatal("符号链接副本应被拒绝")
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("符号链接目标被改写：%q", b)
	}
	other := filepath.Join(dir, "other.md")
	os.WriteFile(other, []byte("different"), 0o600)
	if err := ensureBodyCopy(other, src); err == nil {
		t.Fatal("内容不一致的副本应被拒绝")
	}
}

// B5：GIT_DIR 等定位变量不能让别的仓库被判为同仓。
func TestGitLocatorEnvIgnored(t *testing.T) {
	e, _, _, _ := crossSetup(t)
	other := filepath.Join(e.root, "other-git")
	os.MkdirAll(other, 0o755)
	if out, err := exec.Command("git", "-C", other, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	t.Setenv("GIT_DIR", filepath.Join(e.proj, ".git"))
	kProj, _, err := gitProject(e.proj)
	if err != nil {
		t.Fatal(err)
	}
	kOther, _, err := gitProject(other)
	if err != nil {
		t.Fatal(err)
	}
	if kProj == kOther {
		t.Fatal("GIT_DIR 不应让别的仓库被判为同仓")
	}
}

// B6：回复的 responds_to 指向对方请求号，不被本组同号的已取消请求拦截；回复可后台补投并被对方结清。
func TestCrossReplyNotBlockedByLocalCancelledSameReq(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body) // A 的 op/O1-000
	t.Setenv("HERDR_PANE_ID", ownerPane(t, b))
	e.mustRun("send", "--team", b, "--task", "op", "--to-team", a, "--title", "自发：y", "--file", body) // B 自己的 op/O1-000
	e.mustRun("send", "--team", b, "--from", "O1", "--task", "op", "--to", "W1", "--title", "取消：y", "--file", body, "--set", "cancels=op/O1-000")
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	e.mustFail("send", "--team", b, "--task", "op", "--to-team", a, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "完成：x", "--file", body)
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	has(t, e.mustRun("send", "--team", b, "--resend", "op/O1-002", "--wait-idle", "1m"), "delivery=SENT", "同号已取消的本组请求不拦截跨编组回复")
	has(t, e.mustRun("status", "--team", a), "task op: messages=1 open=0", "A 的请求被结清")
}

// B7：收件箱在途行未补写终态时，status 单列 UNRECONCILED，不计入 open。
func TestCrossInboxUnreconciledShownSeparately(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body)
	inbox := filepath.Join(mustLoad(t, b).TaskDir, ".inbox")
	row := message{Req: "op/O1-009", From: a + ":O1", To: "O1", Title: "同步：孤儿", File: filepath.Join(inbox, "x.md"),
		Delivery: "UNKNOWN", Note: "in-flight", Fields: map[string]string{"reply": "async", "reply_to": "O1"}}
	line, _ := json.Marshal(row)
	f, err := os.OpenFile(filepath.Join(inbox, ledgerName), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(append(line, '\n'))
	f.Close()
	out := e.mustRun("status", "--team", b)
	has(t, out, "inbox: inbound=2 open=1 unreconciled=1", "在途行单列")
	has(t, out, "UNRECONCILED "+a+":O1 op/O1-009", "列出对账缺口")
}

// setRoleJSON 直接改写状态文件中某成员的顶层字段（如 stale）。
func setRoleJSON(t *testing.T, team, key, field string, val any) {
	t.Helper()
	p := newStore().file(team)
	raw, _ := os.ReadFile(p)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["roles"].(map[string]any)[key].(map[string]any)[field] = val
	out, _ := json.Marshal(m)
	if err := os.WriteFile(p, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// appendInboxRow 向团队收件箱台账追加一行，用于构造对账缺口与回复末行。
func appendInboxRow(t *testing.T, team string, row message) {
	t.Helper()
	inbox := filepath.Join(mustLoad(t, team).TaskDir, inboxDirName)
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	line, _ := json.Marshal(row)
	f, err := os.OpenFile(filepath.Join(inbox, ledgerName), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}

// C1：输入门内收件人被改为 stale，门内复核拒绝，零 Submit。
func TestCrossTeamGateRecheckStaleRecipientNoSubmit(t *testing.T) {
	e, a, b, body := crossSetup(t)
	bOwner := mustLoad(t, b).role("O1").Name
	hits := 0
	crossGateHook = func() {
		hits++
		setRoleJSON(t, b, "O1", "stale", true)
	}
	t.Cleanup(func() { crossGateHook = func() {} })
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	prompts := len(e.prompts(bOwner))
	out := e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body)
	if hits == 0 {
		t.Fatal("门内复核未执行")
	}
	has(t, out, "delivery=NOT_SENT", "门内复核失败记 NOT_SENT")
	if len(e.prompts(bOwner)) != prompts {
		t.Fatal("门内复核失败时不得 Submit")
	}
}

// C1：门内身份变化（重绑）时拒绝 Submit。
func TestCrossTeamGateRecheckIdentityChangeNoSubmit(t *testing.T) {
	e, a, b, body := crossSetup(t)
	bOwner := mustLoad(t, b).role("O1").Name
	hits := 0
	crossGateHook = func() {
		hits++
		setRoleIdentityTerminal(t, b, "O1", "terminal-rebound")
	}
	t.Cleanup(func() { crossGateHook = func() {} })
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	prompts := len(e.prompts(bOwner))
	out := e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body)
	if hits == 0 {
		t.Fatal("门内复核未执行")
	}
	has(t, out, "NOT_SENT", "身份变化记 NOT_SENT")
	if len(e.prompts(bOwner)) != prompts {
		t.Fatal("身份变化时不得 Submit")
	}
}

// C2：收件编组的 O1 尚未 init（无冻结身份）时首发被拒，不分配请求号、不留文件与台账行。
func TestCrossTeamOwnerNotInitRefusedBeforeReq(t *testing.T) {
	e, a, _, body := crossSetup(t)
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p97")
	e.mustRun("up")
	c := newStore().findByAnchor("w0:p97")
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	aSub := filepath.Join(mustLoad(t, a).TaskDir, "fresh")
	has(t, e.mustFail("send", "--team", a, "--task", "fresh", "--to-team", c, "--title", "同步：x", "--file", body), "尚未 init", "未 init 的 Owner 被拒")
	if _, err := os.Stat(aSub); !os.IsNotExist(err) {
		t.Fatalf("拒绝后不应留下任务目录：%v", err)
	}
	if n := len(readLedger(aSub)); n != 0 {
		t.Fatalf("拒绝后不应有台账行：%d", n)
	}
}

// C3：显式 NAKAMA_RUNTIME=orca 时，status --repo 在 Orca store 内列出同仓编组；默认不混入 Orca store。
func TestStatusRepoRuntimeFollowsSelectHost(t *testing.T) {
	e, a, _, _ := crossSetup(t)
	h := newStore()
	ot := asOrca(herdrTeamMap(t, a), "orcateam", filepath.Join(e.proj, ".nakama-orca", "orcateam"))
	writeTeamMap(t, h.sub("orca"), ot)
	cwd, _ := os.Getwd()
	if err := os.Chdir(e.proj); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(cwd) })

	t.Setenv("NAKAMA_RUNTIME", "orca")
	out := e.mustRun("status", "--repo")
	has(t, out, "repo team=orcateam ", "显式 orca 列出 Orca store 中的同仓编组")
	hasNot(t, out, "repo team="+a+" ", "显式 orca 不列出 Herdr store")

	t.Setenv("NAKAMA_RUNTIME", "")
	out = e.mustRun("status", "--repo")
	has(t, out, "repo team="+a+" ", "默认列出 Herdr store")
	hasNot(t, out, "repo team=orcateam ", "默认不混入 Orca store")
}

// C4：收件箱里 B 的 DONE 只有在途行、没有终态行时，status 单列 UNRECONCILED，不计入 open。
func TestCrossInboxInFlightReplyUnreconciled(t *testing.T) {
	e, a, b, _ := crossSetup(t)
	appendInboxRow(t, a, message{Req: "tb/O1-000", From: b + ":O1", To: "O1", Title: "完成：x", File: "x.md",
		Delivery: "UNKNOWN", Note: "in-flight", Fields: map[string]string{"status": "DONE", "responds_to": "op/O1-000", "reply_to": "O1"}})
	out := e.mustRun("status", "--team", a)
	has(t, out, "inbox: inbound=0 open=0 unreconciled=1", "在途回复单列")
	has(t, out, "UNRECONCILED "+b+":O1 tb/O1-000", "列出对账缺口")
}

// N1：回复末行由 SENT 变为 NOT_SENT 时，对应请求重新显示为未结。
func TestCrossReplyNotSentReopensRequest(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, b))
	e.mustRun("send", "--team", b, "--task", "tb", "--to-team", a, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "完成：x", "--file", body)
	has(t, e.mustRun("status", "--team", a), "task op: messages=1 open=0", "DONE 结清")

	inbox := filepath.Join(mustLoad(t, a).TaskDir, inboxDirName)
	row := inboxFind(readLedger(inbox), b+":O1", "tb/O1-000")
	if row == nil {
		t.Fatal("A 收件箱缺少 B 的回复")
	}
	nr := *row
	nr.Delivery, nr.Note = "NOT_SENT", "blocked"
	appendInboxRow(t, a, nr)
	has(t, e.mustRun("status", "--team", a), "task op: messages=1 open=1", "回复 NOT_SENT 后请求重新未结")
}

// D1：门内在册身份（roster）被填入 session，而宿主观测仍为空：门内身份复核拒绝，零 Submit。
func TestCrossTeamGateIdentityMismatchNoSubmit(t *testing.T) {
	e, a, b, body := crossSetup(t)
	bOwner := mustLoad(t, b).role("O1").Name
	hits := 0
	crossGateHook = func() {
		hits++
		setRoleIdentityField(t, b, "O1", "session", "S")
	}
	t.Cleanup(func() { crossGateHook = func() {} })
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	prompts := len(e.prompts(bOwner))
	out := e.mustFail("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body)
	if hits == 0 {
		t.Fatal("门内复核未执行")
	}
	has(t, out, "NOT_SENT", "门内身份不一致记 NOT_SENT")
	if len(e.prompts(bOwner)) != prompts {
		t.Fatal("门内身份不一致时不得 Submit")
	}
}

// setRoleIdentityField 改写状态文件中某成员 identity 的一个字段。
func setRoleIdentityField(t *testing.T, team, key, field string, val any) {
	t.Helper()
	p := newStore().file(team)
	raw, _ := os.ReadFile(p)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["roles"].(map[string]any)[key].(map[string]any)["identity"].(map[string]any)[field] = val
	out, _ := json.Marshal(m)
	if err := os.WriteFile(p, out, 0o600); err != nil {
		t.Fatal(err)
	}
}
