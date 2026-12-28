package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func makeTestJWT(exp time.Time) string {
	return jwt(map[string]any{
		"exp":   float64(exp.Unix()),
		"email": "u@example.com",
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type":  "plus",
			"chatgpt_account_id": "acc-1",
		},
	})
}

func TestCallerCancelDuringRefreshPreservesRotatedRefreshToken(t *testing.T) {
	refreshEntered := make(chan struct{}, 1)
	releaseRefresh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseRefresh) }) }
	defer release()

	var mu sync.Mutex
	curRefresh := "refresh-1"
	used := map[string]bool{}
	var refreshCalls atomic.Int32
	var reqCanceled atomic.Bool

	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		rt := r.Form.Get("refresh_token")
		mu.Lock()
		if rt != curRefresh || used[rt] {
			mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"refresh token already used"}`)
			return
		}
		used[rt] = true
		n := refreshCalls.Add(1)
		nextRefresh := fmt.Sprintf("refresh-%d", n+1)
		curRefresh = nextRefresh
		mu.Unlock()

		select {
		case refreshEntered <- struct{}{}:
		default:
		}
		select {
		case <-releaseRefresh:
		case <-r.Context().Done():
			reqCanceled.Store(true)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"access_token":  makeTestJWT(time.Now().Add(time.Hour)),
			"refresh_token": nextRefresh,
			"id_token":      makeTestJWT(time.Now().Add(time.Hour)),
		})
	}))
	defer authSrv.Close()

	a := newApp(endpoints{API: authSrv.URL, Auth: authSrv.URL})
	close(a.loaded)
	a.tok = &tokens{
		AccessToken:  makeTestJWT(time.Now().Add(-time.Minute)), // expired
		RefreshToken: "refresh-1",
	}

	callerCtx, cancelCaller := context.WithCancel(t.Context())
	defer cancelCaller()
	callerErr := make(chan error, 1)
	go func() {
		_, err := a.access(callerCtx)
		callerErr <- err
	}()

	select {
	case <-refreshEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("refresh request never started")
	}

	// Cancel caller A after the server already spent single-use refresh-1.
	cancelCaller()

	select {
	case err := <-callerErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled caller err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("canceled caller blocked on in-flight token refresh")
	}

	release()

	// Caller B must receive the rotated token without failing or signing the user out.
	tok, err := a.access(t.Context())
	if err != nil {
		t.Fatalf("subsequent access failed after leader cancel during refresh: %v", err)
	}
	if tok.RefreshToken != "refresh-2" {
		t.Fatalf("saved refresh token = %q, want refresh-2", tok.RefreshToken)
	}
	if reqCanceled.Load() {
		t.Fatal("single-use refresh HTTP request was aborted by caller cancel")
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("refresh calls = %d, want 1", refreshCalls.Load())
	}
}

func TestDoLeaderCancelCompletesForWaiterAndPreservesLedger(t *testing.T) {
	writeEntered := make(chan struct{}, 1)
	releaseWrite := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseWrite) }) }
	defer release()

	var writeCalls atomic.Int32
	var writeCanceled atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/ps/mcp" && strings.Contains(string(body), `"tools/call"`) {
			if writeCalls.Add(1) == 1 {
				select {
				case writeEntered <- struct{}{}:
				default:
				}
			}
			select {
			case <-releaseWrite:
			case <-r.Context().Done():
				writeCanceled.Store(true)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"sent-ok"}]}}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	a := newApp(endpoints{API: srv.URL, Auth: srv.URL})
	close(a.loaded)
	a.tok = &tokens{
		AccessToken:  makeTestJWT(time.Now().Add(time.Hour)),
		RefreshToken: "refresh-1",
	}
	a.tools = []mcpTool{{Name: "mail.send_message"}}
	a.toolsAt = time.Now()
	a.ledger = newLedger(t.TempDir())

	params := wire.ConnectorDoParams{
		RequestID: "req-chatgpt-1",
		Name:      "chatgpt_write",
		Args:      json.RawMessage(`{"name":"mail.send_message","arguments":{"to":"bob@example.com"}}`),
	}

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	defer cancelLeader()
	leaderErr := make(chan error, 1)
	go func() {
		_, err := a.do(leaderCtx, params)
		leaderErr <- err
	}()

	select {
	case <-writeEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("write MCP call never started")
	}

	type waiterOut struct {
		res wire.ConnectorCallResult
		err error
	}
	waiterCh := make(chan waiterOut, 1)
	go func() {
		res, err := a.do(t.Context(), params)
		waiterCh <- waiterOut{res, err}
	}()

	cancelLeader()

	select {
	case err := <-leaderErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled leader err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("canceled leader blocked on in-flight action write")
	}

	release()

	got := <-waiterCh
	if got.err != nil || got.res.Text != "sent-ok" {
		t.Fatalf("live waiter got (%+v, %v), want (sent-ok, nil)", got.res, got.err)
	}
	if writeCanceled.Load() {
		t.Fatal("in-flight approved write HTTP call was canceled by leader cancel")
	}
	if writeCalls.Load() != 1 {
		t.Fatalf("write MCP calls = %d, want 1", writeCalls.Load())
	}
}

type trackingChatGPTBody struct {
	closed atomic.Bool
}

func (b *trackingChatGPTBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *trackingChatGPTBody) Close() error {
	b.closed.Store(true)
	return nil
}

type chatgptRT func(*http.Request) (*http.Response, error)

func (f chatgptRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSendPreservesContextCancelAndClosesBodyOnError(t *testing.T) {
	a := newApp(endpoints{API: "https://chatgpt.com/backend-api", Auth: "https://auth.openai.com"})
	close(a.loaded)
	a.tok = &tokens{
		AccessToken:  makeTestJWT(time.Now().Add(time.Hour)),
		RefreshToken: "refresh-1",
	}

	body := &trackingChatGPTBody{}
	a.http = &http.Client{
		Transport: chatgptRT(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"https://other.example/"}},
				Body:       body,
			}, nil
		}),
	}
	// Part 1: Canceled context must preserve context.Canceled in send().
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := a.send(canceledCtx, http.MethodGet, a.ep.API+"/ps/mcp", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("send(canceled) err = %v, want context.Canceled", err)
	}

	// Part 2: Non-nil resp.Body must be closed when Do returns both resp and err (via CheckRedirect).
	a.http = &http.Client{
		Transport: chatgptRT(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"https://other.example/"}},
				Body:       body,
			}, nil
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirect refused")
		},
	}
	a.dataDir = t.TempDir()
	_, err = a.download(t.Context(), pluginDetail{
		Name: "demo",
		Release: struct {
			DisplayName       string   `json:"display_name"`
			Description       string   `json:"description"`
			Version           string   `json:"version"`
			AppIDs            []string `json:"app_ids"`
			BundleDownloadURL string   `json:"bundle_download_url,omitempty"`
			Skills            []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"skills"`
			Interface struct {
				DeveloperName   string `json:"developer_name"`
				LongDescription string `json:"long_description"`
			} `json:"interface"`
		}{Version: "1.0.0", BundleDownloadURL: "https://cdn.example/demo.tgz"},
	})
	if err == nil {
		t.Fatal("expected download error on refused redirect")
	}
	if !body.closed.Load() {
		t.Fatal("download leaked resp.Body on http.Do error")
	}
}

