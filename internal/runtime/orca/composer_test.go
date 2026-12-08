package orca

import (
	"encoding/json"
	"os"
	"testing"
)

type composerCase struct {
	Kind, Label, Screen string
	Draft               *string
}

func composerCases(t *testing.T) []composerCase {
	t.Helper()
	b, err := os.ReadFile("testdata/composer.json")
	if err != nil {
		t.Fatal(err)
	}
	var cs []composerCase
	if err := json.Unmarshal(b, &cs); err != nil {
		t.Fatal(err)
	}
	return cs
}

// 标签含 empty 的样本必须判空，其余一律 false。claude.spaces 是已知盲区：屏幕与 draft 都看不到空格，
// 与真空不可区分，首版接受（仅空格不改变提交内容）。
func TestEmptyComposerSamples(t *testing.T) {
	want := map[string]bool{"codex.empty": true, "codex.draft": false, "codex.spaces": false,
		"claude.empty": true, "claude.draft": false, "claude.spaces": true}
	cases := composerCases(t)
	if len(cases) != len(want) {
		t.Fatalf("样本数 %d", len(cases))
	}
	for _, c := range cases {
		if got := EmptyComposer(c.Kind, c.Screen, c.Draft); got != want[c.Label] {
			t.Errorf("%s = %v，期望 %v", c.Label, got, want[c.Label])
		}
	}
}

func TestEmptyComposerEdgeCases(t *testing.T) {
	s := func(x string) *string { return &x }
	for _, c := range []struct {
		name, kind, screen string
		draft              *string
		want               bool
	}{
		{"codex 历史回显不是输入框", "codex", "› Ask Codex to do anything\nreply\n› typed\n  footer", nil, false},
		{"codex 占位文字出现在最后一个 › 行", "codex", "› old prompt\nreply\n› Ask Codex to do anything\n  footer", nil, true},
		{"codex 占位文字后多一个字", "codex", "› Ask Codex to do anything!\n  footer", nil, false},
		{"codex draft 非空", "codex", "› Ask Codex to do anything", s("x"), false},
		{"codex 没有 › 行", "codex", "nothing here", nil, false},
		{"codex › 行之后内容过多（已不是输入框）", "codex", "› Ask Codex to do anything\n1\n2\n3\n4\n5\n6\n7", nil, false},
		{"claude draft 非空但屏幕为空", "claude", "──\n❯\n──\n  status", s("hello"), false},
		{"claude 屏幕有字", "claude", "──\n❯ typed\n──\n  status", nil, false},
		{"claude 空", "claude", "──\n❯\n──\n  status", nil, true},
		{"claude 历史回显在上方", "claude", "❯ old\nanswer\n──\n❯\n──\n  status", nil, true},
		{"claude draft 为空串视为无草稿但非 nil 不判空", "claude", "──\n❯\n──", s(""), false},
		{"其他 kind", "pi", "❯\n", nil, false},
		{"没有 ❯ 行", "claude", "nothing", nil, false},
	} {
		if got := EmptyComposer(c.kind, c.screen, c.draft); got != c.want {
			t.Errorf("%s = %v，期望 %v", c.name, got, c.want)
		}
	}
}
