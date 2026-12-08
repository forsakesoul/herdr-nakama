package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/forsakesoul/herdr-nakama/internal/runtime/orca"
)

// bindTeam 按 --team 给出的 id 定位编组所属的运行时，并把 a.st / a.rt 指向它。
// 必须先于该 id 的任何锁、exists、load：锁目录跟随 a.st。
// NAKAMA_RUNTIME=herdr|orca 显式指定时只查该运行时；未设置时只在 Orca 存在则用 Orca，两边同名则要求消歧，
// 只在 Herdr 存在或都不存在则保持 Herdr（后续沿用现有 notFound 文案）。
func (a *app) bindTeam(id string) error {
	hs := a.st.base()
	ost := hs.orca()
	useOrca := a.useOrca
	switch rt := os.Getenv("NAKAMA_RUNTIME"); rt {
	case "herdr":
		a.st = hs
	case "orca":
		useOrca()
	case "":
		inH, inO := hs.exists(id), ost.exists(id)
		switch {
		case inH && inO:
			return a.fail(L("编组 %s 同时存在于 Herdr 与 Orca 的状态目录；请用 NAKAMA_RUNTIME=herdr 或 NAKAMA_RUNTIME=orca 消歧。"), id)
		case inO:
			useOrca()
		default:
			a.st = hs
		}
	default:
		return a.fail(L("NAKAMA_RUNTIME 取值无效：%s（只能是 herdr 或 orca）"), rt)
	}
	return nil
}

func (a *app) useOrca() {
	a.st = a.st.base().orca()
	a.rt = orca.New(a.stdout, a.stderr)
	a.callerDone = false
}

func (a *app) isOrca() bool { return a.st.runtime == "orca" }

// addr 是成员在宿主里的寻址：Herdr 用角色名；Orca 没有可重命名的名字，用已核实的 terminal handle（§4.8 稳定 ref 直投）。
func (a *app) addr(r *Role) string {
	if a.isOrca() {
		return string(r.Pane)
	}
	return r.Name
}

// manualLaunch：该引擎是否经 pane run 手动启动、init 时首次冻结身份。Orca 下所有引擎都是，且不改名。
func (a *app) manualLaunch(g engine) bool { return a.isOrca() || g.needsRename() }

// callerPane 是调用者所在的宿主 pane：Herdr 读 HERDR_PANE_ID；Orca 用 Caller 读回核对后的 handle，核对失败视为拿不到。
func (a *app) callerPane() string {
	rt, ok := a.rt.(orca.Runtime)
	if !a.isOrca() || !ok {
		return os.Getenv("HERDR_PANE_ID")
	}
	if !a.callerDone {
		if self, err := rt.Caller(); err == nil {
			a.callerH = self.Handle
		}
		a.callerDone = true
	}
	return a.callerH
}

// selectHost：不带 --team、按 pane 定位的入口先调用，按 §6 在 Herdr 与 Orca 之间选择宿主。
// 没有任何上下文且未显式选择时，Orca 无从锚定调用者（不可达），结果必为 Herdr，保持现状（含其错误文案）。
func (a *app) selectHost() error {
	explicit := os.Getenv("NAKAMA_RUNTIME")
	var h, o ctxProbe
	h.present = os.Getenv("HERDR_PLUGIN_CONTEXT_JSON") != "" || os.Getenv("HERDR_PANE_ID") != ""
	o.present = os.Getenv("ORCA_TERMINAL_HANDLE") != ""
	if !h.present && !o.present && explicit == "" {
		return nil
	}
	// 显式选择时只核验所选一方，另一方的上下文与可达性无关。
	if h.present && explicit != "orca" {
		h.verified = a.herdrContextReadable()
	}
	if o.present && explicit != "herdr" {
		_, err := orca.New(a.stdout, a.stderr).Caller()
		o.verified = err == nil
	}
	which, err := selectRuntime(explicit, h, o, true, false)
	if err != nil {
		return a.fail("%v", err)
	}
	if which == "orca" {
		a.useOrca()
	}
	return nil
}

