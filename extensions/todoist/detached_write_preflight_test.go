package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type todoistCountingHub struct {
	invalidates atomic.Int32
}

func (h *todoistCountingHub) Invalidate(string) error {
	h.invalidates.Add(1)
	return nil
}

func TestDetachedWriteLeaderCancelCompletesForWaiterAndReplay(t *testing.T) {
	cases := []struct {
		name     string
		action   string
		args     string
		wantPath string
		wantText string
		respCode int
		respBody string
	}{
		{
			name:     "todoist_create",
			action:   "todoist_create",
			args:     `{"content":"Detached Create"}`,
			wantPath: "/tasks",
			wantText: "Created Todoist task created-1: Detached Create",
			respCode: http.StatusOK,
			respBody: `{"id":"created-1","content":"Detached Create"}`,
		},
		{
			name:     "todoist_update",
			action:   "todoist_update",
			args:     `{"id":"task-1","content":"Detached Update"}`,
			wantPath: "/tasks/task-1",
			wantText: "Updated Todoist task task-1: Detached Update",
			respCode: http.StatusOK,
			respBody: `{"id":"task-1","content":"Detached Update"}`,
		},
		{
			name:     "todoist_complete",
			action:   "todoist_complete",
			args:     `{"id":"task-1"}`,
			wantPath: "/tasks/task-1/close",
			wantText: "Closed Todoist task task-1",
			respCode: http.StatusNoContent,
			respBody: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			started := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			doRelease := func() { releaseOnce.Do(func() { close(release) }) }
			defer doRelease()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != tc.wantPath {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if hits.Add(1) == 1 {
					close(started)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				if tc.respBody != "" {
					w.Header().Set("Content-Type", "application/json")
				}
				w.WriteHeader(tc.respCode)
				if tc.respBody != "" {
					fmt.Fprint(w, tc.respBody)
				}
			}))
			defer srv.Close()

			dir := t.TempDir()
			store, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			waitJoined := make(chan struct{}, 4)
			store.onInflightWait = func(string) { waitJoined <- struct{}{} }

			hub := &todoistCountingHub{}
			a := &app{
				client:   newClient(srv.URL, testToken),
				hub:      hub,
				receipts: store,
			}

			leaderCtx, cancelLeader := context.WithCancel(t.Context())
			defer cancelLeader()

			type resMsg struct {
				res map[string]any
				err error
			}
			leaderCh := make(chan resMsg, 1)
			go func() {
				res, err := a.doAction(leaderCtx, "req-"+tc.name, tc.action, json.RawMessage(tc.args))
				leaderCh <- resMsg{res: res, err: err}
			}()

			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("leader request never reached server")
			}

			waiterCh := make(chan resMsg, 1)
			go func() {
				res, err := a.doAction(t.Context(), "req-"+tc.name, tc.action, json.RawMessage(tc.args))
				waiterCh <- resMsg{res: res, err: err}
			}()

			select {
			case <-waitJoined:
			case <-time.After(2 * time.Second):
				t.Fatal("waiter never coalesced on in-flight write")
			}

			cancelLeader()

			select {
			case lres := <-leaderCh:
				if !errors.Is(lres.err, context.Canceled) {
					t.Fatalf("canceled leader err = %v, want context.Canceled", lres.err)
				}
			case <-time.After(2 * time.Second):
				doRelease()
				t.Fatal("canceled leader blocked instead of returning context.Canceled promptly")
			}

			doRelease()

			select {
			case wres := <-waiterCh:
				if wres.err != nil {
					t.Fatalf("live waiter failed after leader cancel: %v", wres.err)
				}
				if got, _ := wres.res["text"].(string); got != tc.wantText {
					t.Fatalf("live waiter text = %q, want %q", got, tc.wantText)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("live waiter did not complete after server released")
			}

			if got := hits.Load(); got != 1 {
				t.Fatalf("server hits = %d, want 1", got)
			}
			if got := hub.invalidates.Load(); got != 1 {
				t.Fatalf("hub.Invalidate count = %d, want 1", got)
			}
			st := a.status()
			if st["state"] != "ok" {
				t.Fatalf("status after detached write = %+v, want ok", st)
			}
			if _, ok := st["last_sync"]; !ok {
				t.Fatalf("status after detached write missing last_sync: %+v", st)
			}

			reloaded, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			a.mu.Lock()
			a.receipts = reloaded
			a.mu.Unlock()

			replayRes, err := a.doAction(t.Context(), "req-"+tc.name, tc.action, json.RawMessage(tc.args))
			if err != nil {
				t.Fatalf("replay after reload failed: %v", err)
			}
			if got, _ := replayRes["text"].(string); got != tc.wantText {
				t.Fatalf("replay text = %q, want %q", got, tc.wantText)
			}
			if got := hits.Load(); got != 1 {
				t.Fatalf("replay unexpectedly hit server (hits=%d)", got)
			}
			if got := hub.invalidates.Load(); got != 1 {
				t.Fatalf("replay unexpectedly invalidated hub (count=%d)", got)
			}
		})
	}
}

