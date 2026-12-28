package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"pgregory.net/rapid"
)

// blockingJustMeBackend wraps a real PortAdapter so tests can deterministically pause
// a specific session's SessionJustMeMarkE call while revoking/rotating/closing the bridge,
// while still mutating the real meetingsessionapp.Service state and counting rollbacks.
type blockingJustMeBackend struct {
	sessionBridgeBackend
	mu        sync.Mutex
	blockSess string
	entered   chan struct{}
	release   chan struct{}
	relOnce   sync.Once
	rollbacks atomic.Int32
}

func (b *blockingJustMeBackend) SessionJustMeMark(machine, session string) func() {
	rb, _ := b.SessionJustMeMarkE(machine, session)
	return rb
}

func (b *blockingJustMeBackend) SessionJustMeMarkE(machine, session string) (func(), error) {
	b.mu.Lock()
	shouldBlock := b.blockSess != "" && b.blockSess == session
	entered := b.entered
	release := b.release
	b.mu.Unlock()

	rb, err := b.sessionBridgeBackend.SessionJustMeMarkE(machine, session)
	if err != nil {
		return nil, err
	}
	if shouldBlock {
		close(entered)
		<-release
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			b.rollbacks.Add(1)
			if rb != nil {
				rb()
			}
		})
	}, nil
}

func (b *blockingJustMeBackend) unblock() {
	b.relOnce.Do(func() {
		if b.release != nil {
			close(b.release)
		}
	})
}

func postUnixBridgeJSON(t testing.TB, socketPath, token, endpoint string, body any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequest(http.MethodPost, "http://session-bridge"+endpoint, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", endpoint, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func newBlockingBridge(t testing.TB, blockSess string) (*sessionBridge, *meetingsessionapp.Service, *blockingJustMeBackend, string, string) {
	t.Helper()
	svc := meetingsessionapp.NewService(nil)
	adapter := meetingsessionapp.NewPortAdapter(svc, nil)
	backend := &blockingJustMeBackend{
		sessionBridgeBackend: adapter,
		blockSess:            blockSess,
		entered:              make(chan struct{}),
		release:              make(chan struct{}),
	}
	dir, err := os.MkdirTemp("", "sbr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	b, err := startSessionBridge(sock, backend, nil, "recording", "other-consumer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		backend.unblock()
		b.Close()
	})
	_, tok := b.issue("recording")
	return b, svc, backend, sock, tok
}

func TestSessionBridgeJustMeMarkRollsBackOnConcurrentRevoke(t *testing.T) {
	for _, tc := range []struct {
		name       string
		invalidate func(b *sessionBridge)
		viaMux     bool
	}{
		{
			name:       "revoke_extension",
			invalidate: func(b *sessionBridge) { b.revokeExtension("recording") },
		},
		{
			name:       "rotate_grant",
			invalidate: func(b *sessionBridge) { _, _ = b.issue("recording") },
		},
		{
			name:       "bridge_close",
			invalidate: func(b *sessionBridge) { b.Close() },
			viaMux:     true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const machine, session = "machine-revoke", "sess-inflight"
			b, svc, backend, sock, tok := newBlockingBridge(t, session)

			type result struct {
				code int
				body map[string]any
			}
			resCh := make(chan result, 1)
			go func() {
				if tc.viaMux {
					req := httptest.NewRequest(http.MethodPost, "/session/justme/mark",
						bytes.NewReader([]byte(`{"machine":"`+machine+`","session":"`+session+`"}`)))
					req.Header.Set("Authorization", "Bearer "+tok)
					req.Header.Set("Content-Type", "application/json")
					rec := httptest.NewRecorder()
					b.mux.ServeHTTP(rec, req)
					var out map[string]any
					_ = json.NewDecoder(rec.Body).Decode(&out)
					resCh <- result{code: rec.Code, body: out}
					return
				}
				code, body := postUnixBridgeJSON(t, sock, tok, "/session/justme/mark", map[string]string{
					"machine": machine,
					"session": session,
				})
				resCh <- result{code: code, body: body}
			}()

			<-backend.entered
			if !svc.JustMeNow(machine, session) {
				t.Fatal("expected backend mark to be active while in flight")
			}

			// Invalidate the grant or close the bridge while SessionJustMeMarkE is in flight.
			tc.invalidate(b)
			backend.unblock()

			res := <-resCh
			if res.code != http.StatusUnauthorized {
				t.Fatalf("status = %d (%v), want 401", res.code, res.body)
			}
			if got := backend.rollbacks.Load(); got != 1 {
				t.Fatalf("rollback calls = %d, want 1 after rejected in-flight mark", got)
			}
			if svc.JustMeNow(machine, session) {
				t.Fatal("leaked active JustMe mark in meetingsessionapp.Service after 401 rejection")
			}
			b.mu.Lock()
			retained := len(b.marks)
			b.mu.Unlock()
			if retained != 0 {
				t.Fatalf("retained bridge marks = %d, want 0", retained)
			}
		})
	}
}

