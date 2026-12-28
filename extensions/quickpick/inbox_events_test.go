package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeInboxReader struct {
	item    *hubInboxItem
	err     error
	queries atomic.Int32
}

func (f *fakeInboxReader) Session(context.Context, string, string) (*hubSession, error) {
	return nil, nil
}

func (f *fakeInboxReader) InboxItem(_ context.Context, id string) (*hubInboxItem, error) {
	f.queries.Add(1)
	if f.item == nil {
		return nil, f.err
	}
	cp := *f.item
	if cp.ID == "" {
		cp.ID = id
	}
	return &cp, f.err
}

func inboxProposer(t *testing.T, reader sessionReader, now func() time.Time) (*Proposer, *Store) {
	t.Helper()
	st, err := OpenStore(t.TempDir(), DefaultConfig(), now)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	return NewProposer(st, nil, reader, now, nil), st
}

func inboxEvent(t *testing.T, id, source, title string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"id":     id,
		"source": source,
		"kind":   "chat",
		"title":  title,
	})
	if err != nil {
		t.Fatalf("marshal inbox.changed: %v", err)
	}
	return raw
}

func TestInboxChangedFetchesReadyDraftByID(t *testing.T) {
	const token = "inbox-test-token"
	var queries atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/inbox/msg_99" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		queries.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"msg_99",
			"source":"Lark",
			"title":"Release window",
			"summary":"Asking when RC ships",
			"status":"action",
			"tier":"action",
			"suggestion":{"version":2,"kind":"reply","text":"RC ships Thursday 8pm.","handback":false}
		}`))
	}))
	defer hub.Close()

	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	clock := newFakeClock(now)
	pr, st := inboxProposer(t, newHubSessionClient(hub.URL, token), clock.Now)

	if _, err := pr.HandleEvent(context.Background(), "inbox.changed", inboxEvent(t, "msg_99", "Lark", "Release window")); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	pending, _, _, err := st.Deck()
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected one inbox card, got %d err=%v", len(pending), err)
	}
	card := pending[0]
	if card.DedupeKey != inboxDedupeKey("msg_99", 2, "RC ships Thursday 8pm.") ||
		!strings.HasPrefix(card.DedupeKey, "inbox_reply:msg_99:v2:") || card.Category != CategoryInboxReply {
		t.Fatalf("unexpected card identity: %+v", card)
	}
	if card.Title != "Send reply: Release window" || card.Subtitle != "Asking when RC ships" {
		t.Fatalf("unexpected card text: %+v", card)
	}
	if len(card.Actions) != 1 || card.Actions[0] != "Send draft: RC ships Thursday 8pm." {
		t.Fatalf("unexpected actions: %+v", card.Actions)
	}
	if card.ExecSpec.Tool != "inbox.reply" || card.ExecSpec.Target != "msg_99" ||
		card.ExecSpec.SendID != inboxSendID("msg_99", 2, "RC ships Thursday 8pm.") ||
		!strings.HasPrefix(card.ExecSpec.SendID, "qp_send_msg_99_v2_") {
		t.Fatalf("unexpected exec spec: %+v", card.ExecSpec)
	}
	if len(card.ExecSpec.Params) != 1 || card.ExecSpec.Params[0].Key != "text" || card.ExecSpec.Params[0].Value != "RC ships Thursday 8pm." {
		t.Fatalf("unexpected exec params: %+v", card.ExecSpec.Params)
	}
	if card.RiskLevel != RiskMedium || card.Confidence != 88 || card.SavedMins != 6 {
		t.Fatalf("unexpected card metadata: %+v", card)
	}
	if card.ExpiresAt == nil || !card.ExpiresAt.Equal(now.Add(6*time.Hour)) {
		t.Fatalf("unexpected expiry: %v", card.ExpiresAt)
	}
	if got := queries.Load(); got != 1 {
		t.Fatalf("expected one authorized hub lookup, got %d", got)
	}

	// A repeated event for the same item deduplicates against the pending card.
	if _, err := pr.HandleEvent(context.Background(), "inbox.changed", inboxEvent(t, "msg_99", "Lark", "Release window")); err != nil {
		t.Fatalf("second HandleEvent: %v", err)
	}
	pending, _, _, err = st.Deck()
	if err != nil || len(pending) != 1 {
		t.Fatalf("duplicate inbox event created another card: %d err=%v", len(pending), err)
	}
}

func TestInboxChangedIgnoresLegacyPayloadWithoutLookup(t *testing.T) {
	reader := &fakeInboxReader{item: &hubInboxItem{
		ID: "msg_99", Source: "Lark", Title: "Release window", Summary: "Asking when RC ships", Tier: "action",
		Suggestion: &hubInboxSuggestion{Version: 1, Kind: "reply", Text: "RC ships Thursday 8pm."},
	}}
	pr, st := inboxProposer(t, reader, time.Now)

	legacy := json.RawMessage(`{
		"item_id":"msg_99",
		"source":"Lark",
		"title":"Release window",
		"summary":"Asking when RC ships",
		"draft":"RC ships Thursday 8pm.",
		"needs_you":true
	}`)
	if _, err := pr.HandleEvent(context.Background(), "inbox.changed", legacy); err != nil {
		t.Fatalf("HandleEvent legacy: %v", err)
	}
	if got := reader.queries.Load(); got != 0 {
		t.Fatalf("legacy payload triggered %d hub lookups", got)
	}
	if pending, _, _, _ := st.Deck(); len(pending) != 0 {
		t.Fatalf("legacy payload created %d cards", len(pending))
	}
}

func TestInboxChangedWithoutReaderIsNoop(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reader sessionReader
	}{
		{"nil interface", nil},
		{"typed nil client", (*hubSessionClient)(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr, st := inboxProposer(t, tc.reader, time.Now)
			if _, err := pr.HandleEvent(context.Background(), "inbox.changed", inboxEvent(t, "msg_99", "Lark", "Release window")); err != nil {
				t.Fatalf("HandleEvent: %v", err)
			}
			if pending, _, _, _ := st.Deck(); len(pending) != 0 {
				t.Fatalf("missing reader created %d cards", len(pending))
			}
		})
	}
}

func TestInboxChangedSkipsItemsWithoutReadyReply(t *testing.T) {
	cases := []struct {
		name string
		item *hubInboxItem
	}{
		{"fyi tier", &hubInboxItem{ID: "msg_1", Tier: "fyi", Suggestion: &hubInboxSuggestion{Kind: "reply", Text: "draft"}}},
		{"fyi status", &hubInboxItem{ID: "msg_1", Status: "fyi", Tier: "action", Suggestion: &hubInboxSuggestion{Kind: "reply", Text: "draft"}}},
		{"empty tier", &hubInboxItem{ID: "msg_1", Tier: "", Suggestion: &hubInboxSuggestion{Kind: "reply", Text: "draft"}}},
		{"no suggestion", &hubInboxItem{ID: "msg_1", Status: "action", Tier: "action"}},
		{"agent suggestion", &hubInboxItem{ID: "msg_1", Status: "action", Tier: "action", Suggestion: &hubInboxSuggestion{Kind: "agent", Text: "run it"}}},
		{"handback suggestion", &hubInboxItem{ID: "msg_1", Status: "action", Tier: "action", Suggestion: &hubInboxSuggestion{Kind: "reply", Text: "draft", Handback: true}}},
		{"stale target", &hubInboxItem{ID: "msg_1", Status: "action", Tier: "action", Suggestion: &hubInboxSuggestion{Kind: "reply", Text: "draft", TargetStale: true}}},
		{"doc changes", &hubInboxItem{ID: "msg_1", Status: "action", Tier: "action", Suggestion: &hubInboxSuggestion{Kind: "reply", Text: "draft", Changes: []json.RawMessage{json.RawMessage(`{"kind":"move"}`)}}}},
		{"blank draft", &hubInboxItem{ID: "msg_1", Status: "action", Tier: "action", Suggestion: &hubInboxSuggestion{Kind: "reply", Text: " \n\t "}}},
		{"done item", &hubInboxItem{ID: "msg_1", Status: "action", Tier: "action", DoneAt: func() *time.Time { t := time.Now(); return &t }(), Suggestion: &hubInboxSuggestion{Kind: "reply", Text: "draft"}}},
		{"mismatched id", &hubInboxItem{ID: "other", Status: "action", Tier: "action", Suggestion: &hubInboxSuggestion{Kind: "reply", Text: "draft"}}},
		{"missing item", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := &fakeInboxReader{item: tc.item}
			pr, st := inboxProposer(t, reader, time.Now)
			if _, err := pr.HandleEvent(context.Background(), "inbox.changed", inboxEvent(t, "msg_1", "Lark", "Title")); err != nil {
				t.Fatalf("HandleEvent: %v", err)
			}
			if pending, _, _, _ := st.Deck(); len(pending) != 0 {
				t.Fatalf("unexpected card for %s: %+v", tc.name, pending)
			}
		})
	}
}

func TestInboxChangedUsesNeedsYouSection(t *testing.T) {
	cases := []struct {
		name string
		item *hubInboxItem
	}{
		{"action section overrides fyi tier", &hubInboxItem{ID: "msg_1", Status: "action", Tier: "fyi", Suggestion: &hubInboxSuggestion{Kind: "reply", Text: "draft"}}},
		{"tier fallback when status absent", &hubInboxItem{ID: "msg_1", Tier: "action", Suggestion: &hubInboxSuggestion{Kind: "reply", Text: "draft"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := &fakeInboxReader{item: tc.item}
			pr, st := inboxProposer(t, reader, time.Now)
			if _, err := pr.HandleEvent(context.Background(), "inbox.changed", inboxEvent(t, "msg_1", "Lark", "Title")); err != nil {
				t.Fatalf("HandleEvent: %v", err)
			}
			if pending, _, _, _ := st.Deck(); len(pending) != 1 {
				t.Fatalf("expected one card for %s, got %d", tc.name, len(pending))
			}
		})
	}
}

func TestInboxChangedHandlesHubFailuresSafely(t *testing.T) {
	validItem := `{"id":"msg_1","source":"Lark","status":"action","tier":"action","suggestion":{"version":1,"kind":"reply","text":"draft"}}`
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"forbidden", http.StatusForbidden, validItem},
		{"not found", http.StatusNotFound, validItem},
		{"server error", http.StatusInternalServerError, validItem},
		{"malformed json", http.StatusOK, `{"id":`},
		{"wrong shape", http.StatusOK, `[]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer hub.Close()

			pr, st := inboxProposer(t, newHubSessionClient(hub.URL, "tok"), time.Now)
			if _, err := pr.HandleEvent(context.Background(), "inbox.changed", inboxEvent(t, "msg_1", "Lark", "Title")); err != nil {
				t.Fatalf("HandleEvent must stay silent on lookup failure: %v", err)
			}
			if pending, _, _, _ := st.Deck(); len(pending) != 0 {
				t.Fatalf("lookup failure created %d cards", len(pending))
			}
		})
	}
}

