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
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestUIDraftIDPrefixCannotBrickReceiptStoreReload(t *testing.T) {
	f := newFakeShortcut(t)
	a := f.app()
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = store

	// 125-byte DraftID previously passed readState (<=128) and wrote a 135-byte
	// "ui-create:..." key that openWriteStore rejected on restart.
	longDraftID := strings.Repeat("d", 125)
	for _, tc := range []struct {
		action string
		state  pageState
	}{
		{"confirm-create", pageState{Mode: "review-create", DraftID: longDraftID, Name: "Valid story", WorkflowStateID: 10}},
		{"confirm-edit", pageState{Mode: "review-edit", DraftID: longDraftID, StoryID: 42, WorkflowStateID: 11}},
	} {
		_, err = a.action(t.Context(), withAction(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, tc.action, tc.state))
		if err == nil {
			if _, reloadErr := openWriteStore(dir); reloadErr != nil {
				t.Fatalf("%s wrote an unreloadable receipt store: %v", tc.action, reloadErr)
			}
			t.Fatalf("%s accepted DraftID whose prefixed request_id exceeds 128 bytes", tc.action)
		}
	}
	if _, reloadErr := openWriteStore(dir); reloadErr != nil {
		t.Fatalf("receipt store broken after rejected confirm actions: %v", reloadErr)
	}
}

func TestReceiptStoreStaysReloadableWithMaxDescriptionsAndOversizedAPIResponse(t *testing.T) {
	t.Run("many max-length Han descriptions stay within 2 MiB and reload", func(t *testing.T) {
		f := newFakeShortcut(t)
		a := f.app()
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a.receipts = store

		desc := strings.Repeat("故", maxDescriptionChars)
		raw, err := json.Marshal(createArgs{
			Name:            "Large description story",
			Description:     desc,
			WorkflowStateID: 10,
			StoryType:       "feature",
		})
		if err != nil {
			t.Fatal(err)
		}
		// 75 creates (< 256 receipt limit) each with a 10,000-Han-char description
		// previously produced >2.2 MiB write-receipts.json and bricked openWriteStore.
		for i := range 75 {
			id := fmt.Sprintf("large-create-%03d", i)
			if _, err := a.doAction(t.Context(), id, "shortcut_create_story", raw); err != nil {
				t.Fatalf("create %d failed: %v", i, err)
			}
		}
		info, err := os.Stat(store.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > 2<<20 {
			t.Fatalf("write-receipts.json size = %d exceeds 2 MiB", info.Size())
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("openWriteStore failed after 75 max-description creates: %v", err)
		}
		a.receipts = reloaded
		before := len(f.creates)
		if _, err := a.doAction(t.Context(), "large-create-000", "shortcut_create_story", raw); err != nil {
			t.Fatalf("replay after reload failed: %v", err)
		}
		if len(f.creates) != before {
			t.Fatalf("replay after reload sent a duplicate create (%d -> %d)", before, len(f.creates))
		}
	})

	t.Run("oversized remote story name in create response is bounded in receipt", func(t *testing.T) {
		hugeName := strings.Repeat("X", 2500000)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/member":
				_ = json.NewEncoder(w).Encode(member{ID: "member-1", MentionName: "reader", Name: "User"})
			case "/workflows":
				_ = json.NewEncoder(w).Encode(sampleWorkflows())
			case "/stories":
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(story{ID: 99, Name: hugeName, WorkflowID: 1, WorkflowStateID: 10})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(srv.URL, testToken), receipts: store}
		raw := []byte(`{"name":"Normal title","workflow_state_id":10}`)
		if _, err := a.doAction(t.Context(), "huge-resp-1", "shortcut_create_story", raw); err != nil {
			t.Fatalf("doAction failed: %v", err)
		}
		if _, err := openWriteStore(dir); err != nil {
			t.Fatalf("openWriteStore failed after oversized remote story name: %v", err)
		}
	})
}

