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

func TestReinitPreservesWriteStoreInFlightAndDiskReceipts(t *testing.T) {
	t.Run("disk-backed reinit keeps singleflight and prevents receipt clobber", func(t *testing.T) {
		var slowEntered atomic.Bool
		enteredCh := make(chan struct{})
		releaseSlow := make(chan struct{})
		var posts atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+testKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var body struct {
				URL string `json:"url"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
			n := posts.Add(1)
			if strings.HasSuffix(body.URL, "/slow") && slowEntered.CompareAndSwap(false, true) {
				close(enteredCh)
				<-releaseSlow
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":"bm-%d","title":"Saved","content":{"type":"link","url":%q}}`, n, body.URL)
		}))
		t.Cleanup(srv.Close)

		dir := t.TempDir()
		a := newApp()
		makeInit := func() *ext.Init {
			return &ext.Init{InitializeParams: wire.InitializeParams{
				Config:    json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srv.URL)),
				Secrets:   map[string]string{"api_key": testKey},
				Extension: &wire.ExtensionInfo{DataDir: dir},
			}}
		}
		if _, err := a.init(t.Context(), makeInit(), nil); err != nil {
			t.Fatalf("initial init: %v", err)
		}

		type resErr struct {
			res connectorTextResponse
			err error
		}
		slowCh := make(chan resErr, 1)
		go func() {
			res, err := a.doAction(t.Context(), "req-slow", "karakeep_save", []byte(`{"url":"https://example.com/slow"}`))
			slowCh <- resErr{res, err}
		}()

		select {
		case <-enteredCh:
		case <-time.After(3 * time.Second):
			t.Fatal("slow save did not reach upstream")
		}

		// Hot re-init on the same DataDir while req-slow is still in flight.
		if _, err := a.init(t.Context(), makeInit(), nil); err != nil {
			t.Fatalf("re-init: %v", err)
		}

		// A duplicate retry of req-slow must coalesce onto the in-flight write,
		// not fail with unknown-outcome due to a replacement writeStore.
		retryCh := make(chan resErr, 1)
		go func() {
			res, err := a.doAction(t.Context(), "req-slow", "karakeep_save", []byte(`{"url":"https://example.com/slow"}`))
			retryCh <- resErr{res, err}
		}()

		// An independent write completes while req-slow is still running.
		otherRes, err := a.doAction(t.Context(), "req-other", "karakeep_save", []byte(`{"url":"https://example.com/other"}`))
		if err != nil {
			close(releaseSlow)
			t.Fatalf("req-other failed: %v", err)
		}

		close(releaseSlow)
		slowRes := <-slowCh
		retryRes := <-retryCh
		if slowRes.err != nil {
			t.Fatalf("req-slow failed: %v", slowRes.err)
		}
		if retryRes.err != nil {
			t.Fatalf("req-slow coalesced retry failed after re-init: %v", retryRes.err)
		}
		if retryRes.res.Text != slowRes.res.Text {
			t.Fatalf("retry result %q != leader result %q", retryRes.res.Text, slowRes.res.Text)
		}
		if posts.Load() != 2 {
			t.Fatalf("upstream POST count = %d, want 2 (1 slow + 1 other)", posts.Load())
		}

		// Re-opening from disk must retain BOTH req-slow and req-other as done.
		diskStore, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("re-open write store: %v", err)
		}
		if got, ok := diskStore.entries["req-slow"]; !ok || got.Status != "done" || got.Text != slowRes.res.Text {
			t.Fatalf("disk receipt req-slow = (%+v, %v), want done %q", got, ok, slowRes.res.Text)
		}
		if got, ok := diskStore.entries["req-other"]; !ok || got.Status != "done" || got.Text != otherRes.Text {
			t.Fatalf("disk receipt req-other clobbered after re-init: (%+v, %v), want done %q", got, ok, otherRes.Text)
		}
	})

	t.Run("in-memory reinit keeps idempotency receipts", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"bm-mem","title":"Mem","content":{"type":"link","url":"https://example.com/mem"}}`)
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srv.URL)),
			Secrets: map[string]string{"api_key": testKey},
		}}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatalf("init 1: %v", err)
		}
		first, err := a.doAction(t.Context(), "req-mem-1", "karakeep_save", []byte(`{"url":"https://example.com/mem"}`))
		if err != nil {
			t.Fatalf("first save: %v", err)
		}

		// Re-init with empty DataDir must not wipe in-memory idempotency receipts.
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatalf("init 2: %v", err)
		}
		second, err := a.doAction(t.Context(), "req-mem-1", "karakeep_save", []byte(`{"url":"https://example.com/mem"}`))
		if err != nil {
			t.Fatalf("replay after re-init: %v", err)
		}
		if second.Text != first.Text {
			t.Fatalf("replay text %q != first %q", second.Text, first.Text)
		}
		if posts.Load() != 1 {
			t.Fatalf("upstream POST count = %d, want 1 (replayed idempotently)", posts.Load())
		}
	})
}

func TestDetailViewShowsHighlightsWithEmptyBookmarkID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/bookmarks/bm-empty-hl":
			fmt.Fprint(w, `{"id":"bm-empty-hl","title":"Article","content":{"type":"link","url":"https://example.com/a","text":"Body"}}`)
		case "/bookmarks/bm-empty-hl/highlights":
			fmt.Fprint(w, `{"highlights":[{"id":"h1","text":"Nested highlight without bookmarkId","note":"Attached note"},{"id":"h-foreign","bookmarkId":"other-bm","text":"Foreign highlight"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testKey), receipts: newWriteStore("")}
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail", Values: map[string]string{"id": "bm-empty-hl"},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("detail action: (%+v, %v)", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("CheckView: %v", err)
	}
	raw, _ := json.Marshal(res.View)
	text := string(raw)
	if !strings.Contains(text, "Nested highlight without bookmarkId") {
		t.Fatalf("detailView dropped valid highlight with omitted bookmarkId: %s", text)
	}
	if strings.Contains(text, "Foreign highlight") {
		t.Fatalf("detailView rendered mismatched foreign highlight: %s", text)
	}
}

