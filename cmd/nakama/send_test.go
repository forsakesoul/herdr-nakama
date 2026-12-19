package main

import (
	"encoding/json"
	"fmt"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// sendSetup：up + init 得到已初始化的组，并准备一份正文草稿。withAdvisor 时带一个 cc Advisor。
func sendSetup(t *testing.T, withAdvisor bool) (e *tenv, id, body string) {
	t.Helper()
	e = newEnv(t)
	e.config("normal")
	if withAdvisor {
		e.mustRun("up", "--advisor", "cc")
	} else {
		e.mustRun("up")
	}
	id = e.teamID()
	e.mustRun("init", "--team", id)
	body = filepath.Join(e.root, "draft.md")
	os.WriteFile(body, []byte("正文第一行\n正文第二行\n"), 0o644)
	return e, id, body
}

func TestSendDeliversWritesFileAndLedger(t *testing.T) {
	e, id, body := sendSetup(t, false)
	owner, worker := id+"_design", id+"_execute"
	sub := filepath.Join(realPath(e.proj), ".nakama", id, "op_x")

	out := e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "w1", "--title", "派单：路径修复", "--file", body, "--reply", "async", "--set", "handoff=op_x_h1")
	has(t, out, "req=op_x/O1-000 delivery=SENT to=W1 file="+filepath.Join(sub, "O1-000.md"), "输出请求号与投递结果")
	p := e.lastPrompt(worker)
	has(t, p, "[O1-000｜派单：路径修复]", "消息头")
	has(t, p, "task=op_x req=op_x/O1-000 from=O1 to=W1 reply=async reply_to=O1 handoff=op_x_h1", "关联字段")
	has(t, p, "file="+filepath.Join(sub, "O1-000.md"), "只带文件路径")
	hasNot(t, p, "正文第一行", "正文不内联")
	b, _ := os.ReadFile(filepath.Join(sub, "O1-000.md"))
	has(t, string(b), "[O1-000｜派单：路径修复]\ntask=op_x", "文件以消息头开头")
	has(t, string(b), "\n\n正文第一行\n正文第二行\n", "文件含完整正文")

	st := e.mustRun("status", "--team", id)
	has(t, st, "task op_x: messages=1 open=1", "status 汇总")
	has(t, st, "WAITING  op_x/O1-000 O1→W1 派单：路径修复", "未答复请求")

	e.mustRun("send", "--team", id, "--from", "W1", "--task", "op_x", "--to", owner, "--title", "完成：路径修复", "--file", body, "--status", "DONE", "--responds-to", "op_x/O1-000")
	has(t, e.lastPrompt(owner), "req=op_x/W1-000 from=W1 to=O1 status=DONE responds_to=op_x/O1-000", "回报带状态与关联")
	has(t, e.mustRun("status", "--team", id), "task op_x: messages=2 open=0", "答复后结清")

	has(t, e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "修复：边界", "--file", body), "req=op_x/O1-001", "序号按本实例已有文件递增")
}

func TestSendBusyRecipientKeepsMessageForResend(t *testing.T) {
	e, id, body := sendSetup(t, false)
	worker := id + "_execute"
	before := len(e.prompts(worker))

	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	out := e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "async")
	has(t, out, "req=op_x/O1-000 delivery=NOT_SENT", "忙碌时不投递")
	has(t, out, "--resend op_x/O1-000", "提示补投")
	eq(t, len(e.prompts(worker)), before, "未向忙碌的收件人发送输入")
	eq(t, e.count("agent", "wait"), 1, "只有界等待一次")
	has(t, e.mustRun("status", "--team", id), "NOT_SENT op_x/O1-000 O1→W1 派单：x", "status 列出未送达")

	t.Setenv("FAKE_WORKING_SUFFIX", "")
	has(t, e.mustRun("send", "--team", id, "--from", "O1", "--resend", "op_x/O1-000"), "req=op_x/O1-000 delivery=SENT", "补投沿用原请求号")
	has(t, e.lastPrompt(worker), "reply=async reply_to=O1", "补投保留关联字段")
	ents, _ := os.ReadDir(filepath.Join(realPath(e.proj), ".nakama", id, "op_x"))
	eq(t, len(ents), 2, "只有一个消息文件和台账")
	hasNot(t, e.mustRun("status", "--team", id), "NOT_SENT", "补投后不再列为未送达")
}

func TestSendRelayNoDeliverAndSync(t *testing.T) {
	e, id, body := sendSetup(t, true)
	owner, advisor := id+"_design", id+"_advisor"

	e.mustRun("send", "--team", id, "--from", "W1", "--task", "op_x", "--to", "A1", "--title", "完成：x", "--file", body, "--status", "DONE", "--set", "relay_to=O1")
	has(t, e.lastPrompt(advisor), "relay_to=O1", "转交标记")
	e.mustRun("send", "--team", id, "--from", "A1", "--resend", "op_x/W1-000", "--to", "O1")
	p := e.lastPrompt(owner)
	has(t, p, "req=op_x/W1-000 from=W1 to=O1 status=DONE", "转交沿用原请求号与发件人")
	has(t, p, "relayed_by=A1", "转交者")

	before := len(e.prompts(owner))
	has(t, e.mustRun("send", "--team", id, "--from", "A1", "--task", "op_x", "--to", "O1", "--title", "答复：身份", "--file", body, "--status", "DONE", "--no-deliver"), "req=op_x/A1-000 delivery=SYNC", "同步答复只落盘")
	eq(t, len(e.prompts(owner)), before, "--no-deliver 不投递")

	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "A1", "--title", "确认：身份", "--file", body, "--reply", "sync")
	argv := e.argvs()[len(e.argvs())-2] // 末尾是随后的 agent read
	eq(t, strings.Join(argv[len(argv)-3:], " "), "--wait --timeout 120000", "同步请求等待答复")
	eq(t, e.argvs()[len(e.argvs())-1][1], "read", "同步请求输出对方回复")

	t.Setenv("FAKE_PROMPT_ERROR", "timeout")
	out := e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "A1", "--title", "确认：状态", "--file", body, "--reply", "sync")
	has(t, out, "delivery=SENT", "超时仍是已投递")
	has(t, out, "READ_PENDING", "提示补读而非重发")
	t.Setenv("FAKE_PROMPT_ERROR", "server_unavailable")
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "A1", "--title", "确认：y", "--file", body), "delivery=UNKNOWN", "结果不明不记为未发送")

	// 补投提示：经 A1 转交的 UNKNOWN 以末行转交者为补投者，先核对收件人实际是否送达。
	e.mustFail("send", "--team", id, "--from", "A1", "--resend", "op_x/W1-000")
	st := e.mustRun("status", "--team", id)
	has(t, st, "先确认原 send 已结束并重跑 status；仍为 UNKNOWN 时用 herdr agent read "+owner+" 核对 op_x/W1-000 是否已送达", "UNKNOWN 先确认在途结束再核对")
	has(t, st, "在 A1 的 pane 中运行", "转交者优先作为补投者")
	has(t, st, "--resend 'op_x/W1-000'", "补投命令带引号的请求号")
	hasNot(t, st, "在 W1 的 pane 中运行", "末行转交后不指向原作者")
}

func TestSendFromOtherTeamReportsMember(t *testing.T) {
	e, id, body := sendSetup(t, false)
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p99")
	e.mustRun("up")
	st := newStore()
	other, err := st.load(st.findByAnchor("w0:p99"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_PANE_ID", string(other.role("W1").Pane))
	prompts := e.count("agent", "prompt")
	out := e.mustFail("send", "--team", id, "--from", "O1", "--to", "W1", "--task", "op_wrong", "--title", "x", "--file", body)
	has(t, out, other.TeamID+"/W1", "指出实际登记的编组与成员")
	hasNot(t, out, "delivery=", "不能冒用成员或自动转投")
	eq(t, e.count("agent", "prompt"), prompts, "未投递")
}

func TestSendGuards(t *testing.T) {
	e, id, body := sendSetup(t, false)
	base := []string{"send", "--team", id, "--task", "op_x", "--title", "派单：x", "--file", body}
	with := func(extra ...string) []string { return append(append([]string{}, base...), extra...) }
	prompts := e.count("agent", "prompt")

	has(t, e.mustFail(with("--to", "W1")...), "无法确定发件人", "拿不到 pane 时必须 --from")
	has(t, e.mustFail(with("--from", "O1", "--to", "O1")...), "不能发给自己", "不发给自己")
	has(t, e.mustFail(with("--from", "O1", "--to", "A1")...), "没有在册成员 A1", "未知收件人")
	has(t, e.mustFail(with("--from", "O1", "--to", "W1", "--set", "status=DONE")...), "--set 须为", "专用字段不经 --set")
	has(t, e.mustFail(with("--from", "O1", "--to", "W1", "--status", "OK")...), "--status 只能是", "状态取值受限")
	has(t, e.mustFail(with("--from", "W1", "--to", "O1", "--status", "DONE", "--reply", "async")...), "不能同用", "回报不能同时要求答复")
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--task", "../x", "--to", "W1", "--title", "t", "--file", body), "task_id 只能用", "task_id 不能逃出任务目录")
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "t", "--file", filepath.Join(e.root, "none.md")), "正文文件不是普通可读文件", "正文须存在")
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op_x/O1-009"), "任务目录不存在", "未知任务不重投")
	eq(t, e.count("agent", "prompt"), prompts, "以上拒绝均未投递")
	if _, err := os.Stat(filepath.Join(realPath(e.proj), ".nakama", id, "op_x")); err == nil {
		t.Fatal("参数校验失败不应创建任务目录")
	}

	// 发件人取自当前 pane；与 --from 不一致即拒绝。
	t.Setenv("HERDR_PANE_ID", e.str("roles", "W1", "pane"))
	has(t, e.mustFail(with("--from", "O1", "--to", "W1")...), "与当前 pane 的成员 W1 不一致", "不能冒用其他成员")
	has(t, e.mustRun(with("--to", "O1")...), "req=op_x/W1-000 delivery=SENT to=O1", "按 pane 识别发件人")
	t.Setenv("HERDR_PANE_ID", "")

	// 收件人身份漂移：不投递，消息保留。
	e.rowSet(id+"_execute", e.str("roles", "W1", "pane"), "term_other", "pi", "")
	out := e.mustFail(with("--from", "O1", "--to", "W1")...)
	has(t, out, "delivery=NOT_SENT", "身份漂移不投递")
	has(t, out, "收件人身份核验失败", "标识对端核验失败")
	has(t, out, "实例身份漂移", "给出原因")
	hasNot(t, out, "--preflight", "terminal 改变时不提示按纯会话漂移恢复")
}

