package main

import (
	"os"
	"strings"
)

// lang：NAKAMA_LANG > LC_ALL > LC_MESSAGES > LANG，取 zh 前缀为中文，其余（含 ja）一律 en。
// 每次现读环境，测试用 t.Setenv 即可切换。
func lang() string {
	for _, k := range []string{"NAKAMA_LANG", "LC_ALL", "LC_MESSAGES", "LANG"} {
		v := strings.ToLower(os.Getenv(k))
		if v == "" {
			continue
		}
		if strings.HasPrefix(v, "zh") {
			return "zh"
		}
		return "en"
	}
	return "en"
}

// L 把中文源文案换成当前语言；英文目录缺失时回落源文案（TestCatalogComplete 保证不会缺）。
func L(zh string) string {
	if lang() == "zh" {
		return zh
	}
	if tr, ok := catalog[zh]; ok {
		return tr
	}
	return zh
}
