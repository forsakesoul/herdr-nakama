package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExampleClaudePreset 直接读取发布示例，避免角色预设与实际启动命令漂移。
func TestExampleClaudePreset(t *testing.T) {
	b, err := os.ReadFile("../../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	c := &config{}
	if err := json.Unmarshal(b, &c.root); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ role, input, command string }{
		{"owner", "claude", "cc --model 'claude-opus-5-5' --effort 'medium'"},
		{"worker", "claude", "cc --model 'haiku' --effort 'medium'"},
		{"advisor", "claude", "cc --model 'claude-opus-5-5' --effort 'medium'"},
		{"worker", "cc/sonnet:medium", "cc --model 'sonnet' --effort 'medium'"},
	} {
		s, err := c.pickEngine(tc.role, tc.input)
		if err != nil {
			t.Fatal(err)
		}
		g, ok := parseEngine(s)
		if !ok {
			t.Fatalf("invalid engine for %s: %q", tc.role, s)
		}
		eq(t, g.paneCommand("", "", 0), tc.command, tc.role+"/"+tc.input)
	}
}

// 配置与状态目录：Herdr 注入的目录优先，其次 XDG，最后 HOME 下的默认位置；改名后目录名固定为 nakama。
func TestConfigAndStatePaths(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"HERDR_PLUGIN_CONFIG_DIR", "XDG_CONFIG_HOME", "HERDR_PLUGIN_STATE_DIR", "XDG_STATE_HOME"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	eq(t, configFile(), filepath.Join(home, ".config", "nakama", "config.local.json"), "缺省配置路径")
	eq(t, newStore().dir, filepath.Join(home, ".local", "state", "nakama"), "缺省状态目录")

	t.Setenv("XDG_CONFIG_HOME", "/xdg/config")
	t.Setenv("XDG_STATE_HOME", "/xdg/state")
	eq(t, configFile(), "/xdg/config/nakama/config.local.json", "XDG_CONFIG_HOME")
	eq(t, newStore().dir, "/xdg/state/nakama", "XDG_STATE_HOME")

	t.Setenv("HERDR_PLUGIN_CONFIG_DIR", "/herdr/config")
	t.Setenv("HERDR_PLUGIN_STATE_DIR", "/herdr/state")
	eq(t, configFile(), "/herdr/config/config.local.json", "Herdr 注入的配置目录优先于 XDG")
	eq(t, newStore().dir, "/herdr/state", "Herdr 注入的状态目录优先于 XDG")
}

