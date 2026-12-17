package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// 引擎写法：<launcher>/<model>[:effort]。provider（pi）与 ccenv 的 env 文件路径由私有 profile 提供。
type engine struct{ launcher, model, effort, envProfile string }

var (
	modelRe      = regexp.MustCompile(`^[A-Za-z0-9._-]*(\[[0-9]+[A-Za-z]\])?$`)
	effortRe     = regexp.MustCompile(`^[a-z]*$`)
	envProfileRe = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
)

func parseEngine(e string) (engine, bool) {
	var g engine
	g.launcher = e
	rest := ""
	if i := strings.IndexByte(e, '/'); i >= 0 {
		g.launcher, rest = e[:i], e[i+1:]
	}
	if profile, ok := strings.CutPrefix(g.launcher, "ccenv."); ok {
		if !envProfileRe.MatchString(profile) {
			return g, false
		}
		g.launcher, g.envProfile = "ccenv", profile
	}
	g.model = rest
	if i := strings.IndexByte(rest, ':'); i >= 0 {
		g.model, g.effort = rest[:i], rest[i+1:]
	}
	if !modelRe.MatchString(g.model) || !effortRe.MatchString(g.effort) {
		return g, false
	}
	switch g.launcher {
	case "codex", "pi":
		if g.model == "" {
			return g, false
		}
		if g.effort == "" {
			g.effort = "medium"
		}
	case "qoder", "ccenv":
		if g.model == "" || g.effort != "" {
			return g, false
		}
	case "agy":
		if g.model == "" || g.effort != "" || engineWindowRe.MatchString(g.model) {
			return g, false
		}
	case "cc":
		if g.model == "" && g.effort != "" {
			return g, false
		}
	default:
		return g, false
	}
	return g, true
}

// 引擎对应的 Herdr agent 种类（集中一处）：pi→pi，cc/ccenv→claude，codex→codex，qoder→qodercli，agy→agy。
func (g engine) kind() string {
	switch g.launcher {
	case "codex":
		return "codex"
	case "qoder":
		return "qodercli"
	case "agy":
		return "agy"
	case "cc", "ccenv":
		return "claude"
	}
	return "pi"
}

// cc/ccenv/pi/agy 由 pane run 手动启动，init 时再 rename 绑定。agy 走 pane run 是为了给 Worker 带上
// AGY_CLI_AUTO_COMPACT_OVERRIDE：herdr agent start 不能传环境变量。
func (g engine) needsRename() bool {
	return g.launcher == "cc" || g.launcher == "ccenv" || g.launcher == "pi" || g.launcher == "agy"
}

// 引擎启动提示（供 NEXT 输出）。
func (g engine) hint() string {
	switch g.launcher {
	case "codex":
		return fmt.Sprintf(L("/model 核对 %s + %s，并确认完全访问权限"), g.model, g.effort)
	case "qoder":
		return fmt.Sprintf(L("确认 %s 模型与 bypass_permissions 完全访问权限"), g.model)
	case "cc":
		m := g.model
		if m == "" {
			return L("确认走 Claude 官方订阅（无 ANTHROPIC_BASE_URL 覆盖）、核对本机默认模型与 effort，并确认已跳过权限检查")
		}
		if g.effort != "" {
			m += " + " + g.effort
		}
		return fmt.Sprintf(L("确认走 Claude 官方订阅（无 ANTHROPIC_BASE_URL 覆盖）、模型为 %s，并已跳过权限检查"), m)
	case "ccenv":
		return fmt.Sprintf(L("确认实际为 %s 并已跳过权限检查"), g.model)
	case "agy":
		return fmt.Sprintf(L("确认 agy 模型为 %s，并已跳过权限检查（状态栏显示 auto 属正常）；首次在新目录启动需在 pane 内确认信任，启动期间会等待"), g.model)
	case "pi":
		// 提示会进入 Herdr 的 action log，不得带 provider 等私有配置值。
		return fmt.Sprintf(L("确认 Pi 的模型为 %s、思考级别 %s，provider 与 profile 一致；已信任项目资源，工具按当前用户权限执行"), g.model, g.effort)
	}
	return ""
}

// pane run 的命令文本会进入目标 shell：env 文件内容绝不拼入，路径与参数一律 POSIX 单引号编码。
// pct>0 时注入原生自动压缩比例（只作用于该条命令；ccenv 在 env 文件之后，env 文件不能覆盖）。
func (g engine) paneCommand(piProvider, ccEnv string, pct int) string {
	env := ""
	if pct > 0 {
		env = "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=" + strconv.Itoa(pct) + " "
	}
	switch g.launcher {
	case "codex", "qoder":
		// Orca、Rex 没有 agent start：codex/qoder 也经 pane run 启动，参数与 startArgs 一致。
		c := g.kind()
		for _, x := range g.startArgs(pct) {
			c += " " + posixQuote(x)
		}
		return c
	case "agy":
		c := "agy --model " + posixQuote(g.model) + " --dangerously-skip-permissions"
		if pct > 0 {
			c = "AGY_CLI_AUTO_COMPACT_OVERRIDE=" + strconv.Itoa(pct) + "% " + c
		}
		return c
	case "cc":
		c := env + "cc"
		if g.model != "" {
			c += " --model " + posixQuote(g.model)
		}
		if g.effort != "" {
			c += " --effort " + posixQuote(g.effort)
		}
		return c
	case "ccenv":
		return "set -a; . " + posixQuote(ccEnv) + " || exit 1; set +a; " + env + "cc --model " + posixQuote(g.model)
	}
	return "pi --approve --provider " + posixQuote(piProvider) + " --model " + posixQuote(g.model) + " --thinking " + posixQuote(g.effort)
}

