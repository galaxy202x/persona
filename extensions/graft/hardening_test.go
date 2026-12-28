package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestInstanceURLAndRepoValidationHardening(t *testing.T) {
	for _, bad := range []string{
		"http://graft.example.com",
		"https://user:pass@graft.example.com",
		"https://graft.example.com?x=1",
		"https://graft.example.com#frag",
		"ftp://graft.example.com",
		"",
	} {
		if _, err := instanceURL(bad); err == nil {
			t.Fatalf("instanceURL accepted unsafe URL %q", bad)
		}
	}
	for _, good := range []string{
		"https://graft.example.com/",
		"http://127.0.0.1:8420",
		"http://localhost:8420",
	} {
		if _, err := instanceURL(good); err != nil {
			t.Fatalf("instanceURL rejected valid URL %q: %v", good, err)
		}
	}
	for _, pair := range [][2]string{
		{"..", "repo"},
		{"owner", "."},
		{"own/er", "repo"},
		{"owner", "re?po"},
		{"owner", "re#po"},
		{" owner", "repo"},
		{"", "repo"},
	} {
		if err := validRepo(pair[0], pair[1]); err == nil {
			t.Fatalf("validRepo accepted unsafe pair %v", pair)
		}
	}
}

func TestRedirectsNotFollowedAndOversizedRejected(t *testing.T) {
	t.Run("redirects are refused", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
		}))
		t.Cleanup(srv.Close)
		c := newClient(srv.URL, testToken)
		if _, err := c.radar(t.Context(), "acme", "app"); err == nil {
			t.Fatal("redirect response must not succeed")
		}
	})

	t.Run("oversized response rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(strings.Repeat(" ", 4<<20+16)))
		}))
		t.Cleanup(srv.Close)
		c := newClient(srv.URL, testToken)
		if _, err := c.radar(t.Context(), "acme", "app"); err == nil || !strings.Contains(err.Error(), "oversized") {
			t.Fatalf("expected oversized error, got %v", err)
		}
	})
}

