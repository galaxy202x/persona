package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestProxyAndCredentialRedactionHardening(t *testing.T) {
	t.Run("invalid proxy never leaks username token", func(t *testing.T) {
		f := newFakeCursor(t)
		const secretUser = "tok_secret_proxy_user_998877"
		for _, bad := range []string{
			"socks5://" + secretUser + "@proxy.example.com:1080",
			"http://" + secretUser + "@proxy.example.com/badpath",
			"http://" + secretUser + ":s3cretpw@proxy.example.com:99999",
		} {
			_, err := parseProxy(bad)
			if err == nil {
				t.Fatalf("parseProxy(%q) succeeded, want error", bad)
			}
			if strings.Contains(err.Error(), secretUser) {
				t.Fatalf("parseProxy(%q) leaked username: %v", bad, err)
			}
			c := newClient(f.srv.URL, testKey, bad)
			a := &app{client: c, receipts: newWriteStore(""), lastErr: c.err}
			if _, err := call(t, a, "cursorcloud_me", nil); err == nil || strings.Contains(err.Error(), secretUser) {
				t.Fatalf("callTool leaked username: %v", err)
			}
			statusJSON, _ := json.Marshal(a.status())
			if strings.Contains(string(statusJSON), secretUser) {
				t.Fatalf("status leaked username: %s", statusJSON)
			}
			v, err := a.render(t.Context(), uiRequest(pageUI, pageState{}))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(viewText(v), secretUser) {
				t.Fatalf("notice view leaked username: %s", viewText(v))
			}
		}
	})

	t.Run("parseProxy rejects empty, zero, out-of-range ports and overlong URLs", func(t *testing.T) {
		for _, bad := range []string{
			"http://proxy.example.com:",
			"http://proxy.example.com:0",
			"http://proxy.example.com:65536",
			"http://proxy.example.com:99999",
			"http://" + strings.Repeat("a", 1025) + ".example.com:3128",
		} {
			if _, err := parseProxy(bad); err == nil {
				t.Fatalf("parseProxy(%q) accepted, want error", bad)
			}
		}
	})

	t.Run("redact scrubs proxy basic auth token, encoded password, and token-as-username without corrupting normal words", func(t *testing.T) {
		const user = "user"
		const rawPass = "p@ss/w0rd secret"
		const encodedPass = "p%40ss%2Fw0rd%20secret"
		proxyURL := "http://" + user + ":" + encodedPass + "@127.0.0.1:8080"
		c := newClient("https://api.cursor.com", testKey, proxyURL)
		proxyBasic := base64.StdEncoding.EncodeToString([]byte(user + ":" + rawPass))
		msg := fmt.Sprintf("Proxy-Authorization: Basic %s url=http://%s:%s@127.0.0.1 raw=%s normal user word", proxyBasic, user, encodedPass, rawPass)
		redacted := c.redact(msg)
		for _, leak := range []string{proxyBasic, encodedPass, rawPass, user + ":"} {
			if strings.Contains(redacted, leak) {
				t.Fatalf("redact leaked %q in %q", leak, redacted)
			}
		}
		if !strings.Contains(redacted, "normal user word") {
			t.Fatalf("redact corrupted normal text with passworded proxy username: %q", redacted)
		}
		// Token-as-username (no password) must still be scrubbed everywhere.
		const tokenUser = "tok_proxy_only_9988"
		cTok := newClient("https://api.cursor.com", testKey, "http://"+tokenUser+"@127.0.0.1:8080")
		tokBasic := base64.StdEncoding.EncodeToString([]byte(tokenUser + ":"))
		redTok := cTok.redact(fmt.Sprintf("Basic %s token=%s", tokBasic, tokenUser))
		for _, leak := range []string{tokBasic, tokenUser} {
			if strings.Contains(redTok, leak) {
				t.Fatalf("redact leaked token-as-username %q in %q", leak, redTok)
			}
		}
	})

	t.Run("newClient rejects API key with whitespace or control chars fail-closed", func(t *testing.T) {
		f := newFakeCursor(t)
		for _, badKey := range []string{
			"key_synthetic_ctrl\nX-Injected: 1",
			"key_synthetic_ctrl\r\nX-Injected: 1",
			"key_synthetic with space",
			"key_synthetic\x7fdel",
		} {
			c := newClient(f.srv.URL, badKey, "")
			a := &app{client: c, receipts: newWriteStore(""), lastErr: c.err}
			_, err := call(t, a, "cursorcloud_me", nil)
			if err == nil {
				t.Fatalf("bad key %q was accepted", badKey)
			}
			if strings.Contains(err.Error(), "key_synthetic") {
				t.Fatalf("error leaked bad key: %v", err)
			}
			statusJSON, _ := json.Marshal(a.status())
			if strings.Contains(string(statusJSON), "key_synthetic") {
				t.Fatalf("status leaked bad key: %s", statusJSON)
			}
		}
		if len(f.reqs()) != 0 {
			t.Fatalf("malformed API key reached network: %d requests", len(f.reqs()))
		}
	})
}

