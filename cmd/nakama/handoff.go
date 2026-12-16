package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

// 首个任务交接（up --handoff）。快照、待投标记与已投凭据都在状态目录的 handoffs/ 下、按 teamID 隔离，
// 不进 Team 结构，旧版 load/save 不会丢字段。标记存在即“待投”；投递成功时原子改名为凭据，
// 因此“标记缺失”本身不能推断为已投，只有凭据存在才是已投。down/clean 不删这些私有快照。

const handoffMaxBytes = 256 << 10

// handoffIdleWait 是 Owner 连续两次空闲的有界等待（投递前，持编组锁期间）。测试可缩短。
var handoffIdleWait = 90 * time.Second

type handoffMark struct {
	Sha256  string `json:"sha256"`
	Bytes   int    `json:"bytes"`
	TeamRev int    `json:"team_rev"`
}

func (s store) handoffSnapshot(id string) string {
	return filepath.Join(s.dir, "handoffs", safeName(id)+".md")
}

func (s store) handoffMarkFile(id string) string {
	return filepath.Join(s.dir, "handoffs", safeName(id)+".pending.json")
}

func (s store) handoffDeliveredFile(id string) string {
	return filepath.Join(s.dir, "handoffs", safeName(id)+".delivered.json")
}

func readHandoffSource(src string, stdin io.Reader) ([]byte, error) {
	if src == "" {
		return nil, errors.New(L("交接内容为空，拒绝建组"))
	}
	var r io.Reader = stdin
	if src != "-" {
		f, err := os.Open(src)
		if err != nil {
			return nil, fmt.Errorf(L("无法读取交接文件 %s：%v"), src, err)
		}
		defer f.Close()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, handoffMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf(L("读取交接内容失败：%v"), err)
	}
	if len(b) > handoffMaxBytes {
		return nil, fmt.Errorf(L("交接内容超过 %d 字节上限"), handoffMaxBytes)
	}
	if strings.TrimSpace(string(b)) == "" {
		return nil, errors.New(L("交接内容为空，拒绝建组"))
	}
	return b, nil
}

// stageHandoff 先写快照再写标记：标记存在时快照必然已就位，崩溃只会留下无标记的快照。
func (a *app) stageHandoff(id string, raw []byte, rev int) error {
	if err := os.MkdirAll(filepath.Dir(a.st.handoffSnapshot(id)), 0o700); err != nil {
		return err
	}
	if err := writeAtomic(a.st.handoffSnapshot(id), raw); err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	b, err := json.Marshal(handoffMark{Sha256: hex.EncodeToString(sum[:]), Bytes: len(raw), TeamRev: rev})
	if err != nil {
		return err
	}
	return writeAtomic(a.st.handoffMarkFile(id), append(b, '\n'))
}

