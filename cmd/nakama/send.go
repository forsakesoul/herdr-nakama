package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/forsakesoul/nakama/internal/runtime"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// send：成员之间的业务消息投递。分配请求号、把正文落盘到任务目录、核对收件人身份与空闲状态、投递并记台账。
// 不取 team 锁：只读编组状态；请求号靠硬链接的排他语义在任务目录内无锁分配。
// send 由 agent 高频调用且随时可能被中断，而本插件的锁不自动接管，持锁会让一次中断卡死整个编组。
// 例外是 flock：请求尝试锁与收件人输入锁都由内核在进程退出时释放，被中断不会遗留。

// message 是台账（<任务目录>/<task_id>/ledger.jsonl）的一行；同一 req 以最后一行的 to / delivery 为准。
type message struct {
	At       string            `json:"at"`
	Req      string            `json:"req"`
	From     string            `json:"from"`
	To       string            `json:"to"`
	Title    string            `json:"title"`
	Fields   map[string]string `json:"fields,omitempty"`
	File     string            `json:"file"`
	Delivery string            `json:"delivery"` // NOT_SENT | SENT | UNKNOWN | SYNC（同步答复，不反向投递）
	Note     string            `json:"note,omitempty"`
	Via      string            `json:"via,omitempty"` // 转交者（通用转交）
	// 指针区分：投递行一律带该字段（含 0），旧台账与非投递行没有。只采数据，不据此改变投递判定。
	WaitMs *int64 `json:"wait_ms,omitempty"`
	// 首次发送时冻结的收发双方身份：自动补投跨进程只认它，不认之后 rebind 的新身份。旧台账没有该字段。
	Target *Ident `json:"target,omitempty"`
	Sender *Ident `json:"sender,omitempty"`
	// 本次投递是否已在收件箱写入在途行（不持久化）：只有它存在时，发件终态落账后才需要补写收件箱终态行。
	inflight bool
	// 本次 NOT_SENT 是否因收件人忙（可后台等待）；失败类原因不置位，不持久化。
	waitable bool
}

const ledgerName = "ledger.jsonl"

var (
	msgIDRe    = regexp.MustCompile(`^[OWA][1-9][0-9]*-[0-9]{3,}$`)
	fieldKeyRe = regexp.MustCompile(`^[a-z][a-z_]{0,31}$`)
	// 由专用参数或命令本身决定的字段，不允许经 --set 覆盖。
	reservedFields = map[string]bool{"task": true, "req": true, "from": true, "to": true, "file": true, "status": true, "responds_to": true, "reply": true, "relayed_by": true, "from_team": true, "to_team": true}
	fieldOrder     = []string{"status", "responds_to", "reply", "reply_to"}
)

// 消息头：收件人看到的 prompt 与正文文件的开头一致，只用语言无关的 key=value。
func (m message) header() string {
	task, inst, _ := strings.Cut(m.Req, "/")
	kv := []string{"task=" + task, "req=" + m.Req, "from=" + m.From, "to=" + m.To}
	seen := map[string]bool{}
	for _, k := range fieldOrder {
		if v := m.Fields[k]; v != "" {
			kv, seen[k] = append(kv, k+"="+v), true
		}
	}
	var rest []string
	for k := range m.Fields {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		kv = append(kv, k+"="+m.Fields[k])
	}
	if m.Via != "" {
		kv = append(kv, "relayed_by="+m.Via)
	}
	return fmt.Sprintf("[%s｜%s]\n%s", inst, m.Title, strings.Join(kv, " "))
}

func readLedger(sub string) []message {
	b, _ := os.ReadFile(filepath.Join(sub, ledgerName))
	var out []message
	for _, l := range strings.Split(string(b), "\n") {
		var m message
		if json.Unmarshal([]byte(l), &m) == nil && m.Req != "" {
			out = append(out, m)
		}
	}
	return out
}

func (a *app) appendLedger(sub string, m message) error {
	p := filepath.Join(sub, ledgerName)
	if st, err := os.Lstat(p); err == nil && !st.Mode().IsRegular() {
		return a.fail(L("台账 %s 不是普通文件；拒绝写入。"), p)
	}
	m.At = time.Now().UTC().Format(time.RFC3339)
	line, _ := json.Marshal(m)
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.Write(append(line, '\n'))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		return a.fail(L("台账写入失败：%v"), err)
	}
	return nil
}

// 任务子目录：只认状态里记录的任务目录，路径上任何一级是符号链接都拒绝（与 listTasks 一致）。
// created 为真仅当本次调用实际 Mkdir 成功（即新建），供调用方决定是否提示。
func (a *app) taskSubdir(t *Team, task string, create bool) (sub string, created bool, err error) {
	if !taskDirUsable(t) {
		if taskDirState(t) == "missing" {
			return "", false, a.fail(L("任务目录 %s 已丢失或不可用：其中的台账与消息正文无法恢复，旧 task_id 的 req 不可补读；运行 `%s init --team %s` 重建空目录后用新的 task_id 继续。"), t.TaskDir, a.cliPrefix(), t.TeamID)
		}
		return "", false, a.fail(L("编组 %s 没有可用的任务目录；send 不可用。"), t.TeamID)
	}
	if !taskNameRe.MatchString(task) {
		return "", false, a.fail(L("task_id 只能用字母、数字、点、下划线和连字符：%s"), task)
	}
	sub = filepath.Join(t.TaskDir, task)
	if create {
		switch merr := os.Mkdir(sub, 0o700); {
		case merr == nil:
			created = true
		case !errors.Is(merr, os.ErrExist):
			return "", false, a.fail(L("无法创建任务目录 %s：%v"), sub, merr)
		}
	}
	if !realDir(sub) {
		return "", false, a.fail(L("任务目录不存在：%s"), task)
	}
	return sub, created, nil
}

// 成员引用：成员键（不分大小写）或角色名。
func (a *app) memberRef(t *Team, s string) (string, error) {
	if k := strings.ToUpper(s); t.role(k) != nil {
		return k, nil
	}
	for _, k := range t.members() {
		if t.role(k).Name == s {
			return k, nil
		}
	}
	return "", a.fail(L("编组 %s 没有在册成员 %s（已停用的实例不再收发消息）。"), t.TeamID, s)
}

// 发件人：当前 pane 对应的成员；拿不到 pane 时才用 --from，两者都有则必须一致。
func (a *app) senderKey(t *Team, cliFrom string) (string, error) {
	byPane, pane := "", a.callerPane()
	for _, k := range t.members() {
		if pane != "" && string(t.role(k).Pane) == pane {
			byPane = k
		}
	}
	// 有 pane 却不是在册成员（如已停用的实例）：不能靠 --from 借用其他成员的名义。
	if pane != "" && byPane == "" {
		var owners []string
		for _, id := range a.st.findByPane(pane) {
			other, err := a.st.load(id)
			if err != nil {
				continue
			}
			for _, member := range other.members() {
				if string(other.role(member).Pane) == pane {
					owners = append(owners, id+"/"+member)
				}
			}
		}
		if len(owners) > 0 {
			return "", a.fail(L("当前 pane %s 不是编组 %s 的在册成员，不能发送。在册位置（编组/成员）：%s"), pane, t.TeamID, strings.Join(owners, ", "))
		}
		return "", a.fail(L("当前 pane %s 不是编组 %s 的在册成员，不能发送。"), pane, t.TeamID)
	}
	if cliFrom == "" {
		if byPane == "" {
			return "", a.fail(L("无法确定发件人：当前 pane 不是编组 %s 的成员，请用 --from 指定成员键。"), t.TeamID)
		}
		return byPane, nil
	}
	from, err := a.memberRef(t, cliFrom)
	if err != nil {
		return "", err
	}
	if byPane != "" && byPane != from {
		return "", a.fail(L("--from %s 与当前 pane 的成员 %s 不一致。"), from, byPane)
	}
	return from, nil
}