// 缺文件视为空配置；文件存在但不可读或不是 JSON 对象时必须报错，不能静默当作缺配置。
func TestLoadConfigErrors(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HERDR_PLUGIN_CONFIG_DIR", dir)
	file := filepath.Join(dir, "config.local.json")

	c, err := loadConfig()
	if err != nil || len(c.root) != 0 {
		t.Fatalf("缺文件应为空配置：%v %v", c, err)
	}
	legacyFile := filepath.Join(dir, "config.json")
	if err := os.WriteFile(legacyFile, []byte(`{"default_profile":{"owner":"codex/old:high"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	eq(t, c.profileStr("owner"), "codex/old:high", "本地文件缺失时读取旧配置")

	for name, body := range map[string]string{"非法 JSON": "{", "数组": "[]", "null": "null", "字符串": `"x"`} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), file) {
			t.Errorf("%s 应报告本地配置错误：%v", name, err)
		}
	}
	if err := os.WriteFile(file, []byte(`{"default_profile":{"owner":"codex/new:high"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	eq(t, c.profileStr("owner"), "codex/new:high", "本地配置优先")

	os.Remove(file)
	os.Mkdir(file, 0o700) // 目录：存在但读不了
	if _, err := loadConfig(); err == nil {
		t.Error("不可读的配置应报错")
	}
}

// 引擎取值：CLI > default_profile.<role>；简写按 engine_map 展开，值为对象时按角色取。
func TestPickEngine(t *testing.T) {
	c := &config{root: map[string]any{"default_profile": map[string]any{
		"owner":  "sol",
		"worker": "ds",
		"engine_map": map[string]any{
			"sol": "codex/gpt-6.2-sol:high",
			"ds":  map[string]any{"owner": "pi/m:low", "worker": "pi/m:high"},
		},
	}}}
	for _, tc := range []struct{ role, cli, want string }{
		{"owner", "", "codex/gpt-6.2-sol:high"},
		{"worker", "", "pi/m:high"},
		{"owner", "ds", "pi/m:low"},
		{"worker", "cc/haiku", "cc/haiku"},
		{"advisor", "ds", ""}, // 对象里没有该角色：展开为空串，由 parseEngine 拒绝
	} {
		got, err := c.pickEngine(tc.role, tc.cli)
		if err != nil {
			t.Fatalf("%s/%q: %v", tc.role, tc.cli, err)
		}
		eq(t, got, tc.want, tc.role+"/"+tc.cli)
	}
	if _, err := c.pickEngine("advisor", ""); err == nil {
		t.Error("CLI 与 profile 都缺失时应报错，不内置默认引擎")
	}
}

// 状态目录回退：只有 Herdr 插件目录已存在时才用它；不存在则落回旧目录，两套目录互不合并。
func TestStateDirFallbackToPluginDir(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"HERDR_PLUGIN_STATE_DIR", "XDG_STATE_HOME"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	pluginDir := filepath.Join(home, ".local", "state", "herdr", "plugins", "forsakesoul.nakama")
	eq(t, newStore().dir, filepath.Join(home, ".local", "state", "nakama"), "插件目录不存在时回落旧目录")

	if err := os.MkdirAll(pluginDir, 0o700); err != nil {
		t.Fatal(err)
	}
	eq(t, newStore().dir, pluginDir, "插件目录已存在时优先使用")

	t.Setenv("HERDR_PLUGIN_STATE_DIR", "/explicit")
	eq(t, newStore().dir, "/explicit", "显式 HERDR_PLUGIN_STATE_DIR 优先于插件目录")
}

// advisor_codex：Codex Advisor 的缺省 45%，显式值须小于有效 fallback；旧配置的 advisor 语义保持不变。
func TestCompactPctAdvisorCodex(t *testing.T) {
	e := newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "codex/gpt-6-luna:max" }, "projects": {} }`)
	eq(t, compactThreshold("advisor_codex", "codex/gpt-6-luna:max"), 45, "缺省 Codex Advisor 45%")
	eq(t, compactThreshold("advisor", "cc/haiku"), 30, "Claude Advisor 仍为 30%")
	eq(t, launchCompactPct("advisor_codex", "codex/gpt-6-luna:max"), 50, "Codex Advisor 兜底注入取 fallback")

	for _, tc := range []struct {
		name, cfg string
		want      int
	}{
		{"缺省值在 fallback 40 时截断", `"compact_pct": {"fallback": 40}`, 39},
		{"条目调高 fallback 后恢复缺省", `"compact_pct": {"fallback": 40}, "compact_pct_by_engine": {"codex/": {"fallback": 60}}`, 45},
		{"显式全局值生效", `"compact_pct": {"advisor_codex": 40}`, 40},
		{"旧配置 Codex 条目 advisor 同时覆盖", `"compact_pct": {"advisor": 44}, "compact_pct_by_engine": {"codex/": {"advisor": 30, "fallback": 40}}`, 30},
	} {
		e2 := newEnv(t)
		e2.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "none", ` + tc.cfg + ` }, "projects": {} }`)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if _, err := cfg.compactPct(); err != nil {
			t.Fatalf("%s: 合法配置被拒绝：%v", tc.name, err)
		}
		eq(t, compactThreshold("advisor_codex", "codex/gpt-6-luna:max"), tc.want, tc.name)
	}
	e3 := newEnv(t)
	e3.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "none", "compact_pct": {"advisor": 44}, "compact_pct_by_engine": {"codex/": {"advisor": 30, "fallback": 40}} }, "projects": {} }`)
	eq(t, compactThreshold("advisor", "codex/gpt-6-luna:max"), 30, "Codex 条目 advisor 覆盖全局 advisor")
	eq(t, compactThreshold("advisor", "cc/haiku"), 44, "非 Codex Advisor 仍用全局 advisor")

	for _, bad := range []string{
		`"compact_pct": {"advisor_codex": 50}`,
		`"compact_pct": {"fallback": 45, "advisor_codex": 45}`,
		`"compact_pct": {"advisor_codex": 0}`,
		`"compact_pct": {"advisor_codex": 45}, "compact_pct_by_engine": {"co": {"fallback": 40}}`,
		`"compact_pct_by_engine": {"codex/": {"advisor_codex": 30}}`,
		`"compact_pct": {"advisor_codex": 40}, "compact_pct_by_engine": {"codex/": {"fallback": 40}}`,
	} {
		e4 := newEnv(t)
		e4.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "none", ` + bad + ` }, "projects": {} }`)
		has(t, e4.mustFail("up"), "compact_pct", "up 拒绝："+bad)
		eq(t, e4.count("pane", "split"), 0, "拒绝时不建 pane："+bad)
	}

	e5 := newEnv(t)
	e5.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "none", "compact_pct": {"advisor_codex": 45}, "compact_pct_by_engine": {"cc/": {"fallback": 40}} }, "projects": {} }`)
	eq(t, launchCompactPct("advisor", "cc/haiku"), 40, "非 Codex 条目的 fallback 不受 advisor_codex 影响")
	e5.mustRun("up")
}

// default_profile.compact_pct：按角色覆盖整理比例；status 每次读取配置，up 拒绝不合法的值。
func TestCompactPctConfig(t *testing.T) {
	e, _, _ := ccSetup(t)
	eq(t, compactThreshold("owner", ""), 35, "缺省 Owner 35%")
	eq(t, compactThreshold("worker_codex", ""), 60, "缺省 Codex Worker 60%")
	eq(t, compactThreshold("advisor", ""), 30, "缺省 Advisor 30%")
	eq(t, compactThreshold("worker", ""), 40, "缺省 Worker 40%")
	eq(t, compactThreshold("fallback", ""), 50, "缺省兜底 50%")

	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "cc", "compact_pct": { "owner": 15, "advisor": 25 } }, "projects": {} }`)
	eq(t, compactThreshold("owner", ""), 15, "配置覆盖 Owner")
	eq(t, compactThreshold("advisor", ""), 25, "配置覆盖 Advisor")
	eq(t, compactThreshold("worker", ""), 40, "未写的角色用缺省")
	eq(t, ctxReading{used: 160_000, window: 1_000_000}.String("owner"), "ctx=160k/1M(16%) OVER", "status 按配置判定 OVER，无需重新建组")

	for _, bad := range []string{`"compact_pct": 20`, `"compact_pct": {"owner": 0}`, `"compact_pct": {"owner": 95}`, `"compact_pct": {"owner": 12.5}`, `"compact_pct": {"boss": 20}`, `"compact_pct": {"owner": "20"}`, `"compact_pct": {"fallback": 30}`, `"compact_pct": {"owner": 60}`} {
		e2 := newEnv(t)
		e2.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "none", ` + bad + ` }, "projects": {} }`)
		has(t, e2.mustFail("up"), "compact_pct", "up 拒绝不合法配置："+bad)
		eq(t, e2.count("pane", "split"), 0, "拒绝时不建 pane："+bad)
		eq(t, compactThreshold("owner", ""), 35, "不合法时回落缺省："+bad)
	}

	e3 := newEnv(t)
	e3.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "none", "compact_pct": { "worker": 30, "fallback": 70 } }, "projects": {} }`)
	e3.mustRun("up")
	has(t, e3.argvOf("pane", "run", e3.str("roles", "W1", "pane"))[3], "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=30 cc", "Worker 原生阈值取配置值")
	has(t, e3.argvOf("pane", "run", e3.str("roles", "O1", "pane"))[3], "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=70 cc", "Owner 兜底取配置值")
}