func TestRedactSecretsAmbientProxyAndQuotedHeaders(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://envproxyuser:p%20ss%40word@proxy.corp:8080")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")

	token := "kk_tok/with+special=chars"
	c := newClient("https://karakeep.example.com/api/v1", token)
	c.http = ext.NewSafeHTTPClient(5*time.Second, ext.WithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		msg := strings.Join([]string{
			"proxy auth failed for envproxyuser",
			"decoded=p ss@word",
			"query=" + url.QueryEscape("p ss@word"),
			"path=" + url.PathEscape("p ss@word"),
			`Proxy-Authorization: Basic "YWxpY2U6cEBz cw=="`,
			`Authorization: Bearer "quoted tok val"`,
			`X-API-Key: "header-secret-val"`,
			"tokpath=" + url.PathEscape(token),
		}, "; ")
		return nil, errors.New(msg)
	})))

	a := &app{client: c, receipts: newWriteStore("")}
	_, err := a.callTool(t.Context(), "karakeep_lists", nil)
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("want errUnavailable, got %v", err)
	}
	statusErr, _ := a.status()["error"].(string)
	for _, out := range []string{err.Error(), statusErr} {
		for _, leaked := range []string{
			"envproxyuser",
			"p ss@word",
			"p+ss%40word",
			"p%20ss%40word",
			"YWxpY2U6cEBz",
			"cw==",
			"quoted tok val",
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

func TestReinitWriteStoreRapidProperty(t *testing.T) {
	var (
		totalSaves        int
		totalReplays      int
		totalReinits      int
		totalEmptyIDHL    int
		totalForeignHL    int
		totalRedactions   int
	)

	rapid.Check(t, func(rt *rapid.T) {
		var (
			mu    sync.Mutex
			hits  = map[string]int{}
			seqID int
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				URL string `json:"url"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
			mu.Lock()
			seqID++
			id := fmt.Sprintf("bm-%d", seqID)
			hits[body.URL]++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%q,"title":"Saved","content":{"type":"link","url":%q}}`, id, body.URL)
		}))
		defer srv.Close()

		useDisk := rapid.Bool().Draw(rt, "useDisk")
		dir := ""
		if useDisk {
			dir = t.TempDir()
		}

		a := newApp()
		initApp := func(key string) {
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Config:    json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srv.URL)),
				Secrets:   map[string]string{"api_key": key},
				Extension: &wire.ExtensionInfo{DataDir: dir},
			}}
			if _, err := a.init(t.Context(), in, nil); err != nil {
				rt.Fatalf("init: %v", err)
			}
		}
		initApp(testKey)

		type committed struct {
			url  string
			text string
		}
		model := map[string]committed{}
		var reqIDs []string

		steps := rapid.IntRange(8, 20).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // fresh save
				reqID := fmt.Sprintf("req-%d", step)
				saveURL := fmt.Sprintf("https://example.com/item/%d", step)
				raw, _ := json.Marshal(saveArgs{URL: saveURL})
				res, err := a.doAction(t.Context(), reqID, "karakeep_save", raw)
				if err != nil {
					rt.Fatalf("save %s: %v", reqID, err)
				}
				model[reqID] = committed{url: saveURL, text: res.Text}
				reqIDs = append(reqIDs, reqID)
				totalSaves++

			case 1: // replay existing request_id
				if len(reqIDs) == 0 {
					continue
				}
				reqID := reqIDs[rapid.IntRange(0, len(reqIDs)-1).Draw(rt, "replayIdx")]
				want := model[reqID]
				raw, _ := json.Marshal(saveArgs{URL: want.url})
				res, err := a.doAction(t.Context(), reqID, "karakeep_save", raw)
				if err != nil {
					rt.Fatalf("replay %s: %v", reqID, err)
				}
				if res.Text != want.text {
					rt.Fatalf("replay %s text=%q want %q", reqID, res.Text, want.text)
				}
				totalReplays++

			case 2: // hot re-init with same DataDir
				initApp(testKey)
				totalReinits++

			case 3: // highlight filtering invariant in detailView
				emptyBM := rapid.Bool().Draw(rt, "emptyBookmarkID")
				hlBM := "bm-prop"
				if emptyBM {
					hlBM = ""
					totalEmptyIDHL++
				}
				totalForeignHL++
				v := detailView(
					&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
					pageState{Mode: "detail", BookmarkID: "bm-prop", DraftID: "d1"},
					bookmark{ID: "bm-prop", Title: "Prop", Content: bookmarkContent{Type: "text", Text: "Body"}},
					[]highlight{
						{ID: "h-own", BookmarkID: hlBM, Text: "OWN_HIGHLIGHT_TEXT"},
						{ID: "h-other", BookmarkID: "foreign-bm", Text: "FOREIGN_HIGHLIGHT_TEXT"},
					},
				)
				if err := wire.CheckView(v); err != nil {
					rt.Fatalf("detailView CheckView: %v", err)
				}
				raw, _ := json.Marshal(v)
				s := string(raw)
				if !strings.Contains(s, "OWN_HIGHLIGHT_TEXT") {
					rt.Fatalf("missing own highlight (emptyBM=%v)", emptyBM)
				}
				if strings.Contains(s, "FOREIGN_HIGHLIGHT_TEXT") {
					rt.Fatalf("leaked foreign highlight")
				}

			case 4: // redaction invariant on quoted headers & URLs
				secret := rapid.StringMatching(`[a-zA-Z0-9]{6,12}`).Draw(rt, "secret")
				sample := fmt.Sprintf(`Authorization: Basic "%s %s" X-API-Key: "%s"`, secret, secret, secret)
				redacted := redactSecrets(sample, "")
				if strings.Contains(redacted, secret) {
					rt.Fatalf("secret %q leaked in %q", secret, redacted)
				}
				totalRedactions++
			}
		}

		// Verify every saved URL hit upstream exactly once (at-most-once across re-inits).
		mu.Lock()
		for id, c := range model {
			if hits[c.url] != 1 {
				mu.Unlock()
				rt.Fatalf("request %s URL %s executed %d times, want 1", id, c.url, hits[c.url])
			}
		}
		mu.Unlock()

		// Verify disk store persisted every committed receipt.
		if useDisk && len(model) > 0 {
			diskStore, err := openWriteStore(dir)
			if err != nil {
				rt.Fatalf("openWriteStore: %v", err)
			}
			for id, c := range model {
				got, ok := diskStore.entries[id]
				if !ok || got.Status != "done" || got.Text != c.text {
					rt.Fatalf("disk receipt %s = (%+v, %v), want done %q", id, got, ok, c.text)
				}
			}
		}
	})

	if totalSaves == 0 || totalReplays == 0 || totalReinits == 0 || totalEmptyIDHL == 0 || totalForeignHL == 0 || totalRedactions == 0 {
		t.Fatalf("anti-vacuity failed: saves=%d replays=%d reinits=%d emptyHL=%d foreignHL=%d redactions=%d",
			totalSaves, totalReplays, totalReinits, totalEmptyIDHL, totalForeignHL, totalRedactions)
	}
}