// 发件人：在册、已初始化且冻结身份仍匹配的成员；send 与 rules 共用。
// pane 被别的实例占用后，不能再以原成员名义写台账、发消息或读取规则。
func (a *app) verifiedSender(t *Team, cliFrom string) (string, error) {
	from, drift, err := a.senderOrDrift(t, cliFrom)
	if err != nil {
		return "", err
	}
	if drift != nil {
		return "", a.fail("%s", a.driftText(t, L("发件人"), from))
	}
	return from, nil
}

// 同 verifiedSender，但把“仅会话漂移”单独交还（pane、terminal、name 都不变，只有 session 不同，fillSession 也不放行）：
// 只有 cmdSend 新建消息的路径接受它，用来落账 NOT_SENT；其余调用方（rules、--resend、--wait-idle）仍按拒绝处理。
func (a *app) senderOrDrift(t *Team, cliFrom string) (string, *Ident, error) {
	from, err := a.senderKey(t, cliFrom)
	if err != nil {
		return "", nil, err
	}
	sr := t.role(from)
	if !sr.Inited || sr.Stale || sr.Identity == nil {
		return "", nil, a.fail(L("发件人 %s 尚未初始化。"), from)
	}
	if obj, msg := a.verifyIdentity(t, from, sr.Identity, false); msg != "" {
		if _, ok := fillSession(*sr.Identity, identOf(obj)); !ok {
			if observed, drifted := sessionDrift(t, from, *sr.Identity, obj); drifted {
				return from, &observed, nil
			}
			return "", nil, a.fail("%s", a.messageIdentityError(t, from, L("发件人"), *sr.Identity, obj, msg))
		}
	}
	return from, nil, nil
}

// 只有 session 变化：观测身份完整、任务名等于冻结名，且除 session 外与冻结身份（pane、terminal 等）一致。
func sessionDrift(t *Team, key string, expected Ident, obj runtime.Agent) (Ident, bool) {
	r, observed := t.role(key), identOf(obj)
	if observed.complete() && obj.Name == r.Name &&
		expected.Session != "" && observed.Session != "" && observed.Session != expected.Session {
		expected.PaneID = string(r.Pane)
		expected.Session = observed.Session
		return observed, sameIdent(expected, observed)
	}
	return Ident{}, false
}

func (a *app) messageIdentityError(t *Team, key, party string, expected Ident, obj runtime.Agent, reason string) string {
	if _, drifted := sessionDrift(t, key, expected, obj); drifted {
		return a.driftText(t, party, key)
	}
	return fmt.Sprintf(L("%s身份核验失败：%s"), party, reason)
}

func (a *app) driftText(t *Team, party, key string) string {
	return fmt.Sprintf(L("%s %s 会话绑定失配（binding=candidate，pane 与 terminal 未变）。请先运行 %s rebind --team %s --preflight，按预检证据核对前台会话 ID。"), party, key, a.cliPrefix(), t.TeamID)
}

// 分配请求号并落盘：序号取本实例已有文件的最大值加一，硬链接已存在就换下一个号重试。
func (a *app) allocMessage(sub string, m *message, task string, body []byte) error {
	next := 0
	ents, _ := os.ReadDir(sub)
	for _, e := range ents {
		id := strings.TrimSuffix(e.Name(), ".md")
		if inst, seq, ok := strings.Cut(id, "-"); ok && inst == m.From && msgIDRe.MatchString(id) {
			if n, _ := strconv.Atoi(seq); n >= next {
				next = n + 1
			}
		}
	}
	for tries := 0; tries < 100; tries, next = tries+1, next+1 {
		id := fmt.Sprintf("%s-%03d", m.From, next)
		m.Req, m.File = task+"/"+id, filepath.Join(sub, id+".md")
		if err := a.checkHeader(*m); err != nil {
			return err
		}
		tmp, err := os.CreateTemp(sub, "."+id+".tmp.*")
		if err != nil {
			return a.fail(L("无法写入消息文件：%v"), err)
		}
		_, err = tmp.Write(append([]byte(m.header()+"\n\n"), body...))
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Link(tmp.Name(), m.File)
		}
		os.Remove(tmp.Name())
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrExist) {
			return a.fail(L("无法写入消息文件：%v"), err)
		}
	}
	return a.fail(L("无法分配请求号：%s 的序号持续冲突。"), m.From)
}

