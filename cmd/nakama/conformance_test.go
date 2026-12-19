package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// spec/conformance/v1 是跨语言 fixture 的唯一来源；compact.py 读取其按版本固定的副本并核对 MANIFEST。
const conformanceDir = "../../spec/conformance/v1"

func loadFixture(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(conformanceDir, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func TestConformanceHerdrLockKey(t *testing.T) {
	var f struct {
		Cases []struct {
			Name     string
			Identity Ident
			D0       string
		}
	}
	loadFixture(t, "herdr/lock_key.json", &f)
	if len(f.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range f.Cases {
		eq(t, ltDigest(c.Identity), c.D0, c.Name)
	}
}

func TestConformanceHerdrComposer(t *testing.T) {
	var cases map[string]map[string]string
	loadFixture(t, "herdr/composer.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases")
	}
	for kind, screens := range cases {
		if len(screens) == 0 {
			t.Fatalf("%s: no samples", kind)
		}
		for name, screen := range screens {
			eq(t, emptyComposer(kind, screen), name == "empty" || strings.HasPrefix(name, "empty_"), kind+"/"+name)
		}
	}
}

func TestConformanceReqGrammar(t *testing.T) {
	var f struct {
		TaskIDValid     []string `json:"task_id_valid"`
		TaskIDInvalid   []string `json:"task_id_invalid"`
		InstanceValid   []string `json:"instance_valid"`
		InstanceInvalid []string `json:"instance_invalid"`
		ReqValid        []string `json:"req_valid"`
		ReqInvalid      []string `json:"req_invalid"`
		FieldKeyValid   []string `json:"field_key_valid"`
		FieldKeyInvalid []string `json:"field_key_invalid"`
		BodyMax         int      `json:"body_max_bytes"`
		HeaderMax       int      `json:"header_max_bytes"`
	}
	loadFixture(t, "common/req.json", &f)
	// 与 --responds-to 的校验相同：拆成 task_id 与实例两段分别匹配。
	fullReq := func(s string) bool {
		task, inst, ok := strings.Cut(s, "/")
		return ok && taskNameRe.MatchString(task) && msgIDRe.MatchString(inst)
	}
	for _, set := range []struct {
		re           func(string) bool
		valid, wrong []string
		label        string
	}{
		{taskNameRe.MatchString, f.TaskIDValid, f.TaskIDInvalid, "task_id"},
		{msgIDRe.MatchString, f.InstanceValid, f.InstanceInvalid, "instance"},
		{fullReq, f.ReqValid, f.ReqInvalid, "req"},
		{fieldKeyRe.MatchString, f.FieldKeyValid, f.FieldKeyInvalid, "field"},
	} {
		if len(set.valid) == 0 || len(set.wrong) == 0 {
			t.Fatalf("%s: empty case set", set.label)
		}
		for _, s := range set.valid {
			eq(t, set.re(s), true, set.label+" "+s)
		}
		for _, s := range set.wrong {
			eq(t, set.re(s), false, set.label+" "+s)
		}
	}
	eq(t, maxBody, f.BodyMax, "body limit")
	eq(t, maxHeader, f.HeaderMax, "header limit")
}

func TestConformanceHeader(t *testing.T) {
	var f struct {
		Cases []struct {
			Name    string
			Message struct {
				Req, From, To, Title, Via string
				Fields                    map[string]string
			}
			Header string
		}
	}
	loadFixture(t, "common/header.json", &f)
	if len(f.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range f.Cases {
		m := c.Message
		eq(t, message{Req: m.Req, From: m.From, To: m.To, Title: m.Title, Via: m.Via, Fields: m.Fields}.header(), c.Header, c.Name)
	}
}

func TestConformanceIdentityFill(t *testing.T) {
	var f struct {
		Cases []struct {
			Name             string
			Frozen, Observed Ident
			OK               bool
		}
	}
	loadFixture(t, "common/identity_fill.json", &f)
	if len(f.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range f.Cases {
		got, ok := fillSession(c.Frozen, c.Observed)
		eq(t, ok, c.OK, c.Name)
		if ok {
			eq(t, got, c.Observed, c.Name+" identity")
		}
	}
}

// 驱动真实 status：台账行按追加顺序写入任务 op，核对 open 计数与每个未结项。
func TestConformanceLedgerStatus(t *testing.T) {
	var f struct {
		Cases []struct {
			Name string
			Rows []message
			Open [][2]string
		}
	}
	loadFixture(t, "common/ledger_status.json", &f)
	if len(f.Cases) == 0 {
		t.Fatal("no cases")
	}
	e, id, _ := sendSetup(t, false)
	ledger := filepath.Join(e.str("task_dir"), "op", ledgerName)
	os.MkdirAll(filepath.Dir(ledger), 0o700)
	for _, c := range f.Cases {
		var data []byte
		for _, row := range c.Rows {
			line, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			data = append(append(data, line...), '\n')
		}
		writeFile(t, ledger, data)
		got := e.mustRun("status", "--team", id)
		has(t, got, "task op: messages=", c.Name)
		has(t, got, fmt.Sprintf(" open=%d\n", len(c.Open)), c.Name+" open")
		for _, o := range c.Open {
			has(t, got, fmt.Sprintf("    %-8s %s ", o[0], o[1]), c.Name+" "+o[0])
		}
	}
}

func TestConformanceRebindSession(t *testing.T) {
	var f struct {
		Cases []struct {
			Name, Kind, Recorded, Observed, Result string
			Stable                                 bool
			Confirm                                *string
			FrozenTranscript                       bool `json:"frozen_transcript"`
			CandidateTranscript                    bool `json:"candidate_transcript"`
		}
	}
	loadFixture(t, "common/rebind_session.json", &f)
	if len(f.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			t.Setenv("CODEX_HOME", "")
			t.Setenv("PI_CODING_AGENT_DIR", "")
			transcript := func(s string) {
				p := map[string]string{
					"claude": filepath.Join(home, ".claude", "projects", "p", s+".jsonl"),
					"codex":  filepath.Join(home, ".codex", "sessions", "2026", "01", "01", "rollout-x-"+s+".jsonl"),
					"pi":     filepath.Join(home, ".pi", "agent", "sessions", "p", "x_"+s+".jsonl"),
				}[c.Kind]
				writeFile(t, p, []byte("{}\n"))
			}
			if c.FrozenTranscript {
				transcript(c.Recorded)
			}
			if c.CandidateTranscript {
				transcript(c.Observed)
			}
			confirm := map[string]string{}
			if c.Confirm != nil {
				confirm["W1"] = *c.Confirm
			}
			var out bytes.Buffer
			a := &app{stdout: &out, stderr: &out}
			a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
			res := rebindResult{used: map[string]bool{}}
			old := Ident{TerminalID: "t1", PaneID: "w1:p2", Kind: c.Kind, Session: c.Recorded}
			cand := old
			cand.Session = c.Observed
			a.checkRebindSession("W1", old, cand, c.Stable, confirm, &res)
			got := "pass"
			switch {
			case len(res.evidenceHolds) > 0:
				got = "hold"
			case len(res.problems) > 0:
				got = "reject"
			case len(res.needArgs) > 0:
				got = "need_confirm"
			case len(res.confirmed) > 0:
				got = "confirmed"
			}
			eq(t, got, c.Result, c.Name)
		})
	}
}

func TestConformanceRebindBinding(t *testing.T) {
	var f struct {
		Cases []struct {
			Name, Binding    string
			RoleName         string `json:"role_name"`
			ObservedName     string `json:"observed_name"`
			Frozen, Observed Ident
		}
	}
	loadFixture(t, "common/rebind_binding.json", &f)
	if len(f.Cases) == 0 {
		t.Fatal("no cases")
	}
	e := newEnv(t)
	a := &app{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	for i, c := range f.Cases {
		pane := fmt.Sprintf("w9:p%d", i+1)
		key := c.ObservedName
		if key == "" {
			key = "@" + pane
		}
		e.rowSet(key, pane, c.Observed.TerminalID, c.Observed.Kind, c.Observed.Session)
		frozen := c.Frozen
		frozen.PaneID = pane
		got, _ := a.rebindRoleBinding(&Role{Name: c.RoleName, Pane: NullStr(pane), Identity: &frozen})
		eq(t, got, c.Binding, c.Name)
		e.rowDel(key)
	}
}

// 门内首次补全 session 时须换到新锁键（ID-4）。
func TestConformanceGateRekey(t *testing.T) {
	var f struct {
		Session string
		Target  struct {
			Delivery, Note string
			Prompts        int
		}
	}
	loadFixture(t, "herdr/gate_rekey.json", &f)
	e, id, body := sendSetup(t, false)
	worker := id + "_execute"
	frozen := e.ident("W1")
	frozen.Session = ""
	e.stateSet(func(m map[string]any) {
		m["roles"].(map[string]any)["W1"].(map[string]any)["identity"].(map[string]any)["session"] = ""
	})
	e.rowSet(worker, frozen.PaneID, frozen.TerminalID, frozen.Kind, "")
	filled := frozen
	filled.Session = f.Session
	os.MkdirAll(e.compactionLock(filled), 0o700)
	// 对照：session 在门外就可见时，补全后的锁键命中窗口，必须拦下。证明窗口建在了正确的键上。
	e.rowSet(worker, frozen.PaneID, frozen.TerminalID, frozen.Kind, f.Session)
	n := len(e.prompts(worker))
	e.mustFail("send", "--team", id, "--from", "O1", "--task", "op_c", "--to", "W1", "--title", "t", "--file", body)
	ctl := lastRow(filepath.Join(e.str("task_dir"), "op_c"), "op_c/O1-000")
	eq(t, ctl.Delivery+"/"+ctl.Note, "NOT_SENT/compacting", "control")
	eq(t, len(e.prompts(worker)), n, "control prompts")
	e.rowSet(worker, frozen.PaneID, frozen.TerminalID, frozen.Kind, "")
	// 门外两次空闲观测都看不到 session，门内那次才首次出现。
	t.Setenv("NAKAMA_FAKE_SESSION_AFTER", "2")
	_, out := e.run("send", "--team", id, "--from", "O1", "--task", "op_k", "--to", "W1", "--title", "t", "--file", body)
	row := lastRow(filepath.Join(e.str("task_dir"), "op_k"), "op_k/O1-000")
	if row == nil {
		t.Fatalf("no ledger row:\n%s", out)
	}
	prompts := len(e.prompts(worker)) - n
	if row.Delivery != f.Target.Delivery || row.Note != f.Target.Note || prompts != f.Target.Prompts {
		t.Fatalf("delivery=%s note=%s prompts=%d\n%s", row.Delivery, row.Note, prompts, out)
	}
}

// MANIFEST.sha256 让外部副本（awesome-skills）能核对自己固定的版本；fixture 改动须同步重算。
// Rex 的 VT 抓屏规范化后与 Herdr 同形，输入框判定照用；锁键沿用 D0（compact.py 的 Rex 宿主算出同一身份）。
func TestConformanceRexScreen(t *testing.T) {
	var f struct {
		Screen []struct {
			Name, Kind, VT, Screen string
			Rows                   int
		}
	}
	loadFixture(t, "rex/terminal.json", &f)
	if len(f.Screen) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range f.Screen {
		got := rex.VisibleScreen(c.VT, c.Rows, true)
		eq(t, got, c.Screen, c.Name)
		if c.Kind != "" {
			eq(t, emptyComposer(c.Kind, got), strings.HasSuffix(c.Name, "_empty"), c.Name+" composer")
		}
	}
	id := Ident{TerminalID: "pid:4242", PaneID: "block:01a2", Session: "s-1"}
	if got, err := lockKeyFor("rex", id); err != nil || got != ltDigest(id) {
		t.Errorf("rex lock key must be D0: %q %v", got, err)
	}
}

func TestConformanceManifest(t *testing.T) {
	var names []string
	sums := map[string]string{}
	err := filepath.WalkDir(conformanceDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".json" {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		rel, _ := filepath.Rel(conformanceDir, p)
		names = append(names, filepath.ToSlash(rel))
		sums[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	var want strings.Builder
	for _, n := range names {
		want.WriteString(sums[n] + "  " + n + "\n")
	}
	got, err := os.ReadFile(filepath.Join(conformanceDir, "MANIFEST.sha256"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want.String() {
		t.Fatalf("MANIFEST.sha256 out of date; expected:\n%s", want.String())
	}
}

// 崩溃或失败后的后台自动补投：核对实际提交次数、追加的台账行与 status。
func TestConformanceLedgerRecovery(t *testing.T) {
	var f struct {
		Cases []struct {
			Name     string
			NoTarget bool `json:"no_target"`
			Rows     []message
			Expect   struct {
				OK          bool
				Submissions int
				Appended    []string
				Open        [][2]string
			}
		}
	}
	loadFixture(t, "common/ledger_recovery.json", &f)
	if len(f.Cases) == 0 {
		t.Fatal("no cases")
	}
	const req = "op/O1-000"
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			e, id, _ := ccSetup(t)
			worker := id + "_execute"
			sub := filepath.Join(e.str("task_dir"), "op")
			target := e.ident("W1")
			var data []byte
			for _, row := range c.Rows {
				_, inst, _ := strings.Cut(row.Req, "/")
				row.File = filepath.Join(sub, inst+".md")
				writeFile(t, row.File, []byte(row.Title+"\n\nbody\n"))
				if !c.NoTarget {
					row.Target = &target
				}
				line, _ := json.Marshal(row)
				data = append(append(data, line...), '\n')
			}
			writeFile(t, filepath.Join(sub, ledgerName), data)
			n := len(e.prompts(worker))
			ok, out := e.run("send", "--team", id, "--from", "O1", "--resend", req, "--wait-idle", "5s")
			eq(t, ok, c.Expect.OK, "ok\n"+out)
			eq(t, len(e.prompts(worker))-n, c.Expect.Submissions, "submissions")
			appended := []string{}
			for _, m := range readLedger(sub)[len(c.Rows):] {
				if m.Req == req {
					s := m.Delivery
					if m.Note != "" {
						s += "/" + m.Note
					}
					appended = append(appended, s)
				}
			}
			eq(t, strings.Join(appended, ","), strings.Join(c.Expect.Appended, ","), "appended")
			st := e.mustRun("status", "--team", id)
			has(t, st, fmt.Sprintf(" open=%d\n", len(c.Expect.Open)), "open")
			for _, o := range c.Expect.Open {
				has(t, st, fmt.Sprintf("    %-8s %s ", o[0], o[1]), o[0])
			}
		})
	}
}

// 重绑按步骤重放：每步核对 rename 次数、持久化计划、rev、完整身份、锚点、审计、停用与 TEAM_UPDATE 标记。
func TestConformanceRebindFlow(t *testing.T) {
	type expect struct {
		OK             bool
		Renames        int
		Pending        []string
		RevDelta       int `json:"rev_delta"`
		Members        map[string]string
		Anchor         string
		Audit          []string
		TeamUpdate     []string `json:"team_update"`
		StateUnchanged bool     `json:"state_unchanged"`
		Retired        []struct{ Member, Op string }
	}
	var f struct {
		Cases []struct {
			Name        string
			Workers     int
			Lost        []string
			KindChanged string `json:"kind_changed"`
			NameTaken   string `json:"name_taken"`
			Steps       []struct {
				FailRename        int    `json:"fail_rename"`
				ApplyErrorRename  int    `json:"apply_error_rename"`
				DriftBeforeCommit string `json:"drift_before_commit"`
				Discard           bool
				Retire            []string `json:"retire"`
				Expect            expect
			}
		}
	}
	loadFixture(t, "common/rebind_flow.json", &f)
	if len(f.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var e *tenv
			var id string
			if c.Workers == 2 {
				e, id = retireSetup(t)
			} else {
				e, id = rebindSetup(t, true, false)
			}
			old := map[string]Ident{}
			for _, k := range []string{"O1", "W1"} {
				old[k] = e.ident(k)
			}
			oldAnchor := e.str("anchor", "terminal_id")
			for _, k := range c.Lost {
				e.rowDel(e.str("roles", k, "name"))
				e.rowDel("@" + e.str("roles", k, "pane"))
			}
			restart(e, restartOpt{})
			t.Setenv("FAKE_ANCHOR_TERM", "term_new_anchor")
			if k := c.KindChanged; k != "" {
				p := e.str("roles", k, "pane")
				e.rowSet("@"+p, p, "term_new_"+p, "claude", old[k].Session)
			}
			if k := c.NameTaken; k != "" {
				e.rowSet(e.str("roles", k, "name"), "w0:p99", "term_x", old[k].Kind, "")
			}
			want := func(k, label string) Ident {
				id := old[k]
				switch label {
				case "new":
					id.TerminalID = "term_new_" + id.PaneID
				case "drift":
					id.TerminalID = "term_drift"
				}
				return id
			}
			rev, _ := strconv.Atoi(e.str("team_rev"))
			for i, s := range c.Steps {
				label := fmt.Sprintf("step %d ", i+1)
				before, base := readState(t, e), e.count("agent", "rename")
				t.Setenv("NAKAMA_FAKE_RENAME_FAIL_AT", "")
				t.Setenv("NAKAMA_FAKE_RENAME_APPLY_ERR_AT", "")
				if s.FailRename > 0 {
					t.Setenv("NAKAMA_FAKE_RENAME_FAIL_AT", strconv.Itoa(base+s.FailRename))
				}
				if s.ApplyErrorRename > 0 {
					t.Setenv("NAKAMA_FAKE_RENAME_APPLY_ERR_AT", strconv.Itoa(base+s.ApplyErrorRename))
				}
				args := []string{"--team", id, "--confirm-anchor", "term_new_anchor"}
				if s.Discard {
					args = []string{"--team", id, "--discard-pending"}
				}
				for _, k := range s.Retire {
					args = append(args, "--retire", k)
				}
				var hook func(a *app)
				if k := s.DriftBeforeCommit; k != "" {
					name, pane := e.str("roles", k, "name"), e.str("roles", k, "pane")
					hook = func(a *app) {
						a.hookBeforeCommit = func() { e.rowSet(name, pane, "term_drift", old[k].Kind, old[k].Session) }
					}
				}
				err, out := e.rebindInProc(hook, args...)
				x := s.Expect
				eq(t, err == nil, x.OK, label+"ok\n"+out)
				eq(t, e.count("agent", "rename")-base, x.Renames, label+"renames")
				if x.Pending == nil {
					eq(t, e.str("rebind_pending"), "<nil>", label+"no plan")
				}
				for j, w := range x.Pending {
					eq(t, stateAt(e, "rebind_pending", "steps", j, "result"), w, fmt.Sprintf("%splan step %d", label, j))
				}
				eq(t, e.str("team_rev"), strconv.Itoa(rev+x.RevDelta), label+"team_rev")
				for k, l := range x.Members {
					eq(t, e.ident(k), want(k, l), label+k+" identity")
				}
				wantAnchor := oldAnchor
				if x.Anchor == "new" {
					wantAnchor = "term_new_anchor"
				}
				eq(t, e.str("anchor", "terminal_id"), wantAnchor, label+"anchor")
				var audit []string
				for j := 0; stateAt(e, "rebinds", j) != "<bad>"; j++ {
					audit = append(audit, stateAt(e, "rebinds", j, "result"))
				}
				eq(t, strings.Join(audit, ","), strings.Join(x.Audit, ","), label+"audit")
				for _, k := range []string{"O1", "W1"} {
					eq(t, e.str("roles", k, "team_update_pending") == "true", slices.Contains(x.TeamUpdate, k), label+k+" team_update")
				}
				for _, r := range x.Retired {
					eq(t, e.str("roles", r.Member), "<nil>", label+r.Member+" no longer listed")
					found := false
					for j := 0; stateAt(e, "retired", j) != "<bad>"; j++ {
						inst, _ := strconv.Atoi(r.Member[1:])
						found = found || (stateAt(e, "retired", j, "role") == "worker" && stateAt(e, "retired", j, "instance") == strconv.Itoa(inst) && stateAt(e, "retired", j, "op") == r.Op)
					}
					eq(t, found, true, label+r.Member+" retirement record")
				}
				if x.StateUnchanged {
					eq(t, string(readState(t, e)), string(before), label+"state bytes")
				}
			}
		})
	}
}

// Herdr 的 sync 发送：提交结果与答复证据分开，屏幕回读永远不能结清请求，也不触发重发。
func TestConformanceSyncReadback(t *testing.T) {
	var f struct {
		Cases []struct {
			Name string
			Stub struct {
				PromptError string `json:"prompt_error"`
				ReadText    string `json:"read_text"`
				ReadFail    bool   `json:"read_fail"`
				SyncAnswer  bool   `json:"sync_answer"`
			}
			Expect struct {
				OK                       bool
				Delivery, Note, Evidence string
				Submissions, Readbacks   int
				Open                     [][2]string
			}
		}
	}
	loadFixture(t, "herdr/sync_readback.json", &f)
	if len(f.Cases) == 0 {
		t.Fatal("no cases")
	}
	const req = "op/O1-000"
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			e, id, body := ccSetup(t)
			worker := id + "_execute"
			t.Setenv("FAKE_PROMPT_ERROR", c.Stub.PromptError)
			t.Setenv("FAKE_AGENT_READ_TEXT", c.Stub.ReadText)
			if c.Stub.ReadFail {
				t.Setenv("FAKE_AGENT_READ_FAIL", "1")
			}
			prompts, reads := len(e.prompts(worker)), e.count("agent", "read")
			ok, out := e.run("send", "--team", id, "--from", "O1", "--to", "W1", "--task", "op", "--title", "t", "--file", body, "--reply", "sync")
			x := c.Expect
			eq(t, ok, x.OK, "ok\n"+out)
			row := lastRow(filepath.Join(e.str("task_dir"), "op"), req)
			eq(t, row.Delivery+"/"+row.Note, x.Delivery+"/"+x.Note, "ledger")
			eq(t, len(e.prompts(worker))-prompts, x.Submissions, "submissions")
			eq(t, e.count("agent", "read")-reads, x.Readbacks, "readbacks")
			t.Setenv("FAKE_PROMPT_ERROR", "")
			if c.Stub.SyncAnswer {
				e.mustRun("send", "--team", id, "--from", "W1", "--to", "O1", "--task", "op", "--title", "a", "--file", body, "--responds-to", req, "--status", "DONE", "--no-deliver")
			}
			// 由实际结果推导证据三态：只有台账里 W1→O1、responds_to 本 req 的 SYNC 行算 attributed；
			// 否则看回读正文是否到达发件人。
			evidence := "none"
			if strings.Contains(out, "READBACK-MARK") {
				evidence = "unattributed"
			}
			for _, m := range readLedger(filepath.Join(e.str("task_dir"), "op")) {
				if m.Delivery == "SYNC" && m.From == "W1" && m.To == "O1" && m.Fields["responds_to"] == req {
					evidence = "attributed"
				}
			}
			eq(t, evidence, x.Evidence, "evidence")
			st := e.mustRun("status", "--team", id)
			has(t, st, fmt.Sprintf(" open=%d\n", len(x.Open)), "open")
			for _, o := range x.Open {
				has(t, st, fmt.Sprintf("    %-8s %s ", o[0], o[1]), o[0])
			}
			n := len(e.prompts(worker))
			has(t, e.mustRun("send", "--team", id, "--from", "O1", "--resend", req, "--wait-idle", "2s"), "req="+req+" delivery=SENT", "auto-resend sees SENT")
			eq(t, len(e.prompts(worker)), n, "no resubmission")
		})
	}
}