// compact_pct_by_engine：最长引擎前缀胜出，条目角色键 > compact_pct > 缺省；Owner/Advisor 的兜底按自身引擎。
func TestCompactPctByEngine(t *testing.T) {
	e := newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "cc/haiku", "worker": "codex/gpt-6-luna:max", "advisor": "none",
		"compact_pct": { "worker_codex": 55 },
		"compact_pct_by_engine": { "codex/": {"worker": 45}, "codex/gpt-6-luna": {"worker": 25}, "cc/haiku": {"owner": 20, "fallback": 70}, "agy/": {"advisor": 10} } }, "projects": {} }`)
	eq(t, compactThreshold("worker_codex", "codex/gpt-6-luna:max"), 25, "最长前缀胜出")
	eq(t, compactThreshold("worker_codex", "codex/gpt-6.2-sol:high"), 45, "较短前缀命中，条目 worker 对应 Codex Worker")
	eq(t, compactThreshold("worker", "cc/sonnet"), 40, "未命中回落缺省")
	eq(t, compactThreshold("owner", "cc/haiku"), 20, "Owner 条目")
	eq(t, compactThreshold("owner", "cc/sonnet"), 35, "未命中的 Owner 回落缺省")
	eq(t, launchCompactPct("owner", "cc/haiku"), 70, "Owner 注入 fallback 取自身引擎条目")
	eq(t, launchCompactPct("advisor", "agy/gemini-4-x"), 50, "条目没写 fallback 时回落缺省")
	eq(t, roleThreshold(&Role{Engine: "codex/gpt-6-luna:max"}, "worker"), 25, "status 用解析后的阈值")
	eq(t, ctxReading{used: 70_000, window: 258_400}.format(ctxReading{used: 70_000, window: 258_400}.overAt(roleThreshold(&Role{Engine: "codex/gpt-6-luna:max"}, "worker"))), "ctx=70k/258k(27%) OVER", "OVER 按条目 25%")

	e2 := newEnv(t)
	e2.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "codex/gpt-6-luna:max", "advisor": "none", "compact_pct": { "worker_codex": 55 }, "compact_pct_by_engine": { "codex/": {"worker": 45} } }, "projects": {} }`)
	eq(t, compactThreshold("worker_codex", "codex/x"), 45, "条目覆盖 worker_codex")
	e3 := newEnv(t)
	e3.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "none", "compact_pct_by_engine": { "codex/": {"owner": 20} } }, "projects": {} }`)
	eq(t, compactThreshold("worker_codex", "codex/x"), 60, "条目没写 worker 时回落 worker_codex")
	e3.mustRun("up")

	for _, bad := range []string{`"compact_pct_by_engine": 1`, `"compact_pct_by_engine": {"cc": 1}`, `"compact_pct_by_engine": {"cc": {"worker_codex": 50}}`,
		`"compact_pct_by_engine": {"cc": {"worker": 0}}`, `"compact_pct_by_engine": {"cc": {"worker": 91}}`, `"compact_pct_by_engine": {"cc": {"worker": 12.5}}`,
		`"compact_pct_by_engine": {"": {"worker": 20}}`, `"compact_pct_by_engine": {"cc": {"fallback": 30}}`, `"compact_pct_by_engine": {"cc": {"owner": 60}}`} {
		e4 := newEnv(t)
		e4.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "none", ` + bad + ` }, "projects": {} }`)
		has(t, e4.mustFail("up"), "compact_pct_by_engine", "up 拒绝："+bad)
		eq(t, e4.count("pane", "split"), 0, "拒绝时不建 pane："+bad)
		eq(t, compactThreshold("owner", "cc"), 35, "不合法时回落缺省："+bad)
	}
}