func TestProtocolIsScopedByRole(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	owner, worker, advisor := e.lastPrompt(id+"_design"), e.lastPrompt(id+"_execute"), e.lastPrompt(id+"_advisor")
	for name, p := range map[string]string{"owner": owner, "worker": worker, "advisor": advisor} {
		hasNot(t, p, "<!-- role:", name+" 不带角色标记")
		hasNot(t, p, "<!-- /role -->", name+" 不带角色标记")
		has(t, p, "### 通信", name+" 收到通用小节")
		has(t, p, " send --team "+id+" --task <task_id>", name+" 收到发送命令")
		has(t, p, " status --team "+id, name+" 收到状态命令")
	}
	// 初始化只含核心与索引：owner 的按需章节正文不内联，经 --section 读取。
	has(t, owner, "- patrol：", "owner 初始化索引列 patrol")
	hasNot(t, owner, "### 执行巡检（Owner）", "owner 初始化不内联 patrol 正文")
	has(t, e.mustRun("rules", "--team", id, "--from", "O1", "--section", "patrol"), "### 执行巡检（Owner）", "owner 经 --section 读取 patrol")
	hasNot(t, worker, "### 执行巡检（Owner）", "worker 不收 owner 小节")
	has(t, worker, "### Worker 投递", "worker 小节")
	has(t, worker, "### reply 状态机", "worker 也发起请求")
	hasNot(t, advisor, "### Worker 投递", "advisor 不收 worker 小节")
	hasNot(t, advisor, "### reply 状态机", "advisor 不发起请求")
	has(t, advisor, "## 审查输出", "advisor 小节")
	hasNot(t, owner, "## 审查输出", "owner 不收 advisor 小节")
	hasNot(t, worker, "## 审查输出", "worker 不收 advisor 小节")
	hasNot(t, advisor, "### 独立 Advisor 代收", "代收小节已删除")
	// 上下文策略：Worker 专属整理句不进 Advisor；Owner/Advisor 自行压缩句不进 Worker。
	hasNot(t, advisor, "原生自动压缩由引擎执行，Worker 不为它停工", "advisor 不收 Worker 整理句")
	hasNot(t, worker, "使用 long-task Skill 的自动压缩分支整理本角色上下文", "worker 不收 Owner/Advisor 自动压缩句")
	has(t, advisor, "使用 long-task Skill 的自动压缩分支整理本角色上下文", "advisor 收自动压缩句")
	has(t, owner, "使用 long-task Skill 的自动压缩分支整理本角色上下文", "owner 收自动压缩句")
	for name, p := range map[string]string{"owner": owner, "worker": worker, "advisor": advisor} {
		has(t, p, "--wait-idle 30m", name+" 收后台补投规则")
		has(t, p, "阈值按角色由用户配置决定（default_profile.compact_pct）", name+" 收阈值来源")
		hasNot(t, p, "Owner 与 Advisor 为 50%", name+" 协议不写死比例")
	}
	// h5：快照定义三角色可见；调度（S_A/S_AB）只给 Owner，写保护与预热只读例外给 Worker，快照审查来源给 Advisor。
	for name, p := range map[string]string{"owner": owner, "worker": worker, "advisor": advisor} {
		hasNot(t, p, "审查快照（所有角色共用定义）", name+" 协议不再定义快照")
		hasNot(t, p, "git archive", name+" 无只读副本要求")
	}
	has(t, owner, "并行放行", "owner 收并行放行规则")
	has(t, owner, "写全快照内容与含义", "owner 收快照内容要求")
	has(t, owner, "git diff --binary --full-index <base> -- <在审路径>", "owner 收哈希契约命令")
	has(t, worker, "交接包要求快照时", "worker 收快照仅按交接要求生成")
	has(t, worker, "同一条命令与路径集合", "worker 收同一命令契约")
	has(t, advisor, "默认审查 Owner 指定基线到当前的 live diff", "advisor 收默认审查来源")
	hasNot(t, worker, "并行放行", "worker 不收 Owner 并行规则")
	hasNot(t, advisor, "并行放行", "advisor 不收 Owner 并行规则")
	hasNot(t, worker, "S_AB", "worker 不收 Owner 调度")
	hasNot(t, advisor, "S_AB", "advisor 不收 Owner 调度")
	has(t, worker, "审查针对的改动路径在审查期间禁止写", "worker 收写保护")
	has(t, worker, "只读预热", "worker 收只读预热例外")
	has(t, owner, "只读预热请求", "owner 收预热派发")
	has(t, worker, "不自行定位或改方向", "worker 收定位归 Owner")
	has(t, owner, "不把查清原因交给 Worker", "owner 收先定位再交接")
	has(t, advisor, "默认审查 Owner 指定基线到当前的 live diff", "advisor 收快照审查来源")
	has(t, advisor, "同一条命令（同一 base、同参数、同路径集合）", "advisor 收前后同命令比对")
	has(t, advisor, "git ls-files --others --exclude-standard", "advisor 收 untracked 清单比对")
	// h6：预热回报不要求 handoff、快照仅按交接包要求生成；全局通过点要求全部累计差异。
	for name, p := range map[string]string{"owner": owner, "worker": worker} {
		has(t, p, "只读预热的回报按原 req 回 DONE/BLOCKED", name+" 收预热回报规则")
	}
	hasNot(t, advisor, "只读预热的回报按原 req 回 DONE/BLOCKED", "advisor 不收 Worker 回报条")
	hasNot(t, worker, "若 Owner 在交接包要求阶段或最终快照审查", "worker 旧快照句已删除")
	has(t, owner, "只有截至某点的全部累计差异都已审过，才推进全局通过点", "owner 全局通过点条件")
	// 规则重读失败停点在恢复信息（所有角色可见），不只在 Owner/Worker 的职责保全里。
	for name, p := range map[string]string{"owner": owner, "worker": worker, "advisor": advisor} {
		has(t, p, "规则重读失败则停在只读补证", name+" 收规则重读失败停点")
	}
	has(t, worker, "原生自动压缩由引擎执行，Worker 不为它停工", "worker 收整理句")
	for name, p := range map[string]string{"owner": owner, "worker": worker, "advisor": advisor} {
		has(t, p, "一次整理只压缩一次", name+" 收共享整理句")
		hasNot(t, p, "准备点=min(15 万 token", name+" 不再有旧阈值句")
	}
	if len(worker) >= len(owner) || len(advisor) >= len(worker) {
		t.Fatalf("按角色裁剪后应 owner > worker > advisor：%d %d %d", len(owner), len(worker), len(advisor))
	}
}

func TestDownArchivesAndFreesAnchor(t *testing.T) {
	e, id, body := sendSetup(t, false)
	archived := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "archive", id+".json")
	taskDir := filepath.Join(realPath(e.proj), ".nakama", id)
	writes := e.count("agent", "prompt") + e.count("agent", "rename")
	workerPane := e.str("roles", "W1", "pane")

	has(t, e.mustFail("down"), "down 必须指定 --team", "不按 pane 猜测")
	has(t, e.mustFail("down", "--team", id), "需要 --yes", "非交互须显式确认")
	out := e.mustRun("down", "--team", id, "--yes")
	has(t, out, "已解散", "解散")
	has(t, out, "的 pane "+workerPane+" 未关闭", "提示成员 pane 保留")
	if _, err := os.Stat(archived); err != nil {
		t.Fatalf("状态应归档：%v", err)
	}
	if _, err := os.Stat(taskDir); err == nil {
		t.Fatal("空任务目录应随解散删除")
	}
	eq(t, e.count("agent", "prompt")+e.count("agent", "rename"), writes, "解散不向成员发送输入、不改名")
	has(t, e.mustRun("status"), "暂无编组", "status 不再列出")
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "t", "--file", body), "编组不存在", "解散后不能再投递")

	// 锚点释放：同一 pane 可以重新建组；有消息的任务目录保留。
	e.mustRun("up")
	id2 := e.teamID()
	if id2 == id {
		t.Fatal("应是新编组")
	}
	e.mustRun("init", "--team", id2)
	e.mustRun("send", "--team", id2, "--from", "O1", "--task", "op_y", "--to", "W1", "--title", "派单：y", "--file", body)
	has(t, e.mustRun("down", "--team", id2, "--yes"), "任务目录保留："+filepath.Join(realPath(e.proj), ".nakama", id2), "有内容的任务目录不删")
}

