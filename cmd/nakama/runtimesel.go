package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/orca"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// runtimeNames 是可选的运行时，顺序即 status/clean 的遍历顺序。
var runtimeNames = []string{"herdr", "orca", "rex"}

func validRuntime(name string) bool {
	for _, n := range runtimeNames {
		if n == name {
			return true
		}
	}
	return false
}

func invalidRuntime(v string) string {
	return fmt.Sprintf(L("NAKAMA_RUNTIME 取值无效：%s（只能是 herdr、orca 或 rex）"), v)
}

// bindTeam 按 --team 给出的 id 定位编组所属的运行时，并把 a.st / a.rt 指向它。
// 必须先于该 id 的任何锁、exists、load：锁目录跟随 a.st。
// NAKAMA_RUNTIME 显式指定时只查该运行时；未设置时只在一个非 Herdr 运行时存在则用它，多处同名则要求消歧，
// 只在 Herdr 存在或都不存在则保持 Herdr（后续沿用现有 notFound 文案）。
func (a *app) bindTeam(id string) error {
	switch rt := os.Getenv("NAKAMA_RUNTIME"); {
	case rt == "":
		var found []string
		for _, n := range runtimeNames {
			if a.st.sub(n).exists(id) {
				found = append(found, n)
			}
		}
		switch {
		case len(found) > 1:
			return a.fail(L("编组 %s 同时存在于多个运行时的状态目录（%s）；请用 NAKAMA_RUNTIME=<运行时> 消歧。"), id, strings.Join(found, ", "))
		case len(found) == 1:
			a.useRuntime(found[0])
		default:
			a.useRuntime("herdr")
		}
	case validRuntime(rt):
		a.useRuntime(rt)
	default:
		return a.fail("%s", invalidRuntime(rt))
	}
	return nil
}

// useRuntime 把 a.st / a.rt 指向指定运行时；已在 Herdr 时保留现有宿主（含测试注入的假宿主）。
func (a *app) useRuntime(name string) {
	wasHerdr := a.named()
	a.st = a.st.sub(name)
	switch name {
	case "orca":
		a.rt = orca.New(a.stdout, a.stderr)
	case "rex":
		a.rt = rex.New()
	default:
		if !wasHerdr {
			a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
		}
	}
	a.callerDone, a.callerH = false, ""
}

func (a *app) isOrca() bool { return a.st.runtime == "orca" }
func (a *app) isRex() bool  { return a.st.runtime == "rex" }

// named：宿主有可重命名、可寻址的 agent 名字（只有 Herdr）。没有名字的运行时用已核实的 pane 寻址，身份比较不看名字。
func (a *app) named() bool { return a.st.runtime == "" }

// runtimeName 是当前运行时给人看的名字。
func (a *app) runtimeName() string {
	if a.st.runtime == "" {
		return "herdr"
	}
	return a.st.runtime
}

// addr 是成员在宿主里的寻址：Herdr 用角色名；Orca 用已核实的 terminal handle（§4.8 稳定 ref 直投），Rex 用 block ID。
func (a *app) addr(r *Role) string {
	if !a.named() {
		return string(r.Pane)
	}
	return r.Name
}

// manualLaunch：该引擎是否经 pane run 手动启动、init 时首次冻结身份。Herdr 之外的运行时所有引擎都是。
func (a *app) manualLaunch(g engine) bool { return !a.named() || g.needsRename() }

// callerPane 是调用者所在的宿主 pane：Herdr 读 HERDR_PANE_ID；Orca、Rex 用读回核对后的 handle/block，核对失败视为拿不到。
func (a *app) callerPane() string {
	if a.named() {
		return os.Getenv("HERDR_PANE_ID")
	}
	if !a.callerDone {
		switch rt := a.rt.(type) {
		case orca.Runtime:
			if self, err := rt.Caller(); err == nil {
				a.callerH = self.Handle
			}
		case rex.Runtime:
			if id, err := rt.Caller(); err == nil {
				a.callerH = id
			}
		}
		a.callerDone = true
	}
	return a.callerH
}