func TestOpenWriteStoreRejectsSymlinkAndInvalidEntries(t *testing.T) {
	t.Run("rejects symlinked write-receipts.json", func(t *testing.T) {
		outside := t.TempDir()
		target := filepath.Join(outside, "target.json")
		if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := os.Symlink(target, filepath.Join(dir, "write-receipts.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore followed symlinked write-receipts.json")
		}
	})

	t.Run("rejects writing over a symlinked write-receipts.json", func(t *testing.T) {
		outside := t.TempDir()
		target := filepath.Join(outside, "target.json")
		if err := os.WriteFile(target, []byte(`keep`), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, store.path); err != nil {
			t.Fatal(err)
		}
		if _, err := store.commit("req-symlink", "k1", func() (string, error) {
			t.Fatal("fn should not run when write-receipts.json is a symlink")
			return "", nil
		}); err == nil {
			t.Fatal("commit succeeded when write-receipts.json was replaced by a symlink")
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "keep" {
			t.Fatalf("symlink target was modified: %q %v", got, err)
		}
	})

	t.Run("rejects receipt with empty key or blank id", func(t *testing.T) {
		for name, payload := range map[string]string{
			"empty key": `{"req-1":{"key":"","status":"done"}}`,
			"blank id":  `{"   ":{"key":"shortcut_update_story_state:{}","status":"done"}}`,
		} {
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(payload), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := openWriteStore(dir); err == nil {
					t.Fatalf("openWriteStore accepted %s", name)
				}
			})
		}
	})
}

func TestWriteStorePostWriteFailureKeepsMemoryConsistentWithDisk(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission bits")
	}
	dir := filepath.Join(t.TempDir(), "data")
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	// First persist ("pending") succeeds; during fn(), the directory becomes
	// read-only so the second persist ("done") fails.
	_, err = store.commit("req-fail-done", "k1", func() (string, error) {
		if chErr := os.Chmod(dir, 0o555); chErr != nil {
			return "", chErr
		}
		return "done-text", nil
	})
	if err == nil {
		t.Fatal("expected commit to fail when persisting done receipt failed")
	}

	// In-memory state must remain "pending" matching disk, not falsely report "done".
	var calls int
	if _, retryErr := store.commit("req-fail-done", "k1", func() (string, error) {
		calls++
		return "should-not-run", nil
	}); retryErr == nil {
		t.Fatal("in-memory retry succeeded as done even though disk only persisted pending")
	}
	if calls != 0 {
		t.Fatalf("retry executed fn %d times, want 0", calls)
	}
}