func TestDownArchivesUnparseableState(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	os.WriteFile(e.stateFile(), []byte(`{"team_id":"`+id+`","anchor":{"pane_id":"w0:p1"}}`), 0o600)
	has(t, e.mustFail("status", "--team", id), "状态文件校验失败", "损坏的状态")
	has(t, e.mustRun("down", "--team", id, "--yes"), "按原样归档", "损坏的状态也能解散")
	e.mustRun("up")
}

func TestMenuDownAndRebind(t *testing.T) {
	e, id := rebindSetup(t, true, false)
	e.anchorEnv(t)
	withTTY(t, true)

	_, out := e.pick("\n")
	hasNot(t, out, "重绑", "绑定有效时菜单不显示重绑")
	has(t, out, "d  解散编组", "菜单显示解散")

	restart(e, restartOpt{})
	t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
	ok, out := e.pick("b\ny\n\n")
	if !ok {
		t.Fatalf("菜单重绑应成功：\n%s", out)
	}
	has(t, out, "锚点 terminal 已变化", "显示需要确认的观测值")
	has(t, out, "重绑完成", "提交")
	eq(t, e.str("anchor", "terminal_id"), "term_new_anchor", "锚点 terminal 已更新")
	eq(t, e.str("roles", "O1", "identity", "terminal_id"), "term_new_"+e.str("roles", "O1", "pane"), "成员 terminal 已更新")

	ok, out = e.pick("d\nn\n")
	has(t, out, "已取消", "解散需确认")
	eq(t, e.teamID(), id, "取消后编组仍在")
	if ok, out = e.pick("d\ny\n\n"); !ok {
		t.Fatalf("菜单解散应成功：\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "archive", id+".json")); err != nil {
		t.Fatalf("状态应归档：%v", err)
	}
}

func TestAutoInitChainsAfterUpAndAdd(t *testing.T) {
	e := newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "codex/gpt-6.1-luna:medium", "advisor": "none", "auto_init": true }, "projects": {} }`)
	has(t, e.mustRun("up"), "READY", "建组后接着初始化")
	id := e.teamID()
	eq(t, e.str("phase"), "initialized", "已初始化")
	e.mustRun("add", "--team", id, "--engine", "codex/gpt-6.2-sol:high")
	eq(t, e.str("phase"), "initialized", "加人后接着初始化")
	eq(t, e.str("roles", "A1", "inited"), "true", "新成员已初始化")
	has(t, e.lastPrompt(id+"_design"), "[TEAM_UPDATE] team_rev=2", "其余成员收到更新")
}

func TestSendBoundaries(t *testing.T) {
	e, id, body := sendSetup(t, true)
	owner, worker := id+"_design", id+"_execute"
	send := func(args ...string) []string { return append([]string{"send", "--team", id}, args...) }

	// RESULT_REPLAY：只落盘的同步答复之后可以沿用原请求号补投。
	e.mustRun(send("--from", "W1", "--task", "op_x", "--to", "O1", "--title", "答复：身份", "--file", body, "--status", "DONE", "--no-deliver")...)
	has(t, e.mustRun(send("--from", "W1", "--resend", "op_x/W1-000")...), "req=op_x/W1-000 delivery=SENT to=O1", "同步答复可补投")
	has(t, e.lastPrompt(owner), "req=op_x/W1-000 from=W1 to=O1 status=DONE", "补投内容不变")

	// 台账里混入坏行：跳过，不影响后续读写。
	sub := filepath.Join(realPath(e.proj), ".nakama", id, "op_x")
	f, _ := os.OpenFile(filepath.Join(sub, ledgerName), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("not json\n{\"req\":\"\"}\n")
	f.Close()
	has(t, e.mustRun("status", "--team", id), "task op_x: messages=1 open=0", "坏行被忽略")

	// 收件人在投递前被移除：原收件人不再接收，须显式改投。
	t.Setenv("FAKE_WORKING_SUFFIX", "_advisor")
	has(t, e.mustFail(send("--from", "O1", "--task", "op_x", "--to", "A1", "--title", "审查：diff", "--file", body, "--reply", "async")...), "delivery=NOT_SENT", "advisor 忙碌")
	st := e.mustRun("status", "--team", id)
	has(t, st, "NOT_SENT op_x/O1-000 O1→A1", "列为未送达")
	hasNot(t, st, "WAITING", "没送出去的请求不算等待答复")
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	e.mustRun("drop", "--team", id)
	gone := e.mustRun("status", "--team", id)
	has(t, gone, "无法直接补投（O1 → A1）", "发件人或收件人已停用时只说明无法直接补投")
	hasNot(t, gone, "--resend", "已停用方不给可执行的补投命令")
	has(t, e.mustFail(send("--from", "O1", "--resend", "op_x/O1-000")...), "没有在册成员 A1", "不向已停用实例补投")
	has(t, e.mustRun(send("--from", "O1", "--resend", "op_x/O1-000", "--to", "W1")...), "req=op_x/O1-000 delivery=SENT to=W1", "改投在册成员")
	hasNot(t, e.lastPrompt(worker), "relayed_by", "作者自己改投不是代收")

	// 新成员初始化前既不能发也收不到。
	e.mustRun("add", "--team", id, "--role", "worker", "--engine", "cc")
	has(t, e.mustFail(send("--from", "W2", "--task", "op_x", "--to", "O1", "--title", "t", "--file", body)...), "发件人 W2 尚未初始化", "未初始化不能发")
	has(t, e.mustFail(send("--from", "O1", "--task", "op_x", "--to", "W2", "--title", "t", "--file", body)...), "W2 未完成初始化", "未初始化收不到")
	eq(t, len(e.prompts(id+"_execute2")), 0, "未初始化成员没有收到输入")

	// 任务目录被换成符号链接：拒绝写入。
	dir := filepath.Join(realPath(e.proj), ".nakama", id)
	os.Rename(dir, dir+".real")
	os.Symlink(dir+".real", dir)
	has(t, e.mustFail(send("--from", "O1", "--task", "op_x", "--to", "W1", "--title", "t", "--file", body)...), "没有可用的任务目录", "不跟随符号链接")
}

func TestStatusViewFollowsLedger(t *testing.T) {
	e, id, body := sendSetup(t, false)
	send := func(from, to, title string, extra ...string) {
		t.Helper()
		e.mustRun(append([]string{"send", "--team", id, "--from", from, "--task", "op", "--to", to, "--title", title, "--file", body}, extra...)...)
	}
	open := func() string {
		out := e.mustRun("status", "--team", id)
		return out[strings.Index(out, "  task op:"):]
	}

	send("O1", "W1", "派单：a", "--reply", "async") // O1-000
	send("W1", "O1", "停点：a", "--status", "CONTEXT_READY", "--responds-to", "op/O1-000")
	has(t, open(), "PAUSED   op/O1-000", "停点 → PAUSED")
	send("O1", "W1", "恢复：a", "--set", "resumes=op/W1-000")
	has(t, open(), "WAITING  op/O1-000", "恢复 → WAITING")
	send("W1", "O1", "阻塞：a", "--status", "BLOCKED", "--responds-to", "op/O1-000")
	has(t, open(), "BLOCKED  op/O1-000", "阻塞 → BLOCKED")

	send("O1", "W1", "派单：a 新版", "--reply", "async", "--set", "replaces=op/O1-000") // O1-002
	out := open()
	hasNot(t, out, "op/O1-000", "被替代的请求不再列出")
	has(t, out, "WAITING  op/O1-002", "新请求等待中")

	send("O1", "W1", "取消：a", "--reply", "sync", "--set", "cancels=op/O1-002") // O1-003
	has(t, open(), "WAITING  op/O1-002", "取消未确认前仍未结")
	send("W1", "O1", "取消确认：a", "--status", "DONE", "--responds-to", "op/O1-003", "--no-deliver")
	has(t, open(), "open=0", "取消确认后两条都结清")

	send("O1", "W1", "派单：b", "--reply", "async") // O1-004
	send("W1", "O1", "完成：b", "--status", "DONE", "--responds-to", "op/O1-004")
	send("W1", "O1", "晚到：b", "--status", "BLOCKED", "--responds-to", "op/O1-004")
	has(t, open(), "open=0", "晚到的阻塞不重开已答复的请求")
}

// 真机上见过 Codex 在一轮进行中被短暂报成空闲：单次空闲观测不足以投递。
func TestSendRequiresStableIdle(t *testing.T) {
	e, id, body := sendSetup(t, false)
	worker := id + "_execute"
	before := len(e.prompts(worker))
	t.Setenv("NAKAMA_FAKE_STATUS_SEQ", "idle,working")
	out := e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body)
	has(t, out, "delivery=NOT_SENT", "空闲一闪而过不投递")
	eq(t, len(e.prompts(worker)), before, "未发送输入")
	eq(t, e.count("agent", "wait"), 1, "转入有界等待")
}

func TestDownReportsArchiveFailure(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	// archive 位置被普通文件占住：建目录失败。
	os.WriteFile(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "archive"), nil, 0o600)
	has(t, e.mustFail("down", "--team", id, "--yes"), "归档失败", "不得报告成功")
	eq(t, e.teamID(), id, "编组仍在")
}

func TestSendVerifiesSenderAndRoster(t *testing.T) {
	e, id, body := sendSetup(t, false)
	args := []string{"send", "--team", id, "--task", "op", "--to", "W1", "--title", "t", "--file", body}
	n := e.count("agent", "prompt")

	t.Setenv("HERDR_PANE_ID", "w0:p99") // 有 pane 但不是成员：--from 不能借名
	has(t, e.mustFail(append(args, "--from", "O1")...), "不是编组", "拒绝")
	t.Setenv("HERDR_PANE_ID", "")

	// 发件人的 pane 换了实例。
	e.rowSet(id+"_design", e.str("roles", "O1", "pane"), "term_other", "codex", "")
	out := e.mustFail(append(args, "--from", "O1")...)
	has(t, out, "发件人身份核验失败", "标识本端核验失败")
	has(t, out, "实例身份漂移", "发件人身份漂移时拒绝")
	eq(t, e.count("agent", "prompt"), n, "均未投递")
	if _, err := os.Stat(filepath.Join(realPath(e.proj), ".nakama", id, "op")); err == nil {
		t.Fatal("未通过发件人核验不应写入任务目录")
	}
}

func TestUndeliveredControlMessagesDoNotSettle(t *testing.T) {
	e, id, body := sendSetup(t, false)
	send := func(ok bool, from, to, title string, extra ...string) {
		t.Helper()
		a := append([]string{"send", "--team", id, "--from", from, "--task", "op", "--to", to, "--title", title, "--file", body}, extra...)
		if ok {
			e.mustRun(a...)
		} else {
			e.mustFail(a...)
		}
	}
	view := func() string {
		out := e.mustRun("status", "--team", id)
		return out[strings.Index(out, "  task op:"):]
	}
	send(true, "O1", "W1", "派单：a", "--reply", "async")
	send(true, "W1", "O1", "停点：a", "--status", "CONTEXT_READY", "--responds-to", "op/O1-000")

	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	send(false, "O1", "W1", "恢复：a", "--set", "resumes=op/W1-000")
	has(t, view(), "PAUSED   op/O1-000", "未送达的恢复不生效")
	send(false, "O1", "W1", "新版：a", "--reply", "async", "--set", "replaces=op/O1-000")
	has(t, view(), "PAUSED   op/O1-000", "未送达的替代不结清原请求")
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	send(false, "W1", "O1", "完成：a", "--status", "DONE", "--responds-to", "op/O1-000")
	has(t, view(), "PAUSED   op/O1-000", "未送达的回报不结清原请求")
	t.Setenv("FAKE_WORKING_SUFFIX", "")

	// 同步请求首次未送达，作者重投时仍等待答复。
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	send(false, "O1", "W1", "确认：b", "--reply", "sync")
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	e.mustRun("send", "--team", id, "--from", "O1", "--resend", "op/O1-003")
	argv := e.argvs()[len(e.argvs())-2]
	eq(t, strings.Join(argv[len(argv)-3:], " "), "--wait --timeout 120000", "重投保留同步等待")
}

// rules：只读重读本角色规则；与初始化 prompt 相比去掉 init 段与 mid-task 段，保留裁剪后的协议与映射。
func TestRulesRereadsRoleRulesWithoutInitOrMidTask(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	statePath := e.stateFile()
	before, _ := os.ReadFile(statePath)
	n := e.count("agent", "prompt")

	t.Setenv("HERDR_PANE_ID", e.str("roles", "W1", "pane"))
	out := e.mustRun("rules", "--team", id)
	has(t, out, "你的角色：Worker", "输出本角色模板")
	has(t, out, "### reply 状态机", "保留协议正文")
	has(t, out, "消息实例：Owner=O1", "保留映射")
	has(t, out, "规则命令", "映射含规则命令行")
	hasNot(t, out, "现在：只初始化", "去掉 init 段")
	hasNot(t, out, "任务已在进行中加入", "去掉 mid-task 段")
	hasNot(t, out, "<!--", "标记行不输出")
	hasNot(t, out, "### 独立 Advisor 代收", "协议不含已删除的代收段")
	eq(t, e.count("agent", "prompt"), n, "不投递 prompt")
	after, _ := os.ReadFile(statePath)
	eq(t, string(after), string(before), "不写状态")

	t.Setenv("HERDR_PANE_ID", "")
	has(t, e.mustFail("rules", "--team", id), "无法确定发件人", "无 pane 且无 --from 时拒绝")
	t.Setenv("HERDR_PANE_ID", "w0:p99")
	has(t, e.mustFail("rules", "--team", id, "--from", "W1"), "不是编组", "pane 不是在册成员时拒绝")
	t.Setenv("HERDR_PANE_ID", "")
	e.rowSet(id+"_execute", e.str("roles", "W1", "pane"), "term_other", "codex", "")
	has(t, e.mustFail("rules", "--team", id, "--from", "W1"), "实例身份漂移", "身份不一致时拒绝")
}

// 协议或上下文漂移：整体失败，stdout 不输出半份规则，不写状态。
func TestRulesRejectsDriftWithoutPartialOutput(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	e.stateSet(func(m map[string]any) { m["protocol_version"] = "sha256:stale" })
	before, _ := os.ReadFile(e.stateFile())
	out := e.mustFail("rules", "--team", id, "--from", "W1")
	has(t, out, "编组的规则与已安装插件或上下文文件不一致或不可读", "协议漂移被拒绝")
	hasNot(t, out, "你的角色：Worker", "不输出半份规则")
	after, _ := os.ReadFile(e.stateFile())
	eq(t, string(after), string(before), "不写状态")
}

// 旧组（无任务目录）的映射也带规则命令行。
func TestMappingExtrasRulesLineForLegacyTeams(t *testing.T) {
	a := &app{st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	has(t, a.mappingExtras(&Team{TeamID: "t1"}), " rules --team t1", "无任务目录时也输出规则命令")
}

// 大正文按 16KB 边界提示；任务目录只在本次新建且数量 ≥5 时提示一次；提示均不阻断投递。
func TestSendHintsForLargeBodyAndManyTasks(t *testing.T) {
	e, id, body := sendSetup(t, false)
	root := filepath.Join(realPath(e.proj), ".nakama", id)
	send := func(task, title, file string) string {
		return e.mustRun("send", "--team", id, "--from", "O1", "--task", task, "--to", "W1", "--title", title, "--file", file)
	}
	// 首次新建 op_x：数量 1，不提示。
	hasNot(t, send("op_x", "派单：首次", body), "本编组已有", "新建但数量不足不提示")
	for _, c := range []struct {
		n    int
		warn bool
	}{{16384, false}, {16385, true}} {
		f := filepath.Join(e.root, fmt.Sprintf("body%d.md", c.n))
		os.WriteFile(f, []byte(strings.Repeat("a", c.n)), 0o644)
		out := send("op_x", "派单：正文边界", f)
		if c.warn {
			has(t, out, "超过 16KB", "16385 字节提示")
		} else {
			hasNot(t, out, "超过 16KB", "16384 字节不提示")
		}
		has(t, out, "delivery=SENT", "提示不阻断投递")
	}
	b, _ := os.ReadFile(filepath.Join(root, "op_x", "O1-002.md"))
	eq(t, len(b) > 16385, true, "正文未截断")

	for _, k := range []string{"t1", "t2", "t3", "t4"} {
		os.MkdirAll(filepath.Join(root, k), 0o700)
	}
	// 已存在任务再次 send 不提示（即使已有 ≥5 个任务目录）。
	hasNot(t, send("op_x", "派单：已存在", body), "本编组已有", "已存在任务不提示")
	hasNot(t, send("t1", "派单：已存在目录", body), "本编组已有", "已存在目录不提示")
	// 本次新建且数量达到 5：提示一次。
	out := send("op_new", "派单：新建", body)
	has(t, out, "本编组已有 6 个任务目录", "新建后数量 ≥5 时提示")
	has(t, out, "delivery=SENT", "提示不阻断投递")
	hasNot(t, send("op_new", "派单：再次", body), "本编组已有", "同一任务再次 send 不提示")
}

// 投递 prompt 末尾带规则命令行；消息文件与台账不带；resend 的投递同样带。
func TestDeliveryPromptCarriesRulesCommand(t *testing.T) {
	e, id, body := sendSetup(t, false)
	worker := id + "_execute"
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：规则", "--file", body)
	p := e.lastPrompt(worker)
	has(t, p, "规则原文不在上下文时先运行", "投递 prompt 带提示")
	has(t, p, " rules --team "+id, "投递 prompt 带规则命令行")
	sub := filepath.Join(realPath(e.proj), ".nakama", id, "op_x")
	for _, f := range []string{"O1-000.md", ledgerName} {
		b, _ := os.ReadFile(filepath.Join(sub, f))
		hasNot(t, string(b), "rules --team", f+" 不带规则命令")
	}
	e.mustRun("send", "--team", id, "--from", "O1", "--resend", "op_x/O1-000")
	has(t, e.lastPrompt(worker), " rules --team "+id, "resend 的投递 prompt 同样带规则命令行")
}

// none 编组（无独立 Advisor）：owner 不含并行与快照规则。
func TestNoneTeamOmitsSnapshotRules(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	hasNot(t, e.lastPrompt(id+"_design"), "并行放行", "none 编组 owner 无并行规则")
	hasNot(t, e.lastPrompt(id+"_execute"), "交接包要求快照时", "none 编组 worker 无快照生成规则")
}

// agy 改由 pane run 启动（为给 Worker 注入原生自动压缩阈值）；它与 codex 一样首条 prompt 后才上报 session，
// 启动取证不得为等 session 轮询：agent get 次数应少于同样走 pane run、但会轮询 session 的 pi。
func TestAgySessionNotPolledAtStart(t *testing.T) {
	gets := func(worker string) (int, []string) {
		e := newEnv(t)
		e.rawConfig(`{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "` + worker + `", "advisor": "none", "pi_provider": "p" }, "projects": {} }`)
		e.mustRun("up")
		eq(t, e.str("roles", "W1", "launch_identity", "session"), "", "启动观测的 session 为空")
		return e.count("agent", "get"), e.argvOf("pane", "run", e.str("roles", "W1", "pane"))
	}
	agy, run := gets("agy/model-a")
	eq(t, len(run), 4, "agy 走 pane run")
	eq(t, run[3], "AGY_CLI_AUTO_COMPACT_OVERRIDE=40% agy --model 'model-a' --dangerously-skip-permissions", "Worker 带原生自动压缩阈值")
	if pi, _ := gets("pi/model-x:low"); agy >= pi {
		t.Errorf("agy 的 agent get 次数 %d 应少于轮询 session 的 pi %d", agy, pi)
	}
}

// agy 的 session 在初始化提示送达后才出现：init 须把它固定为身份基准。
func TestAgyInitPinsSessionThatArrivesWithFirstPrompt(t *testing.T) {
	t.Setenv("NAKAMA_FAKE_SESSION_ON_PROMPT", "1")
	t.Setenv("NAKAMA_FAKE_RENAME_INPLACE", "1") // agy 走 pane run + rename；真实 Herdr 就地改名
	e := newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "agy/model-a", "advisor": "none" }, "projects": {} }`)
	e.mustRun("up")
	id := e.teamID()
	eq(t, e.str("roles", "W1", "launch_identity", "session"), "", "测试前提：启动观测时 session 为空")
	has(t, e.mustRun("init", "--team", id), "READY", "初始化完成")
	eq(t, e.str("roles", "W1", "identity", "session"), "sess-"+e.str("roles", "W1", "name"), "init 固定首次出现的 session")
}