// deliver 向在册收件人投递一次：只有 idle/done 才投递，working 有界等待一次；返回 delivery 与原因。
// 投递前先记 UNKNOWN：进程在 prompt 途中被杀时，台账不会把一次可能已送达的投递记成未发送。
func (a *app) deliver(t *Team, sub string, m *message, sync bool) (string, string) {
	// 重投时 m 来自台账，旧值不得带出；耗时只计收件人状态等待，不含 agent prompt 本身。
	m.WaitMs = nil
	m.waitable = false
	start := time.Now()
	mark := func() { ms := time.Since(start).Milliseconds(); m.WaitMs = &ms }
	// 收件人可能在另一个同仓编组：tt 为收件编组，key 为其中的本地成员键；发件台账与收件箱路径仍归 t、各自编组。
	tt, key, reason := a.recipient(t, m.To)
	if tt == nil {
		mark()
		return "NOT_SENT", reason
	}
	cross := isCross(m.To)
	r := tt.role(key)
	if r == nil || !r.deliverable() {
		mark()
		return "NOT_SENT", fmt.Sprintf(L("收件人 %s 未完成初始化或身份待核对"), m.To)
	}
	// 本次发送的身份基准：空 session 首次补全后固定下来，之后的观测都与它比较。
	base := *r.Identity
	if m.Target != nil {
		if filled, ok := fillSession(base, *m.Target); ok {
			base = filled
		}
	}
	check := func() (string, string) {
		m.waitable = false
		obj, msg := a.verifyIdentity(tt, key, &base, false)
		if filled, ok := fillSession(base, identOf(obj)); ok {
			base, msg = filled, ""
		} else if msg != "" {
			msg = a.messageIdentityError(tt, key, L("收件人"), base, obj, msg)
		}
		// 冻结目标的 session 为空（codex/agy 首条 prompt 前）时，把首次观察到的值记入台账；之后的补投据此比对。
		if m.Target != nil && m.Target.Session == "" && base.Session != "" {
			m.Target.Session = base.Session
		}
		if msg == "" {
			if msg = a.nativeInputVeto(obj, base); msg != "" {
				m.waitable = waitableVeto(msg)
			}
		}
		return obj.Status, msg
	}
	// 空闲要连续观测到两次才算数：Herdr 对一轮进行中的 agent 偶尔会短暂报出 idle/done。
	settled := func() (string, string) {
		st, msg := check()
		if msg == "" && (st == "idle" || st == "done") {
			sleepFor(a.poll)
			st, msg = check()
		}
		return st, msg
	}
	st, msg := settled()
	if msg == "" && st == "working" {
		a.rt.Wait(a.addr(r), time.Minute)
		st, msg = settled()
	}
	switch {
	case msg != "":
		mark()
		return "NOT_SENT", msg
	case st != "idle" && st != "done":
		mark()
		m.waitable = true
		if st == "blocked" && a.awaitingUserScreen(base) {
			return "NOT_SENT", "awaiting_user"
		}
		return "NOT_SENT", fmt.Sprintf(L("%s 当前状态为 %s"), r.Name, st)
	case a.interrupted():
		mark()
		return "NOT_SENT", "interrupted"
	}
	// 等待期间成员可能被移除或替换（send 不取锁）：投递前重读在册状态。跨编组的重核在输入门内完成（见 gated）。
	if !cross {
		cur, err := a.st.load(tt.TeamID)
		if err != nil || cur.role(key) == nil || cur.role(key).Name != r.Name || cur.role(key).Pane != r.Pane {
			mark()
			return "NOT_SENT", fmt.Sprintf(L("编组 %s 没有在册成员 %s（已停用的实例不再收发消息）。"), tt.TeamID, m.To)
		}
	}
	if a.contextFull(r, m) {
		mark()
		m.waitable = true
		return "NOT_SENT", "context_full"
	}
	// 规则原文不在上下文时可据此重读；只进投递 prompt，不写入消息文件与台账。
	hint := fmt.Sprintf(L("规则原文不在上下文时先运行：%s rules --team %s"), a.cliPrefix(), tt.TeamID)
	if kindOf(key) == "worker" && m.Fields["status"] == "" && m.Fields["execution_request"] != "" && m.Fields["resumes"] != "" {
		if files, err := a.rulesFor(tt); err == nil && slices.Contains(protocolSections(files["protocol"]), "worker-recovery") {
			hint += " --section worker-recovery"
		}
	}
	if cross && m.Fields["status"] == "" {
		hint += "\n" + crossReplyHint(a.cliPrefix(), tt, t, m.Req)
	}
	// 先于 UNKNOWN 行落盘：中途被杀时该行也带耗时，最终行沿用同一值。
	mark()
	delivery, note := "NOT_SENT", ""
	// 锁键随身份而定：门内 check() 若首次补全 session，持有的旧门就不是压缩控制器会用的那把锁。
	held, rekey := base, false
	gated := func() { // 在 withInputGate(held, …) 内执行
		m.waitable = false
		// 跨编组：门内重新加载收件编组并核验准入、在册身份与冻结目标；此后的收件箱写入与 Submit 都用这一次的结果。
		ct, cr := tt, r
		if cross {
			var reason string
			if ct, cr, reason = a.crossRecipient(t, tt, key, r, m); reason != "" {
				note = reason
				return
			}
		}
		// 门内再核一次：等待与取锁之间，身份、状态都可能变化（含 long-task 刚开始压缩后的 idle）。
		if st, msg := check(); msg != "" {
			note = msg
			return
		} else if st != "idle" && st != "done" {
			m.waitable = true
			if st == "blocked" && a.awaitingUserScreen(base) {
				note = "awaiting_user"
				return
			}
			note = fmt.Sprintf(L("%s 当前状态为 %s"), r.Name, st)
			return
		}
		// 跨编组：门内在册身份与冻结目标都须与本次观测核过（或补全）的身份兼容，否则不提交。
		if cross && (!sameTarget(*cr.Identity, base) || !sameTarget(*m.Target, base)) {
			note = "identity_changed"
			return
		}
		bk, berr := a.lockKey(base)
		hk, herr := a.lockKey(held)
		if berr != nil || herr != nil {
			note = "compaction_state_unreadable"
			return
		}
		if bk != hk {
			rekey = true
			return
		}
		if note = a.composerVeto(base); note != "" {
			m.waitable = waitableVeto(note)
			return
		}
		m.Delivery, m.Note = "UNKNOWN", "in-flight"
		if a.appendLedger(sub, *m) != nil {
			note = "ledger"
			return
		}
		// 跨编组：收件箱在途行与副本先于 Submit 落盘；写失败则不 Submit，发件台账记 NOT_SENT。
		if cross {
			if err := a.inboxWrite(t, ct, *m, true); err != nil {
				note = "inbox"
				return
			}
			m.inflight = true
		}
		opts := runtime.SubmitOpts{}
		if sync {
			opts.Wait = 120 * time.Second
		}
		res := a.rt.Submit(a.addr(cr), m.header()+"\nfile="+m.File+"\n"+hint, opts)
		switch {
		case res.Kind == runtime.SubmitSent:
			delivery = "SENT"
		case res.Kind == runtime.SubmitBlocked:
			// 宿主在对话框前拒绝且未发送任何输入：确证未送达。
			m.waitable = true
			if res.Code == "agent_working" {
				note = fmt.Sprintf(L("%s 仍在处理上一轮，输入未发出"), r.Name)
			} else {
				note = fmt.Sprintf(L("%s 当前状态为 %s"), r.Name, "blocked")
			}
		case sync && res.Kind == runtime.SubmitTimeout:
			delivery, note = "SENT", "read_pending"
		default:
			code := res.Code
			if code == "" {
				code = "error"
			}
			delivery, note = "UNKNOWN", code
		}
	}
	gateReason := a.withInputGate(held, gated)
	if gateReason == "" && rekey {
		// 退出旧门，以补全后的固定身份进新门，窗口、身份、状态与输入框全部重查。补全只发生一次，第二次不会再换键。
		held, rekey, note = base, false, ""
		gateReason = a.withInputGate(held, gated)
		if gateReason == "" && rekey {
			note = "identity_rekey"
		}
	}
	if gateReason != "" {
		m.waitable = slices.Contains([]string{"input_busy", "compacting", "input_lock_unavailable"}, gateReason)
		return "NOT_SENT", gateReason
	}
	return delivery, note
}

const (
	maxBody     = 64 << 10
	maxHeader   = 2 << 10
	maxReadback = 16 << 10
)

// 消息头原样进入收件人的 prompt，所以按实际请求号、收件人与转交者计算。
func (a *app) checkHeader(m message) error {
	if n := len(m.header()); n > maxHeader {
		return a.fail(L("消息头 %d 字节超过 2KB 上限（标题与 --set 合计），未发送：长内容放进正文文件。"), n)
	}
	return nil
}

func readAtMost(path string, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, n))
}

// tailBuffer 持续接收输出，只保留最后 max 字节（攒到两倍再裁，摊销拷贝）。
type tailBuffer struct {
	b       []byte
	max     int
	dropped bool
}

func (w *tailBuffer) Write(p []byte) (int, error) {
	w.b = append(w.b, p...)
	if len(w.b) > 2*w.max {
		w.b, w.dropped = append(w.b[:0:0], w.b[len(w.b)-w.max:]...), true
	}
	return len(p), nil
}

// 截掉超出部分后把起点推进到 UTF-8 字符边界，不输出半个字符。
func (w *tailBuffer) tail() ([]byte, bool) {
	b, cut := w.b, w.dropped
	if len(b) > w.max {
		b, cut = b[len(b)-w.max:], true
	}
	if cut {
		for len(b) > 0 && !utf8.RuneStart(b[0]) {
			b = b[1:]
		}
	}
	return b, cut
}

// 同步答复的回读会进入发件人的上下文：只保留最后 16KB，并给出完整读取的命令。
func (a *app) syncReadback(name string) {
	out := &tailBuffer{max: maxReadback}
	a.rt.Recent(name, 120, out, a.stderr)
	b, cut := out.tail()
	if cut {
		a.outf(L("（回读超过 16KB，只显示最后 16KB；完整内容：%s %s）\n"), a.runtimeName(), a.rt.RecentCommand(name, 120))
	}
	a.stdout.Write(b)
}

// settleSend 落账顺序：先写发件终态（权威），再补写收件箱终态；发件写失败则不写镜像。finishSend 与 autoResend 共用。
func (a *app) settleSend(t *Team, sub string, m *message) error {
	if err := a.appendLedger(sub, *m); err != nil {
		return err
	}
	a.inboxFinal(t, *m)
	return nil
}

