package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rexTeam 读出 Rex 运行时的唯一编组（<状态根>/runtimes/rex/teams）。
func (e *tenv) rexTeam(t *testing.T) (string, map[string]any) {
	t.Helper()
	dir := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "rex", "teams")
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("rex teams = %d, want 1", len(ents))
	}
	id := strings.TrimSuffix(ents[0].Name(), ".json")
	return id, e.rexTeamMap(t, id)
}

func (e *tenv) rexTeamMap(t *testing.T, id string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "rex", "teams", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// readLedgerLines 读出编组任务目录下所有台账行。
func readLedgerLines(t *testing.T, m map[string]any) []string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(m["task_dir"].(string), "*", "ledger.jsonl"))
	var lines []string
	for _, f := range files {
		b, _ := os.ReadFile(f)
		lines = append(lines, strings.Split(strings.TrimRight(string(b), "\n"), "\n")...)
	}
	return lines
}

func rexRole(m map[string]any, key string) map[string]any {
	return m["roles"].(map[string]any)[key].(map[string]any)
}

// 假 rex 的 up → init → send：编组只落在 Rex 状态根，Herdr 与假 herdr 零调用，成员地址为 block ID。
func TestRexUpInitSendUsesBlockIDs(t *testing.T) {
	e := newEnv(t)
	e.fakeRexFixture()
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
	e.mustRun("up")
	id, m := e.rexTeam(t)
	e.mustRun("init", "--team", id)
	m = e.rexTeamMap(t, id)
	eq(t, fmt.Sprint(m["schema_version"]), "7", "schema 7")
	eq(t, fmt.Sprint(m["runtime"]), "rex", "runtime=rex")
	eq(t, fmt.Sprint(m["spec_version"]), "1", "spec_version")
	pane := rexRole(m, "W1")["pane"].(string)
	if !strings.HasPrefix(pane, "B") {
		t.Fatalf("W1 pane = %q, want a block ID", pane)
	}
	eq(t, fmt.Sprint(rexRole(m, "W1")["inited"]), "true", "init 冻结 W1")

	body := filepath.Join(e.root, "draft.md")
	os.WriteFile(body, []byte("正文\n"), 0o644)
	e.rexCaller(fmt.Sprint(rexRole(m, "O1")["pane"]))
	mark := len(e.rexCalls())
	has(t, e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "派单：首条", "--file", body), "delivery=SENT", "送达")
	since := strings.Join(e.rexCalls()[mark:], "\n")
	has(t, since, "paste-block "+pane, "粘贴 block_id 为 W1")
	has(t, since, "send-key -s "+fakeRexSession+" -b "+pane+" enter", "回车指向 W1")
	for _, l := range e.rexCalls()[mark:] {
		if strings.Contains(l, "send-key") && !strings.Contains(l, "-b "+pane+" ") {
			t.Fatalf("回车指向了其他 block: %s", l)
		}
	}
	eq(t, len(e.argvs()), 0, "假 herdr 零调用")
	if _, err := os.Stat(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "teams")); err == nil {
		ents, _ := os.ReadDir(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "teams"))
		eq(t, len(ents), 0, "Herdr 状态根无编组")
	}
	has(t, strings.Join(readLedgerLines(t, m), "\n"), `"delivery":"SENT"`, "台账记 SENT")
}

// split 后 block rename 成功：标签即成员键。
func TestRexSplitRenamesBlock(t *testing.T) {
	e := newEnv(t)
	e.fakeRexFixture()
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
	e.mustRun("up")
	_, m := e.rexTeam(t)
	pane := rexRole(m, "W1")["pane"].(string)
	has(t, strings.Join(e.rexCalls(), "\n"), "block rename -s "+fakeRexSession+" "+pane+" W1", "W1 block 标签设为成员键")
}

// rename 失败只影响显示：up、init 仍以 block ID 完成首次冻结。
func TestRexRenameFailureDoesNotBlockInit(t *testing.T) {
	e := newEnv(t)
	e.fakeRexFixture()
	t.Setenv("NAKAMA_FAKE_REX_RENAME_FAIL", "1")
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
	has(t, e.mustRun("up"), "只影响显示", "rename 失败给出提示")
	id, m := e.rexTeam(t)
	e.mustRun("init", "--team", id)
	m = e.rexTeamMap(t, id)
	eq(t, fmt.Sprint(rexRole(m, "W1")["inited"]), "true", "rename 失败仍完成 init")
	if !strings.HasPrefix(rexRole(m, "W1")["pane"].(string), "B") {
		t.Fatalf("pane 应为 block ID")
	}
}
