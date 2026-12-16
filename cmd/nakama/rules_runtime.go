package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 非 Herdr 编组的规则按运行时渲染：只替换 protocol.md 里 4 处 Herdr 专属命令，其余字节原样保留。
// 替换表是各语言目录下与 protocol.md 并列的 protocol.<runtime>.json（[{from,to}]，两种语言各 4 处、语义镜像）：
// 以精确源片段为键、每个片段必须恰好出现一次；源 prompt 改动导致对不上时渲染失败，不静默放过。
func swapsFile(runtime string) string { return "protocol." + runtime + ".json" }

// renderRules：Herdr 原样返回（渲染字节与现状一致）；其他运行时按 swapsDir 里的替换表渲染 protocol。
func renderRules(runtime, swapsDir string, files ruleFiles) (ruleFiles, error) {
	if runtime == "" {
		return files, nil
	}
	body, ok := files["protocol"]
	if !ok {
		return files, nil
	}
	path := filepath.Join(swapsDir, swapsFile(runtime))
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var swaps []struct{ From, To string }
	if err := json.Unmarshal(raw, &swaps); err != nil || len(swaps) == 0 {
		return nil, fmt.Errorf(L("运行时渲染表不可用：%s"), path)
	}
	for _, s := range swaps {
		if s.From == "" || strings.Count(body, s.From) != 1 {
			return nil, fmt.Errorf(L("protocol.md 与运行时渲染表不匹配（片段出现 %d 次，应为 1 次）：%s"), strings.Count(body, s.From), s.From)
		}
		body = strings.Replace(body, s.From, s.To, 1)
	}
	out := ruleFiles{}
	for k, v := range files {
		out[k] = v
	}
	out["protocol"] = body
	return out, nil
}
