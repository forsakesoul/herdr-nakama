package main

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
)

const issueNewURL = "https://github.com/forsakesoul/nakama/issues/new"

// 预填的日志只取末尾这么多字节：整条链接要能在终端里点开，GitHub 也拒绝过长的 URL。
const feedbackLogMax = 1500

// 只有人在终端前看到报错时才给链接；agent 的 shell 工具不是终端，不让长链接灌进它的上下文。
var feedbackTTY = func(f *os.File) bool { return fdIsTTY(f.Fd()) }

// errTee 把写往 stderr 的内容原样转发，同时保留末尾一段供反馈预填。
type errTee struct {
	w   io.Writer
	mu  sync.Mutex
	buf []byte
	err bool // 写过 ERROR 行
}

func (t *errTee) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 4*feedbackLogMax {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-2*feedbackLogMax:]...)
	}
	if bytes.Contains(p, []byte("ERROR: ")) {
		t.err = true
	}
	t.mu.Unlock()
	return t.w.Write(p)
}

func (t *errTee) log() (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf), t.err
}

// feedbackURL 生成预填好的新 issue 链接。只带子命令和参数名，不带参数值（可能含标题、路径等私人内容）；
// 日志里的家目录换成 ~。链接只打印给用户，是否提交、提交前删改什么由用户决定。
func feedbackURL(version, rev string, args []string, log string) string {
	cmd := "nakama"
	for i, v := range args {
		if i == 0 || strings.HasPrefix(v, "-") {
			cmd += " " + strings.SplitN(v, "=", 2)[0]
		}
	}
	if home, _ := os.UserHomeDir(); home != "" {
		log = strings.ReplaceAll(log, home, "~")
	}
	log = strings.TrimSpace(log)
	if len(log) > feedbackLogMax {
		log = log[len(log)-feedbackLogMax:]
		if i := strings.IndexByte(log, '\n'); i >= 0 {
			log = log[i+1:] // 从完整的一行开始，也避开被截断的多字节字符
		}
		log = strings.ToValidUTF8(log, "")
	}
	first := ""
	for _, line := range strings.Split(log, "\n") {
		if s, ok := strings.CutPrefix(line, "ERROR: "); ok {
			first = s
			break
		}
	}
	if r := []rune(first); len(r) > 60 {
		first = string(r[:60]) + "…"
	}
	rt := os.Getenv("NAKAMA_RUNTIME")
	if rt == "" {
		rt = "herdr"
	}
	body := fmt.Sprintf(L("## 现象\n\n<!-- 当时想做什么、实际发生了什么 -->\n\n## 环境\n\n- nakama %s（%s）\n- %s/%s，运行时 %s\n- 命令：`%s`\n\n## 报错日志\n\n<!-- 自动截取，提交前请检查并删去不想公开的内容 -->\n\n```\n%s\n```\n"),
		version, rev, runtime.GOOS, runtime.GOARCH, rt, cmd, log)
	q := url.Values{"title": {cmd + ": " + first}, "body": {body}}
	return issueNewURL + "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
}

// issueHint 在报错后打印一次反馈链接；pick 结果页在等待回车前调用，其他命令在退出前调用。
func (a *app) issueHint() {
	if a.tee == nil || a.hinted || !a.ttyOut {
		return
	}
	log, failed := a.tee.log()
	if !failed {
		return
	}
	a.hinted = true
	rev := "unknown"
	if st := currentBuild(); st.ok {
		rev = short(st.revision)
	}
	fmt.Fprintf(a.tee.w, L("遇到问题？可提交 issue（已预填本次报错，提交前可修改）：\n%s\n"), feedbackURL(a.localVersion(), rev, a.args, log))
}