func TestDoActionChecksReceiptBeforeNetworkAndDoesNotBlockDistinctWrites(t *testing.T) {
	t.Run("done and pending receipts resolve offline without network calls", func(t *testing.T) {
		var calls atomic.Int32
		var failAll atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if failAll.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/stories/42":
				if r.Method == http.MethodPut {
					_ = json.NewEncoder(w).Encode(sampleStory())
					return
				}
				_ = json.NewEncoder(w).Encode(sampleStory())
			case "/workflows":
				_ = json.NewEncoder(w).Encode(sampleWorkflows())
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(srv.URL, testToken), receipts: store}
		raw := []byte(`{"story_id":42,"workflow_state_id":11}`)

		out, err := a.doAction(t.Context(), "offline-done", "shortcut_update_story_state", raw)
		if err != nil {
			t.Fatal(err)
		}

		// Simulate complete API outage: replay of a completed receipt must still return
		// the saved result with zero remote requests.
		failAll.Store(true)
		before := calls.Load()
		replayed, err := a.doAction(t.Context(), "offline-done", "shortcut_update_story_state", raw)
		if err != nil {
			t.Fatalf("offline replay of done receipt failed: %v", err)
		}
		if replayed["text"] != out["text"] {
			t.Fatalf("replayed text = %v, want %v", replayed["text"], out["text"])
		}
		if got := calls.Load() - before; got != 0 {
			t.Fatalf("done receipt replay made %d remote API calls, want 0", got)
		}

		// Offline replay of a pending receipt must surface unknown-outcome warning
		// with zero remote calls rather than masking it as HTTP 503.
		key, _, err := receiptKeys("shortcut_update_story_state", updateArgs{StoryID: 42, WorkflowStateID: 11})
		if err != nil {
			t.Fatal(err)
		}
		store.mu.Lock()
		store.entries["offline-pending"] = writeReceipt{Key: key, Status: "pending"}
		store.mu.Unlock()
		beforePending := calls.Load()
		_, err = a.doAction(t.Context(), "offline-pending", "shortcut_update_story_state", raw)
		if err == nil || !strings.Contains(err.Error(), "unknown outcome") {
			t.Fatalf("offline pending replay error = %v, want unknown outcome", err)
		}
		if got := calls.Load() - beforePending; got != 0 {
			t.Fatalf("pending receipt replay made %d remote API calls, want 0", got)
		}
	})

	t.Run("distinct write is not head-of-line blocked by in-flight write", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		t.Cleanup(func() {
			select {
			case <-release:
			default:
				close(release)
			}
		})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/stories/42":
				if r.Method == http.MethodPut {
					var in struct {
						WorkflowStateID int64 `json:"workflow_state_id"`
					}
					_ = json.NewDecoder(r.Body).Decode(&in)
					if in.WorkflowStateID == 11 {
						close(started)
						<-release
					}
					_ = json.NewEncoder(w).Encode(sampleStory())
					return
				}
				_ = json.NewEncoder(w).Encode(sampleStory())
			case "/workflows":
				_ = json.NewEncoder(w).Encode(sampleWorkflows())
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		firstDone := make(chan error, 1)
		go func() {
			_, err := a.doAction(t.Context(), "slow-1", "shortcut_update_story_state", []byte(`{"story_id":42,"workflow_state_id":11}`))
			firstDone <- err
		}()
		<-started

		// Second distinct write must complete while the first PUT is still blocked.
		secondDone := make(chan error, 1)
		go func() {
			_, err := a.doAction(t.Context(), "fast-2", "shortcut_update_story_state", []byte(`{"story_id":42,"workflow_state_id":12}`))
			secondDone <- err
		}()
		if err := <-secondDone; err != nil {
			t.Fatalf("second concurrent write failed: %v", err)
		}
		close(release)
		if err := <-firstDone; err != nil {
			t.Fatalf("first write failed: %v", err)
		}
	})
}

func TestZeroWorkflowIDStoryFailsClosedOnUpdateAndEditView(t *testing.T) {
	var puts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/stories/42":
			if r.Method == http.MethodPut {
				puts.Add(1)
			}
			s := sampleStory()
			s.WorkflowID = 0
			_ = json.NewEncoder(w).Encode(s)
		case "/workflows":
			_ = json.NewEncoder(w).Encode(sampleWorkflows())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	if _, err := a.doAction(t.Context(), "zero-wf-1", "shortcut_update_story_state", []byte(`{"story_id":42,"workflow_state_id":20}`)); err == nil {
		t.Fatal("update succeeded when story had WorkflowID == 0")
	}
	if puts.Load() != 0 {
		t.Fatalf("PUT sent %d times for zero-workflow story, want 0", puts.Load())
	}

	s := sampleStory()
	s.WorkflowID = 0
	v := editView(enUIRequest(), pageState{Mode: "edit", StoryID: 42, DraftID: "d1"}, s, sampleWorkflows())
	if len(v.Sections) != 1 || len(v.Sections[0].Items) != 1 || v.Sections[0].Items[0].Type != wire.ComponentEmpty {
		t.Fatalf("editView exposed workflow choices for WorkflowID==0: %+v", v)
	}
}

func TestSearchMentionInjectionAndTokenHeaderControlChars(t *testing.T) {
	for _, bad := range []string{
		"reader OR owner:other",
		"reader\tis:done",
		"reader:evil",
		"reader(1)",
		"reader\u202e",
		"reader\x07",
	} {
		if err := validMention(bad); err == nil {
			t.Fatalf("validMention accepted unsafe mention %q", bad)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("request should not reach network with control chars in token")
	}))
	t.Cleanup(srv.Close)

	c := newClient(srv.URL, "token-line1\r\nX-Injected: yes")
	_, err := c.member(t.Context())
	if !errors.Is(err, errToken) {
		t.Fatalf("control-char token error = %v, want errors.Is(err, errToken)", err)
	}
}

