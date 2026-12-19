package rex

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Rex 不提供 agent session。各引擎按上报状态的进程 pid 反查，只在恰好得到一个候选时返回：
//   - claude：<CLAUDE_CONFIG_DIR|~/.claude>/sessions/<pid>.json 的 sessionId；
//   - codex（--no-daemon 启动）、qodercli、agy：进程打开着的 rollout / 会话分段 / brain 目录；
//   - pi：Pi 自己经 OSC 7577 向 Rex 上报的恢复命令 `pi --session <id>`。
//
// codex 在首条 prompt 后才有会话，此前返回空串。agy 在 Rex 下启动后不久即打开 brain 目录，可能早于首条 prompt，
// 所以启动观测的 session 可能为空，也可能已有值；首次冻结时由 launchSessionFill 补全。
func (r Runtime) session(b block, kind string, pid int) string {
	if pid <= 0 {
		return ""
	}
	switch kind {
	case "claude":
		return r.claudeSession(pid)
	case "pi":
		return r.resumeSession(b, pid, "pi", "--session")
	}
	re := openFileSession[kind]
	if re == nil {
		return ""
	}
	return unique(re, r.openFiles(pid))
}

var openFileSession = map[string]*regexp.Regexp{
	"codex":    regexp.MustCompile(`/sessions/\d{4}/\d{2}/\d{2}/rollout-[^/]*-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.jsonl$`),
	"qodercli": regexp.MustCompile(`/\.qoder/logs/sessions/[^/]+/([^/]+)/segments/`),
	"agy":      regexp.MustCompile(`/antigravity-cli/brain/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:/|$)`),
}

func unique(re *regexp.Regexp, paths []string) string {
	found := ""
	for _, p := range paths {
		m := re.FindStringSubmatch(p)
		switch {
		case m == nil || m[1] == found:
		case found != "":
			return "" // 多个会话：不猜
		default:
			found = m[1]
		}
	}
	return found
}

func (r Runtime) openFiles(pid int) []string {
	if r.OpenFiles != nil {
		return r.OpenFiles(pid)
	}
	out, err := exec.Command("lsof", "-n", "-P", "-F", "n", "-p", strconv.Itoa(pid)).Output()
	if err != nil && len(out) == 0 {
		return nil
	}
	var paths []string
	for _, line := range strings.Split(string(out), "\n") {
		if p, ok := strings.CutPrefix(line, "n"); ok {
			paths = append(paths, p)
		}
	}
	return paths
}

func (r Runtime) claudeSession(pid int) string {
	dir := r.getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		dir = filepath.Join(r.getenv("HOME"), ".claude")
	}
	b, err := os.ReadFile(filepath.Join(dir, "sessions", strconv.Itoa(pid)+".json"))
	var v struct {
		PID     int    `json:"pid"`
		Session string `json:"sessionId"`
	}
	if err != nil || json.Unmarshal(b, &v) != nil || v.PID != pid {
		return ""
	}
	return v.Session
}

// resumeSession 读 block 的 program_resume_records：同一 pid、同一程序上报的 `<program> ... <flag> <id>`。
func (r Runtime) resumeSession(b block, pid int, program, flag string) string {
	var v struct {
		Records []struct {
			Program string   `json:"program"`
			Command []string `json:"command"`
			Owner   struct {
				PID int `json:"pid"`
			} `json:"owner"`
		} `json:"records"`
	}
	if !r.callJSON(&v, "block", "call", "-s", b.Session, "-b", b.ID, "program_resume_records") {
		return ""
	}
	// 多于一个不同候选时无法证明哪个是当前会话：返回空串。records[].chosen 表示下次重启会恢复的记录，不能证明当前会话，不用。
	found := ""
	for _, x := range v.Records {
		if x.Owner.PID != pid || x.Program != program {
			continue
		}
		for i := 0; i+1 < len(x.Command); i++ {
			if x.Command[i] != flag {
				continue
			}
			sess := x.Command[i+1]
			if sess == "" || (found != "" && sess != found) {
				return ""
			}
			found = sess
		}
	}
	return found
}

var (
	csiSeq   = regexp.MustCompile(`\x1b\[([0-9;?]*)([@-~])`)
	oscSeq   = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	otherEsc = regexp.MustCompile(`\x1b[()][0-9A-Za-z]|\x1b[=>78]`)
)

// VisibleScreen 取 capture 输出的最后 rows 行（capture 含回滚历史，末尾恒有换行）。
// ansi 时把 VT 规范化为“每行 SGR 文本”：光标右移展开为空格，去掉 OSC 与其余控制序列，只保留 SGR。
func VisibleScreen(out string, rows int, ansi bool) string {
	out = strings.ReplaceAll(out, "\r\n", "\n")
	out = strings.TrimSuffix(out, "\n")
	if ansi {
		out = oscSeq.ReplaceAllString(out, "")
		out = otherEsc.ReplaceAllString(out, "")
		out = csiSeq.ReplaceAllStringFunc(out, func(s string) string {
			m := csiSeq.FindStringSubmatch(s)
			switch m[2] {
			case "m":
				return s
			case "C":
				n, err := strconv.Atoi(m[1])
				if err != nil || n < 1 {
					n = 1
				}
				return strings.Repeat(" ", n)
			}
			return ""
		})
		out = strings.ReplaceAll(out, "\r", "")
	}
	lines := strings.Split(out, "\n")
	if len(lines) > rows {
		lines = lines[len(lines)-rows:]
	}
	return strings.Join(lines, "\n")
}