// resumeCommand：在原启动命令上接回冻结的会话。Rex server 重启后 block 里只剩 shell，由 rebind 重新拉起；
// 各引擎默认在原会话上继续（不 fork），所以接回后 session 不变。
func (g engine) resumeCommand(piProvider, ccEnv string, pct int, session string) string {
	c, q := g.paneCommand(piProvider, ccEnv, pct), posixQuote(session)
	switch g.launcher {
	case "codex":
		return "codex resume" + strings.TrimPrefix(c, "codex") + " " + q
	case "agy":
		return c + " --conversation " + q
	case "pi":
		return c + " --session " + q
	}
	return c + " --resume " + q // cc、ccenv、qoder
}

// Orca 首版只支持的引擎：codex 与 cc/ccenv（claude）。
func (g engine) orcaSupported() bool {
	return g.launcher == "codex" || g.launcher == "cc" || g.launcher == "ccenv"
}

// 首条 prompt 之后才上报 session 的引擎（codex、agy）：启动取证不轮询等待，init 时再固定。
func (g engine) sessionAfterPrompt() bool {
	return g.launcher == "codex" || g.launcher == "agy"
}

// agent start 的参数（codex/qoder）。
func (g engine) startArgs(pct int) []string {
	if g.launcher == "codex" {
		args := []string{"--no-daemon", "--model", g.model, "-c", `model_reasoning_effort="` + g.effort + `"`}
		if n := codexCompactLimit(g, pct); n > 0 {
			args = append(args, "-c", "model_auto_compact_token_limit="+strconv.Itoa(n))
		}
		return append(args, "--dangerously-bypass-approvals-and-sandbox", "--no-alt-screen")
	}
	// Suggested next prompts can look identical to a user draft in the terminal snapshot.
	return []string{"--model", g.model, "--permission-mode", "bypass_permissions", "--settings", `{"promptSuggestionEnabled":false}`}
}

// 角色在启动时注入的原生自动压缩比例：Worker 用自身阈值；Owner/Advisor 平时经 long-task 在安全停点整理，
// 启动时只注入更高的兜底比例。
func launchCompactPct(kind, engineRaw string) int {
	switch kind {
	case "worker", "worker_codex":
		return compactThreshold(kind, engineRaw)
	case "owner", "advisor", "advisor_codex":
		return compactThreshold("fallback", engineRaw)
	}
	return 0
}

// 启动参数里实际带上的原生比例：codex 窗口未知或折算不足 6 万时不注入，pi/qoder 没有按角色的参数。
func (g engine) injectedPct(pct int) int {
	if !g.caps().native || g.launcher == "codex" && codexCompactLimit(g, pct) == 0 {
		return 0
	}
	return pct
}

// codex 的阈值是绝对 token 数：窗口取引擎写法后缀（如 [1M]），否则查实测表，都没有不注入。压缩后上下文回不到系统提示与工具定义以下
// （实测约 3 万），阈值过低会每轮都压缩，所以低于 6 万时也不注入。
func codexCompactLimit(g engine, pct int) int {
	w := engineWindow(g.launcher+"/"+g.model, g.model)
	if pct <= 0 || w <= 0 {
		return 0
	}
	if n := w * pct / 100; n >= 60_000 {
		return n
	}
	return 0
}

// 引擎能力（2026-11-29 本机核实，见 docs/reference 的能力表）。功能只按这张表启用：
// read 读用量；native 原生自动压缩阈值可按角色注入；longTask long-task 可压缩该会话；
// idle 空闲状态可靠（后台自动补投依赖它）；ownerCompact Owner 可向其 Worker 发原生 /compact。
type engineCaps struct{ read, native, longTask, idle, ownerCompact bool }

func (g engine) caps() engineCaps {
	switch g.launcher {
	case "cc", "ccenv":
		return engineCaps{read: true, native: true, longTask: true, idle: true, ownerCompact: true}
	case "codex":
		return engineCaps{read: true, native: true, longTask: true, idle: true, ownerCompact: true}
	case "pi":
		return engineCaps{read: true, longTask: true, ownerCompact: true}
	case "agy":
		return engineCaps{read: true, native: true, longTask: true, idle: true, ownerCompact: true}
	}
	return engineCaps{} // qoder：工作中也可能报 idle，且不在 /compact 支持范围
}