func TestUnconfiguredOrBadTokenDoesNotPoisonRequestID(t *testing.T) {
	f := newFakeTodoist(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"content":"Retry after config"}`)

	// 1. Unconfigured client must fail with errNoToken without persisting a pending receipt.
	a := &app{client: newClient(f.srv.URL, ""), receipts: store}
	if _, err := a.doAction(t.Context(), "preflight-req-1", "todoist_create", args); !errors.Is(err, errNoToken) {
		t.Fatalf("unconfigured err = %v, want errNoToken", err)
	}

	// 2. Malformed token must fail with errBadToken without persisting a pending receipt.
	a.mu.Lock()
	a.client = newClient(f.srv.URL, "bad\ntoken")
	a.mu.Unlock()
	if _, err := a.doAction(t.Context(), "preflight-req-2", "todoist_create", args); !errors.Is(err, errBadToken) {
		t.Fatalf("bad token err = %v, want errBadToken", err)
	}

	// 3. Once configured properly, both request_ids must execute cleanly instead of being stuck pending.
	a.mu.Lock()
	a.client = newClient(f.srv.URL, testToken)
	a.mu.Unlock()
	for _, id := range []string{"preflight-req-1", "preflight-req-2"} {
		if _, err := a.doAction(t.Context(), id, "todoist_create", args); err != nil {
			t.Fatalf("retry %s after configuring failed (poisoned pending receipt): %v", id, err)
		}
	}

	// 4. Existing done receipt must still replay offline even if client becomes unconfigured again.
	a.mu.Lock()
	a.client = newClient(f.srv.URL, "")
	a.mu.Unlock()
	if out, err := a.doAction(t.Context(), "preflight-req-1", "todoist_create", args); err != nil || !strings.Contains(fmt.Sprint(out["text"]), "Retry after config") {
		t.Fatalf("offline replay while unconfigured failed: out=%+v err=%v", out, err)
	}
}

func TestRedactURLUserinfoAllowsPunctuationInProxyPassword(t *testing.T) {
	cases := []struct {
		name     string
		pass     string
		raw      string
		wantHost string
	}{
		{
			name:     "closing_paren",
			pass:     "sec)ret_1234",
			raw:      "proxyconnect tcp: proxy http://proxyuser:sec)ret_1234@proxy.example.com:8080: refused",
			wantHost: "proxy.example.com:8080",
		},
		{
			name:     "single_quote_and_parens",
			pass:     "p(a's)s_5678",
			raw:      `Get "https://api.todoist.com/api/v1/tasks": proxy http://proxyuser:p(a's)s_5678@proxy.example.com:8080/connect`,
			wantHost: "proxy.example.com:8080",
		},
		{
			name:     "adjacent_credentialed_urls",
			pass:     "adj)pass_9012",
			raw:      "first=https://u1:p1@a.example.com,proxy=http://proxyuser:adj)pass_9012@proxy.example.com:8080",
			wantHost: "proxy.example.com:8080",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactURLUserinfo(tc.raw)
			for _, leaked := range []string{tc.pass, "proxyuser:"} {
				if strings.Contains(got, leaked) {
					t.Fatalf("leaked %q in %q", leaked, got)
				}
			}
			if !strings.Contains(got, "[redacted]@"+tc.wantHost) {
				t.Fatalf("missing redacted host %q in %q", tc.wantHost, got)
			}
		})
	}
}

