package runtimeextras

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

var (
	ErrTranscriptChanged     = errors.New("transcript changed before fork")
	ErrTranscriptItemMissing = errors.New("transcript item missing")
	ErrTranscriptTurnRunning = errors.New("transcript turn is still running")
	forkResumeReasonMax      = 600
)

// ForkTitle returns the branch title with the existing prefix applied once.
func ForkTitle(title, first, prefix string) string {
	title = strings.TrimSpace(title)
	if title == "" || title == "Claude Code" {
		title = hooks.Snippet(first, 200)
		if r := []rune(title); len(r) > 40 {
			title = string(r[:40]) + "…"
		}
	}
	if title == "" {
		return ""
	}
	if strings.HasPrefix(title, prefix) {
		return title
	}
	return prefix + title
}

// CopyTranscriptUntil copies complete transcript lines up to the requested turn.
func CopyTranscriptUntil(src, dst, oldID, newID, uuid, title string, snapshot os.FileInfo, settledOnly bool) (bool, error) {
	in, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return false, err
	}
	limit := info.Size()
	if snapshot != nil {
		if !os.SameFile(info, snapshot) || limit < snapshot.Size() {
			return false, ErrTranscriptChanged
		}
		limit = snapshot.Size()
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false, err
	}
	ok := false
	defer func() {
		if !ok {
			out.Close()
			_ = os.Remove(dst)
		}
	}()
	w := bufio.NewWriterSize(out, 1<<16)
	r := bufio.NewReaderSize(io.LimitReader(in, limit), 1<<16)
	found := uuid == ""
	var offset, settled, targetEnd int64
	var hasPrompt bool
	queued, replied := int64(-1), false
	oldJSON, err := json.Marshal(oldID)
	if err != nil {
		return false, err
	}
	newJSON, err := json.Marshal(newID)
	if err != nil {
		return false, err
	}
	oldKey := regexp.MustCompile(`("sessionId"[ \t]*:[ \t]*)` + regexp.QuoteMeta(string(oldJSON)))
	newKey := append([]byte("${1}"), bytes.ReplaceAll(newJSON, []byte("$"), []byte("$$"))...)
	whole := true
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if !bytes.HasSuffix(line, []byte("\n")) {
			break
		}
		var e map[string]json.RawMessage
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		prompt := (settledOnly || uuid != "") && TypedPrompt(e)
		if found && uuid != "" && prompt {
			whole = false
			break
		}
		var gotUUID string
		match := !found && uuid != "" && json.Unmarshal(e["uuid"], &gotUUID) == nil && gotUUID == uuid
		if match {
			found = true
		}
		if settledOnly && prompt {
			if hasPrompt {
				settled = offset
			}
			hasPrompt = true
		}
		before := offset
		n, err := w.Write(oldKey.ReplaceAll(line, newKey))
		if err != nil {
			return false, err
		}
		offset += int64(n)
		queued, replied = QueuedAfterReply(e, before, queued, replied)
		if match {
			targetEnd = offset
		}
		if settledOnly && ClaudeForkTurnClosed(e) {
			settled = offset
		}
	}
	if !found {
		return false, ErrTranscriptItemMissing
	}
	if offset == 0 {
		return false, errors.New("the conversation is empty")
	}
	cut := offset
	if settledOnly && whole && settled < offset {
		if settled == 0 || targetEnd > settled {
			return false, ErrTranscriptTurnRunning
		}
		cut, whole = settled, false
	}
	if queued > 0 && queued >= targetEnd && queued < cut {
		cut = queued
	}
	if cut < offset {
		if err := w.Flush(); err != nil {
			return false, err
		}
		if err := out.Truncate(cut); err != nil {
			return false, err
		}
		if _, err := out.Seek(cut, io.SeekStart); err != nil {
			return false, err
		}
	}
	if title != "" {
		b, _ := json.Marshal(map[string]string{"type": "custom-title", "customTitle": title, "sessionId": newID})
		if _, err := w.Write(append(b, '\n')); err != nil {
			return false, err
		}
	}
	if err := w.Flush(); err != nil {
		return false, err
	}
	if err := out.Close(); err != nil {
		return false, err
	}
	ok = true
	return whole, nil
}

// QueuedAfterReply tracks meta input queued after the last transcript reply.
func QueuedAfterReply(e map[string]json.RawMessage, at, queued int64, replied bool) (int64, bool) {
	if string(e["isSidechain"]) == "true" {
		return queued, replied
	}
	switch string(e["type"]) {
	case `"assistant"`:
		return -1, true
	case `"user"`:
		if string(e["isMeta"]) != "true" {
			return -1, false
		}
		if replied && queued < 0 {
			return at, true
		}
	}
	return queued, replied
}

// ClaudeForkTurnClosed reports whether a transcript record closes a turn.
func ClaudeForkTurnClosed(e map[string]json.RawMessage) bool {
	if string(e["isSidechain"]) == "true" {
		return false
	}
	switch string(e["type"]) {
	case `"system"`:
		return string(e["subtype"]) == `"turn_duration"` || string(e["subtype"]) == `"compact_boundary"`
	case `"assistant"`:
		var message struct {
			StopReason string `json:"stop_reason"`
		}
		return json.Unmarshal(e["message"], &message) == nil &&
			(message.StopReason == "end_turn" || message.StopReason == "stop_sequence")
	default:
		return false
	}
}

// TypedPrompt reports whether a transcript line is a user prompt.
func TypedPrompt(e map[string]json.RawMessage) bool {
	if string(e["type"]) != `"user"` || string(e["isMeta"]) == "true" || string(e["isSidechain"]) == "true" {
		return false
	}
	var m struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(e["message"], &m) != nil {
		return false
	}
	var text string
	if json.Unmarshal(m.Content, &text) == nil {
		return true
	}
	var blocks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(m.Content, &blocks) != nil {
		return false
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			return true
		}
	}
	return false
}

// StartFailureReason cleans echoed start-script and repeated lines from a failure message.
func StartFailureReason(text, id, scriptPrefix string) string {
	var lines []string
	seen := map[string]bool{}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || seen[line] || (scriptPrefix != "" && strings.Contains(line, scriptPrefix)) ||
			id != "" && strings.Contains(id, line) {
			continue
		}
		seen[line] = true
		lines = append(lines, line)
	}
	reason := strings.Join(lines, "\n")
	if r := []rune(reason); len(r) > forkResumeReasonMax {
		reason = string(r[:forkResumeReasonMax]) + "…"
	}
	return reason
}

// BridgePreview shortens engine replies before they cross the local runtime connection.
func BridgePreview(text string) string {
	words := transcript.WithoutBotmuxSentinel(text)
	if text != "" && words == "" {
		return transcript.BotmuxSentinel
	}
	return hooks.Snippet(words, 200)
}

// ForkTarget reports whether a session row can be branched.
func ForkTarget(s proto.Session) bool {
	return !s.Starting && !s.Archived && !s.IsSubagent && !strings.Contains(s.SessionID, "@") && s.Agent != "codex"
}
