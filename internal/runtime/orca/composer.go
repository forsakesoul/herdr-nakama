package orca

import "strings"

const codexPlaceholder = "Ask Codex to do anything"

// EmptyComposer 只回答"可证明为空"，无法识别一律 false。
//
// codex：最后一个 `›` 行（此前的 `›` 行是历史回显）去掉前缀后恰为占位文字。
// claude：Orca 的 draft 字段为空，且最后一个 `❯` 行为空。已知盲区：仅空格与真空无法区分（屏幕与 draft 都不显示空格），
// 首版接受，因为仅空格不改变提交内容。
func EmptyComposer(kind, screen string, draft *string) bool {
	if draft != nil && *draft != "" {
		return false
	}
	lines := strings.Split(screen, "\n")
	switch kind {
	case "codex":
		row, after := lastRow(lines, "›")
		return row == " "+codexPlaceholder && after >= 0 && after <= 6
	case "claude":
		row, after := lastRow(lines, "❯")
		return draft == nil && after >= 0 && after <= 6 && strings.TrimSpace(row) == ""
	}
	return false
}

// lastRow 返回最后一个以 prefix 开头的行去掉 prefix 后的内容，以及它之后的非空行数；找不到时 after=-1。
func lastRow(lines []string, prefix string) (row string, after int) {
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], prefix) {
			after = 0
			for _, l := range lines[i+1:] {
				if strings.TrimSpace(l) != "" {
					after++
				}
			}
			return strings.TrimPrefix(lines[i], prefix), after
		}
	}
	return "", -1
}
