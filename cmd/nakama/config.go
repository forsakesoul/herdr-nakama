package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 配置：CLI > default_profile > 报错。不内置任何个人 provider/路径/凭据；projects 只引用上下文文件路径。
// 只解析不执行。
type config struct{ root map[string]any }

func configFile() string {
	if d := os.Getenv("HERDR_PLUGIN_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "config.local.json")
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(base, "nakama", "config.local.json")
}

// 仅在本地文件缺失时回退旧文件，避免忽略用户选中的配置错误。
func loadConfig() (*config, error) {
	file := configFile()
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		file = filepath.Join(filepath.Dir(file), "config.json")
		b, err = os.ReadFile(file)
	}
	if errors.Is(err, os.ErrNotExist) {
		return &config{root: map[string]any{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf(L("无法读取配置 %s：%v"), file, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m == nil {
		return nil, fmt.Errorf(L("配置 %s 不是合法 JSON 对象"), file)
	}
	return &config{root: m}, nil
}

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asStr(v any) string         { s, _ := v.(string); return s }

func (c *config) profileStr(key string) string {
	return asStr(asMap(c.root["default_profile"])[key])
}
func (c *config) piProvider() string { return c.profileStr("pi_provider") }
func (c *config) ccEnvFile() string  { return c.profileStr("cc_env_file") }
func (c *config) ccEnvFiles() map[string]any {
	return asMap(asMap(c.root["default_profile"])["cc_env_files"])
}

// default_profile.compact_pct：按角色覆盖整理比例（1–90 的整数，占有效窗口的百分比），未写的角色用缺省值；
// fallback 须高于 owner、advisor，否则原生兜底会抢在 long-task 之前压缩。
// compact_pct_by_engine 再按引擎串前缀覆盖（owner/worker/advisor/fallback）。这里同时校验两者，up 据此拒绝不合法配置。
func (c *config) compactPct() (map[string]int, error) {
	base, err := c.compactBase()
	if err != nil {
		return nil, err
	}
	entries, err := c.compactEntries()
	if err != nil {
		return nil, err
	}
	for prefix := range entries {
		if _, err := c.compactPctFor(prefix); err != nil {
			return nil, err
		}
	}
	return base, nil
}

func checkCompactFallback(m map[string]int, where string) error {
	if m["fallback"] <= max(m["owner"], m["advisor"]) {
		return fmt.Errorf(L("%s 的有效 fallback 须大于 owner 和 advisor"), where)
	}
	return nil
}

func (c *config) compactBase() (map[string]int, error) {
	m := map[string]int{}
	for k, v := range defaultCompactPct {
		m[k] = v
	}
	raw, ok := asMap(c.root["default_profile"])["compact_pct"]
	if !ok {
		return m, nil
	}
	obj, isMap := raw.(map[string]any)
	if !isMap {
		return nil, errors.New(L("default_profile.compact_pct 须为对象，如 {\"owner\": 20}"))
	}
	for k, v := range obj {
		n, isNum := v.(float64)
		if _, known := defaultCompactPct[k]; !known || !isNum || n != float64(int(n)) || n < 1 || n > 90 {
			return nil, fmt.Errorf(L("default_profile.compact_pct.%s 不合法：键只能是 owner、worker、worker_codex、advisor、fallback，值为 1–90 的整数"), k)
		}
		m[k] = int(n)
	}
	return m, checkCompactFallback(m, "default_profile.compact_pct")
}

// compact_pct_by_engine：引擎串前缀 → {owner|worker|advisor|fallback: 1–90}。
func (c *config) compactEntries() (map[string]map[string]int, error) {
	raw, ok := asMap(c.root["default_profile"])["compact_pct_by_engine"]
	if !ok {
		return nil, nil
	}
	obj, isMap := raw.(map[string]any)
	if !isMap {
		return nil, errors.New(L("default_profile.compact_pct_by_engine 须为对象，如 {\"cc/haiku\": {\"worker\": 30}}"))
	}
	out := map[string]map[string]int{}
	for prefix, v := range obj {
		entry, isMap := v.(map[string]any)
		if prefix == "" || !isMap {
			return nil, fmt.Errorf(L("default_profile.compact_pct_by_engine[%q] 不合法：键须为非空的引擎串前缀，值须为对象"), prefix)
		}
		out[prefix] = map[string]int{}
		for k, x := range entry {
			n, isNum := x.(float64)
			if k != "owner" && k != "worker" && k != "advisor" && k != "fallback" || !isNum || n != float64(int(n)) || n < 1 || n > 90 {
				return nil, fmt.Errorf(L("default_profile.compact_pct_by_engine[%q].%s 不合法：键只能是 owner、worker、advisor、fallback，值为 1–90 的整数"), prefix, k)
			}
			out[prefix][k] = int(n)
		}
	}
	return out, nil
}

// 某个引擎串适用的比例：取 compact_pct_by_engine 中最长的匹配前缀，其角色键覆盖 compact_pct；
// Codex Worker 的 worker 对应合并结果里的 worker_codex。
func (c *config) compactPctFor(engineRaw string) (map[string]int, error) {
	m, err := c.compactBase()
	if err != nil {
		return nil, err
	}
	entries, err := c.compactEntries()
	if err != nil {
		return nil, err
	}
	best := ""
	for prefix := range entries {
		if strings.HasPrefix(engineRaw, prefix) && len(prefix) > len(best) {
			best = prefix
		}
	}
	if best == "" {
		return m, nil
	}
	for k, v := range entries[best] {
		if k == "worker" {
			k = thresholdKey(k, engineRaw)
		}
		m[k] = v
	}
	return m, checkCompactFallback(m, fmt.Sprintf("default_profile.compact_pct_by_engine[%q]", best))
}

// default_profile.model_windows：模型名前缀 → 窗口 token 数（正整数），优先于内置表。
func (c *config) modelWindows() (map[string]int, error) {
	raw, ok := asMap(c.root["default_profile"])["model_windows"]
	if !ok {
		return nil, nil
	}
	obj, isMap := raw.(map[string]any)
	if !isMap {
		return nil, errors.New(L("default_profile.model_windows 须为对象，如 {\"gpt-6-luna\": 258400}"))
	}
	out := map[string]int{}
	for prefix, v := range obj {
		n, isNum := v.(float64)
		if prefix == "" || !isNum || n != float64(int(n)) || n < 1 {
			return nil, fmt.Errorf(L("default_profile.model_windows[%q] 不合法：键须为非空的模型名前缀，值须为正整数"), prefix)
		}
		out[prefix] = int(n)
	}
	return out, nil
}

// 建组 / 加人 / 换人后是否接着初始化；缺省关闭，留给用户先核对各 pane 的模型与权限。
func (c *config) autoInit() bool {
	b, _ := asMap(c.root["default_profile"])["auto_init"].(bool)
	return b
}

// 引擎解析：简写经 engine_map 展开（值可为字符串或按角色的对象），否则视作完整引擎串。
func (c *config) resolveEngine(input, role string) string {
	switch v := asMap(asMap(c.root["default_profile"])["engine_map"])[input].(type) {
	case string:
		return v
	case map[string]any:
		return asStr(v[role])
	}
	return input
}

// 取某角色引擎：CLI > default_profile.<role> > 报错。
func (c *config) pickEngine(role, cli string) (string, error) {
	cand := cli
	if cand == "" {
		cand = c.profileStr(role)
	}
	if cand == "" {
		return "", fmt.Errorf(L("缺少 %s 引擎配置：请在 config.local.json 的 default_profile.%s 填写，或用 CLI 参数指定。不内置个人 provider。"), role, role)
	}
	return c.resolveEngine(cand, role), nil
}

type project struct{ short, contextFile, trigger string }

func (c *config) project(repo string) (project, bool) {
	e := asMap(asMap(c.root["projects"])[repo])
	if e == nil {
		return project{}, false
	}
	return project{short: asStr(e["prefix"]), contextFile: asStr(e["context_file"]), trigger: asStr(e["trigger"])}, true
}
