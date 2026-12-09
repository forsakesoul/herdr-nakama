package orca

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/herdr-nakama/internal/runtime"
)

func sample(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fake 按子命令前两个词分派样本，并记录 argv。
type fake struct {
	t     *testing.T
	by    map[string][]byte
	calls [][]string
}

func (f *fake) exec(args ...string) ([]byte, int) {
	f.calls = append(f.calls, args)
	key := args[0] + " " + args[1]
	if args[0] == "status" {
		key = "status"
	}
	out, ok := f.by[key]
	if !ok {
		f.t.Fatalf("意外调用 %v", args)
	}
	return out, 0
}

func newRT(t *testing.T, env map[string]string, by map[string]string) (Runtime, *fake) {
	f := &fake{t: t, by: map[string][]byte{}}
	for k, v := range by {
		if raw, ok := strings.CutPrefix(v, "raw:"); ok {
			f.by[k] = []byte(raw)
		} else if strings.HasPrefix(v, "{") {
			f.by[k] = []byte(v)
		} else {
			f.by[k] = sample(t, v)
		}
	}
	return Runtime{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Exec: f.exec, Getenv: func(k string) string {
		if strings.Contains(k, "TOKEN") {
			t.Fatalf("不得读取敏感变量 %s", k)
		}
		return env[k]
	}}, f
}

func showOf(t *testing.T, name string) terminalJSON {
	var v struct {
		Result struct {
			Terminal terminalJSON `json:"terminal"`
		} `json:"result"`
	}
	if err := json.Unmarshal(sample(t, name), &v); err != nil {
		t.Fatal(err)
	}
	return v.Result.Terminal
}

func runtimeIDOf(t *testing.T) string {
	var v struct {
		Result struct{ Runtime struct{ RuntimeID string } }
	}
	json.Unmarshal(sample(t, "status"), &v)
	return v.Result.Runtime.RuntimeID
}

func TestCaller(t *testing.T) {
	open := showOf(t, "show_open")
	good := map[string]string{
		"ORCA_TERMINAL_HANDLE": open.Handle, "ORCA_PANE_KEY": open.TabID + ":" + open.LeafID,
		"ORCA_WORKTREE_ID": open.WorktreeID, "ORCA_RUNTIME_SOURCE_INCARNATION": runtimeIDOf(t),
		"ORCA_AGENT_HOOK_TOKEN": "secret-value",
	}
	with := func(k, v string) map[string]string {
		m := map[string]string{}
		for a, b := range good {
			m[a] = b
		}
		m[k] = v
		return m
	}
	stale := `{"ok":false,"error":{"code":"terminal_handle_stale","message":"terminal_handle_stale"}}`
	cases := []struct {
		name string
		env  map[string]string
		show string
		want string // 空=成功
	}{
		{"成功", good, "show_open", ""},
		{"缺环境", with("ORCA_TERMINAL_HANDLE", ""), "show_open", "orca_context_missing"},
		{"handle 失效", good, stale, "terminal_handle_stale"},
		{"show 其他失败", good, `{"ok":false,"error":{"code":"x"}}`, "orca_show_failed"},
		{"已关闭", good, "show_closed", "orca_terminal_closed"},
		{"Orca 重启后孤儿", good, "show_orphaned", "orca_orphaned"},
		{"runtime 重启", with("ORCA_RUNTIME_SOURCE_INCARNATION", "old-runtime"), "show_open", "orca_runtime_restarted"},
		{"paneKey 不一致", with("ORCA_PANE_KEY", "tab:leaf"), "show_open", "orca_context_mismatch"},
		{"worktree 不一致", with("ORCA_WORKTREE_ID", "other::/x"), "show_open", "orca_context_mismatch"},
	}
	for _, c := range cases {
		rt, _ := newRT(t, c.env, map[string]string{"terminal show": c.show, "status": "status"})
		self, err := rt.Caller()
		if c.want == "" {
			if err != nil || self.Handle != open.Handle || self.RuntimeID != runtimeIDOf(t) {
				t.Errorf("%s：期望成功，得到 %v %v", c.name, self, err)
			}
			continue
		}
		oe, _ := err.(*Error)
		if oe == nil || oe.Code != c.want {
			t.Errorf("%s：期望 %s，得到 %v", c.name, c.want, err)
		} else if strings.Contains(err.Error(), "secret-value") {
			t.Errorf("%s：错误文本含敏感值", c.name)
		}
	}
	rt, _ := newRT(t, good, map[string]string{"terminal show": "show_open", "status": `{"ok":false}`})
	if _, err := rt.Caller(); err == nil || err.(*Error).Code != "orca_unreachable" {
		t.Errorf("status 不可用应 orca_unreachable：%v", err)
	}
}

func TestBinNeverUsesElectronMain(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{nil, defaultBin},
		{map[string]string{"NAKAMA_ORCA_BIN": "/x/orca"}, "/x/orca"},
		{map[string]string{"NAKAMA_ORCA_BIN": "/x/orca", "ORCA_CLI_BIN_DIR": "/y"}, "/x/orca"},
		{map[string]string{"ORCA_CLI_BIN_DIR": "/y"}, "/y/orca"},
		{map[string]string{"NAKAMA_ORCA_BIN": "/Applications/Orca.app/Contents/MacOS/orca"}, defaultBin},
		{map[string]string{"ORCA_CLI_BIN_DIR": "/Applications/Orca.app/Contents/MacOS"}, defaultBin},
	} {
		if got := bin(env(c.env)); got != c.want {
			t.Errorf("%v → %s，期望 %s", c.env, got, c.want)
		}
	}
}