func TestCommentDraftPreservationAndBounds(t *testing.T) {
	f := newFakeGraft(t)
	a := f.app(t)

	// Exact 2000-rune UI draft survives review-comment -> Back -> comment byte-for-byte.
	exact2000 := strings.Repeat("c", wire.StringMost)
	review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-comment",
		State:  ext.EncodeState(pageState{Mode: "comment", Owner: "acme", Repo: "app", PRID: 28348, DraftID: "draft-1"}),
		Values: map[string]string{"body": exact2000},
	}})
	if err != nil || review.View == nil || wire.CheckView(review.View) != nil {
		t.Fatalf("review-comment (2000 runes) failed: %v", err)
	}
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "comment", State: review.View.State,
	}})
	if err != nil || back.View == nil || wire.CheckView(back.View) != nil {
		t.Fatalf("Back from review-comment failed: %v", err)
	}
	if got := back.View.Sections[0].Items[0].Value; got != exact2000 {
		t.Fatalf("Back from review-comment modified draft: got len=%d, want %d", len([]rune(got)), len([]rune(exact2000)))
	}

	// Over-limit UI draft (2500 runes) is rejected instead of silently clipped.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-comment",
		State:  ext.EncodeState(pageState{Mode: "comment", Owner: "acme", Repo: "app", PRID: 28348, DraftID: "draft-2"}),
		Values: map[string]string{"body": strings.Repeat("c", 2500)},
	}}); err == nil {
		t.Fatal("review-comment must reject drafts over wire.StringMost")
	}

	// Agent graft_comment tool accepts 2500 and 10000 runes, and rejects 10001 runes.
	for i, n := range []int{2500, maxCommentChars} {
		args, _ := json.Marshal(commentArgs{Owner: "acme", Repo: "app", Number: 28348, Body: strings.Repeat("a", n)})
		if _, err := a.doAction(t.Context(), fmt.Sprintf("tool-len-%d", i), "graft_comment", args); err != nil {
			t.Fatalf("graft_comment rejected valid %d-rune body: %v", n, err)
		}
	}
	tooLong, _ := json.Marshal(commentArgs{Owner: "acme", Repo: "app", Number: 28348, Body: strings.Repeat("a", maxCommentChars+1)})
	if _, err := a.doAction(t.Context(), "tool-len-over", "graft_comment", tooLong); err == nil {
		t.Fatal("graft_comment accepted 10001-rune body")
	}

	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "confirm-comment",
		State: ext.EncodeState(pageState{Mode: "review-comment", Owner: "acme", Repo: "app", PRID: 28348, Body: "no draft id"}),
	}}); err == nil {
		t.Fatal("confirm-comment accepted empty DraftID")
	}

	// DraftID length is bounded to 64 so "ui-comment:" + DraftID (<= 75 bytes) stays within store's 128-byte limit.
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{
		State: ext.EncodeState(pageState{Mode: "review-comment", Owner: "acme", Repo: "app", PRID: 28348, DraftID: strings.Repeat("d", 65), Body: "too long draft id"}),
	}}); err == nil {
		t.Fatal("readState accepted 65-char DraftID")
	}
	draft64 := strings.Repeat("d", 64)
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{
		State: ext.EncodeState(pageState{Mode: "review-comment", Owner: "acme", Repo: "app", PRID: 28348, DraftID: draft64, Body: "boundary draft id"}),
	}}); err != nil {
		t.Fatalf("readState rejected 64-char DraftID: %v", err)
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "confirm-comment",
		State: ext.EncodeState(pageState{Mode: "review-comment", Owner: "acme", Repo: "app", PRID: 28348, DraftID: draft64, Body: "boundary draft id"}),
	}}); err != nil {
		t.Fatalf("confirm-comment rejected 64-char DraftID: %v", err)
	}
	storeDir := strings.TrimSuffix(a.receipts.path, "/write-receipts.json")
	reloaded, err := openWriteStore(storeDir)
	if err != nil {
		t.Fatalf("openWriteStore failed after 64-char DraftID commit: %v", err)
	}
	if _, ok := reloaded.entries["ui-comment:"+draft64]; !ok {
		t.Fatalf("reloaded store missing ui-comment:<64-char> entry")
	}

	// writeStore.commit enforces the same 1..128 byte request_id bound as openWriteStore without writing.
	emptyStoreDir := t.TempDir()
	emptyStore, err := openWriteStore(emptyStoreDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, badID := range []string{"", strings.Repeat("r", 129)} {
		called := false
		if _, err := emptyStore.commit(badID, "k", func() (string, error) {
			called = true
			return "ok", nil
		}); err == nil || called {
			t.Fatalf("commit(%d) succeeded or invoked fn: err=%v called=%v", len(badID), err, called)
		}
		if _, err := os.Stat(emptyStore.path); !os.IsNotExist(err) {
			t.Fatalf("commit(%d) must not create receipt file, stat err=%v", len(badID), err)
		}
	}
}

func TestReceiptLedgerBoundedUnder256MaxLengthComments(t *testing.T) {
	f := newFakeGraft(t)
	a := f.app(t)
	dir := strings.TrimSuffix(a.receipts.path, "/write-receipts.json")

	for i := range 256 {
		body := fmt.Sprintf("%03d-", i) + strings.Repeat("x", maxCommentChars-4)
		args, _ := json.Marshal(commentArgs{Owner: "acme", Repo: "app", Number: 28348, Body: body})
		if _, err := a.doAction(t.Context(), fmt.Sprintf("max-rec-%03d", i), "graft_comment", args); err != nil {
			t.Fatalf("commit %d failed: %v", i, err)
		}
	}
	info, err := os.Stat(a.receipts.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("write-receipts.json mode=%o, want 0600", info.Mode().Perm())
	}
	if info.Size() >= 128<<10 || info.Size() >= 2<<20 {
		t.Fatalf("write-receipts.json size=%d bytes, expected < 128 KiB and < 2 MiB", info.Size())
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore failed to reload 256 receipts: %v", err)
	}
	if len(reloaded.entries) != 256 {
		t.Fatalf("reloaded %d entries, want 256", len(reloaded.entries))
	}
}