// model_windows：配置前缀优先于内置表，引擎后缀 [1M] 仍最优先；不合法时 up 拒绝，status 忽略。
func TestModelWindowsConfig(t *testing.T) {
	e := newEnv(t)
	eq(t, engineWindow("cc/foo-x", "foo-x"), 0, "缺省未知")
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "none", "model_windows": { "foo-": 300000, "foo-long-": 700000, "gpt-6-luna": 400000 } }, "projects": {} }`)
	eq(t, engineWindow("cc/foo-x", "foo-x"), 300_000, "配置登记未知模型")
	eq(t, engineWindow("cc/foo-long-x", "foo-long-x"), 700_000, "最长前缀")
	eq(t, engineWindow("codex/gpt-6-luna:max", "gpt-6-luna"), 400_000, "配置胜过内置表")
	eq(t, engineWindow("cc/foo-x[1M]", "foo-x"), 1_000_000, "引擎后缀优先")
	lu, _ := parseEngine("codex/gpt-6-luna:max")
	eq(t, codexCompactLimit(lu, 40), 160_000, "Codex 注入随配置窗口")

	for _, bad := range []string{`"model_windows": 5`, `"model_windows": {"": 100000}`, `"model_windows": {"a": 0}`, `"model_windows": {"a": 1.5}`, `"model_windows": {"a": "9"}`} {
		e2 := newEnv(t)
		e2.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "none", ` + bad + ` }, "projects": {} }`)
		has(t, e2.mustFail("up"), "model_windows", "up 拒绝："+bad)
		eq(t, e2.count("pane", "split"), 0, "拒绝时不建 pane："+bad)
		eq(t, engineWindow("codex/gpt-6-luna:max", "gpt-6-luna"), 258_400, "不合法时忽略配置："+bad)
	}
}