// release 非 nil 时（新消息路径）可在忙态 NOT_SENT 后派生后台补投，派生前释放尝试锁。
func (a *app) finishSend(t *Team, sub string, m *message, sync bool, from string, release func()) error {
	m.Delivery, m.Note = a.deliver(t, sub, m, sync)
	if err := a.settleSend(t, sub, m); err != nil {
		return err
	}
	spawned := release != nil && a.spawnResend(t, from, m, sync, release)
	err := a.reportSend(t, m, sync)
	if spawned {
		a.warnf("%s", L("已在后台等待收件人空闲后补投（最长 30m，结果见 status 或台账）。"))
	}
	return err
}

func (a *app) reportSend(t *Team, m *message, sync bool) error {
	a.outf("req=%s delivery=%s to=%s file=%s\n", m.Req, m.Delivery, m.To, m.File)
	switch {
	case m.Delivery == "SENT" && m.Note == "read_pending":
		return a.fail(L("已投递，但 120 秒内未取得答复（READ_PENDING）：按协议 get/read 补读，不重发。"))
	case m.Delivery == "SENT":
		if sync {
			a.syncReadback(a.addr(t.role(m.To)))
		}
		return nil
	case m.Delivery == "UNKNOWN":
		return a.fail(L("投递结果不明（%s）：先 get/read 核对是否已送达，确认未送达再 --resend %s。"), m.Note, m.Req)
	}
	if m.Note == "awaiting_user" {
		return a.fail(L("未投递（awaiting_user）：收件人正在等待用户答复，不会代答；正文与请求号已保留，稍后用 --resend %s 补投，或后台运行 --resend %s --wait-idle 30m（等待用户期间不消耗额度）。"), m.Req, m.Req)
	}
	return a.fail(L("未投递（%s）：正文与请求号已保留，稍后用 --resend %s 补投。"), m.Note, m.Req)
}

func (a *app) cmdSend(args []string) error {
	v, help, err := a.parseArgs(args,
		L("用法：nakama send --team <id> --task <task_id> --to <成员键> --title <动作：对象> --file <正文文件>\n            [--status DONE|BLOCKED|CONTEXT_READY] [--responds-to <req>] [--reply sync|async] [--set key=value]... [--no-deliver] [--from <成员键>]\n       nakama send --team <id> --task <task_id> --to-team <编组> --title <动作：对象> --file <正文文件> [--reply async]\n       nakama send --team <id> --task <task_id> --to-team <编组> --responds-to <req> --status DONE|BLOCKED --title <动作：对象> --file <正文文件>\n       nakama send --team <id> --resend <req> [--to <成员键>] [--from <成员键>]\n       nakama send --team <id> --resend <req> --wait-idle <时长> [--from <成员键>]\n"),
		[]string{"--team", "--from", "--to", "--to-team", "--task", "--title", "--file", "--status", "--responds-to", "--reply", "--set", "--resend", "--wait-idle"}, []string{"--no-deliver", "--background"})
	if help || err != nil {
		return err
	}
	id, err := a.resolveTeam(first(v["--team"]), "", "")
	if err != nil {
		return err
	}
	t, err := a.st.load(id)
	if err != nil {
		return a.fail("%v", err)
	}
	if toTeam := first(v["--to-team"]); toTeam != "" {
		return a.sendCross(t, v, toTeam)
	}
	from, drift, err := a.senderOrDrift(t, first(v["--from"]))
	if err != nil {
		return err
	}
	// 发件人仅会话漂移时只有“新建消息”可以落账（见下方）；补投、转交与同步答复仍按拒绝处理。
	_, noDeliver := v["--no-deliver"]
	if drift != nil && (first(v["--wait-idle"]) != "" || first(v["--resend"]) != "" || noDeliver) {
		return a.fail("%s", a.driftText(t, L("发件人"), from))
	}
	if w := first(v["--wait-idle"]); w != "" {
		d, err := time.ParseDuration(w)
		if err != nil || d <= 0 || d > maxWaitIdle || first(v["--resend"]) == "" || first(v["--to"]) != "" {
			return a.fail(L("--wait-idle 只能与 --resend 同用（不能改收件人），时长为 1s–60m，如 30m：%s"), w)
		}
		if _, bg := v["--background"]; bg {
			// 自动派生的后台补投持有请求锁直到退出；已有等待者则静默退出，不重复等待。
			rel, ok := a.tryWaiter("resend-" + first(v["--resend"]))
			if !ok {
				return nil
			}
			defer rel()
		}
		return a.autoResend(t, from, first(v["--resend"]), d, first(v["--from"]) != "")
	}
	if req := first(v["--resend"]); req != "" {
		for k := range v {
			if k != "--team" && k != "--from" && k != "--to" && k != "--resend" {
				return a.fail(L("--resend 只能与 --team / --from / --to 同用。"))
			}
		}
		return a.resend(t, from, req, first(v["--to"]), first(v["--from"]) != "")
	}

	task, title, file := first(v["--task"]), first(v["--title"]), first(v["--file"])
	if task == "" || title == "" || file == "" || first(v["--to"]) == "" {
		return a.fail(L("send 需要 --task、--to、--title 和 --file。"))
	}
	if strings.ContainsAny(title, "\r\n") {
		return a.fail(L("--title 不能换行。"))
	}
	to, err := a.memberRef(t, first(v["--to"]))
	if err != nil {
		return err
	}
	if to == from {
		return a.fail(L("不能发给自己（%s）。"), from)
	}
	fields := map[string]string{}
	if s := first(v["--status"]); s != "" {
		if s != "DONE" && s != "BLOCKED" && s != "CONTEXT_READY" {
			return a.fail(L("--status 只能是 DONE、BLOCKED 或 CONTEXT_READY。"))
		}
		fields["status"] = s
	}
	if s := first(v["--reply"]); s != "" {
		if s != "sync" && s != "async" {
			return a.fail(L("--reply 只能是 sync 或 async。"))
		}
		// 回报不是请求：带 --status 的消息若再要求答复，会在状态视图里变成一条永远等不到答复的请求。
		if fields["status"] != "" {
			return a.fail(L("--status 与 --reply 不能同用：回报不要求对方再答复。"))
		}
		fields["reply"], fields["reply_to"] = s, from
	}
	if s := first(v["--responds-to"]); s != "" {
		linkedTask, inst, _ := strings.Cut(s, "/")
		if !taskNameRe.MatchString(linkedTask) || !msgIDRe.MatchString(inst) {
			return a.fail(L("--responds-to 须为完整请求号（如 op_x/O1-001）：%s"), s)
		}
		if linkedTask != task {
			return a.fail(L("回报须使用原请求的任务：请设置 --task %s。"), linkedTask)
		}
		fields["responds_to"] = s
	}
	for _, kv := range v["--set"] {
		k, val, ok := strings.Cut(kv, "=")
		if !ok || !fieldKeyRe.MatchString(k) || val == "" || strings.ContainsAny(val, " \t\r\n") || (reservedFields[k]) {
			return a.fail(L("--set 须为 key=value（key 为小写字母和下划线，value 不含空白，且不是专用参数已有的字段）：%s"), kv)
		}
		fields[k] = val
	}
	if !readableFile(file) {
		return a.fail(L("正文文件不是普通可读文件：%s"), file)
	}
	// 最多读上限加一字节即可判定超限，不把超大文件整个读进内存。
	body, err := readAtMost(file, maxBody+1)
	if err != nil || strings.TrimSpace(string(body)) == "" {
		return a.fail(L("正文文件为空或不可读：%s"), file)
	}
	// 硬上限在建任务目录与分配请求号之前检查：超限时不留消息文件、不记台账。
	if len(body) > maxBody {
		n := int64(len(body))
		if st, err := os.Stat(file); err == nil {
			n = st.Size()
		}
		return a.fail(L("正文 %d 字节超过 64KB 上限，未发送：证据类内容改传路径，结论类内容按本角色输出格式压缩。"), n)
	}
	// 请求号尚未分配，先用最短的号预检，避免为必然超限的消息建任务目录；分配出实际号后在 allocMessage 内再精确检查。
	if err := a.checkHeader(message{Req: task + "/" + from + "-000", From: from, To: to, Title: title, Fields: fields}); err != nil {
		return err
	}
	// 提示而不阻断：大正文与任务目录过多都会推高后续 prompt 与恢复成本。
	sub, created, err := a.taskSubdir(t, task, true)
	if err != nil {
		return err
	}
	if control := fields["resume_req"]; control != "" && fields["status"] != "" {
		if row := lastRow(sub, control); row != nil && (row.Delivery == "NOT_SENT" || row.Delivery == "SYNC") {
			return a.fail(L("恢复控制 %s 尚未送达；请结束本轮，收到实际恢复通知后再回报。"), control)
		}
	}
	// 恢复后的回报漏带恢复字段会被台账丢弃（整条链卡死），所以在 resume_req 守卫之后由 send 补齐；显式填错则拒绝。
	if err := a.fillResumeFields(sub, fields, from, to); err != nil {
		return err
	}
	// 恢复所指的暂停/阻塞事件若还没送达，Owner 此时发恢复会先于事件到达；必须在 allocMessage 之前拒绝，不留文件与台账行。
	if ev := fields["resumes"]; ev != "" && fields["status"] == "" {
		// UNKNOWN 只警告，与 resume_req 守卫一致：结果不明不等于未送达，核实后放行。
		if row := lastRow(sub, ev); row != nil && row.Delivery == "NOT_SENT" {
			return a.fail(L("暂停/阻塞事件 %s 仍为 NOT_SENT；请结束本轮，收到该通知后再发恢复。"), ev)
		} else if row != nil && row.Delivery == "UNKNOWN" {
			a.warnf(L("暂停/阻塞事件 %s 的投递结果不明（UNKNOWN）：先用 herdr agent read 核实它是否已送达；仍继续发送恢复。"), ev)
		}
	}
	if len(body) > 16384 {
		a.warnf(L("正文 %d 字节超过 16KB：正文偏长，证据类内容改传路径，结论类内容按本角色输出格式压缩。"), len(body))
	}
	if created {
		if n := len(a.listTasks(t)); n >= 5 {
			a.warnf(L("本编组已有 %d 个任务目录：交付后的新独立需求建议用户新建编组，已结任务可交由用户清理。"), n)
		}
	}
	m := message{From: from, To: to, Title: title, Fields: fields, Delivery: "NOT_SENT", Target: identCopy(t.role(to).Identity), Sender: identCopy(t.role(from).Identity)}
	if drift != nil {
		m.Sender = identCopy(drift)
		m.Note = "sender_identity_drift"
	}
	if noDeliver {
		m.Delivery = "SYNC"
	}
	if err := a.allocMessage(sub, &m, task, body); err != nil {
		return err
	}
	// 首条台账行之前就持有尝试锁：后台补投读到这条 NOT_SENT 时，会等本次发送结束再判断。
	lock, ok := a.lockAttempt(t, m.Req, inputLockWait)
	if !ok {
		return a.fail(L("无法取得请求 %s 的投递锁。"), m.Req)
	}
	release := sync.OnceFunc(lock)
	defer release()
	if err := a.appendLedger(sub, m); err != nil {
		return err
	}
	if noDeliver {
		a.outf("req=%s delivery=%s to=%s file=%s\n", m.Req, m.Delivery, m.To, m.File)
		return nil
	}
	if drift != nil {
		// 已登记 NOT_SENT 且不投递；重绑确认新会话后，由本 pane 的 --resend 补投。
		a.outf("req=%s delivery=%s to=%s file=%s\n", m.Req, m.Delivery, m.To, m.File)
		return a.fail(L("发件人会话 ID 已漂移；消息已登记为 NOT_SENT（req=%s）；先运行 %s rebind --team %s --preflight 核对，重绑后在本 pane 运行 %s send --team %s --resend %s"),
			m.Req, a.cliPrefix(), t.TeamID, a.cliPrefix(), t.TeamID, posixQuote(m.Req))
	}
	return a.finishSend(t, sub, &m, fields["reply"] == "sync", from, release)
}

