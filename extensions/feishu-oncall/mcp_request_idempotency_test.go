package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMCPDoDeduplicatesConcurrentRequestID(t *testing.T) {
	store, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := defaultExtConfig()
	bot := newFeishuBot(store, cfg, nil)

	var posts atomic.Int32
	firstPost := make(chan struct{})
	secondPost := make(chan struct{})
	release := make(chan struct{})
	var onceFirst, onceSecond sync.Once
	bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		switch {
		case method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/chats/"):
			return map[string]any{"name": "Demo", "chat_mode": "group"}, nil
		case method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/"):
			id := filepath.Base(apiPath)
			return map[string]any{"items": []any{map[string]any{
				"message_id": id, "chat_id": "oc_demo_reply", "thread_id": "",
			}}}, nil
		case method == "POST" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages"):
			n := posts.Add(1)
			if n == 1 {
				onceFirst.Do(func() { close(firstPost) })
			} else {
				onceSecond.Do(func() { close(secondPost) })
			}
			<-release
			return map[string]any{"message_id": fmt.Sprintf("om_reply_%d", n)}, nil
		default:
			return map[string]any{}, nil
		}
	}

	app := newExtensionApp("test")
	app.bot = bot
	app.store = store
	app.cfg = cfg
	req := wire.MCPToolDoParams{
		Contribution: "feishuoncall_reply",
		RequestID:    "req_concurrent_reply",
		Args:         wire.MCPToolArguments(`{"chat_id":"oc_demo_reply","text":"hello","reply_to_message_id":"om_trigger_1"}`),
	}
	type result struct {
		res wire.MCPToolCallResult
		err error
	}
	firstCh := make(chan result, 1)
	go func() {
		res, err := app.mcpDo(context.Background(), req)
		firstCh <- result{res, err}
	}()
	select {
	case <-firstPost:
	case <-time.After(2 * time.Second):
		t.Fatal("first reply never reached POST")
	}
	secondCh := make(chan result, 1)
	go func() {
		res, err := app.mcpDo(context.Background(), req)
		secondCh <- result{res, err}
	}()
	select {
	case <-secondPost:
		close(release)
		<-firstCh
		<-secondCh
		t.Fatal("duplicate external reply sent for the same request ID")
	case <-time.After(500 * time.Millisecond):
		close(release)
	}
	first := <-firstCh
	second := <-secondCh
	if first.err != nil || second.err != nil {
		t.Fatalf("mcpDo errors: first=%v second=%v", first.err, second.err)
	}
	if posts.Load() != 1 {
		t.Fatalf("expected one POST, got %d", posts.Load())
	}
	if first.res.Text != second.res.Text {
		t.Fatalf("replay mismatch: %q vs %q", first.res.Text, second.res.Text)
	}
}

func TestIdempotencyCachesStayBounded(t *testing.T) {
	app := newExtensionApp("test")
	for i := 0; i < maxIdempotencyEntries+200; i++ {
		key := fmt.Sprintf("k-%d", i)
		app.mu.Lock()
		app.rememberDoneRequestLocked(key, wire.MCPToolCallResult{Text: key})
		app.rememberSentClientLocked(key, map[string]any{"client_id": key})
		app.mu.Unlock()
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	if len(app.doneRequestIDs) != maxIdempotencyEntries || len(app.sentClientIDs) != maxIdempotencyEntries {
		t.Fatalf("cache not bounded: done=%d sent=%d", len(app.doneRequestIDs), len(app.sentClientIDs))
	}
	if _, ok := app.doneRequestIDs["k-0"]; ok {
		t.Fatal("oldest done entry retained")
	}
	newest := fmt.Sprintf("k-%d", maxIdempotencyEntries+199)
	if _, ok := app.doneRequestIDs[newest]; !ok {
		t.Fatal("newest done entry missing")
	}
	if _, ok := app.sentClientIDs[newest]; !ok {
		t.Fatal("newest sent entry missing")
	}
}
