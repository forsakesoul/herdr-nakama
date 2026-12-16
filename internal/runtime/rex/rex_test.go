package rex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

// fake 按参数（去掉 --autostart=false）应答；program_status 依次取 status 中的样本，最后一个保持不变。
type fake struct {
	resp   map[string]string
	status []string
	calls  []string
	stdin  []string
}

func (f *fake) exec(stdin []byte, args ...string) ([]byte, int) {
	if args[0] != "--autostart=false" {
		panic("missing --autostart=false")
	}
	k := strings.Join(args[1:], " ")
	f.calls = append(f.calls, k)
	f.stdin = append(f.stdin, string(stdin))
	if strings.HasSuffix(k, " program_status") && len(f.status) > 0 {
		s := f.status[0]
		if len(f.status) > 1 {
			f.status = f.status[1:]
		}
		return []byte(s), 0
	}
	if v, ok := f.resp[k]; ok {
		return []byte(v), 0
	}
	return nil, exitNotFound
}

func newFake(status ...string) *fake {
	return &fake{status: status, resp: map[string]string{
		"api call session.list":                         `{"sessions":[{"session_id":"S1"},{"session_id":"S2"}]}`,
		"api call -s S1 session.list_blocks":            `{"blocks":[{"block_id":"B0","label":"O1","window_id":"W1"}]}`,
		"api call -s S2 session.list_blocks":            `{"blocks":[{"block_id":"B1","window_id":"W2"}]}`,
		"block call -s S2 -b B1 process":                `{"child":{"pid":100,"name":"login","cwd":"/"},"foreground":{"pid":101,"name":"-zsh","cwd":"/fg"}}`,
		"block call -s S2 -b B1 pwd":                    `{"pwd":"file://host/proj%20x"}`,
		"block call -s S2 -b B1 program_resume_records": `{"records":[{"program":"pi","command":["pi","--model","m","--session","sid-9"],"owner":{"pid":200}}]}`,
	}}
}

func (f *fake) rt(env map[string]string) Runtime {
	return Runtime{
		Exec:   f.exec,
		Getenv: func(k string) string { return env[k] },
		OpenFiles: func(int) []string {
			return []string{"/h/.codex/sessions/2026/12/14/rollout-x-0199aaaa-bbbb-7ccc-8ddd-eeeeffff0000.jsonl"}
		},
		Poll: time.Millisecond,
	}
}