// 漂移登记的消息在作者重绑确认新会话之前不得被任何人转交或补投：按消息本身判断，不看调用者。
// 取首个登记行的 note（补投失败会追加新行覆盖末行 note）；作者重绑后在册身份与 sender 重新兼容，即解除。
func senderDriftPending(t *Team, sub, req string) bool {
	for _, row := range readLedger(sub) {
		if row.Req != req {
			continue
		}
		r := t.role(row.From)
		return row.Note == "sender_identity_drift" && row.Sender != nil && r != nil && r.Identity != nil && !rosterMatches(*row.Sender, *r.Identity)
	}
	return false
}

// resend：沿用原请求号重投（重试、RESULT_REPLAY 补报）；发件人不是原作者时即为转交，原 from 不变。
func (a *app) resend(t *Team, from, req, cliTo string, explicitFrom bool) error {
	task, inst, _ := strings.Cut(req, "/")
	if !msgIDRe.MatchString(inst) {
		return a.fail(L("--resend 须为完整请求号（如 op_x/W1-003）：%s"), req)
	}
	sub, _, err := a.taskSubdir(t, task, false)
	if err != nil {
		return err
	}
	// 显式重投保留既有语义（含对已送达消息的 RESULT_REPLAY 补报与转交），只是与在途尝试串行。
	release, ok := a.lockAttempt(t, req, attemptWait)
	if !ok {
		return a.fail(L("请求 %s 仍有投递在进行；等它结束并重跑 status 后再处理。"), req)
	}
	defer release()
	m := lastRow(sub, req)
	if m == nil || m.File != filepath.Join(sub, inst+".md") || !readableFile(m.File) {
		return a.fail(L("台账中没有可重投的消息：%s"), req)
	}
	if senderDriftPending(t, sub, req) {
		return a.fail("%s", a.driftText(t, L("发件人"), m.From))
	}
	if isCross(m.To) {
		if cliTo != "" {
			return a.fail(L("跨编组消息不能改投（--to）。"))
		}
		if err := a.crossResendGuard(t, m, explicitFrom); err != nil {
			return err
		}
		if tt, key, reason := a.recipient(t, m.To); tt == nil {
			return a.fail("%s", reason)
		} else if tt.role(key) == nil {
			return a.fail(L("收件人 %s 未在册（已停用的实例不再收发消息）。"), m.To)
		}
	} else if cliTo != "" {
		if m.To, err = a.memberRef(t, cliTo); err != nil {
			return err
		}
	} else if t.role(m.To) == nil {
		return a.fail(L("编组 %s 没有在册成员 %s（已停用的实例不再收发消息）。"), t.TeamID, m.To)
	}
	if m.To == from {
		return a.fail(L("不能发给自己（%s）。"), from)
	}
	m.Via = ""
	if from != m.From {
		m.Via = from
	}
	// 转交会追加 relayed_by，收件人也可能改变：按最终消息头检查，超限不投递。
	if err := a.checkHeader(*m); err != nil {
		return err
	}
	return a.finishSend(t, sub, m, m.Via == "" && m.Fields["reply"] == "sync", "", nil)
}

// Rows in one ledger can share a timestamp. Use append order to distinguish a
// fast reply during a successful prompt from one preceding a later retry.
type ledgerMessage struct {
	message
	registered, lastRow, deliveredFrom int
}

