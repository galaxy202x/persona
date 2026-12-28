package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type testRTFunc func(*http.Request) (*http.Response, error)

func (fn testRTFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestInitFailClosedAndReinitPreservesWriteStore(t *testing.T) {
	t.Run("failed re-init clears prior credentials and refuses calls", func(t *testing.T) {
		f := newFakeYouTrack(t)
		a := newApp()
		mustInit(t, a, f.srv.URL, testToken, nil)

		// Invalid config JSON must fail closed instead of keeping old client live.
		_, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":123}`),
			Secrets: map[string]string{"access_token": testToken},
		}}, nil)
		if err == nil {
			t.Fatal("malformed config init unexpectedly succeeded")
		}
		if st := a.status()["state"]; st != "not_configured" {
			t.Fatalf("state after failed re-init = %v, want not_configured", st)
		}
		if _, err := a.callTool(t.Context(), "youtrack_issues", json.RawMessage(`{}`)); !errors.Is(err, errNotConfigured) {
			t.Fatalf("callTool after failed re-init err = %v, want errNotConfigured", err)
		}

		// Re-configure, then fail on invalid token: must also fail closed.
		mustInit(t, a, f.srv.URL, testToken, nil)
		_, err = a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, f.srv.URL)),
			Secrets: map[string]string{"access_token": "bad token with space"},
		}}, nil)
		if err == nil {
			t.Fatal("invalid token init unexpectedly succeeded")
		}
		if _, err := a.callTool(t.Context(), "youtrack_issues", json.RawMessage(`{}`)); !errors.Is(err, errNotConfigured) {
			t.Fatalf("callTool after invalid token re-init err = %v, want errNotConfigured", err)
		}
	})

	t.Run("disk-backed re-init preserves singleflight and disk receipts", func(t *testing.T) {
		var slowEntered atomic.Bool
		enteredCh := make(chan struct{})
		releaseSlow := make(chan struct{})
		var creates atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+testToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/admin/projects/") {
				fmt.Fprint(w, `{"id":"0-7","name":"Reading","shortName":"READ","archived":false}`)
				return
			}
			if r.Method == http.MethodPost {
				var body struct {
					Summary string `json:"summary"`
				}
				_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
				n := creates.Add(1)
				if body.Summary == "slow-issue" && slowEntered.CompareAndSwap(false, true) {
					close(enteredCh)
					<-releaseSlow
				}
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"id":"2-%d","idReadable":"READ-%d","summary":%q,"project":{"id":"0-7","name":"Reading","shortName":"READ"}}`, n, n, body.Summary)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)

		dir := t.TempDir()
		a := newApp()
		makeInit := func() *ext.Init {
			return &ext.Init{InitializeParams: wire.InitializeParams{
				Config:    json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srv.URL)),
				Secrets:   map[string]string{"access_token": testToken},
				Extension: &wire.ExtensionInfo{DataDir: dir},
			}}
		}
		if _, err := a.init(t.Context(), makeInit(), nil); err != nil {
			t.Fatalf("init 1: %v", err)
		}

		type resErr struct {
			out map[string]any
			err error
		}
		slowCh := make(chan resErr, 1)
		go func() {
			out, err := a.doAction(t.Context(), "req-slow", "youtrack_create_issue",
				[]byte(`{"project_id":"0-7","summary":"slow-issue"}`))
			slowCh <- resErr{out, err}
		}()

		select {
		case <-enteredCh:
		case <-time.After(3 * time.Second):
			t.Fatal("slow create did not reach upstream")
		}

		// Hot re-init on the same DataDir while req-slow is in flight.
		if _, err := a.init(t.Context(), makeInit(), nil); err != nil {
			close(releaseSlow)
			t.Fatalf("re-init: %v", err)
		}

		retryCh := make(chan resErr, 1)
		go func() {
			out, err := a.doAction(t.Context(), "req-slow", "youtrack_create_issue",
				[]byte(`{"project_id":"0-7","summary":"slow-issue"}`))
			retryCh <- resErr{out, err}
		}()

		otherOut, err := a.doAction(t.Context(), "req-other", "youtrack_create_issue",
			[]byte(`{"project_id":"0-7","summary":"other-issue"}`))
		if err != nil {
			close(releaseSlow)
			t.Fatalf("req-other: %v", err)
		}

		close(releaseSlow)
		slowRes := <-slowCh
		retryRes := <-retryCh
		if slowRes.err != nil {
			t.Fatalf("req-slow failed: %v", slowRes.err)
		}
		if retryRes.err != nil {
			t.Fatalf("coalesced retry after re-init failed: %v", retryRes.err)
		}
		if retryRes.out["text"] != slowRes.out["text"] {
			t.Fatalf("retry text %v != leader text %v", retryRes.out["text"], slowRes.out["text"])
		}
		if creates.Load() != 2 {
			t.Fatalf("creates = %d, want 2", creates.Load())
		}

		diskStore, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("openWriteStore: %v", err)
		}
		if got, ok := diskStore.entries["req-slow"]; !ok || got.Status != "done" || got.Text != slowRes.out["text"] {
			t.Fatalf("disk req-slow = (%+v, %v)", got, ok)
		}
		if got, ok := diskStore.entries["req-other"]; !ok || got.Status != "done" || got.Text != otherOut["text"] {
			t.Fatalf("disk req-other clobbered = (%+v, %v)", got, ok)
		}
	})

	t.Run("in-memory re-init keeps idempotency receipts", func(t *testing.T) {
		var creates atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet {
				fmt.Fprint(w, `{"id":"0-7","name":"Reading","shortName":"READ","archived":false}`)
				return
			}
			creates.Add(1)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"2-9","idReadable":"READ-9","summary":"Mem","project":{"id":"0-7","name":"Reading","shortName":"READ"}}`)
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		mustInit(t, a, srv.URL, testToken, nil)
		args := []byte(`{"project_id":"0-7","summary":"Mem"}`)
		first, err := a.doAction(t.Context(), "req-mem", "youtrack_create_issue", args)
		if err != nil {
			t.Fatalf("first create: %v", err)
		}
		mustInit(t, a, srv.URL, testToken, nil)
		second, err := a.doAction(t.Context(), "req-mem", "youtrack_create_issue", args)
		if err != nil {
			t.Fatalf("replay after re-init: %v", err)
		}
		if second["text"] != first["text"] || creates.Load() != 1 {
			t.Fatalf("creates=%d first=%v second=%v", creates.Load(), first["text"], second["text"])
		}
	})
}

