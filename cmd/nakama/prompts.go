package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// 提示词组装：编组映射 + 项目上下文（若有）+ protocol.md + 角色模板（含团队规则块）。
// 新组冻结所选语言的四份模板；没有快照的旧组仍检查安装目录的协议摘要。
func (a *app) promptPath(name string) string {
	return filepath.Join(a.root, "prompts", lang(), name+".md")
}
func (a *app) protocolPath() string { return a.promptPath("protocol") }
func (a *app) protocolSha() (string, error) {
	return sha256File(a.protocolPath())
}

// 模板标记：team-rule:<variant>、mid-task、init 三类块；块内行仅在命中时输出，标记行本身从不输出。
// init 段只属于初始化 prompt；规则重读（rules）与 mid-task 段都不带。
func renderRole(tpl, variant string, incMid, incInit bool) string {
	var out strings.Builder
	blk := -1 // -1 不在块内；1 输出；0 丢弃
	lines := strings.Split(tpl, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "<!-- team-rule:"):
			name := strings.TrimSuffix(strings.TrimPrefix(line, "<!-- team-rule:"), " -->")
			blk = b2i(name == variant)
			continue
		case strings.HasPrefix(line, "<!-- /team-rule:"):
			blk = -1
			continue
		case line == "<!-- mid-task -->":
			blk = b2i(incMid)
			continue
		case line == "<!-- /mid-task -->":
			blk = -1
			continue
		case line == "<!-- init -->":
			blk = b2i(incInit)
			continue
		case line == "<!-- /init -->":
			blk = -1
			continue
		}
		if blk != 0 {
			out.WriteString(line + "\n")
		}
	}
	return out.String()
}

// protoView 决定 protocol.md 输出哪些内容：core 输出章节外的核心行；keys 只额外输出所列按需章节。
type protoView struct {
	core bool
	keys map[string]bool
}

// protocol.md 里 <!-- role:owner,worker --> … <!-- /role --> 之间的行只发给列出的角色，其余行所有角色都收到。
// <!-- section:key --> … <!-- /section --> 包住按需章节；章节标记行与角色标记行从不输出。两类块互不嵌套，状态分开记录。
// protocol_version 仍是整份文件的 sha256，与角色和视图无关。
func renderProtocol(proto, kind string, v protoView) string {
	var out strings.Builder
	keep := true
	cur := ""
	for _, line := range strings.Split(strings.TrimSuffix(proto, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "<!-- section:"):
			cur = strings.TrimSuffix(strings.TrimPrefix(line, "<!-- section:"), " -->")
			continue
		case line == "<!-- /section -->":
			cur = ""
			continue
		case strings.HasPrefix(line, "<!-- role:"):
			keep = false
			for _, k := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "<!-- role:"), " -->"), ",") {
				keep = keep || k == kind
			}
			continue
		case line == "<!-- /role -->":
			keep = true
			continue
		}
		if keep && v.visible(cur) {
			out.WriteString(line + "\n")
		}
	}
	return out.String()
}

// visible：按需章节内的行只在所列 key 中可见；章节外的核心行由 core 决定。
func (v protoView) visible(cur string) bool {
	if cur != "" {
		return v.keys[cur]
	}
	return v.core
}

// protocolSections 列出 protocol.md 中全部按需章节的 key（按出现顺序，与角色无关）。
func protocolSections(proto string) []string {
	var keys []string
	for _, line := range strings.Split(proto, "\n") {
		if strings.HasPrefix(line, "<!-- section:") {
			keys = append(keys, strings.TrimSuffix(strings.TrimPrefix(line, "<!-- section:"), " -->"))
		}
	}
	return keys
}