func indexLedger(rows []message) (map[string]ledgerMessage, []string, []ledgerMessage) {
	last := make(map[string]ledgerMessage)
	var order []string
	for i, m := range rows {
		row := i + 1
		entry := last[m.Req]
		if entry.registered == 0 {
			entry.registered = row
			order = append(order, m.Req)
		}
		if entry.To != m.To {
			entry.deliveredFrom = 0
		}
		// A synchronous answer is already returned to its requester when recorded.
		// Replaying it later must not move that answer to another recovery cycle.
		syncAnswer := m.Delivery == "SYNC" && m.Fields["status"] != "" && last[m.Fields["responds_to"]].Fields["reply"] == "sync"
		if (m.Delivery == "SENT" || syncAnswer) && entry.deliveredFrom == 0 {
			entry.deliveredFrom = row
			if entry.To == m.To && entry.Delivery == "UNKNOWN" && entry.Note == "in-flight" {
				entry.deliveredFrom = entry.lastRow
			}
		}
		entry.message, entry.lastRow = m, row
		last[m.Req] = entry
	}
	// Keep the display in registration order, but apply transitions where the
	// successful attempt began. Retrying an old report cannot backdate its effect.
	var delivered []ledgerMessage
	for i, m := range rows {
		entry := last[m.Req]
		if (entry.Delivery == "SENT" && entry.deliveredFrom == i+1) ||
			(entry.Delivery == "SYNC" && entry.registered == i+1) {
			delivered = append(delivered, entry)
		}
	}
	return last, order, delivered
}

func (report ledgerMessage) answers(request message, allowLegacyDone bool) bool {
	version := report.Fields["handoff"]
	// Direct legacy DONEs can omit the version. A report consuming a resume must match it.
	// A request without handoff (Owner review requests usually carry none, while an Advisor
	// reply must) is not version-filtered; a versioned request is still compared strictly.
	versionOK := request.Fields["handoff"] == "" || version == request.Fields["handoff"] || (allowLegacyDone && version == "" && report.Fields["status"] == "DONE")
	return report.From == request.To && report.To == request.From &&
		versionOK &&
		(report.Delivery == "SENT" || (report.Delivery == "SYNC" && request.Fields["reply"] == "sync"))
}

// replyState 推导单个请求的答复状态：从给定初态出发，按已送达的回报、替代、取消与停点逐行推进。
// 纯函数，只读台账行；rows 为本台账已送达行，跨编组请求由调用方给出 state 并传 nil。
func replyState(req string, last map[string]ledgerMessage, rows []ledgerMessage, state string) string {
	state, _ = replyStateResume(req, last, rows, state)
	return state
}

// replyStateResume 同 replyState，并返回等待中的停点所对应的已消费恢复控制（无则为零值）。
func replyStateResume(req string, last map[string]ledgerMessage, rows []ledgerMessage, state string) (string, ledgerMessage) {
	m := last[req].message
	cancel, event := "", ""
	var resume ledgerMessage
	for _, row := range rows {
		other, x := row.Req, row.Fields
		if x["responds_to"] == req && x["status"] != "" {
			// 无消费字段的旧式恢复仍可回报。带消费字段的回报必须命中已送达的本轮控制。
			linked := x["resume_req"] != "" || x["resumes"] != "" || resume.Fields["execution_request"] != ""
			if !row.answers(m, resume.Req == "") || state != "WAITING" ||
				row.registered < max(last[req].deliveredFrom, resume.deliveredFrom) ||
				(linked && (resume.Req == "" || x["resume_req"] != resume.Req || x["resumes"] != resume.Fields["resumes"])) {
				continue
			}
		}
		switch {
		case state == "REPLIED" || state == "SUPERSEDED" || state == "CANCELLED":
		case x["replaces"] == req:
			state = "SUPERSEDED"
		case x["cancels"] == req:
			cancel = other
		case cancel != "" && x["responds_to"] == cancel && x["status"] == "DONE" && row.answers(last[cancel].message, true):
			state = "CANCELLED"
		case x["responds_to"] == req && x["status"] == "DONE":
			state = "REPLIED"
		case x["responds_to"] == req && x["status"] == "BLOCKED":
			state, event = "BLOCKED", other
		case x["responds_to"] == req && x["status"] == "CONTEXT_READY":
			state, event = "PAUSED", other
		case event != "" && x["status"] == "" && x["resumes"] == event &&
			row.registered >= last[event].deliveredFrom && row.Delivery == "SENT" && kindOf(row.From) == "owner" && row.To == m.To &&
			x["handoff"] == m.Fields["handoff"] && (x["execution_request"] == "" || x["execution_request"] == req):
			state, event, resume = "WAITING", "", row
		}
	}
	return state, resume
}

// taskReport 是一个任务的只读视图：statusTasks 打印，同仓编组汇总只读其计数。
type taskReport struct {
	name     string
	messages int
	open     int
	lines    []string
	hints    map[int]string
}

// taskReports 按台账推导未答复请求与未送达消息。只读，是给人和压缩后的角色看的线索；
// 请求是否结清仍由各角色按协议裁决。hints 挂在状态行之后，不计入 open：open 只统计等待、阻塞、停点与未送达的请求。
func (a *app) taskReports(t *Team) []taskReport {
	binding := map[string]string{} // 收件人 -> 绑定标签，一次 status 只对每个收件人查一次
	var out []taskReport
	for _, k := range a.listTasks(t) {
		last, order, delivered := indexLedger(readLedger(filepath.Join(t.TaskDir, k.name)))
		if len(order) == 0 {
			continue
		}
		var lines []string
		hints := map[int]string{}
		for _, req := range order {
			m := last[req].message
			if m.Delivery == "NOT_SENT" || m.Delivery == "UNKNOWN" {
				lines = append(lines, fmt.Sprintf("    %-8s %s %s→%s %s", m.Delivery, req, m.From, m.To, m.Title))
				hints[len(lines)-1] = a.resendHint(t, filepath.Join(t.TaskDir, k.name), req, m)
			}
			// 确证没送出去的请求只列为未送达，不再同时算作等待答复。
			if m.Fields["reply"] == "" || m.Delivery == "NOT_SENT" || (m.Fields["status"] == "" && m.Fields["resumes"] != "") {
				continue
			}
			state := "WAITING"
			rows := delivered
			if isCross(m.To) {
				// 跨编组回复不在本台账：只认收件箱里已送达的 DONE / BLOCKED。
				state = crossReplyState(t, req, m.To)
				rows = nil
			}
			state = replyState(req, last, rows, state)
			if state == "WAITING" || state == "BLOCKED" || state == "PAUSED" {
				lines = append(lines, fmt.Sprintf("    %-8s %s %s→%s %s", state, req, m.From, m.To, m.Title))
				// 收件人绑定失配时其回报会被发送端拒绝，WAITING 因此永远不会结清；提示不计入 open。
				if state == "WAITING" {
					if h := a.bindingHint(t, m.To, binding); h != "" {
						hints[len(lines)-1] = h
					}
				}
			}
		}
		out = append(out, taskReport{name: k.name, messages: len(order), open: len(lines), lines: lines, hints: hints})
	}
	return out
}

func (a *app) statusTasks(t *Team) {
	for _, r := range a.taskReports(t) {
		a.outf("  task %s: messages=%d open=%d\n", r.name, r.messages, r.open)
		for i, l := range r.lines {
			a.outf("%s\n", l)
			if h, ok := r.hints[i]; ok {
				a.outf("      %s\n", h)
			}
		}
	}
	a.statusInbox(t)
}