func TestRapidSessionBridgeJustMeMarkInFlightLifecycle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 0=valid, 1=revoke_extension, 2=rotate_grant, 3=bridge_close
		action := rapid.IntRange(0, 3).Draw(rt, "action")
		withOtherConsumer := rapid.Bool().Draw(rt, "with_other_consumer")

		const machine = "machine-rapid"
		session := fmt.Sprintf("sess-rapid-%d", action)
		otherSession := "sess-other"

		svc := meetingsessionapp.NewService(nil)
		adapter := meetingsessionapp.NewPortAdapter(svc, nil)
		backend := &blockingJustMeBackend{
			sessionBridgeBackend: adapter,
			blockSess:            session,
			entered:              make(chan struct{}),
			release:              make(chan struct{}),
		}
		dir, err := os.MkdirTemp("", "sbr-")
		if err != nil {
			rt.Fatal(err)
		}
		defer os.RemoveAll(dir)
		sock := filepath.Join(dir, "s.sock")
		b, err := startSessionBridge(sock, backend, nil, "recording", "other-consumer")
		if err != nil {
			rt.Fatal(err)
		}
		defer func() {
			backend.unblock()
			b.Close()
		}()

		_, tok := b.issue("recording")
		var otherTok string
		if withOtherConsumer {
			_, otherTok = b.issue("other-consumer")
		}

		codeCh := make(chan int, 1)
		markCh := make(chan string, 1)
		go func() {
			req := httptest.NewRequest(http.MethodPost, "/session/justme/mark",
				bytes.NewReader([]byte(fmt.Sprintf(`{"machine":%q,"session":%q}`, machine, session))))
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			b.mux.ServeHTTP(rec, req)
			var out map[string]any
			_ = json.NewDecoder(rec.Body).Decode(&out)
			codeCh <- rec.Code
			if id, ok := out["mark_id"].(string); ok {
				markCh <- id
			} else {
				markCh <- ""
			}
		}()

		<-backend.entered

		// Optional independent consumer mark before invalidation.
		if withOtherConsumer {
			req := httptest.NewRequest(http.MethodPost, "/session/justme/mark",
				bytes.NewReader([]byte(fmt.Sprintf(`{"machine":%q,"session":%q}`, machine, otherSession))))
			req.Header.Set("Authorization", "Bearer "+otherTok)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			b.mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				rt.Fatalf("other consumer mark status = %d, want 200", rec.Code)
			}
		}

		switch action {
		case 1:
			b.revokeExtension("recording")
		case 2:
			_, _ = b.issue("recording")
		case 3:
			b.Close()
		}
		backend.unblock()

		code := <-codeCh
		markID := <-markCh

		if action == 0 {
			if code != http.StatusOK || markID == "" {
				rt.Fatalf("valid action: code=%d markID=%q, want 200 + non-empty markID", code, markID)
			}
			if !svc.JustMeNow(machine, session) {
				rt.Fatal("valid action: expected active JustMe mark")
			}
			if backend.rollbacks.Load() != 0 {
				rt.Fatalf("valid action: unexpected rollback count %d", backend.rollbacks.Load())
			}
		} else {
			if code != http.StatusUnauthorized || markID != "" {
				rt.Fatalf("action=%d: code=%d markID=%q, want 401 + empty markID", action, code, markID)
			}
			if backend.rollbacks.Load() != 1 {
				rt.Fatalf("action=%d: rollback count=%d, want 1", action, backend.rollbacks.Load())
			}
			if svc.JustMeNow(machine, session) {
				rt.Fatalf("action=%d: leaked active JustMe mark in service", action)
			}
		}

		if withOtherConsumer && action != 3 {
			if !svc.JustMeNow(machine, otherSession) {
				rt.Fatalf("action=%d: unrelated consumer mark lost", action)
			}
		}
	})
}