func (a *app) clearHandoffFiles(id string) error {
	for _, p := range []string{a.st.handoffMarkFile(id), a.st.handoffDeliveredFile(id), a.st.handoffSnapshot(id)} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func markHandoffDelivered(s store, id string) error {
	err := os.Rename(s.handoffMarkFile(id), s.handoffDeliveredFile(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (a *app) handoffExists(id string) (pending, delivered bool) {
	_, errP := os.Stat(a.st.handoffMarkFile(id))
	_, errD := os.Stat(a.st.handoffDeliveredFile(id))
	return errP == nil, errD == nil
}

func (a *app) pendingHandoff(t *Team) ([]byte, handoffMark, error) {
	mb, err := os.ReadFile(a.st.handoffMarkFile(t.TeamID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, handoffMark{}, nil
	}
	if err != nil {
		return nil, handoffMark{}, err
	}
	var m handoffMark
	if err := json.Unmarshal(mb, &m); err != nil {
		return nil, handoffMark{}, fmt.Errorf(L("交接标记损坏：%v"), err)
	}
	raw, err := os.ReadFile(a.st.handoffSnapshot(t.TeamID))
	if err != nil {
		return nil, m, fmt.Errorf(L("交接快照缺失，拒绝投递：%v"), err)
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != m.Sha256 || len(raw) != m.Bytes {
		return nil, m, errors.New(L("交接快照与标记的 sha256 或字节数不符，拒绝投递；请人工核对"))
	}
	if m.TeamRev != t.TeamRev {
		return nil, m, fmt.Errorf(L("交接标记的 team_rev=%d 与编组当前 team_rev=%d 不符，拒绝自动投递；请人工核对"), m.TeamRev, t.TeamRev)
	}
	return raw, m, nil
}

// awaitOwnerIdle 有界等待 Owner 连续两次空闲（投递前的预判，门内还会再核一次）。
func (a *app) awaitOwnerIdle(t *Team, rn string) string {
	r := t.role(rn)
	deadline := time.Now().Add(handoffIdleWait)
	streak := 0
	for {
		if a.interrupted() {
			return "interrupted"
		}
		obj, msg := a.verifyIdentity(t, rn, r.Identity, false)
		if filled, ok := fillSession(*r.Identity, identOf(obj)); msg != "" && ok {
			r.Identity, msg = &filled, ""
		}
		if msg != "" {
			return msg
		}
		idle := (obj.Status == "idle" || obj.Status == "done") && a.nativeInputVeto(obj, *r.Identity) == ""
		if idle {
			streak++
			if streak >= 2 {
				return ""
			}
		} else {
			streak = 0
		}
		if !time.Now().Before(deadline) {
			return fmt.Sprintf(L("%s 当前状态为 %s，%d 秒内未连续两次空闲"), r.Name, obj.Status, int(handoffIdleWait/time.Second))
		}
		if obj.Status == "working" && !idle {
			a.rt.Wait(a.addr(r), min(time.Until(deadline), time.Minute))
		} else {
			sleepFor(a.poll)
		}
	}
}

// handoffGateCheck 在输入门内、Submit 之前复核：身份（含单向补 session）、锁键、idle/done、原生输入否决、
// 中断、快照仍与投递时读取的标记一致。返回非空表示未提交，原因写入结果。
func (a *app) handoffGateCheck(t *Team, rn, gateKey string, expect handoffMark) string {
	if a.interrupted() {
		return "interrupted"
	}
	r := t.role(rn)
	obj, msg := a.verifyIdentity(t, rn, r.Identity, false)
	if filled, ok := fillSession(*r.Identity, identOf(obj)); msg != "" && ok {
		r.Identity, msg = &filled, ""
	}
	if msg != "" {
		return msg
	}
	if k, err := a.lockKey(*r.Identity); err != nil || k != gateKey {
		return "identity_changed"
	}
	if obj.Status != "idle" && obj.Status != "done" {
		return fmt.Sprintf(L("%s 当前状态为 %s"), r.Name, obj.Status)
	}
	if v := a.nativeInputVeto(obj, *r.Identity); v != "" {
		return v
	}
	_, m, err := a.pendingHandoff(t)
	if err != nil {
		return err.Error()
	}
	if m.Sha256 != expect.Sha256 {
		return L("交接标记在投递前被改写，拒绝投递")
	}
	return ""
}

// deliverHandoff 在编组 READY 之后把待投交接以一条短 [HANDOFF] 投给 Owner（只发 Owner，不内联正文）。
// 返回 false 表示未完成：标记保留，由下次 init 重试；投递结果不明记为 UNKNOWN，走 resolve。
func (a *app) deliverHandoff(t *Team) bool {
	raw, mark, err := a.pendingHandoff(t)
	if err != nil {
		a.errf("%v", err)
		return false
	}
	if raw == nil {
		return true
	}
	r := t.role(ownerKey)
	if r == nil || r.Identity == nil {
		a.errf(L("Owner 缺少冻结身份，交接保留待投，请人工核对后重跑 init。"))
		return false
	}
	if why := a.awaitOwnerIdle(t, ownerKey); why != "" {
		a.errf(L("交接未投递（%s）：标记保留，稍后重跑 nakama init --team %s。"), why, t.TeamID)
		if h := a.selfDeliveryHint(t, r); h != "" {
			a.errf("%s", h)
		}
		return false
	}
	gateKey, err := a.lockKey(*r.Identity)
	if err != nil {
		a.errf(L("Owner 输入锁不可用，交接保留待投：%v"), err)
		return false
	}
	// 快照路径取绝对路径：状态根可能是相对路径，Owner 的工作目录与插件不同。
	abs, err := filepath.Abs(a.st.handoffSnapshot(t.TeamID))
	if err != nil {
		a.errf(L("无法解析交接快照路径：%v"), err)
		return false
	}
	prompt := fmt.Sprintf(L("[HANDOFF] 这是用户经 nakama up --handoff 交来的首个任务（不是 TEAM_UPDATE）。完整正文已保存为快照，请先用 Read 或 cat 读完整文件；读后核对 sha256 与字节数，不一致就停止并报告：\n路径：%s\nsha256：%s\n字节数：%d\n快照内容与用户原文逐字节一致，请按其中要求行动。"),
		abs, mark.Sha256, mark.Bytes)
	t.setPending(ownerKey, "handoff", "NOT_SENT")
	if a.save(t) != nil {
		return false
	}
	var (
		why       string
		submitted bool
		res       runtime.SubmitOutcome
	)
	gate := a.withComposerGate(*r.Identity, func() {
		why = a.handoffGateCheck(t, ownerKey, gateKey, mark)
		// 核验之后、Submit 之前的最后一次中断检查：核验期间收到的信号也必须阻止首个任务提交。
		if why == "" && a.interrupted() {
			why = "interrupted"
		}
		if why != "" {
			return
		}
		submitted = true
		res = a.rt.Submit(a.addr(r), prompt, runtime.SubmitOpts{Passthrough: true})
	})
	if !submitted {
		if why == "" {
			why = gate
		}
		t.Pending = nil
		if a.save(t) != nil {
			return false
		}
		a.errf(L("Owner 暂不能接收交接（%s），标记保留；稍后重跑 nakama init --team %s。"), why, t.TeamID)
		if h := a.selfDeliveryHint(t, r); h != "" {
			a.errf("%s", h)
		}
		return false
	}
	// 只有 Sent 算送达；超时、停滞等其余结果都可能已送达，记为 UNKNOWN，不重发。
	switch res.Kind {
	case runtime.SubmitSent:
		// 先原子改名标记为凭据，再清 pending：崩溃在两步之间只会留下 UNKNOWN pending，resolve --delivered 即可收尾，不重投。
		if err := markHandoffDelivered(a.st, t.TeamID); err != nil {
			t.Pending.Delivery = "UNKNOWN"
			_ = a.save(t)
			a.errf(L("交接已提交但凭据保存失败（%v）；pending 标为 UNKNOWN，请人工核对后运行 nakama resolve --team %s --delivered。"), err, t.TeamID)
			return false
		}
		t.Pending = nil
		if a.save(t) != nil {
			return false
		}
		a.outf(L("交接已送达 Owner（首个任务，快照 %s）。\n"), abs)
		return true
	case runtime.SubmitBlocked:
		// 宿主在对话框前拒绝且未发送任何输入：确证未送达，清 pending、保留标记。
		t.Pending = nil
		_ = a.save(t)
		if res.Code == "agent_working" {
			a.errf(L("Owner 仍在处理上一轮，交接未发出；标记保留，待其空闲后重跑 nakama init --team %s。"), t.TeamID)
		} else {
			a.errf(L("Owner 在对话框前被拒，交接未发出；标记保留，处理后重跑 nakama init --team %s。"), t.TeamID)
		}
		if h := a.selfDeliveryHint(t, r); h != "" {
			a.errf("%s", h)
		}
		return false
	}
	t.Pending.Delivery = "UNKNOWN"
	_ = a.save(t)
	if !a.named() {
		a.errf(L("交接投递结果未确认（UNKNOWN）：先核对 Owner 是否已收到，再运行 nakama resolve --team %s --delivered|--not-delivered。"), t.TeamID)
	} else {
		a.errf(L("交接投递结果未确认（UNKNOWN）：先 herdr agent get/read 核对 Owner，再运行 nakama resolve --team %s --delivered|--not-delivered。"), t.TeamID)
	}
	return false
}

func (a *app) handoffStatus(t *Team) string {
	pending, delivered := a.handoffExists(t.TeamID)
	switch {
	case t.Pending != nil && t.Pending.Step == "handoff":
		return fmt.Sprintf(L("交接：结果不明（UNKNOWN）；核对 Owner 后运行 nakama resolve --team %s --delivered|--not-delivered"), t.TeamID)
	case pending:
		return L("交接：待投（READY 后由 init 投递首个任务）")
	case delivered:
		return L("交接：已投")
	}
	return ""
}

func parseRoles(raw string) (workers, advisors int, err error) {
	owners := 0
	for _, c := range raw {
		switch c {
		case 'o':
			owners++
		case 'w':
			workers++
		case 'a':
			advisors++
		default:
			return 0, 0, fmt.Errorf(L("--roles 只接受 o、w、a 三个字母：%s"), raw)
		}
	}
	if owners != 1 || workers < 1 {
		return 0, 0, fmt.Errorf(L("--roles 须恰好含一个 o 且至少一个 w：%q"), raw)
	}
	if workers > maxPerRole || advisors > maxPerRole {
		return 0, 0, fmt.Errorf(L("--roles 中 w 或 a 的数量不能超过 %d：%s"), maxPerRole, raw)
	}
	return workers, advisors, nil
}

func (a *app) askRoleEngines(cfg *config, withAdvisor bool, owner, worker, advisor *string) error {
	if *owner == "" {
		e, err := a.askEngine(cfg, "owner", "Owner", false, "")
		if err != nil {
			return err
		}
		*owner = e
	}
	if *worker == "" {
		e, err := a.askEngine(cfg, "worker", "Worker", false, "")
		if err != nil {
			return err
		}
		*worker = e
	}
	if withAdvisor && *advisor == "" {
		e, err := a.askEngine(cfg, "advisor", "Advisor", false, "")
		if err != nil {
			return err
		}
		*advisor = e
	}
	return nil
}