// selectHost：不带 --team、按 pane 定位的入口先调用，按 §6 在各运行时之间选择宿主。
// 没有任何上下文且未显式选择时，Orca/Rex 无从锚定调用者，结果必为 Herdr，保持现状（含其错误文案）。
func (a *app) selectHost() error {
	explicit := os.Getenv("NAKAMA_RUNTIME")
	herdrCtx := os.Getenv("HERDR_PLUGIN_CONTEXT_JSON") != "" || os.Getenv("HERDR_PANE_ID") != ""
	probes := map[string]ctxProbe{
		"herdr": {present: herdrCtx},
		"orca":  {present: os.Getenv("ORCA_TERMINAL_HANDLE") != ""},
		// Rex 是 GUI 终端，只会在 Herdr 外层：Herdr pane 继承来的 REX_BLOCK 指向外层 block，不构成第二个上下文。
		"rex": {present: os.Getenv("REX_BLOCK") != "" && !herdrCtx},
	}
	any := false
	for _, p := range probes {
		any = any || p.present
	}
	if !any && explicit == "" {
		return nil
	}
	// 显式选择时只核验所选一方，其余各方的上下文与可达性无关。
	verify := map[string]func() bool{
		"herdr": a.herdrContextReadable,
		"orca":  func() bool { _, err := orca.New(a.stdout, a.stderr).Caller(); return err == nil },
		"rex":   func() bool { _, err := rex.New().Caller(); return err == nil },
	}
	for n, p := range probes {
		if p.present && (explicit == "" || explicit == n) {
			p.verified = verify[n]()
			probes[n] = p
		}
	}
	which, err := selectRuntime(explicit, probes, map[string]bool{"herdr": true})
	if err != nil {
		return a.fail("%v", err)
	}
	a.useRuntime(which)
	return nil
}

// forEachRuntime 对每个在场运行时的状态目录各执行一次 fn，期间 a.st / a.rt 指向该运行时，结束后恢复。
// NAKAMA_RUNTIME 已设置时只遍历所选运行时；非法取值直接报错。不带 --team 的 status 与 clean 用它列出各运行时的编组。
func (a *app) forEachRuntime(fn func() error) error { return a.eachRuntime(false, fn) }

// forEachRuntimeStrict 与 forEachRuntime 相同，但非 Herdr 运行时的枚举错误不被跳过（交给回调报告）。
func (a *app) forEachRuntimeStrict(fn func() error) error { return a.eachRuntime(true, fn) }

func (a *app) eachRuntime(strict bool, fn func() error) error {
	st, rt, done, h := a.st, a.rt, a.callerDone, a.callerH
	defer func() { a.st, a.rt, a.callerDone, a.callerH = st, rt, done, h }()
	order := runtimeNames
	switch v := os.Getenv("NAKAMA_RUNTIME"); {
	case v == "":
	case validRuntime(v):
		order = []string{v}
	default:
		return a.fail("%s", invalidRuntime(v))
	}
	for _, name := range order {
		a.st = st
		// 空的非 Herdr store 不必构造宿主，也不应影响 Herdr-only 用户的输出。
		// 非严格遍历：空的非 Herdr store 不构造宿主；严格路径不预枚举，直接交给回调做一次 checked 枚举。
		if name != "herdr" && !strict && len(st.sub(name).list()) == 0 {
			continue
		}
		a.useRuntime(name)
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

// selectRuntime 按 §6 选择运行时，纯函数。顺序：
// 显式选择 → 多上下文拒绝 → 唯一上下文（未通过核验不改用另一方）→ 无上下文时按可达性。
func selectRuntime(explicit string, probes map[string]ctxProbe, reachable map[string]bool) (string, error) {
	unverified := func(name string) error {
		return fmt.Errorf(L("%s 的上下文存在但未通过核验，拒绝继续。"), name)
	}
	if explicit != "" {
		if !validRuntime(explicit) {
			return "", fmt.Errorf("%s", invalidRuntime(explicit))
		}
		if p := probes[explicit]; p.present && !p.verified {
			return "", unverified(explicit)
		}
		return explicit, nil
	}
	var present, reach []string
	for _, n := range runtimeNames {
		if probes[n].present {
			present = append(present, n)
		}
		if reachable[n] {
			reach = append(reach, n)
		}
	}
	switch {
	case len(present) > 1:
		return "", fmt.Errorf(L("同时检测到多个运行时上下文（dual_context：%s）；请用 NAKAMA_RUNTIME=<运行时> 明确选择。"), strings.Join(present, ", "))
	case len(present) == 1:
		if !probes[present[0]].verified {
			return "", unverified(present[0])
		}
		return present[0], nil
	case len(reach) > 1:
		return "", fmt.Errorf(L("没有运行时上下文，且多个宿主都可用（%s）；请用 NAKAMA_RUNTIME=<运行时> 明确选择。"), strings.Join(reach, ", "))
	case len(reach) == 1:
		return reach[0], nil
	}
	return "", fmt.Errorf("%s", L("没有运行时上下文，且没有可用的宿主。"))
}
