package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// 假 rex：NAKAMA_REX_BIN 指向一个脚本，脚本带 NAKAMA_FAKE_REX_MODE 重新执行测试二进制（同假 herdr / 假 orca）。
// 状态存在 <root>/rex.json（每次调用读改写），argv 逐行追加到 <root>/rex.log。只模拟 internal/runtime/rex 实际使用的子命令。
// 引擎 cc 的会话由 $CLAUDE_CONFIG_DIR/sessions/<pid>.json 提供（session.go）。

type fakeRexProg struct {
	App       string `json:"app"`
	State     string `json:"state"`
	UpdatedAt string `json:"updated_at"`
	OwnerPID  int    `json:"owner_pid"`
}

type fakeRexBlock struct {
	ID    string       `json:"id"`
	Label string       `json:"label"`
	CWD   string       `json:"cwd"`
	Pid   int          `json:"pid"`
	Fg    string       `json:"fg"`
	Prog  *fakeRexProg `json:"prog,omitempty"`
	Input string       `json:"input"`
	Typed string       `json:"typed"`
}

type fakeRexState struct {
	Caller string          `json:"caller"`
	Blocks []*fakeRexBlock `json:"blocks"`
	Next   int             `json:"next"`
	Stamp  int             `json:"stamp"`
}

const fakeRexSession = "S1"

