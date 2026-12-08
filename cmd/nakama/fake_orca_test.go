package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 假 orca：NAKAMA_ORCA_BIN 指向一个脚本，脚本带 NAKAMA_FAKE_ORCA_MODE 重新执行测试二进制（同假 herdr 的做法）。
// 状态存在 <root>/orca.json，argv 逐行追加到 <root>/orca.log；JSON 形态取自 P3a 的真实样本。
type fakeTerm struct {
	Inc, Tab, Leaf, WT, CWD string
	Screen                  []string
	Draft                   *string
}

type fakeAgent struct {
	Pane    string // tab:leaf
	Agent   string
	State   string
	Session *string
}

type fakeOrcaState struct {
	RuntimeID string
	N         int
	Terms     map[string]*fakeTerm
	Agents    []fakeAgent
}

func (e *tenv) orcaPaths() (state, log string) {
	return filepath.Join(e.root, "orca.json"), filepath.Join(e.root, "orca.log")
}

// fakeOrca 安装假 orca 并让当前进程处于 term_1（wt1/tab1:leaf1）这个终端里。
func (e *tenv) fakeOrca() {
	e.t.Helper()
	exe, _ := os.Executable()
	script := filepath.Join(e.root, "orca")
	body := "#!/bin/sh\nNAKAMA_FAKE_ORCA_MODE=1 NAKAMA_FAKE_ORCA_ROOT=" + e.root + " exec " + exe + " \"$@\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		e.t.Fatal(err)
	}
	st, log := e.orcaPaths()
	writeFakeState(st, &fakeOrcaState{RuntimeID: "rt1", Terms: map[string]*fakeTerm{
		"term_1": {Inc: "inc1", Tab: "tab1", Leaf: "leaf1", WT: "wt1", CWD: e.proj},
	}})
	os.WriteFile(log, nil, 0o644)
	e.t.Setenv("NAKAMA_ORCA_BIN", script)
	e.inTerm("term_1")
}

// inTerm 把调用者环境设成某个终端（成员 pane 里运行 nakama 时的样子）。
func (e *tenv) inTerm(handle string) {
	e.t.Helper()
	st, _ := e.orcaPaths()
	s := readFakeState(st)
	tm := s.Terms[handle]
	if tm == nil {
		e.t.Fatalf("假 orca 没有终端 %s", handle)
	}
	e.t.Setenv("ORCA_TERMINAL_HANDLE", handle)
	e.t.Setenv("ORCA_PANE_KEY", tm.Tab+":"+tm.Leaf)
	e.t.Setenv("ORCA_WORKTREE_ID", tm.WT)
	e.t.Setenv("ORCA_RUNTIME_SOURCE_INCARNATION", s.RuntimeID)
}