func TestAgent(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "sessions"), 0o700)
	os.WriteFile(filepath.Join(dir, "sessions", "300.json"), []byte(`{"pid":300,"sessionId":"c-1"}`), 0o600)
	env := map[string]string{"CLAUDE_CONFIG_DIR": dir}
	cases := []struct {
		name, status string
		want         runtime.Agent
		ok           bool
	}{
		{"pi error is idle", `{"records":[{"app":"pi","state":"error","owner":{"pid":200}}]}`,
			runtime.Agent{PaneID: "B1", TerminalID: "pid:100", Kind: "pi", Session: "sid-9", Status: "idle"}, true},
		{"blocked child wins", `{"records":[{"app":"codex","state":"idle","owner":{"pid":5}},{"id":"trust","app":"codex","state":"blocked","owner":{"pid":5}}]}`,
			runtime.Agent{PaneID: "B1", TerminalID: "pid:100", Kind: "codex", Session: "0199aaaa-bbbb-7ccc-8ddd-eeeeffff0000", Status: "blocked"}, true},
		{"claude session file", `{"records":[{"app":"claude-code","state":"working","owner":{"pid":300}}]}`,
			runtime.Agent{PaneID: "B1", TerminalID: "pid:100", Kind: "claude", Session: "c-1", Status: "working"}, true},
		{"unknown app", `{"records":[{"app":"vim","state":"idle"}]}`, runtime.Agent{}, false},
		{"shell only", `{"records":[]}`, runtime.Agent{}, false},
	}
	for _, c := range cases {
		got, ok := newFake(c.status).rt(env).Agent("B1")
		if ok != c.ok || got != c.want {
			t.Errorf("%s: got %+v %v, want %+v %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestPaneAndGone(t *testing.T) {
	f := newFake()
	p, ok := f.rt(nil).Pane("B1")
	if !ok || p.CWD != "/proj x" || p.WorkspaceID != "S2" || p.TabID != "W2" || p.TerminalID != "pid:100" || p.ScrollOffset == nil || *p.ScrollOffset != 0 {
		t.Fatalf("pane: %+v %v", p, ok)
	}
	if !f.rt(nil).PaneGone("B9") || f.rt(nil).PaneGone("B1") {
		t.Fatal("gone only when every session lists without the block")
	}
	delete(f.resp, "api call -s S1 session.list_blocks")
	if f.rt(nil).PaneGone("B9") {
		t.Fatal("an unreadable session must not prove the block gone")
	}
}

func TestOccupancy(t *testing.T) {
	cases := []struct{ name, status, process, occ, reason string }{
		{"idle shell", `{"records":[]}`, "", "idle", ""},
		{"agent reports", `{"records":[{"app":"pi","state":"idle"}]}`, "", "occupied", ""},
		{"foreground program", `{"records":[]}`, `{"child":{"pid":100},"foreground":{"name":"vim"}}`, "occupied", "foreground_program"},
	}
	for _, c := range cases {
		f := newFake(c.status)
		if c.process != "" {
			f.resp["block call -s S2 -b B1 process"] = c.process
		}
		if occ, reason := f.rt(nil).Occupancy("B1"); occ != c.occ || reason != c.reason {
			t.Errorf("%s: %s %s", c.name, occ, reason)
		}
	}
	if occ, reason := newFake().rt(nil).Occupancy("B9"); occ != "unknown" || reason != "block_not_found" {
		t.Errorf("missing block: %s %s", occ, reason)
	}
}

func TestCaller(t *testing.T) {
	f := newFake()
	f.resp["whoami --json"] = `{"block_id":"B1"}`
	if id, err := f.rt(map[string]string{"REX_BLOCK": "B1"}).Caller(); err != nil || id != "B1" {
		t.Fatalf("caller: %q %v", id, err)
	}
	for env, code := range map[string]string{"B2": "rex_context_mismatch", "": "rex_context_missing"} {
		_, err := f.rt(map[string]string{"REX_BLOCK": env}).Caller()
		if e, ok := err.(*Error); !ok || e.Code != code {
			t.Errorf("REX_BLOCK=%q: %v", env, err)
		}
	}
}

func TestSubmit(t *testing.T) {
	f := newFake(`{"records":[{"app":"pi","state":"blocked","updated_at":"t1"}]}`)
	if out := f.rt(nil).Submit("B1", "hi", runtime.SubmitOpts{}); out.Kind != runtime.SubmitBlocked {
		t.Fatalf("blocked: %+v", out)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "block.event") || strings.HasPrefix(c, "send-key") {
			t.Fatalf("typed into a blocked agent: %v", f.calls)
		}
	}
	f = newFake(`{"records":[{"app":"pi","state":"idle","updated_at":"t1"}]}`,
		`{"records":[{"app":"pi","state":"idle","updated_at":"t1"}]}`,
		`{"records":[{"app":"pi","state":"working","updated_at":"t2"}]}`)
	f.resp["api call -s S2 block.event -"] = "{}"
	f.resp["send-key -s S2 -b B1 enter"] = ""
	if out := f.rt(nil).Submit("B1", "line1\nline2", runtime.SubmitOpts{}); out.Kind != runtime.SubmitSent {
		t.Fatalf("started: %+v %v", out, f.calls)
	}
	var ev struct {
		Block string `json:"block_id"`
		Event struct {
			Type    string            `json:"type"`
			Payload map[string]string `json:"payload"`
		} `json:"event"`
	}
	for i, c := range f.calls {
		if strings.HasSuffix(c, "block.event -") {
			json.Unmarshal([]byte(f.stdin[i]), &ev)
		}
	}
	if ev.Block != "B1" || ev.Event.Type != "paste" || ev.Event.Payload["text"] != "line1\nline2" {
		t.Fatalf("paste event: %+v", ev)
	}
}

// 上一轮仍在 working 时零输入拒绝；idle→working 与 updated_at 前进的快速 done 才算本轮开始。
func TestSubmitStartEvidence(t *testing.T) {
	noInput := func(f *fake) {
		t.Helper()
		for _, c := range f.calls {
			if strings.Contains(c, "block.event") || strings.HasPrefix(c, "send-key") {
				t.Fatalf("typed into a working agent: %v", f.calls)
			}
		}
	}
	f := newFake(`{"records":[{"app":"pi","state":"working","updated_at":"t1"}]}`,
		`{"records":[{"app":"pi","state":"working","updated_at":"t1"}]}`)
	f.resp["api call -s S2 block.event -"] = "{}"
	f.resp["send-key -s S2 -b B1 enter"] = ""
	if out := f.rt(nil).Submit("B1", "hi", runtime.SubmitOpts{}); out.Kind != runtime.SubmitBlocked || out.Code != "agent_working" {
		t.Fatalf("same working record must be refused: %+v %v", out, f.calls)
	}
	noInput(f)

	f = newFake(`{"records":[{"app":"pi","state":"idle","updated_at":"t1"}]}`,
		`{"records":[{"app":"pi","state":"working","updated_at":"t2"}]}`)
	f.resp["api call -s S2 block.event -"] = "{}"
	f.resp["send-key -s S2 -b B1 enter"] = ""
	if out := f.rt(nil).Submit("B1", "hi", runtime.SubmitOpts{}); out.Kind != runtime.SubmitSent {
		t.Fatalf("idle->working must be sent: %+v %v", out, f.calls)
	}

	f = newFake(`{"records":[{"app":"pi","state":"idle","updated_at":"t1"}]}`,
		`{"records":[{"app":"pi","state":"done","updated_at":"t2"}]}`)
	f.resp["api call -s S2 block.event -"] = "{}"
	f.resp["send-key -s S2 -b B1 enter"] = ""
	if out := f.rt(nil).Submit("B1", "hi", runtime.SubmitOpts{}); out.Kind != runtime.SubmitSent {
		t.Fatalf("fast done with advanced updated_at must be sent: %+v %v", out, f.calls)
	}
}

// 同 pid 与程序的 --session 去重：唯一值才认；不同值多于一个不猜。
func TestResumeSessionCandidates(t *testing.T) {
	const key = "block call -s S2 -b B1 program_resume_records"
	cases := map[string]struct{ records, want string }{
		"two different": {`{"records":[
			{"program":"pi","command":["pi","--session","A"],"owner":{"pid":200}},
			{"program":"pi","command":["pi","--session","B"],"owner":{"pid":200}}]}`, ""},
		"same twice": {`{"records":[
			{"program":"pi","command":["pi","--session","A"],"owner":{"pid":200}},
			{"program":"pi","command":["pi","--session","A"],"owner":{"pid":200}}]}`, "A"},
		"single": {`{"records":[{"program":"pi","command":["pi","--session","A"],"owner":{"pid":200}}]}`, "A"},
		"other pid and program ignored": {`{"records":[
			{"program":"pi","command":["pi","--session","A"],"owner":{"pid":200}},
			{"program":"pi","command":["pi","--session","B"],"owner":{"pid":999}},
			{"program":"claude","command":["claude","--session","C"],"owner":{"pid":200}}]}`, "A"},
	}
	for name, c := range cases {
		f := newFake()
		f.resp[key] = c.records
		if got := f.rt(nil).resumeSession(block{Session: "S2", ID: "B1"}, 200, "pi", "--session"); got != c.want {
			t.Errorf("%s: got %q want %q", name, got, c.want)
		}
	}
}

func TestSplitPassesServer(t *testing.T) {
	f := newFake()
	f.resp["split -s S2 -b B1 --split below -c /p --focus=false --json --env REX_SERVER"] = `{"block_ids":["B2"]}`
	if p, ok := f.rt(map[string]string{"REX_SERVER": "unix:///x"}).Split("B1", "down", "/p"); !ok || p.PaneID != "B2" || p.WorkspaceID != "S2" {
		t.Fatalf("split: %+v %v %v", p, ok, f.calls)
	}
}

// 与 compact.py 共用的 fixture：按打开的文件解析 codex/agy 会话，多于一个候选时不猜。
func TestConformanceOpenFiles(t *testing.T) {
	b, err := os.ReadFile("../../../spec/conformance/v1/rex/terminal.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		OpenFiles []struct {
			Kind, Session string
			Paths         []string
		} `json:"open_files"`
	}
	if err := json.Unmarshal(b, &f); err != nil || len(f.OpenFiles) == 0 {
		t.Fatalf("fixture: %v", err)
	}
	for _, c := range f.OpenFiles {
		if got := unique(openFileSession[c.Kind], c.Paths); got != c.Session {
			t.Errorf("%s %v: got %q want %q", c.Kind, c.Paths, got, c.Session)
		}
	}
}