// codex 的 session 在初始化提示送达后才出现：init 须把它固定为身份基准，之后换了会话的同一 pane 不能再发消息或读规则。
func TestInitPinsSessionThatArrivesWithFirstPrompt(t *testing.T) {
	t.Setenv("NAKAMA_FAKE_SESSION_ON_PROMPT", "1")
	e := newEnv(t)
	e.config("codex")
	e.mustRun("up")
	id := e.teamID()
	eq(t, e.str("roles", "W1", "identity", "session"), "", "测试前提：冻结时 session 为空")
	e.mustRun("init", "--team", id)
	name := e.str("roles", "W1", "name")
	eq(t, e.str("roles", "W1", "identity", "session"), "sess-"+name, "init 固定首次出现的 session")

	body := filepath.Join(e.root, "draft.md")
	os.WriteFile(body, []byte("正文\n"), 0o644)
	send := []string{"send", "--team", id, "--from", "W1", "--task", "op_x", "--to", "O1", "--title", "t", "--file", body}
	e.mustRun(send...)
	e.rowSet(name, e.str("roles", "W1", "pane"), e.str("roles", "W1", "identity", "terminal_id"), "codex", "sess-other")
	e.mustFail(send...)
	e.mustFail("rules", "--team", id, "--from", "W1")
}