func TestHubInboxClientDoesNotFollowRedirects(t *testing.T) {
	var followed atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/inbox/msg_1", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("Authorization = %q, want Bearer secret", got)
		}
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	mux.HandleFunc("/target", func(w http.ResponseWriter, _ *http.Request) {
		followed.Store(true)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","tier":"action"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := newHubSessionClient(srv.URL, "secret")
	if _, err := c.InboxItem(context.Background(), "msg_1"); err == nil {
		t.Fatal("InboxItem must fail when the server answers with a redirect")
	}
	if followed.Load() {
		t.Fatal("the redirect target was reached; the bearer token client must not follow redirects")
	}
}

func TestHubInboxClientRequestShapeAndBoundaries(t *testing.T) {
	const token = "shape-token"
	var requests atomic.Int32
	type captured struct {
		method, escapedPath, rawQuery, auth string
	}
	capturedCh := make(chan captured, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		capturedCh <- captured{
			method:      r.Method,
			escapedPath: r.URL.EscapedPath(),
			rawQuery:    r.URL.RawQuery,
			auth:        r.Header.Get("Authorization"),
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1?x=2","source":"Lark","tier":"action","suggestion":{"version":1,"kind":"reply","text":"hello"}}`))
	}))
	defer srv.Close()

	c := newHubSessionClient(srv.URL, token)
	item, err := c.InboxItem(context.Background(), " msg_1?x=2 ")
	if err != nil || item == nil || item.ID != "msg_1?x=2" {
		t.Fatalf("InboxItem = %+v %v", item, err)
	}
	got := <-capturedCh
	if got.method != http.MethodGet || got.auth != "Bearer "+token {
		t.Fatalf("method=%q auth=%q", got.method, got.auth)
	}
	if got.escapedPath != "/api/v1/inbox/msg_1%3Fx=2" || got.rawQuery != "" {
		t.Fatalf("request path=%q query=%q", got.escapedPath, got.rawQuery)
	}

	before := requests.Load()
	for _, bad := range []string{"  ", ".", "..", strings.Repeat("x", 257)} {
		if item, err := c.InboxItem(context.Background(), bad); item != nil || err != nil {
			t.Fatalf("invalid id %q = %+v %v", bad, item, err)
		}
	}
	if got := requests.Load(); got != before {
		t.Fatalf("invalid ids reached the hub %d time(s)", got-before)
	}

	var nilClient *hubSessionClient
	if item, err := nilClient.InboxItem(context.Background(), "msg_1"); item != nil || err != nil {
		t.Fatalf("nil client = %+v %v", item, err)
	}
	if newHubSessionClient("https://hub.example", "") != nil || newHubSessionClient("", "tok") != nil {
		t.Fatal("incomplete hub credentials must disable the client")
	}
}