func (e *tenv) orcaLog() []string {
	_, log := e.orcaPaths()
	b, _ := os.ReadFile(log)
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// orcaCalls 返回以 prefix 开头（如 "terminal send"）的调用行。
func (e *tenv) orcaCalls(prefix string) []string {
	var out []string
	for _, l := range e.orcaLog() {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return out
}

func readFakeState(file string) *fakeOrcaState {
	b, _ := os.ReadFile(file)
	var s fakeOrcaState
	json.Unmarshal(b, &s)
	return &s
}

func writeFakeState(file string, s *fakeOrcaState) {
	b, _ := json.Marshal(s)
	os.WriteFile(file, b, 0o644)
}

var fakeLaunchRe = regexp.MustCompile(`^(?:[A-Z_]+=\S+ )*(codex|cc)\b`)

func fakeOrca(args []string) {
	root := os.Getenv("NAKAMA_FAKE_ORCA_ROOT")
	stFile, logFile := filepath.Join(root, "orca.json"), filepath.Join(root, "orca.log")
	// 日志行里 argv 以空格连接，--text 的值保持原样（含空格）。
	if f, err := os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintln(f, strings.Join(args, " "))
		f.Close()
	}
	s := readFakeState(stFile)
	flag := func(name string) string {
		for i, a := range args {
			if a == name && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	has := func(name string) bool {
		for _, a := range args {
			if a == name {
				return true
			}
		}
		return false
	}
	reply := func(result any) {
		b, _ := json.Marshal(map[string]any{"id": "x", "ok": true, "result": result})
		fmt.Println(string(b))
		os.Exit(0)
	}
	fail := func(code string) {
		b, _ := json.Marshal(map[string]any{"id": "x", "ok": false, "error": map[string]any{"code": code, "data": map[string]any{"effectsApplied": false}}})
		fmt.Println(string(b))
		os.Exit(1)
	}
	term := func() (*fakeTerm, string) {
		h := flag("--terminal")
		t := s.Terms[h]
		if t == nil {
			fail("terminal_handle_stale")
		}
		return t, h
	}
	showJSON := func(h string, t *fakeTerm) map[string]any {
		return map[string]any{"handle": h, "incarnationId": t.Inc, "orphaned": false, "worktreeId": t.WT, "worktreePath": t.CWD,
			"tabId": t.Tab, "leafId": t.Leaf, "connected": true, "writable": true}
	}
	agentOf := func(t *fakeTerm) *fakeAgent {
		for i := range s.Agents {
			if s.Agents[i].Pane == t.Tab+":"+t.Leaf {
				return &s.Agents[i]
			}
		}
		return nil
	}
	if os.Getenv("FAKE_ORCA_DOWN") != "" {
		os.Exit(3)
	}
	key := args[0]
	if len(args) > 1 && !strings.HasPrefix(args[1], "--") {
		key += " " + args[1]
	}
	switch key {
	case "status":
		reply(map[string]any{"runtime": map[string]any{"runtimeId": s.RuntimeID}})
	case "terminal show":
		t, h := term()
		reply(map[string]any{"terminal": showJSON(h, t)})
	case "terminal split":
		base, _ := term()
		s.N++
		h := fmt.Sprintf("term_%d", s.N+1)
		s.Terms[h] = &fakeTerm{Inc: fmt.Sprintf("inc%d", s.N+1), Tab: base.Tab, Leaf: fmt.Sprintf("leaf%d", s.N+1), WT: base.WT, CWD: base.CWD}
		writeFakeState(stFile, s)
		reply(map[string]any{"split": map[string]any{"handle": h, "tabId": base.Tab, "leafId": s.Terms[h].Leaf}})
	case "terminal send":
		t, h := term()
		text := flag("--text")
		if !has("--wait-submit") {
			// 向 shell 键入启动命令：agent 随之出现（codex 首轮前没有 session，claude 一启动就有）。
			if m := fakeLaunchRe.FindStringSubmatch(text); m != nil {
				a := fakeAgent{Pane: t.Tab + ":" + t.Leaf, Agent: map[string]string{"codex": "codex", "cc": "claude"}[m[1]], State: "done"}
				if a.Agent == "claude" {
					sess := "sess-" + h
					a.Session = &sess
				}
				s.Agents = append(s.Agents, a)
				t.Screen = map[string][]string{"codex": {"", "› Ask Codex to do anything", "", "  gpt"}, "claude": {"", "❯ ", ""}}[a.Agent]
				writeFakeState(stFile, s)
			}
			reply(map[string]any{"send": map[string]any{"handle": h, "accepted": true}})
		}
		a := agentOf(t)
		if a == nil || os.Getenv("FAKE_ORCA_SEND_ERROR") != "" {
			fail("terminal_not_writable")
		}
		if a.Session == nil {
			sess := "csess-" + h
			a.Session = &sess
			writeFakeState(stFile, s)
		}
		reply(map[string]any{"send": map[string]any{"handle": h, "accepted": true, "prompt": map[string]any{
			"stages": []string{"input_accepted", "turn_started"}, "provider": a.Agent, "observation": "supported"}}})
	case "terminal wait":
		_, h := term()
		reply(map[string]any{"wait": map[string]any{"handle": h, "condition": "tui-idle", "satisfied": true}})
	case "terminal read":
		t, h := term()
		if os.Getenv("FAKE_ORCA_SCREEN_FAIL") != "" {
			fail("read_failed")
		}
		tm := showJSON(h, t)
		tail := t.Screen
		if tail == nil {
			tail = []string{"$ "}
		}
		tm["tail"] = tail
		if t.Draft != nil {
			tm["draft"] = *t.Draft
		}
		reply(map[string]any{"terminal": tm})
	case "agent list":
		var list []map[string]any
		for _, a := range s.Agents {
			list = append(list, map[string]any{"orcaSessionId": a.Session, "kind": "terminal", "agent": a.Agent, "state": a.State, "paneKey": a.Pane})
		}
		reply(map[string]any{"agents": list, "truncated": false})
	}
	fail("unknown_command")
}

func (e *tenv) orcaTeamFile() (id, path string) {
	dir := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "orca", "teams")
	ents, _ := os.ReadDir(dir)
	if len(ents) == 0 {
		e.t.Fatal("Orca store 里没有编组")
	}
	id = strings.TrimSuffix(ents[0].Name(), ".json")
	return id, filepath.Join(dir, ents[0].Name())
}

func (e *tenv) orcaState() map[string]any {
	_, p := e.orcaTeamFile()
	b, err := os.ReadFile(p)
	if err != nil {
		e.t.Fatal(err)
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

var _ = testing.Short