func TestSubmitClassification(t *testing.T) {
	cases := []struct {
		name, send string
		want       runtime.SubmitKind
		code       string
	}{
		{"codex 收据 turn_started", "send_codex_ok", runtime.SubmitSent, ""},
		{"claude 收据 turn_started", "send_claude_ok", runtime.SubmitSent, ""},
		{"终端不可写（effectsApplied:false）", "send_error_not_writable", runtime.SubmitBlocked, "terminal_not_writable"},
		{"agent_prompt_blocked", `{"ok":false,"error":{"code":"agent_prompt_blocked","data":{"effectsApplied":false}}}`, runtime.SubmitBlocked, "agent_prompt_blocked"},
		{"handle 失效", `{"ok":false,"error":{"code":"terminal_handle_stale","data":{"effectsApplied":false}}}`, runtime.SubmitBlocked, "terminal_handle_stale"},
		{"未声明 effectsApplied 的拒绝码仍不明", `{"ok":false,"error":{"code":"terminal_not_writable"}}`, runtime.SubmitFailed, "terminal_not_writable"},
		{"effectsApplied:true", `{"ok":false,"error":{"code":"terminal_not_writable","data":{"effectsApplied":true}}}`, runtime.SubmitFailed, "terminal_not_writable"},
		{"其他错误", `{"ok":false,"error":{"code":"internal"}}`, runtime.SubmitFailed, "internal"},
		{"provider 不支持观测（真实 shell 样本）", "send_unsupported", runtime.SubmitFailed, "provider_unsupported"},
		{"只到 input_accepted", `{"ok":true,"result":{"send":{"prompt":{"stages":["input_accepted"],"provider":"codex","observation":"supported"}}}}`, runtime.SubmitFailed, "input_accepted_only"},
		{"坏 JSON", `raw:not json`, runtime.SubmitFailed, "invalid_response"},
		{"result 坏", `{"ok":true,"result":5}`, runtime.SubmitFailed, "invalid_response"},
	}
	for _, c := range cases {
		rt, f := newRT(t, nil, map[string]string{"terminal send": c.send})
		got := rt.Submit("term_x", "hello", runtime.SubmitOpts{})
		if got.Kind != c.want || got.Code != c.code {
			t.Errorf("%s：得到 %+v，期望 kind=%d code=%q", c.name, got, c.want, c.code)
		}
		if a := strings.Join(f.calls[0], " "); !strings.Contains(a, "terminal send --terminal term_x --text hello --enter --wait-submit 20") {
			t.Errorf("%s：argv %s", c.name, a)
		}
	}
}