func TestContextCancellationPropagationAndClientFencing(t *testing.T) {
	t.Run("canceled request propagates context.Canceled and never poisons status", func(t *testing.T) {
		f := newFakeCursor(t)
		a := f.app(testKey)
		if _, err := call(t, a, "cursorcloud_me", nil); err != nil {
			t.Fatal(err)
		}
		if a.status()["state"] != "ok" {
			t.Fatalf("initial status = %v", a.status())
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := a.callTool(ctx, "cursorcloud_me", nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("caller cancellation poisoned connector status: %v", st)
		}
	})

	t.Run("body read cancellation preserves context.Canceled", func(t *testing.T) {
		f := newFakeCursor(t)
		started := make(chan struct{})
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		f.set("GET /v1/me", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"apiKeyName":`))
			flush(w)
			close(started)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		})
		a := f.app(testKey)
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			<-started
			cancel()
		}()
		_, err := a.callTool(ctx, "cursorcloud_me", nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("body cancellation err = %v, want context.Canceled", err)
		}
	})

	t.Run("stale client error does not poison status after client replacement", func(t *testing.T) {
		f := newFakeCursor(t)
		reqStarted := make(chan struct{})
		releaseOld := make(chan struct{})
		oldCalls := 0
		f.set("GET /v1/me", func(w http.ResponseWriter, r *http.Request) {
			oldCalls++
			if oldCalls == 1 {
				close(reqStarted)
				<-releaseOld
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"code":"error","message":"Invalid User API Key"}`)
				return
			}
			fmt.Fprint(w, `{"apiKeyName":"Good","createdAt":"2026-01-01T00:00:00Z"}`)
		})
		a := f.app(testKey)
		done := make(chan error, 1)
		go func() {
			_, err := a.callTool(t.Context(), "cursorcloud_me", nil)
			done <- err
		}()
		<-reqStarted
		// Replace client as init would.
		a.mu.Lock()
		a.client = newClient(f.srv.URL, testKey, "")
		a.lastErr = nil
		a.mu.Unlock()
		if _, err := call(t, a, "cursorcloud_me", nil); err != nil {
			t.Fatal(err)
		}
		close(releaseOld)
		<-done
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("stale client poisoned status: %v", st)
		}
	})

	t.Run("settings.check propagates caller cancellation instead of claiming 8s timeout", func(t *testing.T) {
		f := newFakeCursor(t)
		a := f.app("")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		raw, _ := json.Marshal(map[string]any{"config": map[string]any{}, "secrets": map[string]string{"api_key": testKey}})
		out, err := program(a).Namespaces["settings"](ctx, "check", raw)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("settings.check with canceled ctx returned (%+v, %v), want context.Canceled", out, err)
		}
	})
}

