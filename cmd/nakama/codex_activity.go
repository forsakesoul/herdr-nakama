package main

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"time"
)

// Match the live Codex status row, including its interrupt shortcut.
var codexWorkingRow = regexp.MustCompile(`(?im)^\s*[•◦◌∙●○⠁-⣿]?\s*(?:Working|Compacting(?: context| conversation)?)(?:…|\.\.\.)?[ \t]*\((?:\d+[dhms][ \t]*)+[•·][ \t]*esc to interrupt\)[ \t]*$`)

// Native activity can veto Herdr's idle observation even inside the input gate.
func (a *app) nativeInputVeto(o agentObj, id Ident) string {
	if id.Kind != "codex" || (o.AgentStatus != "idle" && o.AgentStatus != "done") {
		return ""
	}
	pane := a.herdr("pane", "read", id.PaneID, "--source", "visible", "--lines", "12", "--format", "text", "--raw")
	if !pane.ok() {
		return "pane_unreadable"
	}
	if codexWorkingRow.Match(pane.stdout) {
		return "codex_active"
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