func TestLedgerAndRefreshDetachment_RapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		steps := rapid.IntRange(4, 10).Draw(rt, "steps")
		var mu sync.Mutex
		var execCounts sync.Map
		barriers := map[string]struct {
			entered chan struct{}
			release chan struct{}
			succeed bool
			text    string
		}{}

		a := newApp(endpoints{API: "https://chatgpt.com/backend-api", Auth: "https://auth.openai.com"})
		close(a.loaded)
		a.tok = &tokens{
			AccessToken:  makeTestJWT(time.Now().Add(time.Hour)),
			RefreshToken: "refresh-1",
		}
		a.tools = []mcpTool{{Name: "mail.send_message"}}
		a.toolsAt = time.Now()
		a.ledger = newLedger(t.TempDir())
		a.http = &http.Client{Transport: chatgptRT(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			var req struct {
				Params struct {
					Arguments struct {
						Tag string `json:"tag"`
					} `json:"arguments"`
				} `json:"params"`
			}
			_ = json.Unmarshal(raw, &req)
			tag := req.Params.Arguments.Tag
			cv, _ := execCounts.LoadOrStore(tag, &atomic.Int32{})
			cv.(*atomic.Int32).Add(1)

			mu.Lock()
			b := barriers[tag]
			mu.Unlock()
			select {
			case b.entered <- struct{}{}:
			default:
			}
			select {
			case <-b.release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			if !b.succeed {
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":"upstream"}`)),
				}, nil
			}
			payload := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":%q}]}}`, b.text)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(payload)),
			}, nil
		})}

		doneRes := map[string]string{}
		failedIDs := map[string]bool{}

		for i := range steps {
			id := fmt.Sprintf("cg-%d", rapid.IntRange(0, 3).Draw(rt, "id"))
			cancelLeader := rapid.Bool().Draw(rt, "cancelLeader")
			attachWaiter := rapid.Bool().Draw(rt, "attachWaiter")
			succeed := rapid.Bool().Draw(rt, "succeed")
			params := wire.ConnectorDoParams{
				RequestID: id,
				Name:      "chatgpt_write",
				Args:      json.RawMessage(fmt.Sprintf(`{"name":"mail.send_message","arguments":{"tag":%q}}`, id)),
			}

			cv, _ := execCounts.LoadOrStore(id, &atomic.Int32{})
			counter := cv.(*atomic.Int32)

			if want, ok := doneRes[id]; ok {
				res, err := a.do(context.Background(), params)
				if err != nil || res.Text != want {
					rt.Fatalf("replay %s got (%q, %v), want (%q, nil)", id, res.Text, err, want)
				}
				continue
			}
			if failedIDs[id] {
				_, err := a.do(context.Background(), params)
				if err == nil {
					rt.Fatalf("failed id %s unexpectedly succeeded on replay", id)
				}
				continue
			}

			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			wantText := fmt.Sprintf("ok-%s-%d", id, i)
			mu.Lock()
			barriers[id] = struct {
				entered chan struct{}
				release chan struct{}
				succeed bool
				text    string
			}{entered: entered, release: release, succeed: succeed, text: wantText}
			mu.Unlock()

			leaderCtx, cancel := context.WithCancel(context.Background())
			defer cancel()

			type out struct {
				res wire.ConnectorCallResult
				err error
			}
			leaderCh := make(chan out, 1)
			go func() {
				res, err := a.do(leaderCtx, params)
				leaderCh <- out{res, err}
			}()
			<-entered

			var waiterCh chan out
			if attachWaiter {
				waiterCh = make(chan out, 1)
				go func() {
					res, err := a.do(context.Background(), params)
					waiterCh <- out{res, err}
				}()
			}

			if cancelLeader {
				cancel()
				select {
				case lo := <-leaderCh:
					if !errors.Is(lo.err, context.Canceled) {
						close(release)
						rt.Fatalf("canceled leader got err=%v, want context.Canceled", lo.err)
					}
				case <-time.After(2 * time.Second):
					close(release)
					rt.Fatal("canceled leader blocked")
				}
			}

			close(release)

			if !cancelLeader {
				lo := <-leaderCh
				cancel()
				if succeed {
					if lo.err != nil || lo.res.Text != wantText {
						rt.Fatalf("live leader got (%q, %v), want (%q, nil)", lo.res.Text, lo.err, wantText)
					}
				} else if lo.err == nil {
					rt.Fatal("failed write returned nil error to leader")
				}
			}

			if waiterCh != nil {
				wo := <-waiterCh
				if succeed {
					if wo.err != nil || wo.res.Text != wantText {
						rt.Fatalf("live waiter got (%q, %v), want (%q, nil)", wo.res.Text, wo.err, wantText)
					}
				} else if wo.err == nil {
					rt.Fatal("failed write returned nil error to waiter")
				}
			}

			a.ledger.mu.Lock()
			entry := a.ledger.results[id]
			a.ledger.mu.Unlock()
			if entry != nil {
				<-entry.done
			}

			if counter.Load() != 1 {
				rt.Fatalf("id %s executed %d times, want 1", id, counter.Load())
			}
			if succeed {
				doneRes[id] = wantText
			} else {
				failedIDs[id] = true
			}
		}
	})
}
