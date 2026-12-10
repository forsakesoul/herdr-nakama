package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	claudeAsk = "\x1b[0m\x1b[1m请选择\x1b[0m\r\n\r\n" +
		"\x1b[0m\x1b[38;2;87;105;247m❯ \x1b[0m\x1b[38;2;102;102;102m1. \x1b[0m选项 C\r\n     说明\r\n  2. 选项 D\r\n  3. Type something.\r\n" +
		"\x1b[38;2;102;102;102m────────\x1b[0m\r\n  4. Chat about this\r\n\r\n" +
		"\x1b[0m\x1b[38;2;102;102;102mEnter to select · ↑/↓ to navigate · Esc to cancel\x1b[0m"
	claudePerm  = " Do you want to proceed?\r\n ❯ 1. Yes\r\n   2. No\r\n\r\n Esc to cancel · Tab to amend\r\n"
	claudeTrust = "Do you trust the files in this folder?\r\n\r\n ❯ No, exit\r\n   Yes, I trust this folder\r\n\r\n Enter to confirm · Esc to cancel"
	claudeEmpty = "────────\r\n❯ \r\n────────\r\n  ⏵⏵ accept edits on"
)

func TestAwaitingUserScreen(t *testing.T) {
	for name, screen := range map[string]string{"ask": claudeAsk, "permission": claudePerm, "trust": claudeTrust} {
		eq(t, awaitingUser("claude", screen), true, name)
	}
	var far strings.Builder
	far.WriteString("❯ 1. 选项\r\n")
	for i := 0; i < 25; i++ {
		far.WriteString("  说明\r\n")
	}
	far.WriteString("Esc to cancel · Tab to amend")
	for name, c := range map[string][2]string{
		"空输入框": {"claude", claudeEmpty},
		"草稿里写着脚注，后面还有状态栏": {"claude", "────────\r\n❯ Enter to select · Esc to cancel\r\n────────\r\n  ⏵⏵ accept edits on"},
		"运行中的脚注":          {"claude", "  ✻ Working… (esc to interrupt)\r\n"},
		"有脚注无选中行":         {"claude", "some output\r\n Esc to cancel · Tab to amend"},
		"选中行距脚注超过 20 行":   {"claude", far.String()},
		"其他引擎不识别":         {"codex", claudePerm},
	} {
		eq(t, awaitingUser(c[0], c[1]), false, name)
	}
}

// 收件人（Claude Code）停在等待用户的对话框：不投递，原因 awaiting_user；后台补投在此期间不消耗 --wait-idle 额度，有硬上限。
func TestSendAwaitingUserDialog(t *testing.T) {
	e, id, body := sendSetup(t, true)
	name := e.str("roles", "A1", "name")
	sub := filepath.Join(e.str("task_dir"), "op")
	send := []string{"send", "--team", id, "--from", "O1", "--task", "op", "--to", "A1", "--title", "审查", "--file", body}
	prompts := len(e.prompts(name))

	t.Setenv("FAKE_COMPOSER", claudeAsk)
	t.Setenv("FAKE_STATUS", "done")
	out := e.mustFail(send...)
	has(t, out, "awaiting_user", "done + 对话框")
	eq(t, lastRow(sub, "op/O1-000").Note, "awaiting_user", "台账原因")
	eq(t, lastRow(sub, "op/O1-000").Delivery, "NOT_SENT", "未投递")
	eq(t, len(e.prompts(name)), prompts, "零输入")

	t.Setenv("FAKE_STATUS", "blocked")
	has(t, e.mustFail(append(send, "--set", "k=v")...), "awaiting_user", "blocked + 对话框")
	eq(t, lastRow(sub, "op/O1-001").Note, "awaiting_user", "blocked 时同样记 awaiting_user")
	t.Setenv("FAKE_COMPOSER", "")
	has(t, e.mustFail(append(send, "--set", "k=w")...), "当前状态为 blocked", "blocked 无对话框维持原状")

	// 对话框持续约 1.5 秒后消失：--wait-idle 1s 也能送达，等待用户期间不消耗额度。
	t.Setenv("FAKE_STATUS", "done")
	t.Setenv("FAKE_COMPOSER", "")
	screenFile := filepath.Join(e.root, "composer.txt")
	os.WriteFile(screenFile, []byte(claudeAsk), 0o644)
	t.Setenv("FAKE_COMPOSER_FILE", screenFile)
	cleared := make(chan struct{})
	go func() {
		defer close(cleared)
		time.Sleep(1500 * time.Millisecond)
		os.WriteFile(screenFile, nil, 0o644)
	}()
	has(t, e.mustRun("send", "--team", id, "--from", "O1", "--resend", "op/O1-000", "--wait-idle", "1s"), "delivery=SENT", "对话框消失后送达")
	<-cleared
	eq(t, len(e.prompts(name)), prompts+1, "一次投递")

	// 硬上限：对话框一直不消失，累计等待到上限后 timeout，仍为 NOT_SENT。
	old := awaitingUserCap
	awaitingUserCap = 300 * time.Millisecond
	defer func() { awaitingUserCap = old }()
	os.WriteFile(screenFile, []byte(claudeAsk), 0o644)
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op/O1-001", "--wait-idle", "30m"), "timeout", "硬上限")
	eq(t, lastRow(sub, "op/O1-001").Delivery, "NOT_SENT", "台账保留未投递")
}
