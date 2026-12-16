package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// 已停用成员的 Rex block 读不到时，只有确证已关闭或仍是空闲 shell 才允许 clean；Rex 不可达时拒绝。
func TestTasksIdleRexRetired(t *testing.T) {
	cases := map[string]struct {
		resp map[string]string
		ok   bool
	}{
		"rex unreachable": {map[string]string{}, false},
		"block gone": {map[string]string{
			"api call session.list":              `{"sessions":[{"session_id":"S1"}]}`,
			"api call -s S1 session.list_blocks": `{"blocks":[]}`,
		}, true},
		"block occupied by vim": {map[string]string{
			"api call session.list":                 `{"sessions":[{"session_id":"S1"}]}`,
			"api call -s S1 session.list_blocks":    `{"blocks":[{"block_id":"B1","label":"w1","window_id":"W1"}]}`,
			"block call -s S1 -b B1 process":        `{"child":{"pid":1,"name":"login","cwd":"/"},"foreground":{"pid":2,"name":"vim","cwd":"/"}}`,
			"block call -s S1 -b B1 program_status": `{"records":[]}`,
		}, false},
		"block idle shell": {map[string]string{
			"api call session.list":                 `{"sessions":[{"session_id":"S1"}]}`,
			"api call -s S1 session.list_blocks":    `{"blocks":[{"block_id":"B1","label":"w1","window_id":"W1"}]}`,
			"block call -s S1 -b B1 process":        `{"child":{"pid":1,"name":"login","cwd":"/"},"foreground":{"pid":2,"name":"-zsh","cwd":"/"}}`,
			"block call -s S1 -b B1 program_status": `{"records":[]}`,
		}, true},
	}
	for name, c := range cases {
		var buf bytes.Buffer
		a := &app{stdout: &buf, stderr: &buf, st: newStore()}
		a.useRuntime("rex")
		a.rt = rex.Runtime{Exec: func(_ []byte, args ...string) ([]byte, int) {
			if v, ok := c.resp[strings.Join(args[1:], " ")]; ok {
				return []byte(v), 0
			}
			return nil, 3
		}}
		team := &Team{TeamID: "t", Retired: []RetiredRole{{Role: "worker", Name: "w1", Pane: "B1"}}}
		if got := a.tasksIdle(team); got != c.ok {
			t.Errorf("%s: tasksIdle=%v want %v; out=%s", name, got, c.ok, buf.String())
		}
		if !c.ok && !strings.Contains(buf.String(), "w1") {
			t.Errorf("%s: refusal must name the member: %s", name, buf.String())
		}
	}
}
