package herdr

import (
	"os"
	"path/filepath"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "tests", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// 真实 Herdr 0.9.3 夹具：agent get 的 agent 字段即 kind，agent_session.value 即 session；
// 普通 shell pane 也有 terminal_id。
func TestRealFixtures(t *testing.T) {
	o, ok := parseAgent(fixture(t, "agent_get.json"))
	if !ok {
		t.Fatal("agent_get.json 应解析出 agent")
	}
	if o.TerminalID != "term_65db61a36ff8b61" || o.PaneID != "w1P:p4" || o.Kind != "codex" || o.Session != "00000000-0000-0000-0000-000000000000" {
		t.Fatalf("agent 解析不符：%+v", o)
	}
	if got := parsePane(fixture(t, "pane_get_shell.json")).TerminalID; got != "term_shell_0001" {
		t.Fatalf("shell pane terminal_id = %q", got)
	}
}