func TestContextCancellationPreservedAndDoesNotPoisonStatus(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := a.callTool(ctx, "shortcut_workflows", json.RawMessage(`{}`))
		done <- err
	}()
	<-started
	cancel()
	err := <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled callTool error = %v, want errors.Is(err, context.Canceled)", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("caller cancellation poisoned connector status: %+v", st)
	}
}

func TestDoActionRecordsAuthErrorInConnectorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	_, err := a.doAction(t.Context(), "auth-err-1", "shortcut_update_story_state", []byte(`{"story_id":42,"workflow_state_id":11}`))
	if !errors.Is(err, errToken) {
		t.Fatalf("err = %v, want errToken", err)
	}
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("status after doAction 401 = %+v, want state=not_signed_in", st)
	}
}

func TestStrictJSONDecodeAndPerToolArguments(t *testing.T) {
	var out struct {
		StoryID int64 `json:"story_id"`
	}
	for _, bad := range []string{`{} }`, `{} ]`, `{"story_id":1} {}`, `{"story_id":1} null`} {
		if err := decode(json.RawMessage(bad), &out); err == nil {
			t.Fatalf("decode accepted malformed trailing JSON %q", bad)
		}
	}
	oversized := json.RawMessage(`{"story_id":1,"pad":"` + strings.Repeat("a", maxArgsBytes+1) + `"}`)
	if err := decode(oversized, &out); err == nil {
		t.Fatal("decode accepted oversized payload exceeding maxArgsBytes")
	}

	a := newFakeShortcut(t).app()
	if _, err := a.callTool(t.Context(), "shortcut_workflows", json.RawMessage(`{"story_id":42}`)); err == nil {
		t.Fatal("shortcut_workflows accepted unknown field story_id")
	}
	if _, err := a.callTool(t.Context(), "shortcut_story", json.RawMessage(`{"story_id":42,"next":"/api/v3/search/stories?next=tok"}`)); err == nil {
		t.Fatal("shortcut_story accepted unknown field next")
	}
	if _, err := a.callTool(t.Context(), "shortcut_stories", json.RawMessage(`{"story_id":42}`)); err == nil {
		t.Fatal("shortcut_stories accepted unknown field story_id")
	}
}

func TestBiDiLineSeparatorRejectionAndApprovalSummaryFields(t *testing.T) {
	for name, args := range map[string]createArgs{
		"BiDi RLO in title":       {Name: "Safe \u202e evil", WorkflowStateID: 10},
		"BiDi isolate in title":   {Name: "Safe \u2066evil\u2069", WorkflowStateID: 10},
		"line separator in title": {Name: "Line 1\u2028Fake line", WorkflowStateID: 10},
		"para separator in title": {Name: "Line 1\u2029Fake para", WorkflowStateID: 10},
		"BiDi RLO in description": {Name: "Title", Description: "Body \u202e spoof", WorkflowStateID: 10},
	} {
		t.Run(name, func(t *testing.T) {
			if err := args.validate(); err == nil {
				t.Fatalf("validate accepted %s", name)
			}
		})
	}

	res, err := describeAction("shortcut_create_story", json.RawMessage(`{"name":"Ship fix","workflow_state_id":10,"story_type":"bug","deadline":"2026-12-31"}`))
	if err != nil {
		t.Fatal(err)
	}
	summary, _ := res["summary"].(string)
	if !strings.Contains(summary, "bug") || !strings.Contains(summary, "2026-12-31") {
		t.Fatalf("describeAction omitted story_type or deadline from summary: %q", summary)
	}
}

func TestSafeStoryLinkCanonicalHTTPSAndDetailViewCheck(t *testing.T) {
	item := sampleStory()
	item.AppURL = "HTTPS://app.shortcut.com/example/story/42"
	v := detailView(enUIRequest(), pageState{Mode: "detail", StoryID: 42}, item, sampleWorkflows())
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("detailView with uppercase HTTPS scheme failed CheckView: %v", err)
	}

	for _, bad := range []string{
		"https://app.shortcut.com:8443/example/story/42",
		"https://app.shortcut.com/example/story/42 ",
		"https://app.shortcut.com/example/story/42\u202e",
		"https://app.shortcut.com/" + strings.Repeat("a", wire.StringMost+10),
	} {
		if got := safeStoryLink(bad); got != "" {
			t.Fatalf("safeStoryLink(%q) = %q, want empty", bad, got)
		}
	}
}