// 只取命中 variant 的 team-rule 块正文（[TEAM_UPDATE] 用它更新分工）。
func teamRule(tpl, variant string) string {
	var out strings.Builder
	in := false
	for _, line := range strings.Split(tpl, "\n") {
		switch {
		case line == "<!-- team-rule:"+variant+" -->":
			in = true
		case strings.HasPrefix(line, "<!-- /team-rule:"):
			in = false
		case in:
			out.WriteString(line + "\n")
		}
	}
	return out.String()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// mapping：每个成员一段；单个成员时输出与单槽实现逐字一致（默认 1+1 组的 prompt 不变）。
// 单成员的整句仍由基线格式串（含结尾标点）翻译，避免把中文标点当参数插入译文。
func (t *Team) mapping() string {
	o := t.owner()
	workers := t.membersOf("worker")
	w1 := t.role(workers[0])
	s := fmt.Sprintf(L("任务=%s；Owner=%s，pane=%s，%s；执行者=%s，pane=%s，%s；"), t.Prefix, o.Name, o.Pane, o.Engine, w1.Name, w1.Pane, w1.Engine)
	for _, k := range workers[1:] {
		w := t.role(k)
		s += fmt.Sprintf(L("执行者=%s，pane=%s，%s；"), w.Name, w.Pane, w.Engine)
	}
	advisors := t.membersOf("advisor")
	if len(advisors) == 0 {
		s += L("无独立 Advisor。")
	}
	for i, k := range advisors {
		ad := t.role(k)
		if i == len(advisors)-1 {
			s += fmt.Sprintf(L("独立 Advisor=%s，pane=%s，%s。"), ad.Name, ad.Pane, ad.Engine)
		} else {
			s += fmt.Sprintf(L("独立 Advisor=%s，pane=%s，%s；"), ad.Name, ad.Pane, ad.Engine)
		}
	}
	return s + t.instanceLine()
}

// 消息实例行：单个成员保持 Worker=W1 / Advisor=A1 旧写法；多个时附实例号对应的名称。
func (t *Team) instanceLine() string {
	part := func(kind string) string {
		keys := t.membersOf(kind)
		switch len(keys) {
		case 0:
			return L("无")
		case 1:
			return keys[0]
		}
		var xs []string
		for _, k := range keys {
			xs = append(xs, k+"="+t.role(k).Name)
		}
		return strings.Join(xs, "/")
	}
	return fmt.Sprintf(L("消息实例：Owner=O%d；Worker=%s；Advisor=%s"), t.owner().Instance, part("worker"), part("advisor"))
}

// 你的实例行：init 与 [TEAM_UPDATE] 都带上，让每个成员认清自己的键与名称。
func selfLine(t *Team, key string) string {
	return fmt.Sprintf(L("你的实例：%s（%s）"), key, t.role(key).Name) + "\n"
}

// 插件 CLI 的调用前缀（状态目录环境变量 + 可执行文件路径）；映射附加行与投递提示共用。
func (a *app) cliPrefix() string {
	exe, _ := os.Executable()
	// 提示会被复制到别的 pane（cwd 不同）运行，相对的状态目录必须先转成绝对路径。
	dir := a.st.base().dir
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return "HERDR_PLUGIN_STATE_DIR=" + posixQuote(dir) + " " + posixQuote(exe)
}

// 映射之后的附加行：规则命令（所有组都有）、已停用实例、任务目录与清理命令（仅有任务目录时）。
func (a *app) mappingExtras(t *Team) string {
	var b strings.Builder
	bin := a.cliPrefix()
	fmt.Fprintf(&b, L("规则命令（上下文压缩——含手动 /compact——或会话恢复后，先运行它重读本角色规则再做其他事）：%s rules --team %s\n"), bin, t.TeamID)
	if len(t.Retired) > 0 {
		var xs []string
		for _, x := range t.Retired {
			xs = append(xs, fmt.Sprintf("%s%d=%s(pane=%s)", strings.ToUpper(x.Role[:1]), x.Instance, x.Name, x.Pane))
		}
		fmt.Fprintf(&b, L("已停用实例（不再向其派单，也不接收其回报）：%s\n"), strings.Join(xs, "；"))
	}
	if t.TaskDir != "" {
		fmt.Fprintf(&b, L("任务目录=%s。清理命令（仅在用户明确授权删除后执行）：%s\n"), t.TaskDir, bin+" clean --team "+t.TeamID+" --task <task_id> --yes")
		fmt.Fprintf(&b, L("发送命令（成员间的业务消息一律经它投递，参数见共享交接协议）：%s send --team %s --task <task_id> --to <成员键> --title '<动作：对象>' --file <正文文件>\n"), bin, t.TeamID)
		fmt.Fprintf(&b, L("状态命令（列出未答复请求与未送达消息）：%s\n"), bin+" status --team "+t.TeamID)
	}
	return b.String()
}

// [TEAM_UPDATE]：最新映射 + 该角色在新编组下的分工规则块。
func (a *app) teamUpdatePrompt(t *Team, key string) (string, error) {
	variant := "none"
	if t.hasAdvisor() {
		variant = "advisor"
	}
	files, err := a.rulesFor(t, kindOf(key))
	if err != nil {
		return "", a.fail(L("无法读取角色模板 %s：%v"), key, err)
	}
	return fmt.Sprintf("[TEAM_UPDATE] team_rev=%d\n%s\n%s%s%s", t.TeamRev, t.mapping(), a.mappingExtras(t), selfLine(t, key), teamRule(files[kindOf(key)], variant)) +
		L("这是编组控制消息：以本条为准更新编组映射与分工，不回 ACK，不改变当前交接版本、冻结范围和授权。Owner 向新实例派单前，先核对被替换的旧执行者已停止写入。"), nil
}

// 组装完整 prompt；与旧实现一样去掉尾部换行。初始化 prompt 带 init 段与 mid-task 条件段。
func (a *app) assemblePrompt(t *Team, key string) (string, error) {
	return a.buildPrompt(t, key, true)
}

// 规则重读（nakama rules）：同一组装 seam，但去掉 init 段与 mid-task 段。
func (a *app) rulesPrompt(t *Team, key string) (string, error) {
	return a.buildPrompt(t, key, false)
}

// 交付给角色的字节必须与建组时冻结的摘要相符，包含预检后源文件被替换的情况。
func (ctx Context) verifiedBody() ([]byte, error) {
	if !readableFile(ctx.File) {
		return nil, fmt.Errorf(L("声明的上下文文件不可读：%s；停止初始化。"), ctx.File)
	}
	body, err := os.ReadFile(ctx.File)
	if err != nil {
		return nil, err
	}
	actual := fmt.Sprintf("%x", sha256.Sum256(body))
	if actual != ctx.Sha256 {
		return nil, fmt.Errorf(L("上下文文件已变化：%s（记录 %s，当前 %s）；请重新 up 新组或人工确认，不自动改 hash。"), ctx.File, ctx.Sha256, actual)
	}
	return body, nil
}

func (a *app) buildPrompt(t *Team, key string, initial bool) (string, error) {
	variant := "none"
	if t.hasAdvisor() {
		variant = "advisor"
	}
	var b strings.Builder
	b.WriteString(t.mapping() + "\n" + a.mappingExtras(t) + selfLine(t, key) + "\n")
	for _, ctx := range t.contextFiles() {
		if ctx.Worktree != "" {
			fmt.Fprintf(&b, L("项目工作树：%s\n"), ctx.Worktree)
		}
		body, err := ctx.verifiedBody()
		if err != nil {
			return "", a.fail("%v", err)
		}
		fmt.Fprintf(&b, L("项目上下文（来源：%s）：\n%s\n"), ctx.File, body)
	}
	kind := kindOf(key)
	files, err := a.rulesFor(t, kind)
	if err != nil {
		return "", a.fail("%v", err)
	}
	view := protoView{core: true}
	// 多 Worker 或多 Advisor 时首次初始化即内联 multi；其余情况由索引按需读取。
	if initial && (len(t.membersOf("worker")) > 1 || len(t.membersOf("advisor")) > 1) {
		view.keys = map[string]bool{"multi": true}
	}
	b.WriteString(renderProtocol(files["protocol"], kind, view))
	b.WriteString("\n\n")
	incMid := initial && kind != "owner" && t.owner().Inited
	role := renderRole(files[kind], variant, incMid, initial)
	b.WriteString(role)
	return strings.TrimRight(b.String(), "\n"), nil
}

// rules：只读重读本角色规则（压缩或会话恢复后用）。调用者须是在册且身份核验通过的成员；
// 版本漂移或上下文不可读时整体失败，stdout 不输出半份规则；成员尚未初始化时只提示无需运行并以 0 退出；不写状态、不投递 prompt。
func (a *app) cmdRules(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama rules --team <id> [--from <成员键>] [--section <章节>[,<章节>] | --initial]\n"), []string{"--team", "--from", "--section"}, []string{"--initial"})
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
	// Qoder 的长初始化文本不经过 TUI 粘贴。仅允许待初始化实例在自己的 pane 拉取同一份冻结输入。
	if _, initial := v["--initial"]; initial {
		key, err := a.senderKey(t, first(v["--from"]))
		if err != nil {
			return err
		}
		r := t.role(key)
		if len(v["--section"]) != 0 || a.callerPane() != string(r.Pane) ||
			r.Inited || r.Stale || r.Identity == nil || r.Identity.Kind != "qodercli" || t.Pending == nil ||
			t.Pending.Step != "prompt" || t.Pending.Role != key {
			return a.fail(L("当前实例没有可读取的初始化请求。"))
		}
		if obj, msg := a.verifyIdentity(t, key, r.Identity, false); msg != "" {
			if _, ok := fillSession(*r.Identity, identOf(obj)); !ok || (a.named() && obj.Name != r.Name) {
				return a.fail("%s", msg)
			}
		}
		prompt, err := a.assemblePrompt(t, key)
		if err != nil {
			return err
		}
		a.outf("%s\n", prompt)
		return nil
	}
	// 初始化那一轮成员常会照映射里的规则命令试跑：身份尚未冻结所以不输出规则，但这不是故障，不以非零退出引出误报。
	if key, err := a.senderKey(t, first(v["--from"])); err != nil {
		return err
	} else if !t.role(key).Inited {
		fmt.Fprintln(a.stderr, L("初始化尚未完成：初始化提示已含本角色核心规则与按需章节索引，现在无需运行本命令。需要某章节时，待初始化完成后再用 --section 读取；依赖该章节的动作先停。"))
		return nil
	}
	from, err := a.verifiedSender(t, first(v["--from"]))
	if err != nil {
		return err
	}
	if err := a.checkVersionsFor(t, true); err != nil {
		return err
	}
	if len(v["--section"]) > 0 {
		return a.sectionRules(t, from, v["--section"])
	}
	prompt, err := a.rulesPrompt(t, from)
	if err != nil {
		return err
	}
	a.outf("%s\n", prompt)
	return nil
}

// rules --section：只输出所列按需章节的正文，不含映射、上下文与角色模板。未知 key 整体拒绝且 stdout 为空；
// 本角色没有内容的 key 以提示说明并仍以 0 退出。
func (a *app) sectionRules(t *Team, from string, values []string) error {
	files, err := a.rulesFor(t)
	if err != nil {
		return a.fail(L("无法读取 protocol.md：%v"), err)
	}
	proto := files["protocol"]
	known := protocolSections(proto)
	var keys []string
	seen := map[string]bool{}
	var bad []string
	for _, val := range values {
		for _, k := range strings.Split(val, ",") {
			k = strings.TrimSpace(k)
			if seen[k] {
				continue
			}
			seen[k] = true
			if !slices.Contains(known, k) {
				bad = append(bad, k)
				continue
			}
			keys = append(keys, k)
		}
	}
	if len(bad) > 0 {
		return a.fail(L("未知的规则章节：%s。合法章节：%s"), strings.Join(bad, ", "), strings.Join(known, ", "))
	}
	kind := kindOf(from)
	var out strings.Builder
	for _, k := range keys {
		text := strings.TrimRight(renderProtocol(proto, kind, protoView{keys: map[string]bool{k: true}}), "\n")
		if strings.TrimSpace(text) == "" {
			fmt.Fprintf(a.stderr, "%s\n", fmt.Sprintf(L("本角色无该章节内容：%s"), k))
			continue
		}
		out.WriteString(text + "\n\n")
	}
	if out.Len() > 0 {
		a.outf("%s\n", strings.TrimRight(out.String(), "\n"))
	}
	return nil
}