// forEachRuntime 对每个在场运行时的状态目录各执行一次 fn，期间 a.st / a.rt 指向该运行时，结束后恢复。
// NAKAMA_RUNTIME 已设置时只遍历所选运行时；非法取值直接报错。不带 --team 的 status 与 clean 用它列出两边的编组。
func (a *app) forEachRuntime(fn func() error) error {
	st, rt, done, h := a.st, a.rt, a.callerDone, a.callerH
	defer func() { a.st, a.rt, a.callerDone, a.callerH = st, rt, done, h }()
	hs := st.base()
	var order []string
	switch v := os.Getenv("NAKAMA_RUNTIME"); v {
	case "":
		order = []string{"herdr", "orca"}
	case "herdr", "orca":
		order = []string{v}
	default:
		return a.fail(L("NAKAMA_RUNTIME 取值无效：%s（只能是 herdr 或 orca）"), v)
	}
	for _, name := range order {
		a.st, a.rt, a.callerDone, a.callerH = st, rt, false, ""
		if name == "orca" {
			// 空的 Orca store 不必构造宿主，也不应影响 Herdr-only 用户的输出。
			if len(hs.orca().list()) == 0 {
				continue
			}
			a.useOrca()
		} else {
			a.st = hs
		}
		if err := fn(); err != nil {
			return err
		}
	}
	return nil
}

// herdrContextReadable：注入的 pane 能被 Herdr 读回（没有 pane id 时退回 pane current）。
func (a *app) herdrContextReadable() bool {
	var ctx struct {
		Pane string `json:"focused_pane_id"`
	}
	_ = json.Unmarshal([]byte(os.Getenv("HERDR_PLUGIN_CONTEXT_JSON")), &ctx)
	pane := ctx.Pane
	if pane == "" {
		pane = os.Getenv("HERDR_PANE_ID")
	}
	if pane == "" {
		_, ok := a.rt.CurrentPane()
		return ok
	}
	_, ok := a.rt.Pane(pane)
	return ok
}

// ctxProbe：某个宿主的注入上下文是否存在（present），以及读回核对是否通过（verified）。
type ctxProbe struct{ present, verified bool }

// selectRuntime 按 §6 选择运行时，纯函数，本包尚未接入任何命令。顺序：
// 显式选择 → 双上下文拒绝 → 唯一上下文（未通过核验不改用另一方）→ 无上下文时按可达性。
func selectRuntime(explicit string, herdr, orca ctxProbe, herdrReachable, orcaReachable bool) (string, error) {
	probes := map[string]ctxProbe{"herdr": herdr, "orca": orca}
	unverified := func(name string) error {
		return fmt.Errorf(L("%s 的上下文存在但未通过核验，拒绝继续。"), name)
	}
	if explicit != "" {
		p, ok := probes[explicit]
		if !ok {
			return "", fmt.Errorf(L("NAKAMA_RUNTIME 取值无效：%s（只能是 herdr 或 orca）"), explicit)
		}
		if p.present && !p.verified {
			return "", unverified(explicit)
		}
		return explicit, nil
	}
	switch {
	case herdr.present && orca.present:
		return "", fmt.Errorf("%s", L("同时检测到 Herdr 与 Orca 上下文（dual_context）；请用 NAKAMA_RUNTIME=herdr 或 NAKAMA_RUNTIME=orca 明确选择。"))
	case herdr.present || orca.present:
		name, p := "herdr", herdr
		if orca.present {
			name, p = "orca", orca
		}
		if !p.verified {
			return "", unverified(name)
		}
		return name, nil
	case herdrReachable && orcaReachable:
		return "", fmt.Errorf("%s", L("没有 Herdr 或 Orca 上下文，且两个宿主都可用；请用 NAKAMA_RUNTIME=herdr 或 NAKAMA_RUNTIME=orca 明确选择。"))
	case herdrReachable:
		return "herdr", nil
	case orcaReachable:
		return "orca", nil
	}
	return "", fmt.Errorf("%s", L("没有 Herdr 或 Orca 上下文，且没有可用的宿主。"))
}