func TestDetachedWriteAndProxyRedaction_RapidProperty(t *testing.T) {
	t.Run("detached_commit_context_invariants", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			dir := t.TempDir()
			store, err := openWriteStore(dir)
			if err != nil {
				rt.Fatal(err)
			}
			waitJoined := make(chan struct{}, 16)
			store.onInflightWait = func(string) { waitJoined <- struct{}{} }

			cancelLeader := rapid.Bool().Draw(rt, "cancelLeader")
			waiterCount := rapid.IntRange(0, 3).Draw(rt, "waiterCount")
			outcome := rapid.IntRange(0, 2).Draw(rt, "outcome") // 0=ok, 1=err, 2=panic

			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			doRelease := func() { releaseOnce.Do(func() { close(release) }) }
			defer doRelease()

			var execs atomic.Int32
			leaderCtx, leaderCancel := context.WithCancel(context.Background())
			defer leaderCancel()

			type callRes struct {
				text     string
				executed bool
				err      error
				panicked any
			}
			leaderCh := make(chan callRes, 1)
			go func() {
				defer func() {
					if r := recover(); r != nil {
						leaderCh <- callRes{panicked: r}
					}
				}()
				txt, exec, err := store.commitContext(leaderCtx, "prop-td", "k-prop", func() (string, error) {
					execs.Add(1)
					close(entered)
					<-release
					switch outcome {
					case 1:
						return "", errors.New("remote boom")
					case 2:
						panic("remote panic")
					default:
						return "saved-ok", nil
					}
				})
				leaderCh <- callRes{text: txt, executed: exec, err: err}
			}()
			<-entered

			waiterChs := make([]chan callRes, waiterCount)
			for i := range waiterCount {
				ch := make(chan callRes, 1)
				waiterChs[i] = ch
				go func() {
					defer func() {
						if r := recover(); r != nil {
							ch <- callRes{panicked: r}
						}
					}()
					txt, exec, err := store.commitContext(context.Background(), "prop-td", "k-prop", func() (string, error) {
						execs.Add(1)
						return "must-not-run", nil
					})
					ch <- callRes{text: txt, executed: exec, err: err}
				}()
				<-waitJoined
			}

			if cancelLeader {
				leaderCancel()
				select {
				case lres := <-leaderCh:
					if lres.panicked != nil || !errors.Is(lres.err, context.Canceled) {
						rt.Fatalf("canceled leader got %+v, want context.Canceled", lres)
					}
				case <-time.After(2 * time.Second):
					doRelease()
					rt.Fatal("canceled leader blocked waiting on detached write")
				}
			}

			doRelease()

			if !cancelLeader {
				lres := <-leaderCh
				switch outcome {
				case 0:
					if lres.panicked != nil || lres.err != nil || !lres.executed || lres.text != "saved-ok" {
						rt.Fatalf("live leader success got %+v", lres)
					}
				case 1:
					if lres.panicked != nil || lres.err == nil {
						rt.Fatalf("live leader error got %+v", lres)
					}
				case 2:
					if lres.panicked != "remote panic" {
						rt.Fatalf("live leader expected panic propagation, got %+v", lres)
					}
				}
			}

			for i, ch := range waiterChs {
				wres := <-ch
				if wres.panicked != nil {
					rt.Fatalf("waiter %d panicked unexpectedly: %v", i, wres.panicked)
				}
				switch outcome {
				case 0:
					if wres.err != nil || wres.executed || wres.text != "saved-ok" {
						rt.Fatalf("waiter %d on ok got %+v", i, wres)
					}
				case 1:
					if wres.err == nil {
						rt.Fatalf("waiter %d on error expected err, got %+v", i, wres)
					}
				case 2:
					if !errors.Is(wres.err, errInflightAborted) {
						rt.Fatalf("waiter %d on panic got %v, want errInflightAborted", i, wres.err)
					}
				}
			}

			deadline := time.Now().Add(2 * time.Second)
			for {
				store.mu.Lock()
				rem := len(store.inflight)
				store.mu.Unlock()
				if rem == 0 {
					break
				}
				if time.Now().After(deadline) {
					rt.Fatalf("inflight did not drain (remaining=%d)", rem)
				}
				runtime.Gosched()
			}

			if got := execs.Load(); got != 1 {
				rt.Fatalf("fn executed %d times, want 1", got)
			}

			reloaded, err := openWriteStore(dir)
			if err != nil {
				rt.Fatal(err)
			}
			rec, ok := reloaded.entries["prop-td"]
			if !ok {
				rt.Fatal("missing persisted receipt")
			}
			wantStatus := "pending"
			if outcome == 0 {
				wantStatus = "done"
			}
			if rec.Status != wantStatus {
				rt.Fatalf("persisted status = %q, want %q", rec.Status, wantStatus)
			}
		})
	})

	t.Run("redact_url_userinfo_punctuation", func(t *testing.T) {
		punct := []rune{'\'', '(', ')', '!', '$', '&', '*', '+', ',', ';', '=', ':', '[', ']', '@'}
		rapid.Check(t, func(rt *rapid.T) {
			user := rapid.StringMatching(`[a-z]{4,8}`).Draw(rt, "user")
			prefix := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "prefix")
			p1 := punct[rapid.IntRange(0, len(punct)-1).Draw(rt, "p1")]
			p2 := punct[rapid.IntRange(0, len(punct)-1).Draw(rt, "p2")]
			suffix := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "suffix")
			pass := prefix + string(p1) + string(p2) + suffix
			host := rapid.SampledFrom([]string{"proxy.example.com:8080", "[::1]:8080"}).Draw(rt, "host")
			raw := fmt.Sprintf("proxyconnect tcp: proxy http://%s:%s@%s: refused", user, pass, host)

			got := redactURLUserinfo(raw)
			for _, frag := range []string{pass, prefix, suffix, user + ":"} {
				if strings.Contains(got, frag) {
					rt.Fatalf("leaked %q from %q in %q", frag, raw, got)
				}
			}
			if !strings.Contains(got, "[redacted]@"+host) {
				rt.Fatalf("missing redacted host %q in %q", host, got)
			}
		})
	})
}