func TestDetailViewEmptyAndOversizedFieldsAndReceiptFileMode(t *testing.T) {
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	emptyPR := samplePR()
	emptyPR.Title = ""
	if err := wire.CheckView(detailView(r, pageState{Mode: "detail", Owner: "acme", Repo: "app", PRID: 28348, DraftID: "d1"}, emptyPR, nil)); err != nil {
		t.Fatalf("detailView empty title failed CheckView: %v", err)
	}
	longPR := samplePR()
	longPR.Title = strings.Repeat("T", 2100)
	if err := wire.CheckView(detailView(r, pageState{Mode: "detail", Owner: "acme", Repo: "app", PRID: 28348, DraftID: "d2"}, longPR, nil)); err != nil {
		t.Fatalf("detailView 2100-char title failed CheckView: %v", err)
	}

	f := newFakeGraft(t)
	a := f.app(t)
	if _, err := a.doAction(t.Context(), "perm-1", "graft_comment", json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"check perms"}`)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(a.receipts.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("write-receipts.json mode=%o, want 0600", info.Mode().Perm())
	}
}

type idleCloseTransport struct{ closed atomic.Int32 }

func (tr *idleCloseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return http.DefaultTransport.RoundTrip(req)
}

func (tr *idleCloseTransport) CloseIdleConnections() { tr.closed.Add(1) }

func graftInitParams(dir, baseURL, token string) *ext.Init {
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &wire.ExtensionInfo{ID: "graft", DataDir: dir},
		Config:    []byte(`{"instance_url":"` + baseURL + `"}`),
		Secrets:   map[string]string{"access_token": token},
	}}
}

func TestInitClearsCredentialsAndClosesIdleConnections(t *testing.T) {
	t.Run("empty init clears previous client, token, and status", func(t *testing.T) {
		f := newFakeGraft(t)
		a := newApp()
		dir := t.TempDir()
		if _, err := a.init(t.Context(), graftInitParams(dir, f.srv.URL, testToken), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := a.callTool(t.Context(), "graft_radar", json.RawMessage(`{"owner":"acme","repo":"app"}`)); err != nil {
			t.Fatal(err)
		}
		tr := &idleCloseTransport{}
		a.client.http.Transport = tr

		emptyIn := &ext.Init{InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: "graft", DataDir: dir},
		}}
		if _, err := a.init(t.Context(), emptyIn, nil); err != nil {
			t.Fatalf("empty init failed: %v", err)
		}
		if tr.closed.Load() != 1 {
			t.Fatalf("old client idle close count = %d, want 1", tr.closed.Load())
		}
		if a.client.token != "" || a.client.base != "" {
			t.Fatalf("stale credentials survived empty init: base=%q token=%q", a.client.base, a.client.token)
		}
		st := a.status()
		if st["state"] != "not_configured" {
			t.Fatalf("status state = %v, want not_configured", st["state"])
		}
		if _, hasSync := st["last_sync"]; hasSync {
			t.Fatalf("stale last_sync survived empty init: %v", st)
		}
		if _, err := a.callTool(t.Context(), "graft_radar", json.RawMessage(`{"owner":"acme","repo":"app"}`)); err == nil {
			t.Fatal("callTool succeeded after credentials were cleared")
		}
	})

	t.Run("failed re-init clears previous client and closes idle connections", func(t *testing.T) {
		a := newApp()
		a.client = newClient("https://old.example.com", testToken)
		tr := &idleCloseTransport{}
		a.client.http.Transport = tr

		blocked := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := a.init(t.Context(), graftInitParams(blocked, "https://graft.example.com", testToken), nil); err == nil {
			t.Fatal("expected init failure for non-directory DataDir")
		}
		if tr.closed.Load() != 1 {
			t.Fatalf("old client idle close count = %d, want 1", tr.closed.Load())
		}
		if a.client.token != "" || a.client.base != "" {
			t.Fatalf("stale credentials survived failed init: base=%q token=%q", a.client.base, a.client.token)
		}
		if got := a.status()["state"]; got != "not_configured" {
			t.Fatalf("status state = %v, want not_configured", got)
		}
	})

	t.Run("nil hub passed to init does not become typed-nil interface", func(t *testing.T) {
		f := newFakeGraft(t)
		a := newApp()
		if _, err := a.init(t.Context(), graftInitParams(t.TempDir(), f.srv.URL, testToken), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := a.doAction(t.Context(), "nil-hub-req-1", "graft_comment",
			json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"nil hub check"}`)); err != nil {
			t.Fatalf("doAction with nil hub failed: %v", err)
		}
	})
}

