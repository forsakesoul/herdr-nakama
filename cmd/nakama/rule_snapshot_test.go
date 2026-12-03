package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRulesFixture(t *testing.T, dir, version string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range ruleNames {
		body := version + " " + name + "\n"
		if name == "protocol" {
			body += "<!-- section:replay -->\n" + version + " replay\n<!-- /section -->\n"
		}
		if name != "protocol" {
			body += "<!-- team-rule:advisor -->\n" + version + " member update\n<!-- /team-rule:advisor -->\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTeamRuleSnapshotsAcrossUpgrade(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.repoRoot = t.TempDir()
	dir := filepath.Join(e.repoRoot, "prompts", lang())
	writeRulesFixture(t, dir, "original")
	e.mustRun("up", "--advisor", "cc")
	first := e.teamID()
	writeRulesFixture(t, dir, "updated")
	e.mustRun("init", "--team", first)
	for _, role := range []string{"O1", "W1", "A1"} {
		t.Setenv("HERDR_PANE_ID", e.str("roles", role, "pane"))
		for _, out := range []string{e.prompts(e.str("roles", role, "name"))[0], e.mustRun("rules", "--team", first, "--from", role)} {
			has(t, out, "original "+kindOf(role), "建组时角色模板")
			has(t, out, "original protocol", "建组时协议")
			hasNot(t, out, "updated", "隔离新版模板")
		}
		has(t, e.mustRun("rules", "--team", first, "--from", role, "--section", "replay"), "original replay", "按需章节")
	}
	t.Setenv("HERDR_PANE_ID", "")
	e.mustRun("send", "--team", first, "--from", "O1", "--to", "W1", "--file", e.ctx, "--task", "op", "--title", "resume", "--set", "execution_request=op/O1-000", "--set", "resumes=op/W1-000")
	hasNot(t, e.lastPrompt(e.str("roles", "W1", "name")), "--section worker-recovery", "旧快照继续用原规则入口")
	e.mustRun("add", "--team", first, "--role", "worker", "--engine", "cc")
	e.mustRun("init", "--team", first)
	has(t, strings.Join(e.prompts(e.str("roles", "W2", "name")), "\n"), "original worker", "新增成员")
	has(t, strings.Join(e.prompts(e.str("roles", "O1", "name")), "\n"), "[TEAM_UPDATE]", "成员变更通知")
	last := e.lastPrompt(e.str("roles", "O1", "name"))
	has(t, last, "original member update", "变更保留原分工模板")
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p2")
	e.mustRun("up")
	second := newStore().findByAnchor("w0:p2")
	e.mustRun("init", "--team", second)
	has(t, e.mustRun("rules", "--team", second, "--from", "W1"), "updated worker", "新组加载新版")
}

func TestRestoreRulesForLegacyTeam(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	original := filepath.Join(e.repoRoot, "prompts", lang())
	st := newStore()
	// 模拟旧 CLI 创建的记录与文件布局。
	e.stateSet(func(m map[string]any) { delete(m, "rules_sha256") })
	if err := os.Remove(st.ruleFile(id)); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(st.file(id))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, role := range []string{"W1", "A1"} {
		want[role] = e.mustRun("rules", "--team", id, "--from", role)
	}
	e.repoRoot = t.TempDir()
	next := filepath.Join(e.repoRoot, "prompts", lang())
	writeRulesFixture(t, next, "new")
	for _, role := range []string{"W1", "A1"} {
		out, detail, ok := runSplit(e, "rules", "--team", id, "--from", role)
		if ok || out != "" {
			t.Fatalf("升级后的旧组读到了规则: %q", out)
		}
		has(t, detail, "restore-rules --team "+id, "提供实际组的恢复入口")
	}
	// 从另一锚点新建的组继续使用新版；恢复命令不应向任何 pane 投递。
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p2")
	e.mustRun("up")
	other := st.findByAnchor("w0:p2")
	e.mustRun("init", "--team", other)
	read := func(file string) string {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	otherState := read(st.file(other))
	otherRules := e.mustRun("rules", "--team", other, "--from", "W1")
	logBefore := read(e.log)
	args := []string{"restore-rules", "--team", id, "--from"}
	e.mustFail(append(args, next)...)
	if _, err := os.Stat(st.ruleFile(id)); !os.IsNotExist(err) {
		t.Fatalf("拒绝后创建了快照: %v", err)
	}
	e.mustRun(append(args, original)...)
	e.mustRun(append(args, original)...)
	eq(t, read(e.log), logBefore, "恢复不调用 Herdr")
	eq(t, read(st.file(other)), otherState, "其他组状态不变")
	eq(t, e.mustRun("rules", "--team", other, "--from", "W1"), otherRules, "其他组继续使用新版")
	for _, role := range []string{"W1", "A1"} {
		eq(t, e.mustRun("rules", "--team", id, "--from", role), want[role], "恢复原文")
	}
	after, err := os.ReadFile(st.file(id))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, string(after), string(before), "恢复不重写旧组状态")
}

func TestRuleSnapshotIntegrityAndRepair(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	args := []string{"restore-rules", "--team", id, "--from"}
	source := filepath.Join(e.repoRoot, "prompts", lang())
	other := t.TempDir()
	writeRulesFixture(t, other, "different")
	proto, err := os.ReadFile(filepath.Join(source, "protocol.md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "protocol.md"), proto, 0600); err != nil {
		t.Fatal(err)
	}
	file := newStore().ruleFile(id)
	for _, damage := range []string{"missing", "corrupt"} {
		if damage == "missing" {
			err = os.Remove(file)
		} else {
			err = os.WriteFile(file, []byte("{}"), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
		e.mustFail("rules", "--team", id, "--from", "W1", "--section", "replay")
		rev := e.str("team_rev")
		e.mustFail("drop", "--team", id, "--role", "advisor")
		eq(t, e.str("team_rev"), rev, "快照损坏时不提交成员变更")
		e.mustFail(append(args, other)...)
		e.mustRun(append(args, source)...)
		e.mustRun("rules", "--team", id, "--from", "W1", "--section", "replay")
	}
}
