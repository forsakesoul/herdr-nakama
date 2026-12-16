package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// herdrTeamMap 读出 ccSetup 建好的 Herdr 编组 JSON。
func herdrTeamMap(t *testing.T, id string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "teams", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func writeTeamMap(t *testing.T, s store, m map[string]any) {
	t.Helper()
	if err := os.MkdirAll(s.teamsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(s.file(m["team_id"].(string)), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// renamed 深拷贝并改名：team_id、prefix 与成员名必须一致才能通过校验。
func renamed(m map[string]any, id string) map[string]any {
	b, _ := json.Marshal(m)
	o := map[string]any{}
	json.Unmarshal(b, &o)
	o["team_id"], o["prefix"] = id, id
	for key, rv := range o["roles"].(map[string]any) {
		r := rv.(map[string]any)
		kind, inst := kindOf(key), int(r["instance"].(float64))
		r["name"] = roleName(id, kind, inst)
	}
	return o
}

func asOrca(m map[string]any, id, taskDir string) map[string]any {
	o := renamed(m, id)
	o["schema_version"], o["runtime"], o["spec_version"] = 7, "orca", "1"
	o["task_dir"] = taskDir
	return o
}

func TestOrcaStoreRoundTripAndIsolation(t *testing.T) {
	e, id, _ := ccSetup(t)
	_ = e
	h := newStore()
	o := h.sub("orca")
	if o.dir != filepath.Join(h.dir, "runtimes", "orca") || o.runtime != "orca" || o.base().dir != h.dir {
		t.Fatalf("orca store = %+v", o)
	}
	herdr, err := h.load(id)
	if err != nil {
		t.Fatal(err)
	}

	// Orca 编组写出 schema 7，读回成功。
	ot := *herdr
	ot.Runtime = "orca"
	if err := o.save(&ot); err != nil {
		t.Fatal(err)
	}
	got, err := o.load(id)
	if err != nil || got.SchemaVersion != 7 || got.Runtime != "orca" || got.SpecVersion != "1" {
		t.Fatalf("orca load = %+v %v", got, err)
	}
	// 运行时与 store 不匹配时 save 拒绝（不静默写错目录）。
	if h.save(&ot) == nil || o.save(herdr) == nil {
		t.Error("runtime 与 store 不匹配的 save 必须失败")
	}

	// Herdr store 拒读 schema 7；Orca store 拒读 schema 6。
	b, _ := os.ReadFile(o.file(id))
	var m map[string]any
	json.Unmarshal(b, &m)
	m = renamed(m, "orcaonly")
	writeTeamMap(t, h, m)
	if _, err := h.load("orcaonly"); err == nil || !strings.Contains(err.Error(), "状态文件校验失败") {
		t.Errorf("Herdr store 应拒读 schema 7：%v", err)
	}
	hm := herdrTeamMap(t, id)
	writeTeamMap(t, o, hm)
	hm["team_id"] = id
	if _, err := o.load(id); err == nil {
		// o.file(id) 刚被 Herdr 内容覆盖，应被拒绝。
		t.Error("Orca store 应拒读 schema ≤6")
	}

	// schema ≤6 带 runtime 或 spec_version 字段即损坏（两个 store 都拒绝）。
	for _, field := range []string{"runtime", "spec_version"} {
		bad := renamed(herdrTeamMap(t, id), "bad"+field)
		bad[field] = map[string]string{"runtime": "orca", "spec_version": "1"}[field]
		writeTeamMap(t, h, bad)
		writeTeamMap(t, o, bad)
		if _, err := h.load(bad["team_id"].(string)); err == nil {
			t.Errorf("Herdr store 应拒读带 %s 的 schema ≤6", field)
		}
		if _, err := o.load(bad["team_id"].(string)); err == nil {
			t.Errorf("Orca store 应拒读带 %s 的 schema ≤6", field)
		}
	}
	// schema 7 必须三者齐备。
	for name, mut := range map[string]func(map[string]any){
		"缺 spec_version":   func(m map[string]any) { delete(m, "spec_version") },
		"runtime 不是 orca":  func(m map[string]any) { m["runtime"] = "herdr" },
		"spec_version 非 1": func(m map[string]any) { m["spec_version"] = "2" },
	} {
		bad := asOrca(herdrTeamMap(t, id), "bad7", "")
		mut(bad)
		writeTeamMap(t, o, bad)
		if _, err := o.load("bad7"); err == nil {
			t.Errorf("%s：应判损坏", name)
		}
	}
}

// 同一 cwd 下 Herdr 与 Orca 各有 team_id 为 orca 的编组：任务目录互不相干，Herdr 侧 clean 不碰 Orca 数据。
func TestOrcaTaskDirIsolation(t *testing.T) {
	e, id, _ := ccSetup(t)
	h, o := newStore(), newStore().sub("orca")
	cwd := herdrTeamMap(t, id)["cwd"].(string)
	hDir, oDir := filepath.Join(cwd, ".nakama", "orca"), filepath.Join(cwd, ".nakama-orca", "orca")
	if taskDirFor(&Team{CWD: cwd, TeamID: "orca"}) != hDir || taskDirFor(&Team{CWD: cwd, TeamID: "orca", Runtime: "orca"}) != oDir {
		t.Fatal("taskDirFor 路径不对")
	}
	hm := herdrTeamMap(t, id)
	hm = renamed(hm, "orca")
	hm["task_dir"] = hDir
	writeTeamMap(t, h, hm)
	writeTeamMap(t, o, asOrca(hm, "orca", oDir))
	for _, f := range []string{filepath.Join(hDir, "t1", "f"), filepath.Join(oDir, "t2", "f")} {
		os.MkdirAll(filepath.Dir(f), 0o700)
		os.WriteFile(f, []byte("x"), 0o600)
	}

	t.Setenv("NAKAMA_RUNTIME", "herdr")
	e.mustRun("clean", "--team", "orca", "--task", "t1", "--yes", "--force")
	if _, err := os.Stat(filepath.Join(hDir, "t1")); !os.IsNotExist(err) {
		t.Error("Herdr 侧应删除 .nakama/orca/t1")
	}
	if _, err := os.Stat(filepath.Join(oDir, "t2", "f")); err != nil {
		t.Errorf("Orca 数据必须不变：%v", err)
	}
	if _, err := o.load("orca"); err != nil {
		t.Errorf("Orca 状态必须不变：%v", err)
	}

	// createTaskDir：Orca 编组建在 .nakama-orca，.gitignore 写在其父目录，不碰 .nakama。
	cwd2 := t.TempDir()
	a := &app{stdout: &strings.Builder{}, stderr: &strings.Builder{}, st: o}
	ot := &Team{TeamID: "orca2", CWD: cwd2, Runtime: "orca", SchemaVersion: 7, SpecVersion: "1", Roles: map[string]*Role{}}
	if err := a.createTaskDir(ot); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(cwd2, ".nakama-orca", "orca2")
	if ot.TaskDir != want || !realDir(want) {
		t.Errorf("task dir = %q", ot.TaskDir)
	}
	if b, err := os.ReadFile(filepath.Join(cwd2, ".nakama-orca", ".gitignore")); err != nil || string(b) != "*\n" {
		t.Errorf(".gitignore = %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(cwd2, ".nakama")); !os.IsNotExist(err) {
		t.Error("不得创建 .nakama")
	}
}

// bindTeam：--team 定位的四种情况，加同名时 NAKAMA_RUNTIME=herdr 不读 Orca 文件。
func TestBindTeam(t *testing.T) {
	e, id, _ := ccSetup(t)
	h, o := newStore(), newStore().sub("orca")
	cwd := herdrTeamMap(t, id)["cwd"].(string)
	mk := func(dir, task string) {
		os.MkdirAll(filepath.Join(dir, task), 0o700)
		os.WriteFile(filepath.Join(dir, task, "f"), []byte("x"), 0o600)
	}
	hm := herdrTeamMap(t, id)
	hDir := filepath.Join(cwd, ".nakama", id)
	hm["task_dir"] = hDir
	writeTeamMap(t, h, hm)
	mk(hDir, "herdr_task")
	oDir := filepath.Join(cwd, ".nakama-orca", id)
	writeTeamMap(t, o, asOrca(hm, id, oDir))
	mk(oDir, "orca_task")
	onlyO := "onlyorca"
	oDir2 := filepath.Join(cwd, ".nakama-orca", onlyO)
	writeTeamMap(t, o, asOrca(hm, onlyO, oDir2))
	mk(oDir2, "orca_only_task")

	clean := func(team string) (bool, string) { return e.run("clean", "--team", team) }

	// 两边同名且未设变量：拒绝并要求消歧。
	if ok, out := clean(id); ok || !strings.Contains(out, "NAKAMA_RUNTIME") {
		t.Errorf("同名应要求消歧：%v %s", ok, out)
	}
	// 仅 Orca 存在：自动选 Orca。
	if ok, out := clean(onlyO); !ok || !strings.Contains(out, "orca_only_task") {
		t.Errorf("仅 Orca：%v %s", ok, out)
	}
	// 显式选择。
	t.Setenv("NAKAMA_RUNTIME", "orca")
	if ok, out := clean(id); !ok || !strings.Contains(out, "orca_task") || strings.Contains(out, "herdr_task") {
		t.Errorf("NAKAMA_RUNTIME=orca：%v %s", ok, out)
	}
	// 同名时 herdr：走 Herdr，且完全不读 Orca 文件（把它写坏也不影响）。
	os.WriteFile(o.file(id), []byte("not json"), 0o600)
	t.Setenv("NAKAMA_RUNTIME", "herdr")
	if ok, out := clean(id); !ok || !strings.Contains(out, "herdr_task") {
		t.Errorf("NAKAMA_RUNTIME=herdr：%v %s", ok, out)
	}
	// 显式 herdr 时 Orca-only 的编组视为不存在。
	if ok, out := clean(onlyO); ok || !strings.Contains(out, "编组不存在") {
		t.Errorf("herdr 下找不到 Orca 编组：%v %s", ok, out)
	}
	// 非法取值。
	t.Setenv("NAKAMA_RUNTIME", "tmux")
	if ok, out := clean(id); ok || !strings.Contains(out, "NAKAMA_RUNTIME") {
		t.Errorf("非法取值：%v %s", ok, out)
	}
	// 未设变量、只在 Herdr 存在：保持 Herdr。
	t.Setenv("NAKAMA_RUNTIME", "")
	os.Remove(o.file(id))
	if ok, out := clean(id); !ok || !strings.Contains(out, "herdr_task") {
		t.Errorf("仅 Herdr：%v %s", ok, out)
	}
	// 都不存在：沿用现有 notFound 文案。
	if ok, out := clean("nosuch"); ok || !strings.Contains(out, "编组不存在：nosuch") {
		t.Errorf("都不存在：%v %s", ok, out)
	}
}

func TestSelectRuntime(t *testing.T) {
	ok, bad, none := ctxProbe{true, true}, ctxProbe{true, false}, ctxProbe{}
	for _, c := range []struct {
		name           string
		explicit       string
		herdr, orca    ctxProbe
		hReach, oReach bool
		want           string // 空 = 期望报错
	}{
		{"双上下文都有效", "", ok, ok, true, true, ""},
		{"双上下文一方未核验", "", ok, bad, true, true, ""},
		{"仅 Herdr 有效", "", ok, none, true, true, "herdr"},
		{"仅 Orca 有效", "", none, ok, true, true, "orca"},
		{"Herdr 上下文核验失败不改用 Orca", "", bad, none, true, true, ""},
		{"Orca 上下文核验失败不改用 Herdr", "", none, bad, true, true, ""},
		{"无上下文两方可达", "", none, none, true, true, ""},
		{"无上下文仅 Herdr 可达", "", none, none, true, false, "herdr"},
		{"无上下文仅 Orca 可达", "", none, none, false, true, "orca"},
		{"无上下文都不可达", "", none, none, false, false, ""},
		{"显式 herdr 且有效", "herdr", ok, ok, true, true, "herdr"},
		{"显式 orca 且双上下文", "orca", ok, ok, true, true, "orca"},
		{"显式选择的一方未核验", "orca", ok, bad, true, true, ""},
		{"显式选择的一方无上下文", "orca", ok, none, true, true, "orca"},
		{"显式选择与另一方核验失败无关", "herdr", ok, bad, true, true, "herdr"},
		{"显式非法取值", "tmux", ok, none, true, true, ""},
	} {
		got, err := selectRuntime(c.explicit, map[string]ctxProbe{"herdr": c.herdr, "orca": c.orca}, map[string]bool{"herdr": c.hReach, "orca": c.oReach})
		if c.want == "" {
			if err == nil {
				t.Errorf("%s：应报错，得到 %q", c.name, got)
			}
		} else if err != nil || got != c.want {
			t.Errorf("%s：得到 %q %v，期望 %s", c.name, got, err, c.want)
		}
	}
	if _, err := selectRuntime("", map[string]ctxProbe{"herdr": ok, "orca": ok}, nil); err == nil || !strings.Contains(err.Error(), "dual_context") {
		t.Errorf("双上下文错误应提示 dual_context：%v", err)
	}
	// Rex：唯一有效上下文即选中；与其他运行时上下文并存时拒绝；显式 rex 只核验 Rex。
	for _, c := range []struct {
		name     string
		explicit string
		probes   map[string]ctxProbe
		want     string
	}{
		{"仅 Rex 有效", "", map[string]ctxProbe{"rex": ok}, "rex"},
		{"Rex 上下文核验失败不改用 Herdr", "", map[string]ctxProbe{"rex": bad}, ""},
		{"Herdr 跑在 Rex 里", "", map[string]ctxProbe{"herdr": ok, "rex": ok}, ""},
		{"显式 rex 且双上下文", "rex", map[string]ctxProbe{"herdr": ok, "rex": ok}, "rex"},
		{"显式 herdr 不受 Rex 核验失败影响", "herdr", map[string]ctxProbe{"herdr": ok, "rex": bad}, "herdr"},
		{"显式 rex 但未核验", "rex", map[string]ctxProbe{"rex": bad}, ""},
	} {
		got, err := selectRuntime(c.explicit, c.probes, map[string]bool{"herdr": true})
		if c.want == "" {
			if err == nil {
				t.Errorf("%s：应报错，得到 %q", c.name, got)
			}
		} else if err != nil || got != c.want {
			t.Errorf("%s：得到 %q %v，期望 %s", c.name, got, err, c.want)
		}
	}
}