func TestSubmitWaitsForIdle(t *testing.T) {
	for _, c := range []struct {
		name, wait string
		want       runtime.SubmitKind
		code       string
	}{
		{"空闲", "wait_ok", runtime.SubmitSent, ""},
		{"超时", "wait_timeout", runtime.SubmitTimeout, "timeout"},
		{"提交已证实后 wait 其他错误仍是 Timeout", `{"ok":false,"error":{"code":"boom"}}`, runtime.SubmitTimeout, "boom"},
		{"提交已证实后 wait 坏 JSON 仍是 Timeout", `raw:not json`, runtime.SubmitTimeout, "invalid_response"},
	} {
		rt, f := newRT(t, nil, map[string]string{"terminal send": "send_codex_ok", "terminal wait": c.wait})
		got := rt.Submit("term_x", "hi", runtime.SubmitOpts{Wait: 120 * time.Second})
		if got.Kind != c.want || got.Code != c.code {
			t.Errorf("%s：得到 %+v", c.name, got)
		}
		if a := strings.Join(f.calls[1], " "); !strings.Contains(a, "terminal wait --terminal term_x --for tui-idle --timeout-ms 120000") {
			t.Errorf("%s：wait argv %s", c.name, a)
		}
	}
	// 收据不能证明提交时不应进入等待。
	rt, f := newRT(t, nil, map[string]string{"terminal send": "send_unsupported"})
	rt.Submit("term_x", "hi", runtime.SubmitOpts{Wait: time.Second})
	if len(f.calls) != 1 {
		t.Errorf("未证明提交就等待了：%v", f.calls)
	}
}

func TestWait(t *testing.T) {
	rt, f := newRT(t, nil, map[string]string{"terminal wait": "wait_ok"})
	for _, until := range [][]string{nil, {"idle"}, {"working", "done"}} {
		if !rt.Wait("term_x", time.Second, until...) {
			t.Errorf("until=%v 应走 tui-idle 并满足", until)
		}
	}
	n := len(f.calls)
	for _, until := range [][]string{{"working"}, {"blocked", "unknown"}} {
		if rt.Wait("term_x", time.Second, until...) {
			t.Errorf("until=%v Orca 无对应状态，应立即 false", until)
		}
	}
	if len(f.calls) != n {
		t.Error("无对应状态时不应调用 orca")
	}
	rt, _ = newRT(t, nil, map[string]string{"terminal wait": "wait_timeout"})
	if rt.Wait("term_x", time.Second) {
		t.Error("超时应为 false")
	}
	if a := strings.Join(f.calls[0], " "); !strings.Contains(a, "--timeout-ms 1000") {
		t.Errorf("argv %s", a)
	}
}

func TestAgentPaneAndScreen(t *testing.T) {
	open := showOf(t, "show_open")
	rt, _ := newRT(t, nil, map[string]string{"terminal show": "show_open", "agent list": "agent_list"})
	if _, ok := rt.Agent(open.Handle); ok {
		t.Error("该终端不在 agent list 中（纯 shell）应为 false")
	}
	p, ok := rt.Pane(open.Handle)
	if !ok || p.PaneID != open.Handle || p.TerminalID != open.IncarnationID || p.TabID != open.TabID || p.WorkspaceID != open.WorktreeID || p.ScrollOffset != nil {
		t.Errorf("Pane = %+v", p)
	}
	// 与 agent list 中某项同 paneKey 的终端：构造 show 使 paneKey 对上。
	show := strings.NewReplacer(open.TabID, "ce0322b7-9b6e-4fef-b0d7-db46d840878d", open.LeafID, "80983d74-cf1e-4bd1-b0fe-157dcd3c5bfa").Replace(string(sample(t, "show_open")))
	rt, _ = newRT(t, nil, map[string]string{"terminal show": show, "agent list": "agent_list"})
	o, ok := rt.Agent(open.Handle)
	if !ok || o.Kind != "claude" || o.Session != "5bff9196-3228-4bce-885c-7df5e5ba5202" || o.Status != "done" || o.TerminalID != open.IncarnationID || o.PaneID != open.Handle {
		t.Errorf("Agent = %+v", o)
	}
	// 孤儿终端的状态不可信。
	orphan := strings.NewReplacer(open.TabID, "ce0322b7-9b6e-4fef-b0d7-db46d840878d", open.LeafID, "80983d74-cf1e-4bd1-b0fe-157dcd3c5bfa", `"orphaned": false`, `"orphaned": true`).Replace(string(sample(t, "show_open")))
	rt, _ = newRT(t, nil, map[string]string{"terminal show": orphan, "agent list": "agent_list"})
	if o, ok := rt.Agent(open.Handle); !ok || o.Status != "unknown" {
		t.Errorf("orphaned 应为 unknown：%+v", o)
	}
	// working 样本与未观察过的 state。
	working := strings.NewReplacer(open.TabID, "11111111-1111-4111-8111-111111111111", open.LeafID, "22222222-2222-4222-8222-222222222222").Replace(string(sample(t, "show_open")))
	rt, _ = newRT(t, nil, map[string]string{"terminal show": working, "agent list": "agent_list"})
	if o, ok := rt.Agent(open.Handle); !ok || o.Status != "working" {
		t.Errorf("working 应映射为 working：%+v", o)
	}
	for _, c := range []struct{ state, want string }{{"working", "working"}, {"done", "done"}, {"blocked", "unknown"}, {"", "unknown"}} {
		if got := agentStatus(terminalJSON{Connected: true}, c.state); got != c.want {
			t.Errorf("agentStatus(%q)=%s want %s", c.state, got, c.want)
		}
	}
	if agentStatus(terminalJSON{Connected: false}, "working") != "unknown" || agentStatus(terminalJSON{Connected: true, Orphaned: true}, "done") != "unknown" {
		t.Error("未连接或 orphaned 必须 unknown")
	}
	if _, ok := rt.Screen("term_x", true); ok {
		t.Error("ansi=true 必须 ok=false")
	}
}