// 收件人在册但未初始化：status 不给可执行的补投命令，只提示先完成初始化。
func TestStatusHintForUninitializedRecipient(t *testing.T) {
	e, id, body := sendSetup(t, true)
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_y", "--to", "W1", "--title", "派单：y", "--file", body), "delivery=NOT_SENT", "W1 忙碌时未送达")
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	e.stateSet(func(m map[string]any) { dig(m, "roles", "W1").(map[string]any)["inited"] = false })
	st := e.mustRun("status", "--team", id)
	has(t, st, "收件人 W1 未完成初始化：先完成 init", "提示先完成初始化")
	hasNot(t, st, "--resend", "未初始化收件人不给补投命令")

	// 已初始化但 stale：交 Owner 核对身份，同样不给补投命令。
	e.stateSet(func(m map[string]any) {
		r := dig(m, "roles", "W1").(map[string]any)
		r["inited"], r["stale"] = true, true
	})
	st = e.mustRun("status", "--team", id)
	has(t, st, "收件人 W1 身份待核对：由 Owner 核对身份", "stale 收件人交 Owner 核对")
	hasNot(t, st, "--resend", "stale 收件人不给补投命令")
}

// 台账投递行带 wait_ms（不含 prompt 本身）；旧行没有该字段仍可读取；重投不沿用台账里的旧值。
func TestSendLedgerRecordsWaitMs(t *testing.T) {
	e, id, body := sendSetup(t, false)
	sub := filepath.Join(realPath(e.proj), ".nakama", id, "op_x")
	lines := func() []string {
		b, _ := os.ReadFile(filepath.Join(sub, ledgerName))
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	waitOf := func(line string) (float64, bool) {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("台账行不是合法 JSON：%v", err)
		}
		v, ok := m["wait_ms"].(float64)
		return v, ok
	}

	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：成功", "--file", body, "--reply", "async")
	// 首行是分配请求号时写入的占位行，不是投递行：不得带 wait_ms。
	if _, ok := waitOf(lines()[0]); ok {
		t.Fatalf("分配占位行不应带 wait_ms：%s", lines()[0])
	}
	for _, l := range lines()[1:] {
		if _, ok := waitOf(l); !ok {
			t.Fatalf("投递行缺少 wait_ms：%s", l)
		}
	}

	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：忙", "--file", body, "--reply", "async")
	ls := lines()
	busy := ls[len(ls)-1]
	has(t, busy, `"req":"op_x/O1-001"`, "忙碌行")
	has(t, busy, `"delivery":"NOT_SENT"`, "忙碌行为 NOT_SENT")
	if _, ok := waitOf(busy); !ok {
		t.Fatalf("NOT_SENT 行缺少 wait_ms：%s", busy)
	}

	// 台账里手工写入一行带超大 wait_ms 的旧记录，重投后的新行不得沿用该值。
	old := fmt.Sprintf(`{"at":"2020-01-01T00:00:00Z","req":"op_x/O1-001","from":"O1","to":"W1","title":"派单：忙","file":%q,"delivery":"NOT_SENT","wait_ms":999999999}`, filepath.Join(sub, "O1-001.md"))
	f, _ := os.OpenFile(filepath.Join(sub, ledgerName), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(old + "\n")
	f.Close()

	t.Setenv("FAKE_WORKING_SUFFIX", "")
	e.mustRun("send", "--team", id, "--from", "O1", "--resend", "op_x/O1-001")
	ls = lines()
	w, ok := waitOf(ls[len(ls)-1])
	if !ok || w >= 999999999 {
		t.Fatalf("重投沿用了台账旧值：wait_ms=%v ok=%v", w, ok)
	}

	// 旧台账行（无 wait_ms）读取与 status 正常。
	legacy := `{"at":"2020-01-01T00:00:00Z","req":"op_x/O9-000","from":"O9","to":"W1","title":"旧","file":"x","delivery":"SENT"}`
	f, _ = os.OpenFile(filepath.Join(sub, ledgerName), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(legacy + "\n")
	f.Close()
	got := readLedger(sub)
	if got[len(got)-1].WaitMs != nil {
		t.Fatalf("旧行不应有 wait_ms")
	}
	has(t, e.mustRun("status", "--team", id), "task op_x:", "旧台账下 status 正常")
}

// 投递大小：正文与消息头超限时在分配请求号前拒绝（不留文件、不记台账）；prompt 只带消息头与路径；同步回读截尾。
func TestSendSizeLimits(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	worker := id + "_execute"
	root := filepath.Join(realPath(e.proj), ".nakama", id)
	write := func(name, s string) string {
		f := filepath.Join(e.root, name)
		os.WriteFile(f, []byte(s), 0o644)
		return f
	}
	args := func(task, file string, extra ...string) []string {
		return append([]string{"send", "--team", id, "--from", "O1", "--task", task, "--to", "W1", "--title", "派单：大小", "--file", file}, extra...)
	}

	sentinel := "SENTINEL-BODY-LINE"
	at := write("at.md", sentinel+"\n"+strings.Repeat("a", maxBody-len(sentinel)-1))
	has(t, e.mustRun(args("op_ok", at)...), "delivery=SENT", "正好 64KB 仍可发送")
	for _, p := range e.prompts(worker) {
		hasNot(t, p, sentinel, "prompt 不内联正文")
	}

	before := len(e.prompts(worker))
	has(t, e.mustFail(args("op_big", write("big.md", strings.Repeat("a", maxBody+1)))...), "超过 64KB 上限", "超过 64KB 拒绝")
	_, err := os.Stat(filepath.Join(root, "op_big"))
	eq(t, os.IsNotExist(err), true, "拒绝时不建任务目录")

	small := write("small.md", "短正文\n")
	has(t, e.mustFail(args("op_hdr", small, "--set", "note="+strings.Repeat("x", maxHeader))...), "超过 2KB 上限", "小正文、大消息头拒绝")
	_, err = os.Stat(filepath.Join(root, "op_hdr"))
	eq(t, os.IsNotExist(err), true, "消息头超限时也不建任务目录")
	eq(t, len(e.prompts(worker)), before, "超限时不投递")

	t.Setenv("FAKE_AGENT_READ_TEXT", "OLDEST-PART"+strings.Repeat("r", maxReadback)+"NEWEST-PART")
	out := e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_ok", "--to", "A1", "--title", "确认：回读", "--file", small, "--reply", "sync")
	has(t, out, "回读超过 16KB", "回读截断时标注")
	has(t, out, "NEWEST-PART", "保留最新部分")
	hasNot(t, out, "OLDEST-PART", "丢弃最早部分")
}

// 消息头上限按实际请求号与最终收件人计算：序号进位（O1-999 → O1-1000）与转交追加 relayed_by 都可能越线。
func TestSendHeaderLimitUsesActualHeader(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	sub := filepath.Join(realPath(e.proj), ".nakama", id, "op_h")
	body := filepath.Join(e.root, "h.md")
	os.WriteFile(body, []byte("短正文\n"), 0o644)
	title := "派单：头"
	// 让占位头（O1-000）恰好 2048 字节。
	pad := func(req, from, to string) string {
		m := message{Req: req, From: from, To: to, Title: title, Fields: map[string]string{"note": ""}}
		return strings.Repeat("x", maxHeader-len(m.header()))
	}
	note := pad("op_h/O1-000", "O1", "W1")
	os.MkdirAll(sub, 0o700)
	os.WriteFile(filepath.Join(sub, "O1-999.md"), []byte("占位\n"), 0o600)
	ledger := func() string { b, _ := os.ReadFile(filepath.Join(sub, ledgerName)); return string(b) }
	before := ledger()
	out := e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_h", "--to", "W1", "--title", title, "--file", body, "--set", "note="+note)
	has(t, out, "消息头 2050 字节超过 2KB 上限", "进位后的实际消息头超限")
	_, err := os.Stat(filepath.Join(sub, "O1-1000.md"))
	eq(t, os.IsNotExist(err), true, "超限时不写消息文件")
	eq(t, ledger(), before, "超限时不记台账")

	// 转交：原消息恰好在上限内，A1 转交时追加 relayed_by=A1 后越线，不投递。
	os.Remove(filepath.Join(sub, "O1-999.md"))
	note = pad("op_h/O1-000", "O1", "W1")
	has(t, e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_h", "--to", "W1", "--title", title, "--file", body, "--set", "note="+note), "delivery=SENT", "上限内首次发送成功")
	n := len(e.prompts(id + "_execute"))
	has(t, e.mustFail("send", "--team", id, "--from", "A1", "--resend", "op_h/O1-000", "--to", "W1"), "超过 2KB 上限", "转交后的消息头超限")
	eq(t, len(e.prompts(id+"_execute")), n, "转交超限时不投递")
}

// 回读截尾不切坏多字节字符；超大正文只读到上限加一字节即拒绝，并报告文件实际大小。
func TestSendReadbackUTF8AndLargeBody(t *testing.T) {
	e, id, body := sendSetup(t, true)
	t.Setenv("FAKE_AGENT_READ_TEXT", strings.Repeat("中", 5462)) // 16386 字节，单行
	out := e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_u", "--to", "A1", "--title", "确认：中文回读", "--file", body, "--reply", "sync")
	has(t, out, "回读超过 16KB", "截断时标注")
	eq(t, utf8.ValidString(out), true, "截尾后仍是合法 UTF-8")
	has(t, out, strings.Repeat("中", 5000), "保留尾部完整字符")
	t.Setenv("FAKE_AGENT_READ_TEXT", "")

	big := filepath.Join(e.root, "big.md")
	os.WriteFile(big, append([]byte("x"), make([]byte, 1<<20)...), 0o644)
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_u", "--to", "W1", "--title", "派单：大文件", "--file", big), "正文 1048577 字节超过 64KB 上限", "报告实际大小")
}

func TestCodexNativeActivityVetoesIdle(t *testing.T) {
	for _, sample := range []string{"Working", "Compacting", "Checking runner source", "no-spinner", "tool", "no-session"} {
		t.Run(sample, func(t *testing.T) {
			e := newEnv(t)
			e.config("codex")
			t.Setenv("CODEX_HOME", e.root)
			if sample != "no-session" {
				t.Setenv("NAKAMA_FAKE_SESSION_ON_PROMPT", "1")
			}
			e.mustRun("up")
			id := e.teamID()
			e.mustRun("init", "--team", id)
			target := e.ident("W1")
			eq(t, target.Session == "", sample == "no-session", "fixture session binding")
			rollout := filepath.Join(e.root, "sessions/2026/12/02", "rollout-test-"+target.Session+".jsonl")
			event := func(at time.Time) []byte {
				return []byte(fmt.Sprintf("{\"timestamp\":%q,\"type\":\"response_item\",\"payload\":{\"type\":\"custom_tool_call_output\"}}\n", at.UTC().Format(time.RFC3339Nano)))
			}
			if sample == "tool" {
				writeFile(t, rollout, event(time.Now().Add(-25*time.Second)))
			} else if sample == "no-spinner" {
				t.Setenv("FAKE_PANE_TEXT", "• Previous response\n  quoted text\n\n`go test` flaky (5s • esc to interrupt)\n\n› ")
			} else if sample == "no-session" {
				t.Setenv("FAKE_PANE_TEXT", "  Thinking (2m 22s • esc to interrupt) · 1 background terminal running · /ps to view\r\n"+strings.Repeat("draft line\r\n", 15))
			} else {
				t.Setenv("FAKE_PANE_TEXT", "• "+sample+" (17h 22m • esc to interrupt)\n\n› ")
			}
			t.Setenv("FAKE_STATUS", "done")
			targetName := e.str("roles", "W1", "name")
			n := len(e.prompts(targetName))
			args := []string{"send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "执行", "--file", e.ctx}
			before := len(e.argvs())
			ok, out := e.run(args...)
			if ok || !strings.Contains(out, "NOT_SENT") || n != len(e.prompts(targetName)) {
				t.Fatalf("false idle: success=%v prompts=%d delivery=%s", ok, len(e.prompts(targetName))-n, out)
			}
			req := "op/O1-000"
			if sample == "no-session" {
				// 真 Herdr 的 --raw 保留 ANSI；限制行数会裁掉多行输入上方的状态行。
				want := []string{"pane", "read", target.PaneID, "--source", "visible", "--format", "text"}
				eq(t, slices.ContainsFunc(e.argvs()[before:], func(argv []string) bool {
					return slices.Equal(argv, want)
				}), true, "读取完整可见纯文本")
				has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", req), "codex_active", "人工补投重验画面")
				eq(t, len(e.prompts(targetName)), n, "人工补投零输入")
			}
			retry := []string{"send", "--team", id, "--from", "O1", "--resend", req, "--wait-idle", "1s"}
			has(t, e.mustFail(retry...), "timeout", "后台不投递")
			eq(t, lastRow(filepath.Join(e.str("task_dir"), "op"), req).Delivery, "NOT_SENT", "台账保留未投递")
			eq(t, len(e.prompts(targetName)), n, "后台零输入")
			t.Setenv("FAKE_PANE_TEXT", "previous output mentions Working and Compacting\n│ Thinking (2s • esc to interrupt)\n› Checking runner source (2s • esc to interrupt)")
			if sample == "tool" {
				writeFile(t, rollout, event(time.Now().Add(-time.Hour)))
			}
			has(t, e.mustRun(retry...), "delivery=SENT", "稳定空闲")
			e.mustRun(retry...)
			eq(t, len(e.prompts(targetName)), n+1, "一次投递")
		})
	}
}

func TestStatusResumedReportUsesConsumedControl(t *testing.T) {
	e := newEnv(t)
	e.config("codex")
	t.Setenv("CODEX_HOME", e.root)
	t.Setenv("NAKAMA_FAKE_SESSION_ON_PROMPT", "1")
	e.mustRun("up", "--advisor", "cc")
	id, body := e.teamID(), e.ctx
	e.mustRun("init", "--team", id)
	send := func(from, to string, flags ...string) {
		t.Helper()
		e.mustRun(append([]string{"send", "--team", id, "--from", from, "--to", to, "--task", "op", "--file", body, "--title", "test"}, flags...)...)
	}
	view := func() string { return e.mustRun("status", "--team", id) }
	req, stop, resume := "op/O1-000", "op/W1-000", "op/O1-001"
	send("O1", "W1", "--reply", "async")
	has(t, e.mustFail("send", "--team", id, "--from", "W1", "--to", "O1", "--task", id,
		"--file", body, "--title", "test", "--responds-to", req, "--status", "BLOCKED"), "--task op", "回报不能落到其他任务")
	send("W1", "O1", "--responds-to", req, "--status", "BLOCKED")
	send("O1", "W1", "--reply", "async", "--set", "execution_request="+req, "--set", "resumes="+stop)
	has(t, e.lastPrompt(e.str("roles", "W1", "name")), "--section worker-recovery", "恢复控制给出本组冻结的短规则入口")
	// 静默 Worker 的压缩次数供 Owner 巡检，不替 Worker 结算业务请求。
	transcript := filepath.Join(e.root, "sessions/2026/12/02", "rollout-test-"+e.ident("W1").Session+".jsonl")
	writeFile(t, transcript, lines(`{"type":"compacted"}`, `{"type":"compacted"}`))
	stalled := view()
	has(t, stalled, "native_compactions_seen=2", "Owner 可见重复压缩")
	has(t, stalled, "WAITING  "+req, "静默的 Worker 保留待回报")
	report := func(from, status, control, stopped string) {
		send(from, "O1", "--responds-to", req, "--status", status, "--set", "resume_req="+control, "--set", "resumes="+stopped)
	}
	// 显式填错的恢复字段直接拒绝，不写消息；来源不是原收件人的回报只留台账证据，不结清原请求。
	failSend := func(args ...string) string {
		return e.mustFail(append([]string{"send", "--team", id, "--from", "W1", "--to", "O1", "--task", "op", "--file", body, "--title", "test"}, args...)...)
	}
	has(t, failSend("--responds-to", req, "--status", "DONE", "--set", "resume_req=op/O1-999", "--set", "resumes="+stop), "恢复字段不一致", "错误控制被拒绝")
	has(t, failSend("--responds-to", req, "--status", "DONE", "--set", "resume_req="+resume, "--set", "resumes=op/W1-999"), "恢复字段不一致", "错误关联被拒绝")
	send("A1", "O1", "--responds-to", req, "--status", "DONE")
	report("A1", "DONE", resume, stop)
	has(t, view(), "WAITING  "+req, "错误来源不能结清原请求")
	report("W1", "BLOCKED", resume, stop)
	has(t, view(), "BLOCKED  "+req, "正确关联的再次停点")
	report("W1", "DONE", resume, stop)
	has(t, view(), "BLOCKED  "+req, "旧控制不能越过新停点")
	nextStop := "op/W1-001"
	send("O1", "W1", "--reply", "async", "--set", "execution_request="+req, "--set", "resumes="+nextStop)
	report("W1", "DONE", "op/O1-002", nextStop)
	has(t, view(), "open=0", "当前控制及停点均匹配后结清")
}

func TestReportCannotConsumeAnUndeliveredResume(t *testing.T) {
	e := newEnv(t)
	e.config("codex")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	send := func(from, to string, flags ...string) []string {
		return append([]string{"send", "--team", id, "--from", from, "--to", to, "--task", "op", "--file", e.ctx, "--title", "test"}, flags...)
	}
	req, stop, resume := "op/O1-000", "op/W1-000", "op/O1-001"
	e.mustRun(send("O1", "W1", "--reply", "async")...)
	e.mustRun(send("W1", "O1", "--status", "BLOCKED", "--responds-to", req)...)
	sub := filepath.Join(e.str("task_dir"), "op")
	appendRow := func(m message) {
		t.Helper()
		f, err := os.OpenFile(filepath.Join(sub, ledgerName), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := json.NewEncoder(f).Encode(m); err != nil {
			t.Fatal(err)
		}
	}
	control := message{Req: resume, From: "O1", To: "W1", Delivery: "NOT_SENT", Fields: map[string]string{"resumes": stop, "execution_request": req}}
	appendRow(control)
	has(t, e.mustFail(send("W1", "O1", "--status", "DONE", "--responds-to", req, "--set", "resumes="+stop, "--set", "resume_req="+resume)...), "尚未送达", "不给未送达的控制发消费回报")
	appendRow(message{Req: "op/W1-001", From: "W1", To: "O1", Delivery: "SENT", Fields: map[string]string{"responds_to": req, "status": "DONE", "resumes": stop, "resume_req": resume}})
	control.Delivery = "SENT"
	appendRow(control)
	has(t, e.mustRun("status", "--team", id), "WAITING  "+req, "历史回报不能因后来的送达变为有效")
}

func TestStatusRecoveryBoundaries(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	const r, b, c, d = "op/O1-000", "op/W1-000", "op/O1-001", "op/W1-001"
	msg := func(req, from, to string, fields map[string]string) message {
		fields["handoff"] = "h1"
		return message{Req: req, From: from, To: to, Delivery: "SENT", Fields: fields}
	}
	sent := func() []message {
		return []message{
			msg(r, "O1", "W1", map[string]string{"reply": "async"}),
			msg(b, "W1", "O1", map[string]string{"responds_to": r, "status": "BLOCKED"}),
			msg(c, "O1", "W1", map[string]string{"resumes": b, "execution_request": r, "reply": "async"}),
			msg(d, "W1", "O1", map[string]string{"responds_to": r, "status": "DONE", "resumes": b, "resume_req": c}),
		}
	}
	for _, tc := range []struct {
		name, state string
		alter       func([]message) []message
	}{
		{"report version", "WAITING", func(m []message) []message { m[3].Fields["handoff"] = "h2"; return m }},
		{"missing resumed version", "WAITING", func(m []message) []message { delete(m[3].Fields, "handoff"); return m }},
		{"report recipient", "WAITING", func(m []message) []message { m[3].To = "A1"; return m }},
		{"control version", "BLOCKED", func(m []message) []message { m[2].Fields["handoff"] = "h2"; return m }},
		{"wrong legacy ruler", "BLOCKED", func(m []message) []message {
			m[2].From = "A1"
			delete(m[2].Fields, "execution_request")
			delete(m[3].Fields, "resume_req")
			delete(m[3].Fields, "resumes")
			return m
		}},
		{"control recorded only", "BLOCKED", func(m []message) []message { m[2].Delivery = "SYNC"; return m }},
		{"late retry", "WAITING", func(m []message) []message {
			control := m[2]
			m[2].Delivery = "UNKNOWN"
			m[2].Note = "in-flight"
			failed := control
			failed.Delivery = "NOT_SENT"
			return append(m, failed, m[2], control)
		}},
		{"concurrent success", "", func(m []message) []message {
			control := m[2]
			m[2].Delivery = "UNKNOWN"
			m[2].Note = "in-flight"
			return append(m, control)
		}},
		{"report prepared before dispatch", "WAITING", func(m []message) []message {
			pending := m[0]
			pending.Delivery = "NOT_SENT"
			direct := msg(d, "W1", "O1", map[string]string{"responds_to": r, "status": "DONE"})
			early := direct
			early.Delivery = "NOT_SENT"
			return []message{pending, early, m[0], direct}
		}},
		{"control prepared before stop", "BLOCKED", func(m []message) []message {
			early := m[2]
			early.Delivery = "NOT_SENT"
			return []message{m[0], early, m[1], m[2], m[3]}
		}},
		{"sync reply later replayed", "", func(m []message) []message {
			m[0].Fields["reply"] = "sync"
			direct := msg("op/W1-002", "W1", "O1", map[string]string{"responds_to": r, "status": "DONE"})
			replay := direct
			direct.Delivery = "SYNC"
			return []message{m[0], direct, m[1], m[2], replay}
		}},
		{"sync control later delivered", "WAITING", func(m []message) []message {
			delivered := m[2]
			m[2].Delivery = "SYNC"
			return append(m, delivered)
		}},
		{"stale async control", "BLOCKED", func(m []message) []message {
			m[3].Fields["status"] = "BLOCKED"
			stale := m[2]
			stale.Req = "op/O1-002"
			return append(m, stale)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data []byte
			for _, row := range tc.alter(sent()) {
				line, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				data = append(append(data, line...), '\n')
			}
			writeFile(t, filepath.Join(e.str("task_dir"), "op", ledgerName), data)
			got := e.mustRun("status", "--team", id)
			if tc.state == "" {
				has(t, got, "open=0", "已生效的回报结清原请求")
				return
			}
			has(t, got, "open=1", "只有一个业务请求")
			has(t, got, fmt.Sprintf("%-8s %s", tc.state, r), "保留原请求")
		})
	}
}

func TestStatusLateReportResendAfterResume(t *testing.T) {
	e, id, body := sendSetup(t, false)
	const req, stale, stop, resume = "op/O1-000", "op/W1-000", "op/W1-001", "op/O1-001"
	send := func(from, to string, flags ...string) []string {
		return append([]string{"send", "--team", id, "--from", from, "--to", to, "--task", "op", "--file", body, "--title", "test"}, flags...)
	}
	view := func() string { return e.mustRun("status", "--team", id) }

	e.mustRun(send("O1", "W1", "--reply", "async", "--set", "handoff=h1")...)
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	has(t, e.mustFail(send("W1", "O1", "--status", "DONE", "--responds-to", req)...), "NOT_SENT", "原始 DONE 待补投")
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	e.mustRun(send("W1", "O1", "--status", "BLOCKED", "--responds-to", req, "--set", "handoff=h1")...)
	e.mustRun(send("O1", "W1", "--set", "execution_request="+req, "--set", "resumes="+stop, "--set", "handoff=h1")...)
	has(t, view(), "messages=4 open=2", "原请求和待投消息")
	e.mustRun("send", "--team", id, "--from", "W1", "--resend", stale)
	got := view()
	has(t, got, "messages=4 open=1", "补投只移除待投项")
	has(t, got, "WAITING  "+req, "等待本次恢复的回报")
	e.mustRun(send("W1", "O1", "--status", "DONE", "--responds-to", req, "--set", "handoff=h1", "--set", "resume_req="+resume, "--set", "resumes="+stop)...)
	has(t, view(), "messages=5 open=0", "合法新回报结单")
}

func TestCodexQuotedActivityInIdlePane(t *testing.T) {
	const busy = "• Planning (3s • esc to interrupt)"
	for _, tc := range []struct{ name, screen string }{
		{"draft", "› Review this screen:\r\n  " + busy + "\r\n  Thinking (3s • esc to interrupt)"},
		{"assistant", "• The pane showed:\n  " + busy + "\n\n─ Worked for 9s ─\n\n› "},
		{"command", "• Ran cat capture.txt\n  └ Status:\n    " + busy + "\n\n› "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.config("codex")
			e.mustRun("up")
			id := e.teamID()
			e.mustRun("init", "--team", id)
			t.Setenv("FAKE_STATUS", "done")
			target := e.str("roles", "W1", "name")
			n := len(e.prompts(target))
			const req = "op/O1-000"
			t.Setenv("FAKE_PANE_TEXT", busy+"\n\n"+tc.screen)
			args := []string{"send", "--team", id, "--from", "O1", "--to", "W1", "--task", "op", "--title", "test", "--file", e.ctx}
			has(t, e.mustFail(args...), "NOT_SENT", "真实活动与引用同屏时拦截")
			eq(t, len(e.prompts(target)), n, "忙时零输入")
			t.Setenv("FAKE_PANE_TEXT", tc.screen)
			retry := []string{"send", "--team", id, "--from", "O1", "--resend", req, "--wait-idle", "1s"}
			has(t, e.mustRun(retry...), "delivery=SENT", "保留引用也能投递")
			e.mustRun(retry...)
			eq(t, len(e.prompts(target)), n+1, "同一请求只投一次")
			has(t, e.mustRun(args...), "delivery=SENT", "引用留在屏幕时可正常首次投递")
			t.Setenv("FAKE_PANE_TEXT", busy)
			has(t, e.mustFail(args...), "NOT_SENT", "新的真实活动仍然拦截")
			t.Setenv("FAKE_PANE_TEXT", tc.screen)
			has(t, e.mustRun("send", "--team", id, "--from", "O1", "--resend", "op/O1-002"), "delivery=SENT", "引用留在屏幕时可手动补投")
		})
	}
}

func TestDraftPreventsDelivery(t *testing.T) {
	e, id, body := sendSetup(t, true)
	t.Setenv("FAKE_COMPOSER", "────────\n❯ 会议草稿\n第二行\n────────")
	n := e.count("agent", "prompt")
	out := e.mustFail("send", "--team", id, "--from", "O1", "--to", "A1", "--task", "op", "--title", "test", "--file", body)
	has(t, out, "NOT_SENT", "草稿留在编辑器")
	eq(t, e.count("agent", "prompt"), n, "零输入")
	t.Setenv("FAKE_COMPOSER", "")
	has(t, e.mustRun("send", "--team", id, "--from", "O1", "--resend", "op/O1-000"), "delivery=SENT", "草稿处理后可补投")
}

// 门内首次补全 session 但没有压缩窗口：换键重进后照常投递一次，台账记下补全后的目标。
func TestSendRekeyWithoutWindowDeliversOnce(t *testing.T) {
	e, id, body := sendSetup(t, false)
	worker := id + "_execute"
	frozen := e.ident("W1")
	e.stateSet(func(m map[string]any) {
		m["roles"].(map[string]any)["W1"].(map[string]any)["identity"].(map[string]any)["session"] = ""
	})
	e.rowSet(worker, frozen.PaneID, frozen.TerminalID, frozen.Kind, "")
	t.Setenv("NAKAMA_FAKE_SESSION_AFTER", "2")
	n := len(e.prompts(worker))
	has(t, e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_k", "--to", "W1", "--title", "t", "--file", body), "delivery=SENT", "送达")
	eq(t, len(e.prompts(worker))-n, 1, "只提交一次")
	eq(t, lastRow(filepath.Join(e.str("task_dir"), "op_k"), "op_k/O1-000").Target.Session, "sess-late", "台账记下补全后的 session")
}

func TestResumeControlRefusedWhileEventUndelivered(t *testing.T) {
	e := newEnv(t)
	e.config("codex")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	send := func(from, to string, flags ...string) []string {
		return append([]string{"send", "--team", id, "--from", from, "--to", to, "--task", "op", "--file", e.ctx, "--title", "test"}, flags...)
	}
	req, stop, resume := "op/O1-000", "op/W1-000", "op/O1-001"
	e.mustRun(send("O1", "W1", "--reply", "async")...)
	e.mustRun(send("W1", "O1", "--status", "BLOCKED", "--responds-to", req)...)
	sub := filepath.Join(e.str("task_dir"), "op")
	ledger := filepath.Join(sub, ledgerName)
	setEvent := func(delivery string) {
		t.Helper()
		var out []byte
		for _, m := range readLedger(sub) {
			if m.Req == stop {
				m.Delivery = delivery
			}
			line, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			out = append(append(out, line...), '\n')
		}
		writeFile(t, ledger, out)
	}
	state := func() (rows, files int) {
		ents, _ := os.ReadDir(sub)
		return len(readLedger(sub)), len(ents)
	}
	resumeArgs := send("O1", "W1", "--reply", "async", "--set", "execution_request="+req, "--set", "resumes="+stop)
	setEvent("NOT_SENT")
	rows, files := state()
	has(t, e.mustFail(resumeArgs...), "仍为 NOT_SENT", "事件 NOT_SENT 时拒绝恢复")
	if r2, f2 := state(); r2 != rows || f2 != files {
		t.Fatalf("拒绝后台账行 %d→%d、文件 %d→%d 应不变", rows, r2, files, f2)
	}
	setEvent("UNKNOWN")
	has(t, e.mustRun(resumeArgs...), "投递结果不明（UNKNOWN）", "事件 UNKNOWN 时警告并放行")
	setEvent("SENT")
	if out := e.mustRun(resumeArgs...); strings.Contains(out, "UNKNOWN") {
		t.Fatalf("事件 SENT 不应警告：%s", out)
	}
	has(t, e.mustRun("status", "--team", id), "WAITING  "+req, "事件送达后恢复生效")
	// 带 status 的消费回报不受新守卫影响。
	e.mustRun(send("W1", "O1", "--status", "DONE", "--responds-to", req, "--set", "resumes="+stop, "--set", "resume_req="+resume)...)
	has(t, e.mustRun("status", "--team", id), "open=0", "W1 的 DONE 之后结清")
}

// 声明消息（无 reply、无 status）不进入 open 计数（#137 §2：声明不产生 WAITING）。
func TestDeclarationMessageIsNotOpen(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	send := func(title, body string, extra ...string) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "body.md")
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		e.mustRun(append([]string{"send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", title, "--file", file}, extra...)...)
	}
	open := func() string {
		out := e.mustRun("status", "--team", id)
		return out[strings.Index(out, "  task op:"):]
	}
	send("声明：a", "```nakama-declaration\n{\"kind\":\"ruling\",\"handoff\":\"op/O1-000\",\"id\":\"gate\",\"reason\":\"裁决\"}\n```\n")
	has(t, open(), "open=0", "声明消息不计入未答复请求")
}

// #151：恢复后的回报漏带 resume_req/resumes 时由 send 补齐；显式填错则拒绝且不写消息；无恢复时不补。
func TestResumeFieldsAutoFilled(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id, body := e.teamID(), e.ctx
	e.mustRun("init", "--team", id)
	send := func(from, to string, flags ...string) []string {
		return append([]string{"send", "--team", id, "--from", from, "--to", to, "--task", "op", "--file", body, "--title", "test"}, flags...)
	}
	view := func() string { return e.mustRun("status", "--team", id) }

	// (a) 首个停点后的恢复，DONE 漏带字段：补齐并结单。
	e.mustRun(send("O1", "W1", "--reply", "async")...)
	e.mustRun(send("W1", "O1", "--status", "BLOCKED", "--responds-to", "op/O1-000")...)
	e.mustRun(send("O1", "W1", "--reply", "async", "--set", "execution_request=op/O1-000", "--set", "resumes=op/W1-000")...)
	e.mustRun(send("W1", "O1", "--status", "DONE", "--responds-to", "op/O1-000")...)
	has(t, view(), "open=0", "漏带字段的 DONE 被补齐并结单")

	// (b) 第二个停点 BLOCKED 漏带字段：补齐后下一条恢复控制能命中，回报仍可结单。
	e.mustRun(send("O1", "W1", "--reply", "async")...)
	e.mustRun(send("W1", "O1", "--status", "BLOCKED", "--responds-to", "op/O1-002")...)
	e.mustRun(send("O1", "W1", "--reply", "async", "--set", "execution_request=op/O1-002", "--set", "resumes=op/W1-002")...)
	e.mustRun(send("W1", "O1", "--status", "BLOCKED", "--responds-to", "op/O1-002")...)
	has(t, view(), "BLOCKED  op/O1-002", "漏带字段的 BLOCKED 被补齐并记为停点")
	e.mustRun(send("O1", "W1", "--reply", "async", "--set", "execution_request=op/O1-002", "--set", "resumes=op/W1-003")...)
	e.mustRun(send("W1", "O1", "--status", "DONE", "--responds-to", "op/O1-002")...)
	has(t, view(), "open=0", "补齐后的停点可由下一条恢复控制结单")

	// (c) 显式填成别的控制：报错、不写消息。
	e.mustRun(send("O1", "W1", "--reply", "async")...)
	e.mustRun(send("W1", "O1", "--status", "BLOCKED", "--responds-to", "op/O1-005")...)
	e.mustRun(send("O1", "W1", "--reply", "async", "--set", "execution_request=op/O1-005", "--set", "resumes=op/W1-005")...)
	before := view()
	has(t, e.mustFail(send("W1", "O1", "--status", "DONE", "--responds-to", "op/O1-005", "--set", "resume_req=op/O1-999")...), "恢复字段不一致", "显式填错被拒绝")
	eq(t, view(), before, "拒绝时不写台账行")

	// (d) 无恢复在途的回报不补字段。
	e.mustRun(send("O1", "W1", "--reply", "async")...)
	e.mustRun(send("W1", "O1", "--status", "DONE", "--responds-to", "op/O1-007")...)
	ledger, err := os.ReadFile(filepath.Join(e.str("task_dir"), "op", "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(ledger)), "\n")
	hasNot(t, lines[len(lines)-1], "resume_req", "无恢复时不补 resume_req")
}
