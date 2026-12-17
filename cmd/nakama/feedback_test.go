package main

import (
	"bufio"
	"io"
	"net/url"
	"os"
	"strings"
	"testing"
)

func feedbackQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme+"://"+u.Host+u.Path != issueNewURL {
		t.Fatalf("不是新 issue 链接：%q %v", raw, err)
	}
	return u.Query()
}

func TestFeedbackURLPrefillsErrorWithoutArgValues(t *testing.T) {
	home, _ := os.UserHomeDir()
	log := strings.Repeat("WARN: 填充行\n", 400) + "ERROR: 找不到编组 " + home + "/x\n"
	raw := feedbackURL("0.1.5", "abc123", []string{"send", "--team", "t1", "--title=私密标题", "--file", "/p"}, log)
	q := feedbackQuery(t, raw)
	eq(t, q.Get("title"), "nakama send --team --title --file: 找不到编组 ~/x", "标题：子命令、参数名与首条 ERROR")
	body := q.Get("body")
	has(t, body, "nakama 0.1.5（abc123）", "带版本")
	has(t, body, "ERROR: 找不到编组 ~/x", "带报错，家目录换成 ~")
	for _, secret := range []string{"t1", "私密标题", "/p", home} {
		hasNot(t, body, secret, "不带参数值与家目录")
	}
	if n := strings.Count(body, "WARN: 填充行"); n == 0 || n >= 400 {
		t.Fatalf("日志应截取末尾一段：%d 行", n)
	}
	if len(raw) > 8000 {
		t.Fatalf("链接过长：%d", len(raw))
	}
}

func TestIssueHintOnlyAfterErrorOnTerminal(t *testing.T) {
	for _, c := range []struct {
		tty, fail bool
		want      bool
	}{{true, true, true}, {false, true, false}, {true, false, false}} {
		var buf syncBuf
		a := &app{stdout: &buf, root: t.TempDir(), tee: &errTee{w: &buf}, ttyOut: c.tty, args: []string{"init"}}
		a.stderr = a.tee
		if c.fail {
			_ = a.fail("坏了")
		} else {
			a.warnf("提醒")
		}
		a.issueHint()
		a.issueHint()
		n := strings.Count(buf.String(), issueNewURL)
		if (n == 1) != c.want || n > 1 {
			t.Fatalf("tty=%v fail=%v：链接出现 %d 次\n%s", c.tty, c.fail, n, buf.String())
		}
	}
}

// pick 结果页：链接要在「按回车关闭」之前出现，否则 overlay 关掉后就看不到了。
func TestPickResultPageShowsIssueHintBeforeEnter(t *testing.T) {
	var buf syncBuf
	a := &app{stdout: &buf, root: t.TempDir(), tee: &errTee{w: &buf}, ttyOut: true, args: []string{"pick"}, in: bufio.NewReader(strings.NewReader("\n"))}
	a.stderr = a.tee
	_ = a.pickReject("失败")
	out := buf.String()
	if i, j := strings.Index(out, issueNewURL), strings.Index(out, "按回车关闭"); i < 0 || j < i {
		t.Fatalf("链接应在等待回车之前：\n%s", out)
	}
}

// run() 接线：真实入口在终端里报错时打印链接。
func TestRunPrintsIssueHintOnFailure(t *testing.T) {
	old := feedbackTTY
	feedbackTTY = func(*os.File) bool { return true }
	t.Cleanup(func() { feedbackTTY = old })
	r, w, _ := os.Pipe()
	stderr := os.Stderr
	os.Stderr = w
	code := run([]string{"no-such-command"})
	os.Stderr = stderr
	w.Close()
	b, _ := io.ReadAll(r)
	eq(t, code, 1, "未知子命令非零")
	q := feedbackQuery(t, string(b[strings.Index(string(b), issueNewURL):]))
	has(t, q.Get("body"), "no-such-command", "预填报错")
}