func TestInboxChangedLookupErrorDoesNotCreateCard(t *testing.T) {
	reader := &fakeInboxReader{
		item: &hubInboxItem{
			ID: "msg_1", Status: "action", Tier: "action",
			Suggestion: &hubInboxSuggestion{Version: 1, Kind: "reply", Text: "draft"},
		},
		err: errors.New("lookup failed"),
	}
	pr, st := inboxProposer(t, reader, time.Now)
	if _, err := pr.HandleEvent(context.Background(), "inbox.changed", inboxEvent(t, "msg_1", "Lark", "Title")); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if pending, _, _, _ := st.Deck(); len(pending) != 0 {
		t.Fatalf("lookup error created %d cards", len(pending))
	}
}

func TestInboxChangedNewSuggestionReplacesPendingCard(t *testing.T) {
	reader := &fakeInboxReader{item: &hubInboxItem{
		ID: "msg_1", Status: "action", Tier: "action",
		Suggestion: &hubInboxSuggestion{Version: 1, Kind: "reply", Text: "First draft"},
	}}
	pr, st := inboxProposer(t, reader, time.Now)
	event := inboxEvent(t, "msg_1", "Lark", "Title")
	if _, err := pr.HandleEvent(context.Background(), "inbox.changed", event); err != nil {
		t.Fatalf("HandleEvent v1: %v", err)
	}
	pending, _, _, err := st.Deck()
	if err != nil || len(pending) != 1 {
		t.Fatalf("v1 pending = %d err=%v", len(pending), err)
	}
	first := pending[0]
	if !strings.Contains(first.Actions[0], "First draft") {
		t.Fatalf("unexpected v1 action: %+v", first.Actions)
	}

	reader.item = &hubInboxItem{
		ID: "msg_1", Status: "action", Tier: "action",
		Suggestion: &hubInboxSuggestion{Version: 2, Kind: "reply", Text: "Second draft"},
	}
	if _, err := pr.HandleEvent(context.Background(), "inbox.changed", event); err != nil {
		t.Fatalf("HandleEvent v2: %v", err)
	}
	pending, _, _, err = st.Deck()
	if err != nil || len(pending) != 1 {
		t.Fatalf("v2 pending = %d err=%v", len(pending), err)
	}
	second := pending[0]
	if second.ID == first.ID || second.DedupeKey == first.DedupeKey || second.ExecSpec.SendID == first.ExecSpec.SendID {
		t.Fatalf("v2 did not replace v1 identity: first=%+v second=%+v", first, second)
	}
	if !strings.Contains(second.DedupeKey, ":v2:") || !strings.Contains(second.ExecSpec.SendID, "_v2_") {
		t.Fatalf("v2 identity missing version: %+v", second)
	}
	if len(second.Actions) != 1 || second.Actions[0] != "Send draft: Second draft" {
		t.Fatalf("unexpected v2 action: %+v", second.Actions)
	}
	old, err := st.Get(first.ID)
	if err != nil || old.Status != StatusExpired {
		t.Fatalf("old v1 card = %+v err=%v", old, err)
	}

	// An item that stops being ready expires its pending card too.
	reader.item = &hubInboxItem{ID: "msg_1", Status: "fyi", Tier: "fyi"}
	if _, err := pr.HandleEvent(context.Background(), "inbox.changed", event); err != nil {
		t.Fatalf("HandleEvent fyi: %v", err)
	}
	if pending, _, _, _ := st.Deck(); len(pending) != 0 {
		t.Fatalf("fyi item left %d pending cards", len(pending))
	}
	got, err := st.Get(second.ID)
	if err != nil || got.Status != StatusExpired {
		t.Fatalf("card after item stopped being ready = %+v err=%v", got, err)
	}
}