func TestRedactSecretsQuotedAuthAndAmbientProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://envuser:p%20ss%40word@proxy.corp:8080")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")

	token := "perm-yt/tok+with=chars"
	c := newClient("https://youtrack.example.com", token)
	c.http = ext.NewSafeHTTPClient(5*time.Second, ext.WithTransport(testRTFunc(func(*http.Request) (*http.Response, error) {
		msg := strings.Join([]string{
			"proxy failed user=envuser",
			"decoded=p ss@word",
			"query=" + url.QueryEscape("p ss@word"),
			"path=" + url.PathEscape("p ss@word"),
			"raw=p%20ss%40word",
			`Basic "YWxpY2U6cEBzcw=="`,
			`Authorization: Bearer "quoted tok val"`,
			`Proxy-Authorization: Basic "cHJveHk6c2VjcmV0"`,
			`X-API-Key: "header-secret-val"`,
			"tokpath=" + url.PathEscape(token),
		}, "; ")
		return nil, errors.New(msg)
	})))

	a := &app{client: c, receipts: newWriteStore("")}
	_, err := a.callTool(t.Context(), "youtrack_issues", json.RawMessage(`{}`))
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("want errUnavailable, got %v", err)
	}
	statusErr, _ := a.status()["error"].(string)
	for _, out := range []string{err.Error(), statusErr} {
		for _, leaked := range []string{
			"envuser",
			"p ss@word",
			"p+ss%40word",
			"p%20ss@word",
			"p%20ss%40word",
			"YWxpY2U6cEBzcw==",
			"quoted tok val",
			"cHJveHk6c2VjcmV0",
			"header-secret-val",
			token,
			url.PathEscape(token),
		} {
			if strings.Contains(out, leaked) {
				t.Fatalf("secret fragment %q leaked in %q", leaked, out)
			}
		}
	}
}

func TestCustomHTTPClientStillBlocksRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `[]`)
	}))
	t.Cleanup(target.Close)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/issues", http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	c := newClient(origin.URL, testToken)
	// Plain http.Client without CheckRedirect must still have redirects refused.
	c.http = &http.Client{Timeout: 5 * time.Second}
	_, err := c.issues(t.Context(), 0)
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("want HTTP 302 refusal, got %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target was contacted %d times", targetHits.Load())
	}
}