func (a *app) bindingHint(t *Team, to string, cache map[string]string) string {
	tt, key, _ := a.recipient(t, to)
	if tt == nil || tt.role(key) == nil {
		return ""
	}
	r := tt.role(key)
	label, ok := cache[to]
	if !ok {
		label, _ = a.rebindRoleBinding(r)
		cache[to] = label
	}
	// 只提示 candidate：unverified 还包括宿主不可达、观测失败，那不是绑定问题，提示只会增加噪声。
	if label != "candidate" {
		return ""
	}
	return fmt.Sprintf(L("收件人 %s 绑定失配（binding=%s）：其回报会被发送端拒绝；运行 %s rebind --team %s --preflight 核对"),
		to, label, a.cliPrefix(), tt.TeamID)
}

// 未送达消息的补投提示。补投者取台账末行的 Via（转交者），否则取原发件人：resend 以当前 pane 解析发件人，
// 非原作者即记为转交；沿用末行 Via，以保留上一次转交的身份。只提示，不自动补投。
// fillResumeFields 补齐恢复后回报漏带的 resume_req / resumes。仅当原请求按已送达台账正等待一次已消费、带 execution_request 的恢复控制，
// 且本消息方向（原收件人回给原发件人）与交接版本相符时生效；空缺字段取该控制的值，显式给出不同值则报错、不写消息。
func (a *app) fillResumeFields(sub string, fields map[string]string, from, to string) error {
	req := fields["responds_to"]
	if req == "" || fields["status"] == "" || isCross(to) {
		return nil
	}
	last, _, delivered := indexLedger(readLedger(sub))
	orig, ok := last[req]
	if !ok || orig.To != from || orig.From != to || (orig.Fields["handoff"] != "" && fields["handoff"] != orig.Fields["handoff"]) {
		return nil
	}
	state, resume := replyStateResume(req, last, delivered, "WAITING")
	if state != "WAITING" || resume.Req == "" || resume.Fields["execution_request"] == "" {
		return nil
	}
	want := map[string]string{"resume_req": resume.Req, "resumes": resume.Fields["resumes"]}
	for _, key := range []string{"resume_req", "resumes"} {
		switch got := fields[key]; {
		case got == "":
			if want[key] != "" {
				fields[key] = want[key]
			}
		case got != want[key]:
			return a.fail(L("恢复字段不一致：%s 应为 %s，收到 %s；未发送。"), key, want[key], got)
		}
	}
	return nil
}

func lastRow(sub, req string) *message {
	var m *message
	for _, e := range readLedger(sub) {
		if e.Req == req {
			e := e
			m = &e
		}
	}
	return m
}

func identCopy(i *Ident) *Ident {
	if i == nil {
		return nil
	}
	c := *i
	return &c
}

// 观测身份是否仍是冻结目标：session 为空的目标只接受 fillSession 的单向补全。
func sameTarget(target, got Ident) bool {
	if target.Session == "" {
		_, ok := fillSession(target, got)
		return ok || got == target
	}
	return got == target
}

// 在册身份与冻结目标兼容：任一方 session 为空时允许另一方是它的单向补全（send 不写编组状态，在册值可能一直为空）。
func rosterMatches(target, roster Ident) bool {
	return sameTarget(target, roster) || sameTarget(roster, target)
}

// 指令仍有效：它本身、它关联的执行请求（execution_request / resumes / responds_to）都没有出现在任何一行的
// cancels / replaces / invalidates 中。尚未送达的取消也算：后台补投不得抢在取消之前补发。
func requestLive(ledger []message, m message) bool {
	return requestLiveWith(deadRequests(ledger), m)
}

// deadRequests 收集台账中已被取消、替代或失效的请求号；一次构造，多次判定时复用。
func deadRequests(ledger []message) map[string]bool {
	dead := map[string]bool{}
	for _, e := range ledger {
		for _, k := range []string{"cancels", "replaces", "invalidates"} {
			for _, v := range strings.Split(e.Fields[k], ",") {
				if v != "" {
					dead[v] = true
				}
			}
		}
	}
	return dead
}

func requestLiveWith(dead map[string]bool, m message) bool {
	if dead[m.Req] {
		return false
	}
	for _, k := range []string{"execution_request", "resumes", "responds_to"} {
		// 跨编组回复的 responds_to 指向对方编组的请求号，不能用本组台账的 dead 集合判定。
		if k == "responds_to" && isCross(m.To) {
			continue
		}
		if v := m.Fields[k]; v != "" && dead[v] {
			return false
		}
	}
	return true
}

// awaitingUserCap 是后台补投等待“收件人在等用户答复”的累计硬上限；这段等待不消耗 --wait-idle 额度。测试可改小。
var awaitingUserCap = 24 * time.Hour

// waitState 记录补投的等待期限：awaiting 期间 deadline 顺延，累计 awaited 不得超过 awaitingUserCap。
type waitState struct {
	deadline time.Time
	awaited  time.Duration
}

const (
	maxWaitIdle = 60 * time.Minute
	attemptWait = 4 * time.Minute // 覆盖首次发送最多 60 秒的空闲等待与 120 秒的同步等待
)

// autoResend：后台等收件人空闲后补投一条确认未送达的消息。只处理 NOT_SENT；已送达即退出，结果不明停下。
// 等待在锁外：working 用 agent wait，idle 但处于压缩窗口时轮询压缩锁；deadline 只约束提交之前。
func (a *app) autoResend(t *Team, from, req string, d time.Duration, explicitFrom bool) error {
	task, inst, _ := strings.Cut(req, "/")
	if !msgIDRe.MatchString(inst) {
		return a.fail(L("--resend 须为完整请求号（如 op_x/W1-003）：%s"), req)
	}
	sub, _, err := a.taskSubdir(t, task, false)
	if err != nil {
		return err
	}
	ws := &waitState{deadline: time.Now().Add(d)}
	if m := lastRow(sub, req); m != nil && isCross(m.To) {
		if err := a.crossResendGuard(t, m, explicitFrom); err != nil {
			return err
		}
	}
	for {
		m := lastRow(sub, req)
		switch {
		case m == nil || m.File != filepath.Join(sub, inst+".md") || !readableFile(m.File):
			return a.fail(L("台账中没有可重投的消息：%s"), req)
		case m.Delivery == "SENT":
			a.outf("req=%s delivery=SENT to=%s file=%s\n", m.Req, m.To, m.File)
			a.outf("%s", L("已送达，结束等待。\n"))
			return nil
		case m.Delivery != "NOT_SENT":
			return a.fail(L("请求 %s 的最后结果为 %s，不自动补投：先按 status 提示核对。"), req, m.Delivery)
		case m.Target == nil:
			return a.fail(L("请求 %s 没有冻结的收件人身份（旧台账），不自动补投：按 status 提示人工核对后再 --resend。"), req)
		case !requestLive(readLedger(sub), *m):
			return a.fail(L("请求 %s 或其关联的执行请求已被取消、替代或失效，不再补投。"), req)
		}
		if isCross(m.To) && from != m.From {
			return a.fail(L("跨编组消息只能由原发件人 %s 补投。"), m.From)
		}
		tt, key, reason := a.recipient(t, m.To)
		if tt == nil {
			return a.fail("%s", reason)
		}
		if tt.role(key) == nil || tt.role(key).Identity == nil {
			return a.fail(L("收件人 %s 未在册（已停用的实例不再收发消息）。"), m.To)
		}
		r := tt.role(key)
		if g, ok := parseEngine(r.Engine); !ok || !g.caps().idle {
			return a.fail(L("%s 的引擎（%s）空闲状态不可靠，不能后台自动补投：等它空闲后人工 --resend。"), m.To, r.Engine)
		}
		if !rosterMatches(*m.Target, *r.Identity) {
			return a.fail(L("%s 的在册身份与首次发送时不同（可能已重绑），不自动补投：按 status 提示人工核对。"), m.To)
		}
		if senderDriftPending(t, sub, req) {
			return a.fail("%s", a.driftText(t, L("发件人"), m.From))
		}
		if from == m.From && m.Sender != nil && !rosterMatches(*m.Sender, *t.role(from).Identity) {
			return a.fail(L("发件人 %s 的身份与首次发送时不同，不自动补投。"), from)
		}
		if why := a.waitRecipient(r, *m.Target, ws); why != "" {
			return a.fail(L("未投递（%s）：等待收件人空闲未成功，消息保留为 NOT_SENT。"), why)
		}
		release, ok := a.lockAttempt(t, req, time.Until(ws.deadline))
		if !ok {
			return a.fail(L("未投递（%s）：等待收件人空闲未成功，消息保留为 NOT_SENT。"), "attempt_busy")
		}
		// 锁内重读：首次发送或另一个补投可能刚结束。
		m = lastRow(sub, req)
		if m.Delivery != "NOT_SENT" || !requestLive(readLedger(sub), *m) {
			release()
			continue
		}
		// 等待期间收件人可能被移除、down 或重绑：锁内按最新编组状态核对准入、可投递与身份兼容，变化即停止，不以新身份投递。
		if cur, curKey, why := a.recipient(t, m.To); why != "" {
			release()
			return a.fail(L("未投递（%s）：收件人在等待期间已变化，消息保留为 NOT_SENT。"), why)
		} else if cr := cur.role(curKey); cr == nil || !cr.deliverable() || !rosterMatches(*m.Target, *cr.Identity) {
			release()
			return a.fail(L("未投递（%s）：收件人在等待期间已变化，消息保留为 NOT_SENT。"), "identity_changed")
		}
		m.Via = ""
		if from != m.From {
			m.Via = from
		}
		if err := a.checkHeader(*m); err != nil {
			release()
			return err
		}
		m.Delivery, m.Note = a.deliver(t, sub, m, false)
		err := a.settleSend(t, sub, m)
		release()
		if err != nil {
			return err
		}
		if m.Delivery == "NOT_SENT" && time.Now().Before(ws.deadline) && (m.Note == "codex_active" || m.Note == "input_draft_or_unknown" || m.Note == "awaiting_user" || a.recipientBusy(r, *m.Target)) {
			continue // 取锁与提交之间收件人又忙了或进入压缩：仍在期限内就继续等
		}
		return a.reportSend(t, m, false)
	}
}