func TestPageViewStateBoundsNextTokenValidationAndReviewEditWorkflowCheck(t *testing.T) {
	a := newFakeShortcut(t).app()

	t.Run("oversized incoming page state fails readState instead of emitting invalid View", func(t *testing.T) {
		oversized := ext.EncodeState(pageState{
			Mode:        "create",
			DraftID:     "d1",
			Description: strings.Repeat("故", 6000),
		})
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, State: oversized,
		}})
		if err == nil {
			if checkErr := wire.CheckView(v); checkErr != nil {
				t.Fatalf("render emitted CheckView-failing oversized state: %v", checkErr)
			}
			t.Fatal("render accepted >16KB page state")
		}
	})

	t.Run("detail render with near-StateMost state does not overflow after DraftID", func(t *testing.T) {
		// Construct a valid <=16KB state carrying stale Han description fields
		// (5440 runes <= 10000, ~16350 bytes <= 16384); detail render must stay
		// within wire.StateMost even after setting DraftID.
		pad := strings.Repeat("故", 5440)
		st := ext.EncodeState(pageState{Mode: "detail", StoryID: 42, Description: pad})
		if len(st) > wire.StateMost || len(st) < wire.StateMost-64 {
			t.Fatalf("setup state size = %d, want close to %d", len(st), wire.StateMost)
		}
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, State: st,
		}})
		if err != nil {
			t.Fatalf("detail render failed: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detail render overflowed CheckView: %v", err)
		}
	})

	t.Run("list omits invalid next link and prevents reordered-query same-token loop", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/member":
				_ = json.NewEncoder(w).Encode(member{ID: "member-1", MentionName: "reader"})
			case "/search/stories":
				next := "https://evil.example/api/v3/search/stories?next=tok"
				if r.URL.Query().Get("next") == "same" {
					next = "/api/v3/search/stories?page_size=50&next=same"
				}
				_ = json.NewEncoder(w).Encode(storyPage{Data: []story{sampleStory()}, Next: next})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		listApp := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		v, err := listApp.page(t.Context(), enUIRequest(), pageState{})
		if err != nil {
			t.Fatal(err)
		}
		if v.Sections[0].More != nil {
			t.Fatalf("list rendered Load more for hostile next link: %+v", v.Sections[0].More)
		}

		// Reordered query params with identical next token must not loop.
		v2, err := listApp.page(t.Context(), enUIRequest(), pageState{Next: "/api/v3/search/stories?next=same&page_size=50"})
		if err != nil {
			t.Fatal(err)
		}
		if v2.Sections[0].More != nil {
			t.Fatalf("list rendered Load more for same next token with reordered query: %+v", v2.Sections[0].More)
		}
		if _, err := listApp.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "more",
			State:  ext.EncodeState(pageState{Next: "/api/v3/search/stories?next=same&page_size=50"}),
			Values: map[string]string{"next": "/api/v3/search/stories?page_size=50&next=same"},
		}}); err == nil {
			t.Fatal("more action accepted identical next token with reordered query")
		}
	})

	t.Run("review-edit rejects state outside story workflow", func(t *testing.T) {
		_, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "review-edit",
			State:  ext.EncodeState(pageState{Mode: "edit", StoryID: 42, DraftID: "draft-1"}),
			Values: map[string]string{"state_id": "20"},
		}})
		if err == nil {
			t.Fatal("review-edit accepted cross-workflow state_id 20 for workflow 1 story")
		}
	})

	t.Run("stateChoices ignores whitespace-only state names", func(t *testing.T) {
		choices := stateChoices([]workflow{{ID: 1, Name: "", States: []state{{ID: 10, Name: "   "}}}}, 1)
		if len(choices) != 0 {
			t.Fatalf("stateChoices emitted blank choice: %+v", choices)
		}
	})
}