func TestScreenDraftAndSplit(t *testing.T) {
	cases := composerCases(t)
	var cl composerCase
	for _, c := range cases {
		if c.Label == "claude.draft" {
			cl = c
		}
	}
	b, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{"terminal": map[string]any{"handle": "term_x", "tail": strings.Split(cl.Screen, "\n"), "draft": cl.Draft}}})
	rt, f := newRT(t, nil, map[string]string{"terminal read": string(b)})
	text, draft, ok := rt.ScreenDraft("term_x")
	if !ok || text != cl.Screen || draft == nil || *draft != *cl.Draft {
		t.Errorf("ScreenDraft = %q %v %v", text, draft, ok)
	}
	if text2, ok := rt.Screen("term_x", false); !ok || text2 != cl.Screen {
		t.Error("Screen(ansi=false) 应返回纯文本")
	}
	if a := strings.Join(f.calls[0], " "); !strings.Contains(a, "terminal read --terminal term_x --screen") {
		t.Errorf("argv %s", a)
	}

	rt, f = newRT(t, nil, map[string]string{"terminal split": "split", "terminal show": "show_open"})
	p, ok := rt.Split("term_base", "right", "/ignored")
	if !ok || p.PaneID != showOf(t, "show_open").Handle {
		t.Errorf("Split = %+v %v", p, ok)
	}
	if a := strings.Join(f.calls[0], " "); !strings.Contains(a, "terminal split --terminal term_base --direction horizontal") || strings.Contains(a, "ignored") {
		t.Errorf("argv %s", a)
	}
	// split 样本形状是 result.split，缺 handle 即失败。
	rt, _ = newRT(t, nil, map[string]string{"terminal split": `{"ok":true,"result":{"terminal":{"handle":"term_y"}}}`})
	if _, ok := rt.Split("b", "down", ""); ok {
		t.Error("缺 result.split.handle 应失败")
	}
}

func TestUnsupportedCapabilities(t *testing.T) {
	rt := Runtime{Exec: func(args ...string) ([]byte, int) { t.Fatalf("不应调用 orca：%v", args); return nil, 0 }}
	if rt.Rename("h", "n") || rt.StartOnce("n", "k", "h", nil) != runtime.StartFailed {
		t.Error("无对应能力的方法必须明确失败")
	}
	if s, _ := rt.Occupancy("h"); s != "unknown" {
		t.Error("Occupancy 必须 unknown")
	}
	if _, s := rt.NameOwner("n"); s != "unknown" {
		t.Error("NameOwner 必须 unknown")
	}
	rt.Refresh()
}

func TestRunTypesCommandIntoShell(t *testing.T) {
	rt, f := newRT(t, nil, map[string]string{"terminal send": `{"ok":true,"result":{"send":{"handle":"h","accepted":true}}}`})
	if !rt.Run("h", "cc --model 'x'") {
		t.Fatal("ok:true 即为 true")
	}
	want := []string{"terminal", "send", "--terminal", "h", "--text", "cc --model 'x'", "--enter", "--json"}
	if got := f.calls[0]; strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("argv = %q，want %q（不带 --wait-submit：终端上还没有 agent）", got, want)
	}
	rt, _ = newRT(t, nil, map[string]string{"terminal send": `{"ok":false,"error":{"code":"terminal_not_writable"}}`})
	if rt.Run("h", "cc") {
		t.Error("ok:false 必须为 false")
	}
}