func TestYouTrackReinitAndRedactionRapidProperty(t *testing.T) {
	var (
		totalCreates    int
		totalReplays    int
		totalValidInits int
		totalFailInits  int
		totalRedactions int
	)

	rapid.Check(t, func(rt *rapid.T) {
		var (
			mu    sync.Mutex
			hits  = map[string]int{}
			seqID int
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/admin/projects/") {
				fmt.Fprint(w, `{"id":"0-7","name":"Reading","shortName":"READ","archived":false}`)
				return
			}
			var body struct {
				Summary string `json:"summary"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
			mu.Lock()
			seqID++
			id := seqID
			hits[body.Summary]++
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":"2-%d","idReadable":"READ-%d","summary":%q,"project":{"id":"0-7","name":"Reading","shortName":"READ"}}`, id, id, body.Summary)
		}))
		defer srv.Close()

		useDisk := rapid.Bool().Draw(rt, "useDisk")
		dir := ""
		if useDisk {
			dir = t.TempDir()
		}

		a := newApp()
		initValid := func() {
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Config:    json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srv.URL)),
				Secrets:   map[string]string{"access_token": testToken},
				Extension: &wire.ExtensionInfo{DataDir: dir},
			}}
			if _, err := a.init(t.Context(), in, nil); err != nil {
				rt.Fatalf("valid init: %v", err)
			}
		}
		initValid()
		configured := true

		type rec struct {
			summary string
			text    string
		}
		model := map[string]rec{}
		var ids []string

		steps := rapid.IntRange(8, 20).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // create issue
				reqID := fmt.Sprintf("yt-req-%d", step)
				summary := fmt.Sprintf("Issue %d", step)
				raw, _ := json.Marshal(createArgs{ProjectID: "0-7", Summary: summary})
				out, err := a.doAction(t.Context(), reqID, "youtrack_create_issue", raw)
				if configured {
					if err != nil {
						rt.Fatalf("create %s: %v", reqID, err)
					}
					model[reqID] = rec{summary: summary, text: out["text"].(string)}
					ids = append(ids, reqID)
					totalCreates++
				} else {
					if !errors.Is(err, errNotConfigured) {
						rt.Fatalf("unconfigured create err=%v want errNotConfigured", err)
					}
				}

			case 1: // replay existing request_id
				if len(ids) == 0 {
					continue
				}
				reqID := ids[rapid.IntRange(0, len(ids)-1).Draw(rt, "replayIdx")]
				want := model[reqID]
				raw, _ := json.Marshal(createArgs{ProjectID: "0-7", Summary: want.summary})
				out, err := a.doAction(t.Context(), reqID, "youtrack_create_issue", raw)
				if err != nil {
					rt.Fatalf("replay %s: %v", reqID, err)
				}
				if out["text"] != want.text {
					rt.Fatalf("replay %s text=%v want %q", reqID, out["text"], want.text)
				}
				totalReplays++

			case 2: // valid hot re-init
				initValid()
				configured = true
				totalValidInits++

			case 3: // failed re-init (must fail closed without wiping receipts)
				in := &ext.Init{InitializeParams: wire.InitializeParams{
					Config:    json.RawMessage(`{"instance_url":999}`),
					Secrets:   map[string]string{"access_token": testToken},
					Extension: &wire.ExtensionInfo{DataDir: dir},
				}}
				if _, err := a.init(t.Context(), in, nil); err == nil {
					rt.Fatal("invalid init unexpectedly succeeded")
				}
				configured = false
				totalFailInits++
				if st := a.status()["state"]; st != "not_configured" {
					rt.Fatalf("failed init left state=%v want not_configured", st)
				}

			case 4: // redaction invariant with quoted headers and multi-byte prefix
				secret := rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "secret")
				sample := fmt.Sprintf("\u023a Authorization: Basic \"%s %s\" Bearer \"%s\" X-API-Key: \"%s\"", secret, secret, secret, secret)
				redacted := redactSecrets(sample, "")
				if strings.Contains(redacted, secret) {
					rt.Fatalf("quoted secret %q leaked in %q", secret, redacted)
				}
				totalRedactions++
			}
		}

		mu.Lock()
		for id, r := range model {
			if hits[r.summary] != 1 {
				mu.Unlock()
				rt.Fatalf("request %s summary %q executed %d times, want 1", id, r.summary, hits[r.summary])
			}
		}
		mu.Unlock()
	})

	if totalCreates == 0 || totalReplays == 0 || totalValidInits == 0 || totalFailInits == 0 || totalRedactions == 0 {
		t.Fatalf("anti-vacuity failed: creates=%d replays=%d validInits=%d failInits=%d redactions=%d",
			totalCreates, totalReplays, totalValidInits, totalFailInits, totalRedactions)
	}
}