func TestWriteStoreConcurrencyDurabilityAndSecurity(t *testing.T) {
	t.Run("distinct request_ids do not block each other across network calls", func(t *testing.T) {
		f := newFakeCursor(t)
		launchInFlight := make(chan struct{})
		releaseLaunch := make(chan struct{})
		f.set("POST /v1/agents", func(w http.ResponseWriter, r *http.Request) {
			close(launchInFlight)
			<-releaseLaunch
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, mustJSON(map[string]any{"agent": agentJSON(agentID, runID), "run": runJSON(runID, agentID, "CREATING")}))
		})
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(f.srv.URL, testKey, ""), receipts: store}
		launchDone := make(chan error, 1)
		go func() {
			_, err := do(t, a, "req-slow-launch", "cursorcloud_launch", map[string]any{"prompt": "slow task", "repository": testRepo})
			launchDone <- err
		}()
		<-launchInFlight

		deleteDone := make(chan error, 1)
		go func() {
			_, err := do(t, a, "req-fast-delete", "cursorcloud_delete", map[string]any{"id": agentID})
			deleteDone <- err
		}()
		select {
		case err := <-deleteDone:
			if err != nil {
				close(releaseLaunch)
				t.Fatalf("concurrent delete failed: %v", err)
			}
		case <-time.After(2 * time.Second):
			close(releaseLaunch)
			t.Fatal("distinct request_id was blocked while another write held the store lock during network I/O")
		}
		close(releaseLaunch)
		if err := <-launchDone; err != nil {
			t.Fatalf("launch failed: %v", err)
		}
	})

	t.Run("stop preflight failure does not lock request_id as unknown", func(t *testing.T) {
		f := newFakeCursor(t)
		f.set("GET /v1/agents/"+agentID, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		})
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(f.srv.URL, testKey, ""), receipts: store}
		if _, err := do(t, a, "stop-preflight-1", "cursorcloud_stop", map[string]any{"id": agentID}); err == nil {
			t.Fatal("expected preflight 502 error")
		}
		f.set("GET /v1/agents/"+agentID, nil)
		text, err := do(t, a, "stop-preflight-1", "cursorcloud_stop", map[string]any{"id": agentID})
		if err != nil || !strings.Contains(text, "Cancelled run "+runID) {
			t.Fatalf("retry after read-only preflight failure failed: %q %v", text, err)
		}
	})

	t.Run("done persist failure rolls memory back to pending to stay consistent with disk", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.commit("req-disk-fail", "key-1", func() (string, error) {
			if chErr := os.Chmod(dir, 0o500); chErr != nil {
				t.Fatal(chErr)
			}
			return "Completed", nil
		})
		_ = os.Chmod(dir, 0o700)
		if err == nil {
			t.Fatal("expected persistence error when directory is read-only")
		}
		// In-memory replay must agree with on-disk pending state instead of silently succeeding.
		if _, err := store.commit("req-disk-fail", "key-1", func() (string, error) {
			t.Fatal("fn must not execute again after unknown persistence state")
			return "", nil
		}); err == nil || !strings.Contains(err.Error(), "unknown") {
			t.Fatalf("in-memory state diverged from disk: err=%v", err)
		}
	})

	t.Run("rejects symlinked write-receipts.json on open and write", func(t *testing.T) {
		dir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "write-receipts.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore followed symlinked write-receipts.json")
		}
		store := newWriteStore(filepath.Join(dir, "write-receipts.json"))
		if _, err := store.commit("req-sym", "k", func() (string, error) { return "ok", nil }); err == nil {
			t.Fatal("writeStore.write replaced symlinked write-receipts.json")
		}
	})

	t.Run("rejects malformed receipts and bounds oversized agent id so store stays reloadable", func(t *testing.T) {
		dir := t.TempDir()
		badFiles := []string{
			`{"req-1":{"key":"","status":"done"}}`,
			`{"   ":{"key":"abc","status":"done"}}`,
		}
		for _, content := range badFiles {
			if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(dir); err == nil {
				t.Fatalf("openWriteStore accepted malformed receipts: %s", content)
			}
		}
		// >256 receipts on disk must also be rejected.
		over := make(map[string]writeReceipt, 257)
		for i := range 257 {
			over[fmt.Sprintf("r-%d", i)] = writeReceipt{Key: "abcd", Status: "done"}
		}
		data, _ := json.Marshal(over)
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted >256 entries")
		}

		// Oversized agent ID returned by API (under 4 MiB maxBody, above 2 MiB receipt file cap)
		// must be bounded so write-receipts.json stays under 2 MiB and reloadable.
		f := newFakeCursor(t)
		hugeID := "bc-" + strings.Repeat("a", (2<<20)+4096)
		f.set("POST /v1/agents", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, mustJSON(map[string]any{
				"agent": map[string]any{"id": hugeID, "name": "Big", "status": "ACTIVE", "url": "https://cursor.com/agents/" + agentID},
				"run":   runJSON(runID, agentID, "CREATING"),
			}))
		})
		dir2 := t.TempDir()
		store, err := openWriteStore(dir2)
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(f.srv.URL, testKey, ""), receipts: store}
		if _, err := do(t, a, "req-huge-id", "cursorcloud_launch", map[string]any{"prompt": "hi", "repository": testRepo}); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(dir2, "write-receipts.json"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > 2<<20 {
			t.Fatalf("write-receipts.json size %d exceeds 2 MiB", info.Size())
		}
		if _, err := openWriteStore(dir2); err != nil {
			t.Fatalf("reopening store after huge agent id failed: %v", err)
		}
	})

	t.Run("offline replay does not fabricate healthy status", func(t *testing.T) {
		f := newFakeCursor(t)
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(f.srv.URL, testKey, ""), receipts: store}
		if _, err := do(t, a, "replay-status-1", "cursorcloud_delete", map[string]any{"id": agentID}); err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		a.lastErr = errToken
		a.mu.Unlock()
		if _, err := do(t, a, "replay-status-1", "cursorcloud_delete", map[string]any{"id": agentID}); err != nil {
			t.Fatal(err)
		}
		if st := a.status(); st["state"] != "not_signed_in" {
			t.Fatalf("offline replay cleared not_signed_in status: %v", st)
		}
	})
}