// waitRecipient 在锁外等收件人可接收输入；返回非空表示放弃的原因。
// 收件人停在“等用户答复”的对话框时低频轮询，这段时间不消耗 deadline（顺延），只受 awaitingUserCap 约束。
func (a *app) waitRecipient(r *Role, target Ident, ws *waitState) string {
	awaitUser := func() string {
		if ws.awaited >= awaitingUserCap {
			return "timeout"
		}
		step := min(max(10*a.poll, 100*time.Millisecond), awaitingUserCap-ws.awaited)
		sleepFor(step)
		ws.awaited += step
		ws.deadline = ws.deadline.Add(step)
		return ""
	}
	for {
		switch {
		case a.interrupted():
			return "interrupted"
		case !time.Now().Before(ws.deadline):
			return "timeout"
		}
		active, _, err := a.compactionState(target)
		if err != nil {
			return "compaction_state_unreadable"
		}
		deadline := ws.deadline
		o, found := a.rt.Agent(a.addr(r))
		switch {
		case !found:
			return "recipient_not_found"
		case !sameTarget(target, identOf(o)):
			return "identity_changed"
		case active:
			// 压缩窗口内角色多半是 idle，agent wait 会立即返回，只能轮询锁。
			sleepFor(2 * a.poll)
		case o.Status == "idle" || o.Status == "done":
			reason := a.nativeInputVeto(o, identOf(o))
			if reason == "" {
				reason = a.composerVeto(identOf(o))
			}
			switch reason {
			case "awaiting_user":
				if why := awaitUser(); why != "" {
					return why
				}
			case "codex_active", "input_draft_or_unknown":
				sleepFor(min(time.Until(deadline), max(2*a.poll, 100*time.Millisecond)))
			default:
				return reason
			}
		case o.Status == "working":
			ms := min(time.Until(deadline), time.Minute).Milliseconds()
			a.rt.Wait(a.addr(r), time.Duration(ms)*time.Millisecond)
		case o.Status == "blocked" && a.awaitingUserScreen(identOf(o)):
			if why := awaitUser(); why != "" {
				return why
			}
		default: // blocked / unknown：等它自己变化，不代答
			// --until 若包含当前状态会立即满足而忙循环，故排除当前状态。
			ms := min(time.Until(deadline), time.Minute).Milliseconds()
			var until []string
			for _, s := range []string{"idle", "working", "blocked", "done", "unknown"} {
				if s != o.Status {
					until = append(until, s)
				}
			}
			start := time.Now()
			if !a.rt.Wait(a.addr(r), time.Duration(ms)*time.Millisecond, until...) && time.Since(start) < time.Second {
				// 旧 herdr 可能不认 --until 而立即失败：退回轮询，避免忙循环。
				sleepFor(min(time.Until(deadline), 5*time.Second))
			}
		}
	}
}

func (a *app) recipientBusy(r *Role, target Ident) bool {
	if active, _, _ := a.compactionState(target); active {
		return true
	}
	o, ok := a.rt.Agent(a.addr(r))
	return ok && sameTarget(target, identOf(o)) && o.Status == "working"
}

func (a *app) resendHint(t *Team, sub, req string, m message) string {
	resender := m.From
	if m.Via != "" {
		resender = m.Via
	}
	tt, key, _ := a.recipient(t, m.To)
	if resender == m.To || t.role(resender) == nil || tt == nil || tt.role(key) == nil {
		return fmt.Sprintf(L("无法直接补投（%s → %s），由 Owner 按协议处理。"), resender, m.To)
	}
	if r := tt.role(key); !r.deliverable() {
		// 未初始化可由 init 解决；已初始化而 stale 或身份缺失，需 Owner 核对，不属于成员自行处理。
		if !r.Inited {
			return fmt.Sprintf(L("收件人 %s 未完成初始化：先完成 init，再重跑 status 按提示处理。"), m.To)
		}
		return fmt.Sprintf(L("收件人 %s 身份待核对：由 Owner 核对身份并按协议处理。"), m.To)
	}
	if senderDriftPending(t, sub, req) {
		return fmt.Sprintf(L("发件人 %s 会话 ID 已漂移，重绑前任何人都不能补投：先运行 %s rebind --team %s --preflight 核对并重绑，再在 %s 的 pane 中运行 %s send --team %s --resend %s"), m.From, a.cliPrefix(), t.TeamID, m.From, a.cliPrefix(), t.TeamID, posixQuote(req))
	}
	if m.Delivery == "UNKNOWN" {
		return fmt.Sprintf(L("先确认原 send 已结束并重跑 status；仍为 UNKNOWN 时用 herdr agent read %s 核对 %s 是否已送达，确认未送达再在 %s 的 pane 中运行 %s send --team %s --resend %s"),
			tt.role(key).Name, req, resender, a.cliPrefix(), t.TeamID, posixQuote(req))
	}
	// NOT_SENT 也可能在途（send 正等待忙碌收件人），先确认原 send 已结束，避免与之双投。
	return fmt.Sprintf(L("先确认原 send 已结束并重跑 status；仍为 NOT_SENT 时在 %s 的 pane 中运行 %s send --team %s --resend %s"), resender, a.cliPrefix(), t.TeamID, posixQuote(req))
}
