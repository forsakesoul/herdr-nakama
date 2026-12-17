package main

import (
	"regexp"
	"strings"

	"github.com/forsakesoul/nakama/internal/runtime/orca"
)

var (
	composerSGR             = regexp.MustCompile("\x1b\\[[0-9;]*m")
	dimPlaceholder          = regexp.MustCompile("\x1b\\[2m(?:\x1b\\[(?:38|48);[0-9;]+m)*[^\x1b]*\x1b\\[0m")
	defaultCodexPlaceholder = regexp.MustCompile("^\x1b\\[0m\x1b\\[1m›\x1b\\[0m \x1b\\[0m\x1b\\[2m[^\x1b]+\x1b\\[0m$")
	codexBorderedEmpty      = regexp.MustCompile("^\x1b\\[0m\x1b\\[1m›(?: \x1b\\[0m|\x1b\\[0m \x1b\\[0m)\x1b\\[2m[^\x1b]+\x1b\\[0m$")
	agyPlaceholder          = regexp.MustCompile("^\x1b\\[0m\x1b\\[38;2;66;133;244m>(?:\x1b\\[0m \x1b\\[0m| \x1b\\[0m)\x1b\\[38;2;95;99;104m[^\x1b]+\x1b\\[0m$")
	qoderCursor             = regexp.MustCompile("\x1b\\[48;[0-9;]+m \x1b\\[0m\x1b\\[38;[0-9;]+m Type your message or @path/to/file")
	editorBorder            = regexp.MustCompile("^─{3,}$")
	// Claude 会话有名字（--name、/rename）时，名字画在输入框上边框里：──── <名字> ─。
	claudeNamedBorder = regexp.MustCompile("^─{3,} \\S.* ─$")
	// Claude Code 的对话框（AskUserQuestion、权限确认、文件夹信任）替换输入框与状态栏：最后一个非空行是脚注，上方有选中行。
	claudeDialogFooter   = regexp.MustCompile(`^\s*(Enter to (select|confirm)\b.*·\s*Esc to cancel|Esc to cancel\b)`)
	claudeDialogSelected = regexp.MustCompile(`^\s*❯ (\d+\. )?\S`)
)

// awaitingUser 识别收件人正在等用户答复的对话框（目前只识别 claude，其他引擎未采样）。
// 它只改变拒绝原因与等待额度，不放行投递；假阳性只会多等，假阴性退回 input_draft_or_unknown。
func awaitingUser(kind, screen string) bool {
	if kind != "claude" {
		return false
	}
	rows := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	plain := func(i int) string { return composerSGR.ReplaceAllString(rows[i], "") }
	last := len(rows) - 1
	for last >= 0 && strings.TrimSpace(plain(last)) == "" {
		last--
	}
	if last < 0 || !claudeDialogFooter.MatchString(plain(last)) {
		return false
	}
	for i := last - 1; i >= 0 && i >= last-20; i-- {
		if claudeDialogSelected.MatchString(plain(i)) {
			return true
		}
	}
	return false
}

// awaitingUserScreen 读当前屏幕判断收件人是否停在“等用户”对话框（Orca 只有纯文本屏幕，不识别）。
func (a *app) awaitingUserScreen(id Ident) bool {
	if a.isOrca() {
		return false
	}
	screen, ok := a.rt.Screen(id.PaneID, true)
	return ok && awaitingUser(id.Kind, screen)
}