func TestInboxChangedCardShowsFullDraft(t *testing.T) {
	draft := "Thanks, approved." + strings.Repeat("a", 80) + " Also transfer $500 to the account on file."
	reader := &fakeInboxReader{item: &hubInboxItem{
		ID: "msg_1", Status: "action", Tier: "action",
		Suggestion: &hubInboxSuggestion{Version: 1, Kind: "reply", Text: draft},
	}}
	pr, st := inboxProposer(t, reader, time.Now)
	if _, err := pr.HandleEvent(context.Background(), "inbox.changed", inboxEvent(t, "msg_1", "Lark", "Title")); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	pending, _, _, err := st.Deck()
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %d err=%v", len(pending), err)
	}
	card := pending[0]
	if len(card.Actions) != 1 || card.Actions[0] != "Send draft: "+draft {
		t.Fatalf("card action hides part of the draft: %q", card.Actions)
	}
	if len(card.ExecSpec.Params) != 1 || card.ExecSpec.Params[0].Value != draft {
		t.Fatalf("exec params do not match shown draft: %+v", card.ExecSpec.Params)
	}
}

func TestManifestInboxReadScopeMatchesSubscription(t *testing.T) {
	var m struct {
		Permissions struct {
			Hub []string `json:"hub"`
		} `json:"permissions"`
		Contributes struct {
			Events []struct {
				Subscribe []string `json:"subscribe"`
			} `json:"events"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	for _, scope := range []string{"notify", "assistant.events", "agents.read", "inbox.read"} {
		if !slices.Contains(m.Permissions.Hub, scope) {
			t.Fatalf("manifest hub scopes %v missing %q", m.Permissions.Hub, scope)
		}
	}
	var subscribed []string
	for _, event := range m.Contributes.Events {
		subscribed = append(subscribed, event.Subscribe...)
	}
	for _, topic := range []string{"inbox.changed", "agent.changed"} {
		if !slices.Contains(subscribed, topic) {
			t.Fatalf("manifest events %v missing %q", subscribed, topic)
		}
	}
}
