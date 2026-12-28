package tuisubmit

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/steerrest"
	nativetranscript "github.com/nwverse/persona/server/internal/transcript"
)

type Translator struct {
	pending          atomic.Pointer[firstOutput]
	compact          atomic.Pointer[compactWait]
	busy, apiPending bool // apiPending: main-thread request waits; start preserves it, explicit local commands clear
	version          string
	messages         map[string]bool // assistant message ids whose message_start went out
	lastText         string          // the turn's last assistant text
	apiError         bool            // that text is an API error notice (isApiErrorMessage)
	apiRequestAt     time.Time       // newest request time; compare event times because file order differs
	undelivered      string          // a message typed during the turn that never reached Claude Code
	interruptAt      steerrest.TranscriptInterrupt
}

type tuiRow struct {
	Type, Subtype, Version string
	QuerySource            string `json:"querySource"`
	Timestamp              string `json:"timestamp"`
	Sidechain              bool   `json:"isSidechain"`
	Meta                   bool   `json:"isMeta"`
	APIError               bool   `json:"isApiErrorMessage"`
	Compact                struct {
		Post int `json:"postTokens"`
	} `json:"compactMetadata"`
	Message struct {
		ID, Model string
		Content   json.RawMessage `json:"content"`
		Usage     struct {
			Input       int `json:"input_tokens"`
			CacheRead   int `json:"cache_read_input_tokens"`
			CacheCreate int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

type tuiBlock struct{ Type, Text string }

func (r *tuiRow) blocks() []tuiBlock {
	var s string
	if json.Unmarshal(r.Message.Content, &s) == nil {
		return []tuiBlock{{Type: "text", Text: s}}
	}
	var out []tuiBlock
	_ = json.Unmarshal(r.Message.Content, &out)
	return out
}

func NewTranslator() *Translator { return &Translator{messages: map[string]bool{}} }

func (t *Translator) Row(line []byte) []map[string]any {
	var r tuiRow
	if json.Unmarshal(line, &r) != nil || r.Sidechain {
		return nil
	}
	if r.Version != "" {
		t.version = r.Version
	}
	switch r.Type {
	case "api-request":
		if r.QuerySource == "repl_main_thread" {
			t.apiPending = true
			if at, _ := time.Parse(time.RFC3339Nano, r.Timestamp); at.After(t.apiRequestAt) {
				t.apiRequestAt = at
			}
		}
		return nil
	case "user":
		blocks := r.blocks()
		for _, b := range blocks {
			text := strings.TrimSpace(b.Text)
			if b.Type == "text" && (strings.HasPrefix(text, "<command-name>/compact</command-name>") || isCompactCommandText(text)) {
				if w := t.compact.Load(); w != nil {
					if !w.accepts(r.Timestamp) {
						return nil
					}
					w.command = true
				}
			}
			// A local command starts no model request of its own; discard an earlier turn's stale request.
			if b.Type == "text" && (strings.HasPrefix(text, "<command-name>/") || text == "/compact" || strings.HasPrefix(text, "/compact ")) {
				at, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
				if at.IsZero() || t.apiRequestAt.IsZero() || !t.apiRequestAt.After(at) {
					t.apiPending, t.apiRequestAt = false, time.Time{}
				}
			}
			if !r.Meta && b.Type == "text" && strings.HasPrefix(text, "[Request interrupted by user") {
				t.interruptAt.Observe(r.Timestamp) // transcript time, not the node's read time (#33624 R2-Q3)
				return t.end("Request interrupted by user", false, r.Timestamp)
			}
		}
		if r.Meta {
			return nil
		}
		for _, b := range blocks {
			if b.Type == "tool_result" {
				return nil // within a turn
			}
		}
		t.observePrompt(line, &r)
		return t.start()
	case "attachment":
		t.observePrompt(line, &r)
	case "assistant":
		at, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
		if w := t.compact.Load(); w != nil && !w.command && r.APIError {
			return nil // transient upstream failure while the command retries
		}
		if r.APIError && !r.Meta {
			t.releasePrompt(at)
		}
		if r.Message.Model == "<synthetic>" {
			blocks := r.blocks()
			if len(blocks) == 1 && blocks[0].Type == "text" && nativetranscript.ReplyPlaceholder(blocks[0].Text) {
				return nil
			}
		}
		out := t.start()
		if !at.Before(t.apiRequestAt) {
			t.apiPending = false
		}
		if id := r.Message.ID; id != "" && !t.messages[id] {
			t.messages[id] = true
			u := r.Message.Usage
			out = append(out, map[string]any{"type": "stream_event", "event": map[string]any{"type": "message_start",
				"message": map[string]any{"model": r.Message.Model, "usage": map[string]any{"input_tokens": u.Input, "cache_read_input_tokens": u.CacheRead, "cache_creation_input_tokens": u.CacheCreate}}}})
		}
		for _, b := range r.blocks() {
			if !r.Meta && r.Message.Model != "<synthetic>" && (b.Type == "tool_use" || b.Type == "text" && strings.TrimSpace(b.Text) != "" && !nativetranscript.ReplyPlaceholder(b.Text)) {
				t.releasePrompt(at)
			}
			if b.Type != "text" || b.Text == "" {
				continue
			}
			t.lastText, t.apiError = b.Text, r.APIError
			out = append(out,
				map[string]any{"type": "stream_event", "event": map[string]any{"type": "content_block_delta",
					"delta": map[string]any{"type": "text_delta", "text": b.Text}}}, map[string]any{"type": "stream_event", "event": map[string]any{"type": "message_stop"}})
		}
		return out
	case "system":
		switch r.Subtype {
		case "compact_boundary":
			if w := t.compact.Load(); w != nil && (!w.accepts(r.Timestamp) || !t.finishCompact(w)) {
				return nil // stale boundaries must not reach the node either
			}
			return []map[string]any{{"type": "system", "subtype": "compact_boundary", "compact_metadata": map[string]any{"post_tokens": r.Compact.Post}}}
		case "turn_duration":
			return t.end(t.lastText, t.apiError, r.Timestamp)
		}
	}
	return nil
}

func (t *Translator) start() []map[string]any {
	if t.busy {
		return nil
	}
	t.busy, t.lastText, t.apiError = true, "", false
	init := map[string]any{"type": "system", "subtype": "init"}
	if t.version != "" {
		init["claude_code_version"] = t.version
	}
	return []map[string]any{init}
}

func (t *Translator) end(text string, failed bool, timestamp string) []map[string]any {
	at, _ := time.Parse(time.RFC3339Nano, timestamp)
	t.releasePrompt(at)
	if !t.busy {
		return nil
	}
	if w := t.compact.Load(); w != nil && (!w.command || !w.accepts(timestamp) || !t.finishCompact(w)) {
		return nil
	}
	t.busy, t.apiPending, t.apiRequestAt = false, false, time.Time{}
	if t.undelivered != "" {
		text, failed, t.undelivered = t.undelivered, true, ""
	}
	subtype := "success"
	if failed {
		subtype = "error_during_execution"
	}
	return []map[string]any{t.interruptAt.Result(subtype, failed, text)}
}

func (t *Translator) Idle() []map[string]any {
	if t.apiPending {
		return nil
	}
	return t.end(t.lastText, t.apiError, "")
}

func (t *Translator) undeliverable(note string) []map[string]any {
	if t.busy {
		t.undelivered = note
		return nil
	}
	return append(t.start(), t.end(note, true, "")...)
}

// Undelivered is what the node hears about count messages that never reached Claude Code: their turn failed, and why. The
// receipt of one that a Stop cancelled says so already. That fails nothing: it ends the turn the node expects of the
// message, and a turn under way keeps its own outcome.
func (t *Translator) Undelivered(err error, count int) []map[string]any {
	if errors.Is(err, errCompactTimeout) {
		return append(t.start(), t.end(err.Error(), true, "")...)
	}
	if errors.Is(err, ErrInputStopped) {
		if t.busy {
			return nil
		}
		return append(t.start(), t.end("Request interrupted by user", false, "")...)
	}
	note := "Interactive Claude Code did not get your message (" + err.Error() + "). Send it again."
	if errors.Is(err, errCompactRetired) {
		// The watcher is exiting. No later idle event can flush a deferred error.
		return append(t.start(), t.end(note, true, "")...)
	}
	if count > 1 {
		note = fmt.Sprintf("Interactive Claude Code did not get your last %d messages (%v). Send them again.", count, err)
	}
	return t.undeliverable(note)
}

func (t *Translator) Busy() bool { return t.busy }

func (t *Translator) HasUndelivered() bool { return t.undelivered != "" }