func TestConformanceOrcaLockKey(t *testing.T) {
	var f struct {
		Cases []struct {
			Name     string
			Identity Ident
			Key      string
			Error    bool
		}
	}
	loadFixture(t, "orca/lock_key.json", &f)
	if len(f.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range f.Cases {
		got, err := lockKeyFor("orca", c.Identity)
		if c.Error {
			if err == nil {
				t.Errorf("%s: want error, got %s", c.Name, got)
			}
			continue
		}
		if err != nil || got != c.Key {
			t.Errorf("%s: got %q %v, want %s", c.Name, got, err, c.Key)
		}
	}
	// Herdr 路径不受影响：同一身份仍是 D0。
	id := Ident{TerminalID: "term_1", PaneID: "w1:p2", Session: "s-1"}
	if got, err := lockKeyFor("", id); err != nil || got != ltDigest(id) {
		t.Errorf("herdr lock key must stay D0: %q %v", got, err)
	}
	// JSON 无法携带非法 UTF-8，直接构造。
	if _, err := lockKeyFor("orca", Ident{PaneID: "t\xff", TerminalID: "i"}); err == nil {
		t.Error("invalid UTF-8 must error")
	}
}

// nakama accept 的块解析与 via/result 判定反例（spec/v1/08-acceptance.md）。
func TestConformanceAcceptance(t *testing.T) {
	var f struct {
		IndexLines []struct {
			Name string `json:"name"`
			OK   bool   `json:"ok"`
			Line string `json:"line"`
		} `json:"index_lines"`
		EvidenceLines []struct {
			Name string `json:"name"`
			OK   bool   `json:"ok"`
			Line string `json:"line"`
		} `json:"evidence_lines"`
		Judge []struct {
			Name   string `json:"name"`
			Via    string `json:"via"`
			Result string `json:"result"`
			Check  string `json:"check"`
			Expect string `json:"expect"`
		} `json:"judge"`
	}
	loadFixture(t, "common/acceptance.json", &f)
	for _, c := range f.IndexLines {
		b := fencedBlock{kind: "acceptance", closed: true, lines: []acceptLine{{no: 1, text: c.Line}}}
		if _, errs := parseIndexBlock(b, "f", map[string]bool{}); (len(errs) == 0) != c.OK {
			t.Errorf("index %s: want ok=%v, errs=%v", c.Name, c.OK, errs)
		}
	}
	for _, c := range f.EvidenceLines {
		b := fencedBlock{kind: "evidence", closed: true, lines: []acceptLine{{no: 1, text: c.Line}}}
		if _, errs := parseEvidenceBlock(b, "f"); (len(errs) == 0) != c.OK {
			t.Errorf("evidence %s: want ok=%v, errs=%v", c.Name, c.OK, errs)
		}
	}
	for _, c := range f.Judge {
		r := &acceptRun{cache: map[string]snapResult{}}
		it := indexItem{ID: "x", Required: true, Via: c.Via}
		ev := evidence{ID: "x", Result: c.Result, Check: c.Check, Env: c.Via, Via: c.Via}
		if got, _, _ := r.judge(it, ev); got != c.Expect {
			t.Errorf("judge %s: want %s, got %s", c.Name, c.Expect, got)
		}
	}
}

// 场景 fixture：经 runAccept 的实际归属与选取路径运行（不直接调用 judge）。
func TestConformanceAcceptanceScenarios(t *testing.T) {
	var f struct {
		Scenarios []struct {
			Name string `json:"name"`
			Rows []struct {
				Req    string            `json:"req"`
				From   string            `json:"from"`
				To     string            `json:"to"`
				Fields map[string]string `json:"fields"`
			} `json:"rows"`
			Bodies map[string]string `json:"bodies"`
			Expect []string          `json:"expect"`
		} `json:"scenarios"`
	}
	loadFixture(t, "common/acceptance.json", &f)
	indexRe := regexp.MustCompile(`\{INDEX:(\w+):(\w+)\}`)
	evidRe := regexp.MustCompile(`\{EVID:(\w+):(\w+):(\w+)\}`)
	for _, sc := range f.Scenarios {
		t.Run(sc.Name, func(t *testing.T) {
			sub, repo, base := acceptFixture(t)
			fill := func(s string) string {
				s = indexRe.ReplaceAllStringFunc(s, func(m string) string {
					g := indexRe.FindStringSubmatch(m)
					return "```nakama-acceptance\n" + indexLine(g[1], g[2], repo, base) + "\n```\n"
				})
				s = evidRe.ReplaceAllStringFunc(s, func(m string) string {
					g := evidRe.FindStringSubmatch(m)
					var snap any
					if g[2] == "local" {
						snap = gateSnapJSON(t, repo, base, nil)
					}
					return "```nakama-evidence\n" + evidenceLineResult(t, g[1], g[2], g[3], snap) + "\n```\n"
				})
				return s
			}
			var rows []message
			for _, r := range sc.Rows {
				rows = append(rows, message{Req: r.Req, From: r.From, To: r.To, Title: "t", Delivery: "SENT", Fields: r.Fields})
			}
			for req, text := range sc.Bodies {
				acceptBody(t, sub, req, fill(text))
			}
			acceptRowsFile(t, sub, rows...)
			out := runAcceptOut(t, sub, takeSnapshot)
			for _, want := range sc.Expect {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in:\n%s", want, out)
				}
			}
		})
	}
}