func TestStreamRunCancellationExactBytesAndErrors(t *testing.T) {
	t.Run("pre-canceled parent context returns context.Canceled", func(t *testing.T) {
		f := newFakeCursor(t)
		c := newClient(f.srv.URL, testKey, "")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := c.streamRun(ctx, agentID, runID, toolStream)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled streamRun err = %v, want context.Canceled", err)
		}
	})

	t.Run("mid-stream parent cancellation returns context.Canceled instead of nil", func(t *testing.T) {
		f := newFakeCursor(t)
		firstChunkRead := make(chan struct{})
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		f.set(streamRoute(), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, runningHead)
			flush(w)
			// Write a second flushed chunk so the client has already entered the read loop.
			fmt.Fprint(w, "event: assistant\ndata: {\"text\":\" step 2\"}\n\n")
			flush(w)
			close(firstChunkRead)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		})
		c := newClient(f.srv.URL, testKey, "")
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			<-firstChunkRead
			cancel()
		}()
		out, err := c.streamRun(ctx, agentID, runID, streamLimits{Total: 5 * time.Second, Idle: 2 * time.Second, Events: 100, Bytes: 1 << 20})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("mid-stream cancel returned (%+v, %v), want context.Canceled", out, err)
		}
	})

	t.Run("stream ending at exact byte limit reports eof not bytes", func(t *testing.T) {
		f := newFakeCursor(t)
		payload := runningHead
		half := len(payload) / 2
		f.set(streamRoute(), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(payload[:half]))
			flush(w)
			_, _ = w.Write([]byte(payload[half:]))
			flush(w)
		})
		c := newClient(f.srv.URL, testKey, "")
		out, err := c.streamRun(t.Context(), agentID, runID, streamLimits{Total: 5 * time.Second, Idle: 2 * time.Second, Events: 100, Bytes: int64(len(payload))})
		if err != nil {
			t.Fatal(err)
		}
		if out.Cut != "eof" {
			t.Fatalf("exact-limit chunked EOF reported Cut=%q, want eof", out.Cut)
		}
		// One byte beyond the limit must report bytes.
		f.set(streamRoute(), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(payload))
			flush(w)
			_, _ = w.Write([]byte("\n"))
			flush(w)
		})
		out, err = c.streamRun(t.Context(), agentID, runID, streamLimits{Total: 5 * time.Second, Idle: 2 * time.Second, Events: 100, Bytes: int64(len(payload))})
		if err != nil {
			t.Fatal(err)
		}
		if out.Cut != "bytes" {
			t.Fatalf("over-limit stream reported Cut=%q, want bytes", out.Cut)
		}
	})

	t.Run("error event omits empty colon and redacts secrets", func(t *testing.T) {
		f := newFakeCursor(t)
		f.set(streamRoute(), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: error\ndata: {\"message\":\"failed with %s\"}\n\nevent: error\ndata: {}\n\nevent: done\ndata: {}\n\n", testKey)
		})
		c := newClient(f.srv.URL, testKey, "")
		out, err := c.streamRun(t.Context(), agentID, runID, toolStream)
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Messages) != 1 {
			t.Fatalf("got %d error messages, want 1: %+v", len(out.Messages), out.Messages)
		}
		if strings.HasPrefix(out.Messages[0].Text, ":") {
			t.Fatalf("malformed error message prefix: %q", out.Messages[0].Text)
		}
		noLeak(t, out.Messages[0].Text, testKey)
	})

	t.Run("detail and card propagate context cancellation", func(t *testing.T) {
		f := newFakeCursor(t)
		a := f.app(testKey)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := a.render(ctx, uiRequest(cardUI, pageState{})); !errors.Is(err, context.Canceled) {
			t.Fatalf("card with canceled ctx returned err=%v, want context.Canceled", err)
		}
		// Detail canceled mid-fetch (after agent fetch succeeds).
		f.set("GET /v1/agents/"+agentID+"/runs/"+runID, func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		})
		dctx, dcancel := context.WithCancel(t.Context())
		f.set("GET /v1/agents/"+agentID, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, mustJSON(agentJSON(agentID, runID)))
			dcancel()
		})
		if _, err := a.render(dctx, uiRequest(pageUI, pageState{Mode: "detail", ID: agentID})); !errors.Is(err, context.Canceled) {
			t.Fatalf("detail canceled after agent fetch returned err=%v, want context.Canceled", err)
		}
	})
}