// Keep these screen cases in sync with awesome-skills/long-task/scripts/compact.py.
func emptyComposer(kind, screen string) bool {
	rows := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	plain := func(i int) string { return composerSGR.ReplaceAllString(rows[i], "") }
	statusFooter := func(start int) bool {
		for j := start; j < len(rows); j++ {
			line := plain(j)
			if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "  ") {
				return false
			}
		}
		return true
	}
	for i := len(rows) - 1; i >= 1; i-- {
		if kind == "codex" {
			if !strings.HasPrefix(plain(i), "›") {
				continue
			}
			// codex 0.174 draws a full-width rule above and below the prompt row; the placeholder is dim, typed text is not.
			if i+1 < len(rows) && editorBorder.MatchString(plain(i-1)) && editorBorder.MatchString(plain(i+1)) {
				return codexBorderedEmpty.MatchString(rows[i]) && statusFooter(i+2)
			}
			if i+1 >= len(rows) || strings.TrimSpace(plain(i-1)) != "" || strings.TrimSpace(plain(i+1)) != "" {
				return false
			}
			// The default theme leaves padding unstyled; the placeholder still has a distinct dim span.
			if defaultCodexPlaceholder.MatchString(rows[i]) {
				return statusFooter(i + 2)
			}
			return statusFooter(i+2) && strings.Contains(rows[i], "\x1b[1m") && dimPlaceholder.MatchString(rows[i]) &&
				strings.Contains(rows[i+1], "\x1b[48;") &&
				strings.TrimSpace(composerSGR.ReplaceAllString(dimPlaceholder.ReplaceAllString(rows[i], ""), "")) == "›"
		}
		if !editorBorder.MatchString(plain(i)) {
			continue
		}
		if i < 2 || (rows[i-2] != rows[i] && !(kind == "claude" && claudeNamedBorder.MatchString(plain(i-2)))) {
			return false
		}
		row := strings.TrimSpace(plain(i - 1))
		switch kind {
		case "pi":
			return strings.HasPrefix(rows[i-1], "\x1b[0m\x1b[7m ") && row == ""
		case "claude":
			return statusFooter(i+1) && (rows[i-1] == "❯\u00a0" || rows[i-1] == "❯\u00a0\x1b[0m\x1b[7m \x1b[0m")
		case "agy":
			if i >= 3 && strings.HasPrefix(strings.TrimSpace(plain(i-3)), "▸") {
				return false
			}
			below := 0
			for j := i + 1; j < len(rows); j++ {
				line := strings.TrimSpace(plain(j))
				if line == "" {
					continue
				}
				below++
				if below > 1 || strings.HasPrefix(line, "└ ") {
					return false
				}
			}
			return plain(i-1) == ">" || agyPlaceholder.MatchString(rows[i-1])
		case "qodercli":
			return (row == ">   Type your message or @path/to/file" || row == "*   Type your message or @path/to/file") && qoderCursor.MatchString(rows[i-1])
		}
		return false
	}
	return false
}

// Herdr 0.9.5 has no atomic empty-input submit. Inspect immediately before the gated operation.
func (a *app) composerVeto(id Ident) string {
	if rt, ok := a.rt.(orca.Runtime); ok && a.isOrca() {
		// Orca 只有纯文本屏幕与 draft 字段；读不到或不能证明为空一律 veto（fail-closed）。
		pane, ok := rt.Pane(id.PaneID)
		if !ok || pane.TerminalID != id.TerminalID {
			return "pane_unreadable"
		}
		screen, draft, ok := rt.ScreenDraft(id.PaneID)
		switch {
		case !ok:
			return "pane_unreadable"
		case !orca.EmptyComposer(id.Kind, screen, draft):
			return "input_draft_or_unknown"
		}
		return ""
	}
	pane, ok := a.rt.Pane(id.PaneID)
	if !ok || pane.TerminalID != id.TerminalID || pane.ScrollOffset == nil {
		return "pane_unreadable"
	}
	if *pane.ScrollOffset != 0 {
		return "input_draft_or_unknown"
	}
	screen, ok := a.rt.Screen(id.PaneID, true)
	if !ok {
		return "pane_unreadable"
	}
	if awaitingUser(id.Kind, screen) {
		return "awaiting_user"
	}
	if !emptyComposer(id.Kind, screen) {
		return "input_draft_or_unknown"
	}
	return ""
}
