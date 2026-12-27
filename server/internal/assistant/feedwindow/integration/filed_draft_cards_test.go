package integration_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"pgregory.net/rapid"
)

type draftFeedHub struct {
	assistant.Hub
	mu          sync.Mutex
	feedEvents  []assistantwire.FeedEvent
	mailReplies []map[string]any
	onBroadcast func(assistantwire.FeedEvent)
}

func (*draftFeedHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Assistant: assistant.Placement{MachineID: machine, Machines: []string{machine}}}, nil
}

func (*draftFeedHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (h *draftFeedHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.AppID == assistant.AppInbox && call.Method == "inbox.reply_mail" {
		var body map[string]any
		_ = json.Unmarshal(call.Params, &body)
		h.mu.Lock()
		h.mailReplies = append(h.mailReplies, body)
		h.mu.Unlock()
		return json.RawMessage(`{"sent":true}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (h *draftFeedHub) Broadcast(_ context.Context, b assistant.Broadcast) {
	var ev assistantwire.FeedEvent
	if json.Unmarshal(b.Message, &ev) == nil && ev.Type == assistantwire.FeedItemChanged && ev.Item.ID != "" {
		h.mu.Lock()
		hook := h.onBroadcast
		h.mu.Unlock()
		if hook != nil {
			hook(ev)
		}
		h.mu.Lock()
		h.feedEvents = append(h.feedEvents, ev)
		h.mu.Unlock()
	}
}

func (*draftFeedHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*draftFeedHub) NotifyRequest(context.Context, assistantwire.NotifyRequest) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{}, nil
}
func (*draftFeedHub) Snapshot(context.Context, assistantwire.Snapshot) (assistantwire.SnapshotResult, error) {
	return assistantwire.SnapshotResult{}, nil
}
func (*draftFeedHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*draftFeedHub) Tell(string, any) error                                   { return nil }

func (h *draftFeedHub) takeFeedEvents() []assistantwire.FeedEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := slices.Clone(h.feedEvents)
	h.feedEvents = nil
	return out
}

type draftFeedMemStore struct {
	*platformtest.MemStore
	mu           sync.Mutex
	feed         []db.FeedRow
	inbox        map[string]db.InboxRow
	failNextPut  map[string]error
	onUnsentFeed func([]string)
}

func newDraftFeedMemStore() *draftFeedMemStore {
	return &draftFeedMemStore{
		MemStore: &platformtest.MemStore{},
		inbox:    map[string]db.InboxRow{},
	}
}

func (s *draftFeedMemStore) OpenTaskPlans(context.Context) ([]db.TaskPlanRow, error) {
	return nil, nil
}

func (s *draftFeedMemStore) TaskPlans(context.Context, string) ([]db.TaskPlanRow, error) {
	return nil, nil
}

func (s *draftFeedMemStore) TaskPlansByID(context.Context, []string) ([]db.TaskPlanRow, error) {
	return nil, nil
}

func (s *draftFeedMemStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row.Body = slices.Clone(row.Body)
	s.feed = append(s.feed, row)
	return nil
}

func (s *draftFeedMemStore) Feed(_ context.Context, conversation string, since time.Time, limit int) ([]db.FeedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.FeedRow
	for _, r := range s.feed {
		if r.Conversation != conversation {
			continue
		}
		if !since.IsZero() && !r.At.After(since) {
			continue
		}
		cp := r
		cp.Body = slices.Clone(r.Body)
		out = append(out, cp)
	}
	slices.SortStableFunc(out, func(a, b db.FeedRow) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID))
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *draftFeedMemStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.feed {
		if r.ID == id {
			cp := r
			cp.Body = slices.Clone(r.Body)
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *draftFeedMemStore) MarkFeedSent(_ context.Context, kind, ref string, at time.Time, patch json.RawMessage) ([]db.FeedRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var p map[string]json.RawMessage
	_ = json.Unmarshal(patch, &p)
	var out []db.FeedRow
	for i := range s.feed {
		r := &s.feed[i]
		if r.Kind != kind || r.Ref != ref || r.At.After(at) {
			continue
		}
		var body map[string]json.RawMessage
		_ = json.Unmarshal(r.Body, &body)
		if _, has := body["sent_at"]; has {
			continue
		}
		if body == nil {
			body = map[string]json.RawMessage{}
		}
		for k, v := range p {
			body[k] = v
		}
		r.Body, _ = json.Marshal(body)
		cp := *r
		cp.Body = slices.Clone(r.Body)
		out = append(out, cp)
	}
	return out, nil
}

func (s *draftFeedMemStore) UnsentFeedByRefs(_ context.Context, kind string, refs []string) ([]db.FeedRow, error) {
	s.mu.Lock()
	hook := s.onUnsentFeed
	s.mu.Unlock()
	if hook != nil {
		hook(slices.Clone(refs))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.FeedRow
	for _, r := range s.feed {
		if r.Kind != kind || !slices.Contains(refs, r.Ref) {
			continue
		}
		var body map[string]json.RawMessage
		_ = json.Unmarshal(r.Body, &body)
		if _, has := body["sent_at"]; has {
			continue
		}
		cp := r
		cp.Body = slices.Clone(r.Body)
		out = append(out, cp)
	}
	slices.SortStableFunc(out, func(a, b db.FeedRow) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

func (s *draftFeedMemStore) ApplyFeedDecision(_ context.Context, before db.FeedRow, body json.RawMessage, decision db.TodoDecisionRow, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if decision.SupersedesID != "" {
		for _, r := range s.feed {
			if r.Conversation == before.Conversation && r.Kind == "message" && r.Ref == before.Ref &&
				(r.At.After(before.At) || r.At.Equal(before.At) && r.ID > before.ID) {
				return false, nil
			}
		}
	}
	for i := range s.feed {
		if s.feed[i].ID == before.ID && bytes.Equal(s.feed[i].Body, before.Body) {
			s.feed[i].Body = slices.Clone(body)
			return true, nil
		}
	}
	return false, nil
}

func (s *draftFeedMemStore) PutInboxItem(_ context.Context, id string, data []byte, updatedAt time.Time, doneAt *time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failNextPut[id]; err != nil {
		delete(s.failNextPut, id)
		return err
	}
	var doneCopy *time.Time
	if doneAt != nil {
		t := *doneAt
		doneCopy = &t
	}
	s.inbox[id] = db.InboxRow{ID: id, Data: slices.Clone(data), UpdatedAt: updatedAt, DoneAt: doneCopy}
	return nil
}

func (s *draftFeedMemStore) InboxItems(_ context.Context, doneSince time.Time, each func(raw []byte) error) error {
	s.mu.Lock()
	rows := make([][]byte, 0, len(s.inbox))
	for _, r := range s.inbox {
		if r.DoneAt != nil && r.DoneAt.Before(doneSince) {
			continue
		}
		rows = append(rows, slices.Clone(r.Data))
	}
	s.mu.Unlock()
	for _, raw := range rows {
		if err := each(raw); err != nil {
			return err
		}
	}
	return nil
}

func (s *draftFeedMemStore) StoredInboxSources(context.Context) ([]string, error) { return nil, nil }
func (s *draftFeedMemStore) StoredInboxSourceLabels(context.Context) ([]db.InboxSourceLabel, error) {
	return nil, nil
}
func (s *draftFeedMemStore) DoneInboxItems(context.Context, db.InboxDoneQuery) ([]db.InboxRow, error) {
	return nil, nil
}
func (s *draftFeedMemStore) DoneInboxDays(context.Context, string, bool) ([]db.InboxDay, error) {
	return nil, nil
}
func (s *draftFeedMemStore) DoneInboxItemsByID(_ context.Context, ids []string) ([][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out [][]byte
	for _, id := range ids {
		if r, ok := s.inbox[id]; ok && r.DoneAt != nil {
			out = append(out, slices.Clone(r.Data))
		}
	}
	return out, nil
}
func (s *draftFeedMemStore) PurgeInboxItems(context.Context, time.Time) (int64, error) {
	return 0, nil
}
func (s *draftFeedMemStore) DeleteInboxSource(context.Context, string, []string) ([]string, error) {
	return nil, nil
}

func (s *draftFeedMemStore) storedCardBody(id string) json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.feed {
		if r.ID == id {
			return slices.Clone(r.Body)
		}
	}
	return nil
}

type draftFixture struct {
	svc    *assistant.Service
	hub    *draftFeedHub
	store  *draftFeedMemStore
	todoID string
}

func newDraftFixture(t testing.TB, items ...assistant.InboxItem) *draftFixture {
	t.Helper()
	st := newDraftFeedMemStore()
	hub := &draftFeedHub{}
	ctx := context.Background()
	if err := st.PutSetting(ctx, "assistant", assistant.Settings{Main: chat, MachineID: machine}); err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		raw, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PutInboxItem(ctx, it.ID, raw, it.UpdatedAt, it.DoneAt); err != nil {
			t.Fatal(err)
		}
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})
	code, created := doJSON(t, svc, http.MethodPost, "/api/v1/todos", map[string]any{
		"title":  "Follow up on inbox thread",
		"origin": chat,
	})
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("create todo: %d %v", code, created)
	}
	todoID, _ := created["id"].(string)
	if todoID == "" {
		if nested, ok := created["todo"].(map[string]any); ok {
			todoID, _ = nested["id"].(string)
		}
	}
	if todoID == "" {
		t.Fatalf("missing todo id: %v", created)
	}
	hub.takeFeedEvents()
	return &draftFixture{svc: svc, hub: hub, store: st, todoID: todoID}
}

func (f *draftFixture) seedCard(t testing.TB, cardID, ref, draftText string, at time.Time) {
	t.Helper()
	body, err := json.Marshal(assistant.MessageCard{
		TodoID: f.todoID,
		Source: "mail",
		Chat:   "Thread",
		Sender: "Alice",
		Draft:  draftText,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.AppendFeed(context.Background(), db.FeedRow{
		ID:           cardID,
		Conversation: chat,
		At:           at.UTC(),
		Kind:         "message",
		Ref:          ref,
		Body:         body,
	}); err != nil {
		t.Fatal(err)
	}
}

func doJSON(t testing.TB, svc http.Handler, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

type cardBodyFields struct {
	Draft       string     `json:"draft"`
	SentAt      *time.Time `json:"sent_at"`
	Sent        string     `json:"sent"`
	FiledAt     *time.Time `json:"filed_at"`
	DismissalID string     `json:"dismissal_id"`
	DismissedAt *time.Time `json:"dismissed_at"`
}

func decodeCardBody(t testing.TB, raw json.RawMessage) cardBodyFields {
	t.Helper()
	var out cardBodyFields
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode card body %s: %v", raw, err)
	}
	return out
}

func decodeConflictItem(t testing.TB, out map[string]any) assistantwire.FeedItem {
	t.Helper()
	rawItem, ok := out["item"]
	if !ok || rawItem == nil {
		t.Fatalf("expected item in 409 response, got %v", out)
	}
	raw, err := json.Marshal(rawItem)
	if err != nil {
		t.Fatal(err)
	}
	var item assistantwire.FeedItem
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	return item
}

func readFeedCards(t testing.TB, svc http.Handler) []assistantwire.FeedItem {
	t.Helper()
	code, out := doJSON(t, svc, http.MethodGet, feedPath, nil)
	if code != http.StatusOK {
		t.Fatalf("GET feed: %d %v", code, out)
	}
	raw, _ := json.Marshal(out["items"])
	var items []assistantwire.FeedItem
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	var cards []assistantwire.FeedItem
	for _, it := range items {
		if it.Kind == "message" {
			cards = append(cards, it)
		}
	}
	return cards
}

func TestFiledInboxBroadcastsMessageCardUpdates(t *testing.T) {
	now := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)

	t.Run("mark_done_and_reopen", func(t *testing.T) {
		f := newDraftFixture(t, assistant.InboxItem{
			ID: "mail:1", Source: "mail", Kind: assistant.KindMail, Title: "Status check",
			Tier: assistant.TierAction, Last: "u1", StartedAt: now, UpdatedAt: now,
		})
		f.seedCard(t, "card-1", "mail:1", "Thanks, will follow up today.", now.Add(time.Minute))

		if code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:1/done", map[string]any{"done": true}); code != http.StatusOK {
			t.Fatalf("mark done: %d %v", code, out)
		}
		events := f.hub.takeFeedEvents()
		if len(events) != 1 || events[0].Conversation != chat || events[0].Item.ID != "card-1" || events[0].Type != assistantwire.FeedItemChanged {
			t.Fatalf("mark done broadcasts = %+v, want 1 update for card-1", events)
		}
		filedBody := decodeCardBody(t, events[0].Item.Body)
		if filedBody.FiledAt == nil || filedBody.SentAt != nil || filedBody.Draft != "Thanks, will follow up today." {
			t.Fatalf("mark done broadcast body = %+v, want filed_at set and sent_at nil", filedBody)
		}
		// Stored row must remain clean (filed_at is projected, never stored).
		if stored := decodeCardBody(t, f.store.storedCardBody("card-1")); stored.FiledAt != nil {
			t.Fatalf("stored feed row mutated with filed_at: %+v", stored)
		}

		// Reopening clears filed_at in a live broadcast.
		if code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:1/done", map[string]any{"done": false}); code != http.StatusOK {
			t.Fatalf("reopen: %d %v", code, out)
		}
		events = f.hub.takeFeedEvents()
		if len(events) != 1 || events[0].Item.ID != "card-1" {
			t.Fatalf("reopen broadcasts = %+v, want 1 update for card-1", events)
		}
		reopenBody := decodeCardBody(t, events[0].Item.Body)
		if reopenBody.FiledAt != nil || reopenBody.SentAt != nil {
			t.Fatalf("reopen broadcast body = %+v, want filed_at cleared", reopenBody)
		}
	})

	t.Run("dismiss_inbox_item", func(t *testing.T) {
		f := newDraftFixture(t, assistant.InboxItem{
			ID: "mail:dismiss", Source: "mail", Kind: assistant.KindMail, Title: "FYI update",
			Tier: assistant.TierAction, Last: "u1", StartedAt: now, UpdatedAt: now,
		})
		f.seedCard(t, "card-dismiss", "mail:dismiss", "Sounds good.", now.Add(time.Minute))

		if code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:dismiss/done", map[string]any{"done": true, "dismiss": true}); code != http.StatusOK {
			t.Fatalf("dismiss inbox: %d %v", code, out)
		}
		events := f.hub.takeFeedEvents()
		if len(events) != 1 || events[0].Item.ID != "card-dismiss" || decodeCardBody(t, events[0].Item.Body).FiledAt == nil {
			t.Fatalf("dismiss inbox broadcasts = %+v, want filed_at update", events)
		}
	})

	t.Run("external_reply_collection", func(t *testing.T) {
		f := newDraftFixture(t, assistant.InboxItem{
			ID: "ext:thread-1", Source: "ext", Kind: assistant.KindDM, Title: "External DM",
			Tier: assistant.TierAction, Last: "m1", StartedAt: now, UpdatedAt: now,
			Connector: &assistant.InboxConnector{Thread: "thread-1", CanReply: true},
		})
		f.seedCard(t, "card-ext", "ext:thread-1", "On it.", now.Add(time.Minute))

		_ = f.svc.InboxCollected(context.Background(), assistantwire.InboxRound{
			Epoch: "e1", Seq: 1,
			Sources: []assistantwire.InboxSource{{
				ID: "ext", Name: "External",
				Things: []connectorwire.InboxThing{{
					Thread: "thread-1", Kind: assistant.KindDM, Title: "External DM",
					Last: "m2", At: now.Add(2 * time.Minute), Done: connectorwire.DoneReplied,
				}},
			}},
		})
		events := f.hub.takeFeedEvents()
		if len(events) != 1 || events[0].Item.ID != "card-ext" {
			t.Fatalf("external reply broadcasts = %+v, want 1 update for card-ext", events)
		}
		body := decodeCardBody(t, events[0].Item.Body)
		if body.FiledAt == nil || body.SentAt != nil {
			t.Fatalf("external reply broadcast body = %+v, want filed_at set without sent_at", body)
		}
	})

	t.Run("auto_filed_by_mute", func(t *testing.T) {
		f := newDraftFixture(t, assistant.InboxItem{
			ID: "ext:muted", Source: "ext", Kind: assistant.KindDM, Title: "Automated alert",
			Sender: "bot@example.com", Tier: assistant.TierAction, Last: "m1", StartedAt: now, UpdatedAt: now,
			Connector: &assistant.InboxConnector{
				Thread: "muted-thread",
				Tags:   []connectorwire.Tag{{Key: connectorwire.TagSender, Value: "bot@example.com", Name: "Bot"}},
			},
		})
		f.seedCard(t, "card-muted", "ext:muted", "Acknowledged.", now.Add(time.Minute))

		if code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mutes", map[string]any{
			"item_id": "ext:muted",
			"tag":     connectorwire.TagSender,
		}); code != http.StatusOK {
			t.Fatalf("add mute: %d %v", code, out)
		}
		events := f.hub.takeFeedEvents()
		if len(events) != 1 || events[0].Item.ID != "card-muted" || decodeCardBody(t, events[0].Item.Body).FiledAt == nil {
			t.Fatalf("mute auto-file broadcasts = %+v, want filed_at update for card-muted", events)
		}
	})

	t.Run("failed_save_emits_no_broadcast", func(t *testing.T) {
		f := newDraftFixture(t, assistant.InboxItem{
			ID: "mail:fail", Source: "mail", Kind: assistant.KindMail, Title: "Failing save",
			Tier: assistant.TierAction, Last: "u1", StartedAt: now, UpdatedAt: now,
		})
		f.seedCard(t, "card-fail", "mail:fail", "Draft reply.", now.Add(time.Minute))
		f.store.mu.Lock()
		f.store.failNextPut = map[string]error{"mail:fail": errors.New("storage unavailable")}
		f.store.mu.Unlock()

		code, _ := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:fail/done", map[string]any{"done": true})
		if code == http.StatusOK {
			t.Fatalf("expected save failure, got 200")
		}
		if events := f.hub.takeFeedEvents(); len(events) != 0 {
			t.Fatalf("failed save broadcast unexpected events: %+v", events)
		}
	})
}

func TestDraftDismissConflictIncludesProjectedItem(t *testing.T) {
	now := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)

	t.Run("filed_item_returns_projected_filed_at", func(t *testing.T) {
		f := newDraftFixture(t, assistant.InboxItem{
			ID: "mail:1", Source: "mail", Kind: assistant.KindMail, Title: "Status check",
			Tier: assistant.TierAction, Last: "u1", StartedAt: now, UpdatedAt: now,
		})
		f.seedCard(t, "card-1", "mail:1", "Will check shortly.", now.Add(time.Minute))

		if code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:1/done", map[string]any{"done": true}); code != http.StatusOK {
			t.Fatalf("mark done: %d %v", code, out)
		}
		code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/assistant/feed/card-1/dismiss", map[string]any{
			"draft": "Will check shortly.",
		})
		if code != http.StatusConflict || out["code"] != "task_draft_stale" || out["error"] == "" {
			t.Fatalf("dismiss stale = %d %v, want 409 task_draft_stale", code, out)
		}
		item := decodeConflictItem(t, out)
		if item.ID != "card-1" || item.Ref != "mail:1" {
			t.Fatalf("409 item = %+v", item)
		}
		body := decodeCardBody(t, item.Body)
		if body.FiledAt == nil || body.SentAt != nil || body.Draft != "Will check shortly." {
			t.Fatalf("409 item body = %+v, want filed_at set", body)
		}
	})

	t.Run("stale_draft_and_wrong_undo_return_projected_item", func(t *testing.T) {
		f := newDraftFixture(t, assistant.InboxItem{
			ID: "mail:2", Source: "mail", Kind: assistant.KindMail, Title: "Review",
			Tier: assistant.TierAction, Last: "u1", StartedAt: now, UpdatedAt: now,
		})
		f.seedCard(t, "card-2", "mail:2", "Current draft.", now.Add(time.Minute))

		code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/assistant/feed/card-2/dismiss", map[string]any{
			"draft": "Outdated draft.",
		})
		if code != http.StatusConflict || out["code"] != "task_draft_stale" {
			t.Fatalf("stale draft = %d %v", code, out)
		}
		item := decodeConflictItem(t, out)
		if body := decodeCardBody(t, item.Body); body.Draft != "Current draft." || body.FiledAt != nil {
			t.Fatalf("stale draft 409 body = %+v", body)
		}

		// Dismiss cleanly, then verify wrong undo-dismiss returns active dismissal_id.
		code, okOut := doJSON(t, f.svc, http.MethodPost, "/api/v1/assistant/feed/card-2/dismiss", map[string]any{
			"draft": "Current draft.",
		})
		if code != http.StatusOK {
			t.Fatalf("dismiss ok = %d %v", code, okOut)
		}
		dismissalID, _ := okOut["dismissal_id"].(string)
		code, out = doJSON(t, f.svc, http.MethodPost, "/api/v1/assistant/feed/card-2/undo-dismiss", map[string]any{
			"dismissal_id": "wrong-id",
		})
		if code != http.StatusConflict || out["code"] != "task_draft_stale" {
			t.Fatalf("wrong undo = %d %v", code, out)
		}
		item = decodeConflictItem(t, out)
		if body := decodeCardBody(t, item.Body); body.DismissalID != dismissalID {
			t.Fatalf("wrong undo 409 body = %+v, want dismissal_id %q", body, dismissalID)
		}

		// File inbox item, then undo-dismiss with the valid dismissal_id returns 409 with filed_at.
		if code, doneOut := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:2/done", map[string]any{"done": true}); code != http.StatusOK {
			t.Fatalf("mark done = %d %v", code, doneOut)
		}
		code, out = doJSON(t, f.svc, http.MethodPost, "/api/v1/assistant/feed/card-2/undo-dismiss", map[string]any{
			"dismissal_id": dismissalID,
		})
		if code != http.StatusConflict || out["code"] != "task_draft_stale" {
			t.Fatalf("undo after filing = %d %v", code, out)
		}
		item = decodeConflictItem(t, out)
		if body := decodeCardBody(t, item.Body); body.FiledAt == nil || body.DismissalID != dismissalID {
			t.Fatalf("undo after filing 409 body = %+v, want filed_at and dismissal_id", body)
		}
	})
}

func TestMergedMemberDraftCardConsistency(t *testing.T) {
	now := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	f := newDraftFixture(t,
		assistant.InboxItem{
			ID: "mail:member", Source: "mail", Kind: assistant.KindMail, Title: "Member thread",
			Tier: assistant.TierAction, Last: "m1", StartedAt: now, UpdatedAt: now,
		},
		assistant.InboxItem{
			ID: "mail:survivor", Source: "mail", Kind: assistant.KindMail, Title: "Survivor thread",
			Tier: assistant.TierAction, Last: "s1", StartedAt: now, UpdatedAt: now.Add(time.Minute),
		},
	)
	f.seedCard(t, "card-member", "mail:member", "Member draft reply.", now.Add(2*time.Minute))
	f.seedCard(t, "card-survivor", "mail:survivor", "Survivor draft reply.", now.Add(3*time.Minute))

	// Merge member into open survivor.
	code, mergeOut := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/merge", map[string]any{
		"items": []map[string]string{{"id": "mail:member"}, {"id": "mail:survivor"}},
	})
	if code != http.StatusOK {
		t.Fatalf("merge: %d %v", code, mergeOut)
	}
	f.hub.takeFeedEvents()

	// Unfinished merged member has no filed_at while survivor is open, and Dismiss is consistent (200 OK).
	cards := readFeedCards(t, f.svc)
	for _, c := range cards {
		if body := decodeCardBody(t, c.Body); body.FiledAt != nil {
			t.Fatalf("open merged survivor stamped filed_at on %s: %+v", c.ID, body)
		}
	}
	code, dismissOut := doJSON(t, f.svc, http.MethodPost, "/api/v1/assistant/feed/card-member/dismiss", map[string]any{
		"draft": "Member draft reply.",
	})
	if code != http.StatusOK {
		t.Fatalf("dismiss member card while survivor open = %d %v, want 200", code, dismissOut)
	}
	code, undoOut := doJSON(t, f.svc, http.MethodPost, "/api/v1/assistant/feed/card-member/undo-dismiss", map[string]any{
		"dismissal_id": dismissOut["dismissal_id"],
	})
	if code != http.StatusOK {
		t.Fatalf("undo member card while survivor open = %d %v, want 200", code, undoOut)
	}
	f.hub.takeFeedEvents()

	// Filing the survivor broadcasts filed_at for both survivor and merged member cards.
	if code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:survivor/done", map[string]any{"done": true}); code != http.StatusOK {
		t.Fatalf("file survivor: %d %v", code, out)
	}
	events := f.hub.takeFeedEvents()
	seen := map[string]cardBodyFields{}
	for _, ev := range events {
		seen[ev.Item.ID] = decodeCardBody(t, ev.Item.Body)
	}
	if len(seen) != 2 || seen["card-survivor"].FiledAt == nil || seen["card-member"].FiledAt == nil {
		t.Fatalf("filing survivor broadcasts = %+v, want filed_at on both survivor and member cards", events)
	}
	if !seen["card-survivor"].FiledAt.Equal(*seen["card-member"].FiledAt) {
		t.Fatalf("survivor and member filed_at differ: %v vs %v", seen["card-survivor"].FiledAt, seen["card-member"].FiledAt)
	}

	// Dismissing the merged member card while survivor is filed returns 409 with filed_at item.
	code, conflictOut := doJSON(t, f.svc, http.MethodPost, "/api/v1/assistant/feed/card-member/dismiss", map[string]any{
		"draft": "Member draft reply.",
	})
	if code != http.StatusConflict || conflictOut["code"] != "task_draft_stale" {
		t.Fatalf("dismiss member card after survivor filed = %d %v, want 409", code, conflictOut)
	}
	if body := decodeCardBody(t, decodeConflictItem(t, conflictOut).Body); body.FiledAt == nil {
		t.Fatalf("member 409 item missing filed_at: %+v", body)
	}

	// Reopening the survivor broadcasts cleared filed_at for both cards.
	if code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:survivor/done", map[string]any{"done": false}); code != http.StatusOK {
		t.Fatalf("reopen survivor: %d %v", code, out)
	}
	events = f.hub.takeFeedEvents()
	seen = map[string]cardBodyFields{}
	for _, ev := range events {
		seen[ev.Item.ID] = decodeCardBody(t, ev.Item.Body)
	}
	if len(seen) != 2 || seen["card-survivor"].FiledAt != nil || seen["card-member"].FiledAt != nil {
		t.Fatalf("reopen survivor broadcasts = %+v, want cleared filed_at on both cards", events)
	}

	// Re-file survivor, then undo merge: unmerged member becomes open and broadcasts cleared filed_at.
	if code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:survivor/done", map[string]any{"done": true}); code != http.StatusOK {
		t.Fatalf("re-file survivor: %d %v", code, out)
	}
	f.hub.takeFeedEvents()
	if code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/merge/undo", map[string]any{"id": "mail:survivor"}); code != http.StatusOK {
		t.Fatalf("unmerge survivor: %d %v", code, out)
	}
	events = f.hub.takeFeedEvents()
	if len(events) != 1 || events[0].Item.ID != "card-member" || decodeCardBody(t, events[0].Item.Body).FiledAt != nil {
		t.Fatalf("unmerge filed survivor broadcasts = %+v, want card-member cleared", events)
	}
}

func TestCardReplySendPathUnchanged(t *testing.T) {
	now := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	f := newDraftFixture(t, assistant.InboxItem{
		ID: "mail:send", Source: "mail", Kind: assistant.KindMail, Title: "Replyable mail",
		Tier: assistant.TierAction, Last: "u1", StartedAt: now, UpdatedAt: now,
		Mail: &assistant.InboxMail{AccountID: "acc-1", Mailbox: "INBOX", UIDs: []uint32{42}},
	})
	f.seedCard(t, "card-send", "mail:send", "Done and pushed.", now.Add(time.Minute))

	code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:send/reply", map[string]any{
		"card": "card-send",
		"text": "Done and pushed.",
	})
	if code != http.StatusOK {
		t.Fatalf("reply from card: %d %v", code, out)
	}
	events := f.hub.takeFeedEvents()
	if len(events) != 1 || events[0].Item.ID != "card-send" {
		t.Fatalf("card send broadcasts = %+v, want exactly 1 sent broadcast", events)
	}
	body := decodeCardBody(t, events[0].Item.Body)
	if body.SentAt == nil || body.Sent != "Done and pushed." || body.FiledAt != nil {
		t.Fatalf("card send broadcast body = %+v, want sent_at+sent without filed_at", body)
	}

	// Dismissing the sent card returns 409 task_draft_stale with sent_at projected.
	code, conflictOut := doJSON(t, f.svc, http.MethodPost, "/api/v1/assistant/feed/card-send/dismiss", map[string]any{
		"draft": "Done and pushed.",
	})
	if code != http.StatusConflict || conflictOut["code"] != "task_draft_stale" {
		t.Fatalf("dismiss sent card = %d %v, want 409", code, conflictOut)
	}
	conflictBody := decodeCardBody(t, decodeConflictItem(t, conflictOut).Body)
	if conflictBody.SentAt == nil || conflictBody.FiledAt != nil {
		t.Fatalf("sent card 409 body = %+v, want sent_at without filed_at", conflictBody)
	}
}

func TestFiledDraftCardStateMachineRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
		f := newDraftFixture(t, assistant.InboxItem{
			ID: "mail:rapid", Source: "mail", Kind: assistant.KindMail, Title: "Rapid item",
			Tier: assistant.TierAction, Last: "u1", StartedAt: now, UpdatedAt: now,
		})
		f.seedCard(t, "card-rapid", "mail:rapid", "Draft reply.", now.Add(time.Minute))

		filed := false
		dismissalID := ""
		steps := rapid.IntRange(1, 14).Draw(rt, "steps")
		for i := range steps {
			op := rapid.SampledFrom([]string{"done", "dismiss_inbox", "reopen", "dismiss_card", "undo_card"}).Draw(rt, "op")
			switch op {
			case "done", "dismiss_inbox":
				code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:rapid/done", map[string]any{
					"done":    true,
					"dismiss": op == "dismiss_inbox",
				})
				if code != http.StatusOK {
					rt.Fatalf("step %d %s: %d %v", i, op, code, out)
				}
				events := f.hub.takeFeedEvents()
				if !filed {
					if len(events) != 1 || decodeCardBody(t, events[0].Item.Body).FiledAt == nil {
						rt.Fatalf("step %d %s: open->filed broadcasts = %+v, want 1 filed_at", i, op, events)
					}
				}
				filed = true
			case "reopen":
				code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:rapid/done", map[string]any{"done": false})
				if code != http.StatusOK {
					rt.Fatalf("step %d reopen: %d %v", i, code, out)
				}
				events := f.hub.takeFeedEvents()
				if filed {
					if len(events) != 1 || decodeCardBody(t, events[0].Item.Body).FiledAt != nil {
						rt.Fatalf("step %d reopen: filed->open broadcasts = %+v, want 1 cleared", i, events)
					}
				} else if len(events) != 0 {
					rt.Fatalf("step %d reopen while open emitted %+v", i, events)
				}
				filed = false
			case "dismiss_card":
				code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/assistant/feed/card-rapid/dismiss", map[string]any{
					"draft": "Draft reply.",
				})
				f.hub.takeFeedEvents()
				if filed {
					if code != http.StatusConflict || out["code"] != "task_draft_stale" {
						rt.Fatalf("step %d dismiss_card while filed: %d %v", i, code, out)
					}
					if body := decodeCardBody(t, decodeConflictItem(t, out).Body); body.FiledAt == nil {
						rt.Fatalf("step %d dismiss_card 409 missing filed_at: %+v", i, body)
					}
				} else {
					if code != http.StatusOK {
						rt.Fatalf("step %d dismiss_card while open: %d %v", i, code, out)
					}
					dismissalID, _ = out["dismissal_id"].(string)
				}
			case "undo_card":
				useID := dismissalID
				if useID == "" {
					useID = "missing-dismissal"
				}
				code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/assistant/feed/card-rapid/undo-dismiss", map[string]any{
					"dismissal_id": useID,
				})
				f.hub.takeFeedEvents()
				if !filed && dismissalID != "" {
					if code != http.StatusOK {
						rt.Fatalf("step %d undo_card: %d %v", i, code, out)
					}
					dismissalID = ""
				} else {
					if code != http.StatusConflict || out["code"] != "task_draft_stale" {
						rt.Fatalf("step %d stale undo_card: %d %v", i, code, out)
					}
					item := decodeConflictItem(t, out)
					body := decodeCardBody(t, item.Body)
					if filed != (body.FiledAt != nil) {
						rt.Fatalf("step %d undo_card 409 filed_at mismatch: filed=%v body=%+v", i, filed, body)
					}
				}
			}
			// Stored row never holds filed_at; GET /feed matches model filed state.
			if stored := decodeCardBody(t, f.store.storedCardBody("card-rapid")); stored.FiledAt != nil {
				rt.Fatalf("step %d stored row mutated with filed_at: %+v", i, stored)
			}
			cards := readFeedCards(t, f.svc)
			if len(cards) != 1 || (decodeCardBody(t, cards[0].Body).FiledAt != nil) != filed {
				rt.Fatalf("step %d GET feed mismatch: filed=%v cards=%+v", i, filed, cards)
			}
		}
	})
}

func TestConcurrentFilingBroadcastPreservesCommitOrder(t *testing.T) {
	t.Run("delayed_query_drops_superseded_done", func(t *testing.T) {
		now := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
		f := newDraftFixture(t, assistant.InboxItem{
			ID: "mail:race-1", Source: "mail", Kind: assistant.KindMail, Title: "Concurrent filing",
			Tier: assistant.TierAction, Last: "u1", StartedAt: now, UpdatedAt: now,
		})
		f.seedCard(t, "card-race-1", "mail:race-1", "Draft reply.", now.Add(time.Minute))

		doneQueryEntered := make(chan struct{})
		releaseDoneQuery := make(chan struct{})
		var queryCount int
		var hookMu sync.Mutex
		f.store.mu.Lock()
		f.store.onUnsentFeed = func(_ []string) {
			hookMu.Lock()
			queryCount++
			n := queryCount
			hookMu.Unlock()
			if n == 1 {
				close(doneQueryEntered)
				<-releaseDoneQuery
			}
		}
		f.store.mu.Unlock()

		doneErr := make(chan int, 1)
		go func() {
			code, _ := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:race-1/done", map[string]any{"done": true})
			doneErr <- code
		}()

		<-doneQueryEntered
		// Reopen commits and finishes broadcasting while the earlier done query is still paused.
		reopenCode, reopenOut := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:race-1/done", map[string]any{"done": false})
		if reopenCode != http.StatusOK {
			t.Fatalf("reopen while done query paused: %d %v", reopenCode, reopenOut)
		}

		close(releaseDoneQuery)
		if code := <-doneErr; code != http.StatusOK {
			t.Fatalf("done request: %d", code)
		}

		events := f.hub.takeFeedEvents()
		if len(events) == 0 {
			t.Fatal("expected at least one broadcast event for reopen")
		}
		last := decodeCardBody(t, events[len(events)-1].Item.Body)
		if last.FiledAt != nil {
			t.Fatalf("final broadcast left card falsely closed after reopen: events=%+v", events)
		}
		cards := readFeedCards(t, f.svc)
		if len(cards) != 1 || decodeCardBody(t, cards[0].Body).FiledAt != nil {
			t.Fatalf("GET feed after concurrent done/reopen = %+v, want open", cards)
		}
	})

	t.Run("delayed_send_orders_reopen_last", func(t *testing.T) {
		now := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
		f := newDraftFixture(t, assistant.InboxItem{
			ID: "mail:race-2", Source: "mail", Kind: assistant.KindMail, Title: "Concurrent broadcast",
			Tier: assistant.TierAction, Last: "u1", StartedAt: now, UpdatedAt: now,
		})
		f.seedCard(t, "card-race-2", "mail:race-2", "Draft reply.", now.Add(time.Minute))

		doneSendEntered := make(chan struct{})
		releaseDoneSend := make(chan struct{})
		reopenQueried := make(chan struct{})

		var queryCount int
		var hookMu sync.Mutex
		f.store.mu.Lock()
		f.store.onUnsentFeed = func(_ []string) {
			hookMu.Lock()
			queryCount++
			n := queryCount
			hookMu.Unlock()
			if n == 2 {
				close(reopenQueried)
			}
		}
		f.store.mu.Unlock()

		var sendOnce sync.Once
		f.hub.mu.Lock()
		f.hub.onBroadcast = func(ev assistantwire.FeedEvent) {
			if ev.Item.ID == "card-race-2" && decodeCardBody(t, ev.Item.Body).FiledAt != nil {
				sendOnce.Do(func() {
					close(doneSendEntered)
					<-releaseDoneSend
				})
			}
		}
		f.hub.mu.Unlock()

		doneStatus := make(chan int, 1)
		go func() {
			code, _ := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:race-2/done", map[string]any{"done": true})
			doneStatus <- code
		}()

		<-doneSendEntered
		reopenStatus := make(chan int, 1)
		go func() {
			code, _ := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:race-2/done", map[string]any{"done": false})
			reopenStatus <- code
		}()

		// Reopen must commit to storage and reach feed query without being blocked by done's hub send.
		<-reopenQueried
		close(releaseDoneSend)
		if code := <-doneStatus; code != http.StatusOK {
			t.Fatalf("done status = %d", code)
		}
		if code := <-reopenStatus; code != http.StatusOK {
			t.Fatalf("reopen status = %d", code)
		}

		events := f.hub.takeFeedEvents()
		if len(events) == 0 {
			t.Fatal("expected feed events")
		}
		last := decodeCardBody(t, events[len(events)-1].Item.Body)
		if last.FiledAt != nil {
			t.Fatalf("final broadcast left card falsely closed after reopen: events=%+v", events)
		}
	})
}

func TestPartialBatchFailureUsesRestoredSurvivorState(t *testing.T) {
	now := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	f := newDraftFixture(t,
		assistant.InboxItem{
			ID: "mail:member-pf", Source: "mail", Kind: assistant.KindMail, Title: "Member thread",
			Tier: assistant.TierAction, Last: "m1", StartedAt: now, UpdatedAt: now,
		},
		assistant.InboxItem{
			ID: "mail:survivor-pf", Source: "mail", Kind: assistant.KindMail, Title: "Survivor thread",
			Tier: assistant.TierAction, Last: "s1", StartedAt: now, UpdatedAt: now.Add(time.Minute),
		},
	)
	f.seedCard(t, "card-member-pf", "mail:member-pf", "Member draft.", now.Add(2*time.Minute))
	f.seedCard(t, "card-survivor-pf", "mail:survivor-pf", "Survivor draft.", now.Add(3*time.Minute))

	code, mergeOut := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/merge", map[string]any{
		"items": []map[string]string{{"id": "mail:member-pf"}, {"id": "mail:survivor-pf"}},
	})
	if code != http.StatusOK {
		t.Fatalf("merge: %d %v", code, mergeOut)
	}
	// File the survivor first so both survivor and member cards are filed.
	if code, doneOut := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:survivor-pf/done", map[string]any{"done": true}); code != http.StatusOK {
		t.Fatalf("file survivor: %d %v", code, doneOut)
	}
	f.hub.takeFeedEvents()

	// Bulk reopen includes both survivor and merged member in one prepared batch.
	// Inject a write failure on survivor while member write succeeds: member must still resolve
	// survivor's restored DoneAt and emit no false clear broadcast.
	f.store.mu.Lock()
	f.store.failNextPut = map[string]error{"mail:survivor-pf": errors.New("survivor disk error")}
	f.store.mu.Unlock()

	code, bulkOut := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/done", map[string]any{
		"done":  false,
		"items": []map[string]string{{"id": "mail:survivor-pf"}, {"id": "mail:member-pf"}},
	})
	if code != http.StatusOK {
		t.Fatalf("bulk reopen: %d %v", code, bulkOut)
	}

	if events := f.hub.takeFeedEvents(); len(events) != 0 {
		t.Fatalf("failed survivor reopen falsely broadcast member transition: %+v", events)
	}
	cards := readFeedCards(t, f.svc)
	for _, c := range cards {
		if body := decodeCardBody(t, c.Body); body.FiledAt == nil {
			t.Fatalf("card %s lost filed_at after survivor reopen failed: %+v", c.ID, body)
		}
	}
}

func TestRestoredFiledSurvivorReopenClearsMergedMemberCard(t *testing.T) {
	// Survivor was filed older than inboxForget (8 days), so restart loadInbox omits it while still
	// loading the unfinished merged member (DoneAt == nil).
	now := time.Now().UTC().Truncate(time.Second)
	oldDone := now.Add(-10 * 24 * time.Hour)
	memberAt := oldDone.Add(-time.Hour)

	f := newDraftFixture(t,
		assistant.InboxItem{
			ID: "mail:old-survivor", Source: "mail", Kind: assistant.KindMail, Title: "Archived survivor",
			Tier: assistant.TierAction, Last: "s1", StartedAt: memberAt, UpdatedAt: oldDone,
			DoneAt: &oldDone, DoneBy: "user",
			MergedFrom: []assistant.InboxMergeRef{{ID: "mail:old-member", Source: "mail", Title: "Merged member"}},
		},
		assistant.InboxItem{
			ID: "mail:old-member", Source: "mail", Kind: assistant.KindMail, Title: "Merged member",
			Tier: assistant.TierAction, Last: "m1", StartedAt: memberAt, UpdatedAt: memberAt,
			MergedInto: "mail:old-survivor",
		},
	)
	cardAt := now.Add(-time.Hour)
	f.seedCard(t, "card-old-survivor", "mail:old-survivor", "Survivor draft.", cardAt)
	f.seedCard(t, "card-old-member", "mail:old-member", "Member draft.", cardAt.Add(time.Minute))

	// Initial read projects filed_at onto both survivor and member cards via stored survivor fallback.
	cards := readFeedCards(t, f.svc)
	if len(cards) != 2 {
		t.Fatalf("initial cards = %+v, want 2", cards)
	}
	for _, c := range cards {
		if body := decodeCardBody(t, c.Body); body.FiledAt == nil {
			t.Fatalf("initial card %s missing filed_at: %+v", c.ID, body)
		}
	}
	f.hub.takeFeedEvents()

	// Reopening the evicted survivor restores it via restoreInbox; both survivor and merged member
	// cards must receive live clear broadcasts (filed_at removed).
	code, out := doJSON(t, f.svc, http.MethodPost, "/api/v1/inbox/mail:old-survivor/done", map[string]any{"done": false})
	if code != http.StatusOK {
		t.Fatalf("reopen restored survivor: %d %v", code, out)
	}
	events := f.hub.takeFeedEvents()
	seen := map[string]cardBodyFields{}
	for _, ev := range events {
		seen[ev.Item.ID] = decodeCardBody(t, ev.Item.Body)
	}
	if len(seen) != 2 || seen["card-old-survivor"].FiledAt != nil || seen["card-old-member"].FiledAt != nil {
		t.Fatalf("reopen restored survivor broadcasts = %+v, want cleared filed_at on both survivor and member", events)
	}
	cards = readFeedCards(t, f.svc)
	for _, c := range cards {
		if body := decodeCardBody(t, c.Body); body.FiledAt != nil {
			t.Fatalf("card %s still filed after reopening restored survivor: %+v", c.ID, body)
		}
	}
}