func TestStrictDecodeAndInputValidationHardening(t *testing.T) {
	t.Run("decode rejects trailing closers, garbage, and oversized payloads", func(t *testing.T) {
		for _, raw := range []string{
			`{"id":"` + agentID + `"} }`,
			`{"id":"` + agentID + `"} ]`,
			`{"id":"` + agentID + `"} null`,
			`{"id":"` + agentID + `"} garbage`,
			`[]`,
			`"hello"`,
			`123`,
		} {
			var in idArgs
			if err := decode(json.RawMessage(raw), &in); err == nil {
				t.Fatalf("decode(%q) accepted, want error", raw)
			}
		}
		huge := `{"prompt":"` + strings.Repeat("a", (2<<20)+10) + `"}`
		var la launchArgs
		if err := decode(json.RawMessage(huge), &la); err == nil {
			t.Fatal("decode accepted oversized payload")
		}
	})

	t.Run("explicit zero limit is rejected per schema minimum 1", func(t *testing.T) {
		f := newFakeCursor(t)
		a := f.app(testKey)
		if _, err := call(t, a, "cursorcloud_list", map[string]any{"limit": 0}); err == nil {
			t.Fatal("cursorcloud_list accepted explicit limit=0")
		}
		if _, err := call(t, a, "cursorcloud_conversation", map[string]any{"id": agentID, "limit": 0}); err == nil {
			t.Fatal("cursorcloud_conversation accepted explicit limit=0")
		}
		if len(f.reqs()) != 0 {
			t.Fatalf("invalid limit=0 sent %d requests", len(f.reqs()))
		}
	})

	t.Run("validRepository and validHTTPS reject traversal, extra segments, empty query/fragment and control chars", func(t *testing.T) {
		for _, bad := range []string{
			"https://github.com/../evil",
			"https://github.com/owner/..",
			"https://github.com/owner/.",
			"https://github.com/owner/repo/extra/path",
			"https://github.com/owner/repo?",
			"https://github.com/owner/repo#",
			"https://github.com/owner/repo\x7f",
			"https://github.com/owner/repo\x01",
		} {
			if err := validRepository(bad); err == nil {
				t.Fatalf("validRepository(%q) accepted", bad)
			}
		}
		if err := validPrompt("hello\x7fworld"); err == nil {
			t.Fatal("validPrompt accepted DEL control character")
		}
	})
}