// 要求缺口场景（#137 §3）：经 evalAccept 与台账路径运行 requirementGaps。
func TestConformanceRequirementGaps(t *testing.T) {
	var f struct {
		GapScenarios []struct {
			Name       string `json:"name"`
			HadAdvisor bool   `json:"had_advisor"`
			Rows       []struct {
				Req      string            `json:"req"`
				From     string            `json:"from"`
				To       string            `json:"to"`
				Delivery string            `json:"delivery"`
				Fields   map[string]string `json:"fields"`
			} `json:"rows"`
			Bodies      map[string]string `json:"bodies"`
			Expect      []string          `json:"expect"`
			Forbid      []string          `json:"forbid"`
			ExpectEmpty bool              `json:"expect_empty"`
		} `json:"gap_scenarios"`
	}
	loadFixture(t, "common/acceptance.json", &f)
	for _, sc := range f.GapScenarios {
		t.Run(sc.Name, func(t *testing.T) {
			sub, repo, base := acceptFixture(t)
			fill := strings.NewReplacer("{REPO}", repo, "{BASE}", base)
			var rows []message
			for _, r := range sc.Rows {
				delivery := r.Delivery
				if delivery == "" {
					delivery = "SENT"
				}
				rows = append(rows, message{Req: r.Req, From: r.From, To: r.To, Title: "t", Delivery: delivery, Fields: r.Fields})
			}
			for req, text := range sc.Bodies {
				acceptBody(t, sub, req, fill.Replace(text))
			}
			acceptRowsFile(t, sub, rows...)
			gaps := evalAccept(sub, "t", takeSnapshot, false).requirementGaps(strictCtx{hadAdvisor: sc.HadAdvisor})
			has := func(want string) bool {
				code, req, _ := strings.Cut(want, "@")
				for _, g := range gaps {
					if g.Code == code && (req == "" || g.Req == req) {
						return true
					}
				}
				return false
			}
			if sc.ExpectEmpty && len(gaps) > 0 {
				t.Errorf("want no gaps, got %+v", gaps)
			}
			for _, w := range sc.Expect {
				if !has(w) {
					t.Errorf("missing gap %s in %+v", w, gaps)
				}
			}
			for _, w := range sc.Forbid {
				if has(w) {
					t.Errorf("unexpected gap %s in %+v", w, gaps)
				}
			}
		})
	}
}