func fakeRex(args []string) {
	root := os.Getenv("NAKAMA_FAKE_REX_ROOT")
	if f, err := os.OpenFile(filepath.Join(root, "rex.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintln(f, strings.Join(args, " "))
		f.Close()
	}
	stFile := filepath.Join(root, "rex.json")
	var st fakeRexState
	if b, err := os.ReadFile(stFile); err == nil {
		json.Unmarshal(b, &st)
	}
	defer func() { saveFakeRex(stFile, st) }()
	fail := func(code int) { os.Exit(code) }
	out := func(v any) {
		b, _ := json.Marshal(v)
		os.Stdout.Write(append(b, '\n'))
	}
	find := func(id string) *fakeRexBlock {
		for _, b := range st.Blocks {
			if b.ID == id {
				return b
			}
		}
		return nil
	}
	if len(args) > 0 && args[0] == "--autostart=false" {
		args = args[1:]
	}
	// 所有调用都经 -s S -b B 寻址的 block 子命令，统一先取出 block。
	block := func(id string) *fakeRexBlock {
		b := find(id)
		if b == nil {
			fail(3) // exitNotFound
		}
		return b
	}
	switch {
	case len(args) >= 1 && args[0] == "whoami":
		out(map[string]string{"block_id": st.Caller})
	case len(args) >= 2 && args[0] == "api" && args[1] == "call" && len(args) >= 3 && args[2] == "session.list":
		out(map[string]any{"sessions": []map[string]string{{"session_id": fakeRexSession}}})
	case len(args) >= 5 && args[0] == "api" && args[2] == "-s" && args[4] == "session.list_blocks":
		var rows []map[string]string
		for _, b := range st.Blocks {
			rows = append(rows, map[string]string{"block_id": b.ID, "label": b.Label, "window_id": "W1"})
		}
		out(map[string]any{"blocks": rows})
	case len(args) >= 5 && args[0] == "api" && args[2] == "-s" && args[4] == "block.event":
		var ev struct {
			Block string `json:"block_id"`
			Event struct {
				Type    string `json:"type"`
				Payload struct {
					Text string `json:"text"`
				} `json:"payload"`
			} `json:"event"`
		}
		in, _ := io.ReadAll(os.Stdin)
		if json.Unmarshal(in, &ev) != nil || ev.Event.Type != "paste" {
			fail(1)
		}
		block(ev.Block).Input = ev.Event.Payload.Text
		if f, err := os.OpenFile(filepath.Join(root, "rex.log"), os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintf(f, "paste-block %s\n", ev.Block)
			f.Close()
		}
		out(map[string]string{})
	case len(args) >= 7 && args[0] == "block" && args[1] == "call" && args[2] == "-s" && args[4] == "-b":
		b := block(args[5])
		switch args[6] {
		case "process":
			fg := map[string]any{"pid": b.Pid + 1, "name": b.Fg, "cwd": b.CWD}
			out(map[string]any{"child": map[string]any{"pid": b.Pid, "name": "login", "cwd": b.CWD}, "foreground": fg})
		case "pwd":
			out(map[string]string{"pwd": "file://" + b.CWD})
		case "size":
			out(map[string]int{"rows": 24})
		case "program_status":
			recs := []any{}
			if b.Prog != nil {
				recs = append(recs, map[string]any{"app": b.Prog.App, "state": b.Prog.State, "updated_at": b.Prog.UpdatedAt, "owner": map[string]int{"pid": b.Prog.OwnerPID}})
			}
			out(map[string]any{"records": recs})
			// NAKAMA_FAKE_REX_EXIT_AFTER_STATUS=<block>：该 block 的 agent 在这次读取之后退出，回到空闲 shell。
			if os.Getenv("NAKAMA_FAKE_REX_EXIT_AFTER_STATUS") == b.ID {
				b.Prog, b.Fg = nil, "-zsh"
			}
		case "program_resume_records":
			out(map[string]any{"records": []any{}})
		default:
			fail(2)
		}
	case len(args) >= 6 && args[0] == "block" && args[1] == "rename":
		if os.Getenv("NAKAMA_FAKE_REX_RENAME_FAIL") != "" {
			fail(1)
		}
		block(args[4]).Label = args[5]
	case len(args) >= 6 && args[0] == "send" && args[1] == "-s" && args[3] == "-b":
		// 只把命令键入 shell；回车才真正执行（见 send-key）。
		block(args[4]).Typed = args[5]
	case len(args) >= 6 && args[0] == "send-key" && args[1] == "-s" && args[3] == "-b":
		b := block(args[4])
		// NAKAMA_FAKE_REX_ENTER_FAIL：回车失败且无效果；NAKAMA_FAKE_REX_ENTER_LOST：回车已生效但返回失败（确认丢失）。
		if os.Getenv("NAKAMA_FAKE_REX_ENTER_FAIL") != "" {
			fail(1)
		}
		if b.Typed != "" {
			fakeRexLaunch(b, b.Typed)
			b.Typed = ""
			// NAKAMA_FAKE_REX_OCCUPY_ON_LAUNCH=<block>：启动后该 block 被前台程序占用（非 shell，无 agent 上报）。
			if other := os.Getenv("NAKAMA_FAKE_REX_OCCUPY_ON_LAUNCH"); other != "" {
				for _, blk := range st.Blocks {
					if blk.ID == other {
						blk.Fg = "vim"
					}
				}
			}
			if os.Getenv("NAKAMA_FAKE_REX_ENTER_LOST") != "" {
				saveFakeRex(stFile, st)
				fail(1)
			}
		} else if b.Input != "" && b.Prog != nil {
			// 回车提交已粘贴的输入：程序开始处理并在同一次调用中完成，updated_at 前进。
			st.Stamp++
			b.Prog.State, b.Prog.UpdatedAt = "done", fmt.Sprintf("u%d", st.Stamp)
			b.Input = ""
		}
	case len(args) >= 5 && args[0] == "capture" && args[1] == "-s" && args[3] == "-b":
		// 空输入框：分隔线、提示行、分隔线，符合 claude 的空 composer 判定。
		block(args[4])
		fmt.Fprint(os.Stdout, "────────────────────\n❯ \n────────────────────\n")
	case len(args) >= 5 && args[0] == "split" && args[1] == "-s" && args[3] == "-b":
		parent := block(args[4])
		st.Next++
		nb := &fakeRexBlock{ID: fmt.Sprintf("B%d", st.Next+1), CWD: parent.CWD, Pid: 100 * (st.Next + 1), Fg: "-zsh"}
		for i, a := range args {
			if a == "-c" && i+1 < len(args) {
				nb.CWD = args[i+1]
			}
		}
		st.Blocks = append(st.Blocks, nb)
		out(map[string]any{"block_ids": []string{nb.ID}})
	default:
		fail(2)
	}
}

func saveFakeRex(path string, st fakeRexState) {
	b, _ := json.Marshal(st)
	os.WriteFile(path, b, 0o644)
}

// fakeRexLaunch 模拟 shell 里运行 cc：前台变成 claude，程序上报 idle，会话文件按 pid 反查；--resume 给出的会话即其会话。
func fakeRexLaunch(b *fakeRexBlock, cmd string) {
	if b.Prog != nil || !hasWord(cmd, "cc") {
		return
	}
	sess := "sess-" + b.ID
	fields := strings.Fields(cmd)
	for i, f := range fields {
		if f == "--resume" && i+1 < len(fields) {
			sess = strings.Trim(fields[i+1], "'")
		}
	}
	if over := os.Getenv("NAKAMA_FAKE_REX_RESUME_SESSION"); over != "" {
		sess = over
	}
	pid := b.Pid + 2 // 每个 block 一个进程，会话文件按 pid 反查
	b.Fg = "claude"
	b.Prog = &fakeRexProg{App: "claude-code", State: "idle", UpdatedAt: "u0", OwnerPID: pid}
	dir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions")
	os.MkdirAll(dir, 0o755)
	body, _ := json.Marshal(map[string]any{"pid": pid, "sessionId": sess})
	os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", pid)), body, 0o644)
}

// hasWord 判断命令行里是否有独立的词（cc 启动命令的 env 前缀之后仍可识别）。
func hasWord(cmd, w string) bool {
	for _, f := range strings.Fields(cmd) {
		if f == w {
			return true
		}
	}
	return false
}

// fakeRexFixture 安装假 rex 并以 B0 为锚点（调用者 REX_BLOCK），运行时选 rex。
func (e *tenv) fakeRexFixture() {
	e.t.Helper()
	exe, _ := os.Executable()
	script := filepath.Join(e.root, "rex")
	body := "#!/bin/sh\nNAKAMA_FAKE_REX_MODE=1 NAKAMA_FAKE_REX_ROOT=" + e.root + " exec " + exe + " \"$@\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		e.t.Fatal(err)
	}
	st := fakeRexState{Caller: "B0", Blocks: []*fakeRexBlock{{ID: "B0", CWD: e.proj, Pid: 100, Fg: "-zsh"}}}
	b, _ := json.Marshal(st)
	os.WriteFile(filepath.Join(e.root, "rex.json"), b, 0o644)
	os.WriteFile(filepath.Join(e.root, "rex.log"), nil, 0o644)
	e.t.Setenv("NAKAMA_REX_BIN", script)
	e.t.Setenv("NAKAMA_RUNTIME", "rex")
	e.t.Setenv("REX_BLOCK", "B0")
	e.t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(e.root, "claude"))
}

// rexCalls 返回假 rex 收到的全部调用（每行一条）。
func (e *tenv) rexCalls() []string {
	b, _ := os.ReadFile(filepath.Join(e.root, "rex.log"))
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

// rexCaller 让假 rex 报告调用者位于 block（whoami 读回），即在该成员 pane 里运行 nakama。
func (e *tenv) rexCaller(block string) {
	e.t.Helper()
	path := filepath.Join(e.root, "rex.json")
	var st fakeRexState
	b, _ := os.ReadFile(path)
	json.Unmarshal(b, &st)
	st.Caller = block
	b, _ = json.Marshal(st)
	os.WriteFile(path, b, 0o644)
	e.t.Setenv("REX_BLOCK", block)
}
