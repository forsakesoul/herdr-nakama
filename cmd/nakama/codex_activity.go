package main

import (
	"bytes"
	"encoding/json"
	"github.com/forsakesoul/herdr-nakama/internal/runtime"
	"os"
	"regexp"
	"strings"
	"time"
)

// Codex may replace "Working" with a reasoning title; identify the timed interrupt hint.
var codexWorkingRow = regexp.MustCompile(`(?i)^[^\s›│└─][^\r\n]*[ \t]+\((?:\d+[dhms][ \t]*)+[•·][ \t]*esc to interrupt\)(?:[ \t]+·[^\r\n]*)?[ \t]*\r?$`)

func codexPaneWorking(screen []byte) bool {
	// The status widget starts at the pane margin. Codex indents wrapped messages,
	// command output and composer continuations under their leading marker.
	inText := false
	for line := range strings.Lines(string(screen)) {
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			continue
		}
		title := strings.TrimLeft(line, " \t")
		if title != line {
			if strings.HasPrefix(title, "└") || strings.HasPrefix(title, "│") {
				inText = true
			}
			// Retain a standalone, padded title in a clipped view. A spinner in
			// this column belongs to indented content, not to the status widget.
			if inText || len(line)-len(title) > 2 || strings.HasPrefix(title, "•") || strings.HasPrefix(title, "◦") {
				continue
			}
		} else {
			inText = strings.HasPrefix(line, "›") || strings.HasPrefix(line, "•") || strings.HasPrefix(line, "◦")
		}
		if codexWorkingRow.MatchString(title) {
			return true
		}
	}
	return false
}

// Native activity can veto Herdr's idle observation even inside the input gate.
func (a *app) nativeInputVeto(o runtime.Agent, id Ident) string {
	if id.Kind != "codex" || (o.Status != "idle" && o.Status != "done") {
		return ""
	}
	screen, ok := a.rt.Screen(id.PaneID, false)
	if !ok {
		return "pane_unreadable"
	}
	if codexPaneWorking([]byte(screen)) {
		return "codex_active"
	}
	if a.isOrca() {
		// Orca 的 session id 对应不到 codex rollout：只用屏幕判断，不读 transcript；状态未证实 done 时本函数不会被走到。
		return ""
	}
	return codexTranscriptVeto(id.Session, time.Now())
}

// A completed turn supersedes its tool activity. An absent/old rollout adds no veto.
func codexTranscriptVeto(session string, now time.Time) string {
	if session == "" {
		return ""
	}
	path, _, why := sessionTranscript("codex", session)
	if why == "transcript_0" {
		return ""
	}
	if why != "" {
		return "transcript_unreadable"
	}
	const window = 45 * time.Second
	st, err := os.Stat(path)
	if err != nil {
		return "transcript_unreadable"
	}
	if now.Sub(st.ModTime()) > window {
		return ""
	}
	tail, err := readTail(path, ctxTailBytes)
	if err != nil || (len(tail) == 0 && st.Size() > ctxTailBytes) {
		return "transcript_unreadable"
	}
	for len(tail) > 0 {
		tail = bytes.TrimRight(tail, "\n")
		i := bytes.LastIndexByte(tail, '\n') + 1
		var ev struct {
			Timestamp time.Time
			Type      string
			Payload   struct{ Type string }
		}
		err := json.Unmarshal(tail[i:], &ev)
		tail = tail[:i]
		if err != nil || ev.Timestamp.IsZero() || ev.Timestamp.After(now) {
			continue
		}
		if now.Sub(ev.Timestamp) > window {
			break
		}
		switch ev.Type {
		case "compacted":
			return "codex_active"
		case "event_msg":
			switch ev.Payload.Type {
			case "task_complete", "turn_aborted":
				return ""
			case "task_started":
				return "codex_active"
			}
		case "response_item":
			switch ev.Payload.Type {
			case "function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output":
				return "codex_active"
			}
		}
	}
	return ""
}