func TestConcurrentInitAndReadsAreRaceFree(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/persona/repos/acme/app/pulls":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": "28348", "title": "PR", "state": "open", "mergeable": "clean", "author": "alice", "head_ref": "a", "base_ref": "main"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/acme/app/radar":
			_ = json.NewEncoder(w).Encode(radarReport{Repo: "acme/app", BaseBranch: "main"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/persona/repos/acme/app/pulls/28348/comments":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(comment{ID: "cmt-1", ChangeNumber: 28348, Body: "ok"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	a := newApp()
	if _, err := a.init(t.Context(), graftInitParams(dir, srv.URL, testToken), nil); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	var wg sync.WaitGroup
	wg.Add(4)

	go func() {
		defer wg.Done()
		for i := range 25 {
			if i%2 == 0 {
				_, _ = a.init(ctx, graftInitParams(dir, srv.URL, testToken), nil)
			} else {
				_, _ = a.init(ctx, &ext.Init{InitializeParams: wire.InitializeParams{
					Extension: &wire.ExtensionInfo{ID: "graft", DataDir: dir},
				}}, nil)
			}
		}
	}()

	go func() {
		defer wg.Done()
		for range 30 {
			_, _ = a.callTool(ctx, "graft_radar", json.RawMessage(`{"owner":"acme","repo":"app"}`))
			_ = a.status()
		}
	}()

	go func() {
		defer wg.Done()
		req := &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "list", Owner: "acme", Repo: "app"}),
		}}
		for range 30 {
			_, _ = a.render(ctx, req)
		}
	}()

	go func() {
		defer wg.Done()
		for i := range 15 {
			_, _ = a.doAction(ctx, fmt.Sprintf("race-req-%d", i), "graft_comment",
				json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"concurrent check"}`))
		}
	}()

	wg.Wait()
}

type staticErrorTransport struct{ err error }

func (tr staticErrorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, tr.err
}

func TestTransportRedactionCancelStatusAndTokenValidation(t *testing.T) {
	t.Run("transport errors redact proxy credentials and bearer token", func(t *testing.T) {
		a := newApp()
		const secretTok = "graft_tok_super_secret_98765"
		const proxyPass = "proxy_secret_pw_12345"
		a.client = newClient("https://graft.example.com", secretTok)
		a.client.http.Transport = staticErrorTransport{
			err: fmt.Errorf(`proxyconnect tcp: dial tcp: proxy https://proxyuser:%s@proxy.example.com:8080 refused (Authorization: Bearer %s)`, proxyPass, secretTok),
		}

		_, err := a.callTool(t.Context(), "graft_radar", json.RawMessage(`{"owner":"acme","repo":"app"}`))
		if err == nil {
			t.Fatal("expected transport error")
		}
		statusErr, _ := a.status()["error"].(string)
		for _, text := range []string{err.Error(), statusErr} {
			for _, leaked := range []string{secretTok, proxyPass, "proxyuser:"} {
				if strings.Contains(text, leaked) {
					t.Fatalf("leaked credential %q in %q", leaked, text)
				}
			}
		}
	})

	t.Run("canceled read preserves context.Canceled and does not poison status", func(t *testing.T) {
		f := newFakeGraft(t)
		a := f.app(t)
		if _, err := a.callTool(t.Context(), "graft_radar", json.RawMessage(`{"owner":"acme","repo":"app"}`)); err != nil {
			t.Fatalf("initial read failed: %v", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("initial status = %v, want ok", st)
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := a.callTool(ctx, "graft_radar", json.RawMessage(`{"owner":"acme","repo":"app"}`))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled read err = %v, want errors.Is(context.Canceled)", err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("canceled read poisoned status: %v", st)
		}
	})

	t.Run("control characters in token are rejected without hitting network", func(t *testing.T) {
		hits := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		c := newClient(srv.URL, "bad\r\ntoken")
		_, err := c.radar(t.Context(), "acme", "app")
		if !errors.Is(err, errToken) {
			t.Fatalf("control-char token err = %v, want errToken", err)
		}
		if hits != 0 {
			t.Fatalf("expected 0 HTTP hits for malformed token, got %d", hits)
		}
	})
}