// 严格判定场景（#138 accept --strict）：同一样例同时断言普通报告子串、严格段子串、退出码与缺口代码。
func TestConformanceAcceptanceStrict(t *testing.T) {
	var f struct {
		StrictScenarios []struct {
			Name string `json:"name"`
			Rows []struct {
				Req    string            `json:"req"`
				From   string            `json:"from"`
				To     string            `json:"to"`
				Fields map[string]string `json:"fields"`
			} `json:"rows"`
			Bodies      map[string]string `json:"bodies"`
			StrictPass  bool              `json:"strict_pass"`
			StrictCodes []string          `json:"strict_codes"`
			Expect      []string          `json:"expect"`
		} `json:"strict_scenarios"`
	}
	loadFixture(t, "common/acceptance.json", &f)
	indexRe := regexp.MustCompile(`\{INDEX:(\w+):(\w+)\}`)
	evidRe := regexp.MustCompile(`\{EVID:(\w+):([\w:]+):(\w+)\}`)
	for _, sc := range f.StrictScenarios {
		t.Run(sc.Name, func(t *testing.T) {
			sub, repo, base := acceptFixture(t)
			fill := func(s string) string {
				s = indexRe.ReplaceAllStringFunc(s, func(m string) string {
					g := indexRe.FindStringSubmatch(m)
					return "```nakama-acceptance\n" + indexLine(g[1], g[2], repo, base) + "\n```\n"
				})
				return evidRe.ReplaceAllStringFunc(s, func(m string) string {
					g := evidRe.FindStringSubmatch(m)
					var snap any
					if g[2] == "local" || g[2] == "review" {
						snap = gateSnapJSON(t, repo, base, nil)
					}
					return "```nakama-evidence\n" + evidenceLineResult(t, g[1], g[2], g[3], snap) + "\n```\n"
				})
			}
			var rows []message
			for _, r := range sc.Rows {
				rows = append(rows, message{Req: r.Req, From: r.From, To: r.To, Title: "t", Delivery: "SENT", Fields: r.Fields})
			}
			for req, text := range sc.Bodies {
				acceptBody(t, sub, req, fill(text))
			}
			acceptRowsFile(t, sub, rows...)
			ordinary := runAcceptOut(t, sub, takeSnapshot)
			var buf bytes.Buffer
			a := &app{stdout: &buf, stderr: &buf}
			exitErr := a.runAcceptStrict(sub, "t", takeSnapshot, strictCtx{})
			out := buf.String()
			if !strings.HasPrefix(out, ordinary) {
				t.Errorf("strict output must begin with the ordinary report:\n%s", out)
			}
			if (exitErr == nil) != sc.StrictPass {
				t.Errorf("strict exit: got err=%v, want pass=%v\n%s", exitErr, sc.StrictPass, out)
			}
			for _, code := range sc.StrictCodes {
				if !strings.Contains(out, "["+code+"]") {
					t.Errorf("missing gap code %s in:\n%s", code, out)
				}
			}
			for _, want := range sc.Expect {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in:\n%s", want, out)
				}
			}
		})
	}
}
