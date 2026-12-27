package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
)

func TestKBGetToolChatDayPathAndPrecedence(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.Store.Rezone(time.UTC); err != nil {
		t.Fatal(err)
	}
	c := New(h)
	ctx := context.Background()

	day1 := time.Date(2025, 1, 10, 9, 0, 0, 0, time.UTC)
	day2 := time.Date(2025, 1, 20, 9, 0, 0, 0, time.UTC)
	chat := &kb.Chat{ID: "hist-chat", Source: "lark", SourceID: "hist-chat", Kind: "group", Name: "History Chat", Created: day1}
	if err := h.e.Store.PutChat(chat); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Store.AppendMessages(chat, []kb.Line{
		{At: day1, Sender: "Alice", Text: "HISTORICAL_JAN_10"},
		{At: day2, Sender: "Bob", Text: "HISTORICAL_JAN_20"},
	}); err != nil {
		t.Fatal(err)
	}

	// Single-day path from kb_search opens that day directly.
	out, err := c.Tool(ctx, "kb_get", json.RawMessage(`{"id":"chats/hist-chat/messages/2025-01-10.md"}`))
	if err != nil {
		t.Fatalf("single-day path in id: %v", err)
	}
	if !strings.Contains(out, "Messages on 2025-01-10 (next: 2025-01-20):") || !strings.Contains(out, "HISTORICAL_JAN_10") {
		t.Fatalf("unexpected single-day output:\n%s", out)
	}
	if strings.Contains(out, "HISTORICAL_JAN_20") {
		t.Fatalf("single-day path leaked another day:\n%s", out)
	}

	// Explicit day takes precedence over a conflicting path date.
	override, err := c.Tool(ctx, "kb_get", json.RawMessage(`{"path":"chats/hist-chat/messages/2025-01-10.md","day":"2025-01-20"}`))
	if err != nil {
		t.Fatalf("explicit day override: %v", err)
	}
	if !strings.Contains(override, "Messages on 2025-01-20 (prev: 2025-01-10):") || !strings.Contains(override, "HISTORICAL_JAN_20") {
		t.Fatalf("explicit day did not override path day:\n%s", override)
	}
	if strings.Contains(override, "HISTORICAL_JAN_10") {
		t.Fatalf("override leaked path day:\n%s", override)
	}

	// Scoped guest reader cannot access chat days via path or explicit day.
	scopedCtx := WithScope(ctx, NewScope([]string{"allowed-proj"}, nil, nil))
	for _, payload := range []string{
		`{"id":"chats/hist-chat/messages/2025-01-10.md"}`,
		`{"kind":"chats","id":"hist-chat","day":"2025-01-10"}`,
	} {
		got, err := c.Tool(scopedCtx, "kb_get", json.RawMessage(payload))
		if !errors.Is(err, kb.ErrNotFound) || got != "" {
			t.Fatalf("scoped guest %s returned got=%q err=%v; want ErrNotFound", payload, got, err)
		}
	}

	// Outward reader cannot access a sensitive chat via day or single-day path.
	if _, err := h.e.ApplyUser(kb.KindChat, "hist-chat", kb.UserUpdate{SensitiveCategories: []string{"finance"}}); err != nil {
		t.Fatal(err)
	}
	h.outward = true
	for _, payload := range []string{
		`{"id":"chats/hist-chat/messages/2025-01-10.md"}`,
		`{"kind":"chats","id":"hist-chat","day":"2025-01-10"}`,
	} {
		got, err := c.Tool(ctx, "kb_get", json.RawMessage(payload))
		if !errors.Is(err, kb.ErrNotFound) || got != "" {
			t.Fatalf("outward sensitive chat %s returned got=%q err=%v; want ErrNotFound", payload, got, err)
		}
	}
}