func TestViewWireBoundsPaginationAndNilSafety(t *testing.T) {
	t.Run("safeLink aligns with wire.CheckView for uppercase scheme and controls", func(t *testing.T) {
		tx := textsFor("en")
		ag := agent{
			ID:     agentID,
			Name:   "Test",
			Status: "ACTIVE",
			URL:    "HTTPS://cursor.com/agents/" + agentID,
			Repos: []repoConfig{
				{URL: testRepo, PRURL: "HTTPS://github.com/example/demo/pull/1"},
				{URL: testRepo, PRURL: "https://github.com/example/demo/pull/2\x7f"},
			},
		}
		v := detailView(tx, pageState{Mode: "detail", ID: agentID}, detailData{agent: ag})
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detailView failed wire.CheckView: %v", err)
		}
	})

	t.Run("card deduplicates duplicate or empty IDs and stays valid under wire.CheckView", func(t *testing.T) {
		f := newFakeCursor(t)
		f.set("GET /v1/agents", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, mustJSON(map[string]any{"items": []any{
				summaryJSON(agentID, "First", "ACTIVE", runID, "2026-01-15T11:00:00Z"),
				summaryJSON(agentID, "Duplicate", "ACTIVE", runID, "2026-01-15T11:00:00Z"),
				summaryJSON("", "Empty1", "ACTIVE", "", "2026-01-15T11:00:00Z"),
				summaryJSON("", "Empty2", "ACTIVE", "", "2026-01-15T11:00:00Z"),
			}}))
		})
		a := f.app(testKey)
		v, err := a.render(t.Context(), uiRequest(cardUI, pageState{}))
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("card failed wire.CheckView with duplicate/empty IDs: %v", err)
		}
		if err := wire.CheckView(notice("Title", "")); err != nil {
			t.Fatalf("notice with empty text failed wire.CheckView: %v", err)
		}
		if err := wire.CheckView(detailView(textsFor("en"), pageState{Mode: "detail", ID: agentID}, detailData{
			agent: agent{ID: agentID},
			run:   &run{Status: "FINISHED"},
		})); err != nil {
			t.Fatalf("detailView with empty run ID failed wire.CheckView: %v", err)
		}
	})

	t.Run("recent stops on multi-step cursor cycle and ignores invalid IDs", func(t *testing.T) {
		f := newFakeCursor(t)
		calls := 0
		f.set("GET /v1/agents", func(w http.ResponseWriter, r *http.Request) {
			calls++
			cur := r.URL.Query().Get("cursor")
			switch cur {
			case "":
				fmt.Fprintf(w, `{"items":[%s,%s],"nextCursor":"p2"}`,
					mustJSON(summaryJSON("../evil", "Bad", "ACTIVE", "", "2026-01-15T11:00:00Z")),
					mustJSON(summaryJSON(agentID, "One", "ACTIVE", "", "2026-01-15T11:00:00Z")))
			case "p2":
				fmt.Fprintf(w, `{"items":[%s],"nextCursor":"p3"}`, mustJSON(summaryJSON(agentID2, "Two", "ACTIVE", "", "2026-01-15T11:00:00Z")))
			case "p3":
				fmt.Fprintf(w, `{"items":[%s],"nextCursor":"p2"}`, mustJSON(summaryJSON(agentID3, "Three", "ACTIVE", "", "2026-01-15T11:00:00Z")))
			default:
				t.Fatalf("unexpected cursor %q", cur)
			}
		})
		a := f.app(testKey)
		agents, more, err := a.recent(t.Context(), a.client, maxShown)
		if err != nil {
			t.Fatal(err)
		}
		if calls != 3 || more || len(agents) != 3 {
			t.Fatalf("calls=%d more=%v len=%d, want calls=3 more=false len=3", calls, more, len(agents))
		}
	})

	t.Run("action rejects unknown contribution and card contribution", func(t *testing.T) {
		f := newFakeCursor(t)
		a := f.app(testKey)
		for _, contrib := range []string{"nope", cardUI} {
			if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: contrib, Action: "refresh"}}); err == nil {
				t.Fatalf("action accepted contribution %q", contrib)
			}
		}
	})

	t.Run("nil init and UI requests fail closed without panicking", func(t *testing.T) {
		a := newApp()
		if _, err := a.init(t.Context(), nil, nil); err == nil {
			t.Fatal("init(nil) succeeded")
		}
		if _, err := a.render(t.Context(), nil); err == nil {
			t.Fatal("render(nil) succeeded")
		}
		if _, err := a.action(t.Context(), nil); err == nil {
			t.Fatal("action(nil) succeeded")
		}
	})

	t.Run("duration formatting ignores negative and overflowing millisecond values", func(t *testing.T) {
		neg := int64(-5000)
		overflow := int64(math.MaxInt64/1000) + 1
		for _, dur := range []*int64{&neg, &overflow} {
			out := formatRun(run{ID: runID, Status: "FINISHED", DurationMs: dur}, 1000)
			if strings.Contains(out, "duration:") {
				t.Fatalf("invalid duration %d rendered: %q", *dur, out)
			}
			v := detailView(textsFor("en"), pageState{Mode: "detail", ID: agentID}, detailData{
				agent: agent{ID: agentID, LatestRunID: runID},
				run:   &run{ID: runID, Status: "FINISHED", DurationMs: dur},
			})
			if strings.Contains(viewText(v), "Duration:") {
				t.Fatalf("invalid duration %d rendered in view: %s", *dur, viewText(v))
			}
		}
	})
}
