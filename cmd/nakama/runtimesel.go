package main

import (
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
	useOrca := func() {
		a.st = ost
		a.rt = orca.New(a.stdout, a.stderr)
	}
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
