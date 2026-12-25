package feed

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// A clipped or clear-floor read restores send and filing facts from the inbox without writing them back. Repeating
// the read from the unchanged stored rows (the next request or a restart) yields the same response.
func TestMessageCardProjectionIsRepeatableAndNeverMutatesStoredRows(t *testing.T) {
	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	stored := []assistantwire.FeedItem{
		card("sent-card", feedMessage, "item-sent", at, map[string]string{"draft": "on its way"}),
		card("filed-card", feedMessage, "item-filed", at, map[string]string{"draft": "later"}),
	}
	rawBefore := [][]byte{append([]byte(nil), stored[0].Body...), append([]byte(nil), stored[1].Body...)}
	sentAt, filedAt := at.Add(time.Minute), at.Add(2*time.Minute)
	var lookups []bool
	done := func(_ context.Context, ids []string, sentOnly bool) map[string]time.Time {
		lookups = append(lookups, sentOnly)
		if sentOnly {
			if !reflect.DeepEqual(ids, []string{"item-sent", "item-filed"}) {
				t.Fatalf("sent lookup ids = %v", ids)
			}
			return map[string]time.Time{"item-sent": sentAt}
		}
		if !reflect.DeepEqual(ids, []string{"item-filed"}) {
			t.Fatalf("filed lookup ids = %v", ids)
		}
		return map[string]time.Time{"item-filed": filedAt}
	}

	read := func() []assistantwire.FeedItem {
		page := []assistantwire.FeedItem{
			{ID: stored[0].ID, Kind: feedMessage, Ref: stored[0].Ref, At: at, Body: append([]byte(nil), stored[0].Body...)},
			{ID: stored[1].ID, Kind: feedMessage, Ref: stored[1].Ref, At: at, Body: append([]byte(nil), stored[1].Body...)},
		}
		return PresentMessageCards(t.Context(), page, done)
	}
	first, second := read(), read()
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("two reads of unchanged rows differ:\n%+v\n%+v", first, second)
	}
	for i, want := range []struct{ sent, filed *time.Time }{{&sentAt, nil}, {nil, &filedAt}} {
		var body struct {
			SentAt  *time.Time `json:"sent_at"`
			FiledAt *time.Time `json:"filed_at"`
			Draft   string     `json:"draft"`
		}
		if err := json.Unmarshal(first[i].Body, &body); err != nil {
			t.Fatal(err)
		}
		if !equalTime(body.SentAt, want.sent) || !equalTime(body.FiledAt, want.filed) || body.Draft == "" {
			t.Fatalf("card %d projection = %+v, want sent %v filed %v and its draft kept", i, body, want.sent, want.filed)
		}
	}
	for i := range stored {
		if !bytes.Equal(stored[i].Body, rawBefore[i]) {
			t.Fatalf("stored row %d was mutated: %s -> %s", i, rawBefore[i], stored[i].Body)
		}
	}
	if !reflect.DeepEqual(lookups, []bool{true, false, true, false}) {
		t.Fatalf("read-only lookups = %v, want sent then filed for each read", lookups)
	}
}

func equalTime(got, want *time.Time) bool {
	return got == nil && want == nil || got != nil && want != nil && got.Equal(*want)
}

type fakeUnsentMessageStore struct {
	rows []db.FeedRow
}

func (f *fakeUnsentMessageStore) UnsentMessageFeedByRefs(ctx context.Context, refs []string) ([]db.FeedRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []db.FeedRow
	for _, r := range f.rows {
		if r.Kind == feedMessage && slices.Contains(refs, r.Ref) {
			out = append(out, r)
		}
	}
	return out, nil
}

func cardFiledAt(t *testing.T, it assistantwire.FeedItem) *time.Time {
	t.Helper()
	var body struct {
		FiledAt *time.Time `json:"filed_at"`
	}
	if err := json.Unmarshal(it.Body, &body); err != nil {
		t.Fatal(err)
	}
	return body.FiledAt
}

func TestMessageCardSyncerBroadcastsFilingAndReopenWithoutMutatingStoredRows(t *testing.T) {
	at := time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC)
	filedAt := at.Add(36 * time.Minute)
	rawBody := json.RawMessage(`{"draft":"reply"}`)
	store := &fakeUnsentMessageStore{rows: []db.FeedRow{
		{ID: "card-1", Conversation: "conv-1", At: at, Kind: feedMessage, Ref: "item-1", Body: append([]byte(nil), rawBody...)},
		{ID: "card-2", Conversation: "conv-1", At: at, Kind: feedMessage, Ref: "item-failed", Body: append([]byte(nil), rawBody...)},
	}}

	var syncer MessageCardSyncer
	var currentFiled *time.Time
	done := func(_ context.Context, ids []string, sentOnly bool) map[string]time.Time {
		if sentOnly || currentFiled == nil {
			return nil
		}
		out := map[string]time.Time{}
		for _, id := range ids {
			if id == "item-1" {
				out[id] = *currentFiled
			}
		}
		return out
	}

	var got []assistantwire.FeedItem
	broadcast := func(_ context.Context, _ string, it assistantwire.FeedItem) {
		got = append(got, it)
	}

	// Archive with a cancelled caller ctx: WithoutCancel keeps the broadcast alive; failed row is skipped.
	cancelledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	currentFiled = &filedAt
	syncer.SyncInboxRows(
		cancelledCtx,
		[]db.InboxRow{{ID: "item-1"}, {ID: "item-failed"}},
		map[string]bool{"item-failed": true},
		store, nil, done, broadcast,
	)
	if len(got) != 1 || got[0].ID != "card-1" || !equalTime(cardFiledAt(t, got[0]), &filedAt) {
		t.Fatalf("after archive broadcast = %+v, want card-1 with filed_at %v", got, filedAt)
	}
	if !bytes.Equal(store.rows[0].Body, rawBody) {
		t.Fatalf("stored row was mutated: %s", store.rows[0].Body)
	}

	// Reopen broadcasts the card again without filed_at.
	currentFiled = nil
	syncer.SyncInboxRows(t.Context(), []db.InboxRow{{ID: "item-1"}}, nil, store, nil, done, broadcast)
	if len(got) != 2 || got[1].ID != "card-1" || cardFiledAt(t, got[1]) != nil {
		t.Fatalf("after reopen broadcast = %+v, want card-1 without filed_at", got)
	}
}

func TestMessageCardSyncerSkipsRecordedSentCards(t *testing.T) {
	at := time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC)
	sentAt := at.Add(time.Minute)
	store := &fakeUnsentMessageStore{rows: []db.FeedRow{
		{ID: "card-sent", Conversation: "conv-1", At: at, Kind: feedMessage, Ref: "item-1", Body: json.RawMessage(`{"draft":"reply"}`)},
	}}

	var syncer MessageCardSyncer
	done := func(_ context.Context, _ []string, sentOnly bool) map[string]time.Time {
		return map[string]time.Time{"item-1": sentAt}
	}
	var count int
	syncer.SyncInboxRows(t.Context(), []db.InboxRow{{ID: "item-1"}}, nil, store, nil, done, func(_ context.Context, _ string, _ assistantwire.FeedItem) {
		count++
	})
	if count != 0 {
		t.Fatalf("broadcast count = %d, want 0 so markCardsSent remains the only broadcaster of sent text", count)
	}
}

func TestMessageCardSyncerSerializesConcurrentArchiveThenReopen(t *testing.T) {
	at := time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC)
	filedAt := at.Add(time.Minute)
	store := &fakeUnsentMessageStore{rows: []db.FeedRow{
		{ID: "card-1", Conversation: "conv-1", At: at, Kind: feedMessage, Ref: "item-1", Body: json.RawMessage(`{"draft":"reply"}`)},
	}}

	var syncer MessageCardSyncer
	var isFiled atomic.Bool
	isFiled.Store(true)
	done := func(_ context.Context, _ []string, sentOnly bool) map[string]time.Time {
		if sentOnly || !isFiled.Load() {
			return nil
		}
		return map[string]time.Time{"item-1": filedAt}
	}

	inFirstBroadcast := make(chan struct{})
	releaseFirstBroadcast := make(chan struct{})
	var mu sync.Mutex
	var events []*time.Time
	broadcast := func(_ context.Context, _ string, it assistantwire.FeedItem) {
		mu.Lock()
		n := len(events)
		events = append(events, cardFiledAt(t, it))
		mu.Unlock()
		if n == 0 {
			close(inFirstBroadcast)
			<-releaseFirstBroadcast
		}
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		syncer.SyncInboxRows(t.Context(), []db.InboxRow{{ID: "item-1"}}, nil, store, nil, done, broadcast)
	}()

	<-inFirstBroadcast
	// Concurrent reopen happens while the first archive broadcast is in flight.
	isFiled.Store(false)
	syncer.SyncInboxRows(t.Context(), []db.InboxRow{{ID: "item-1"}}, nil, store, nil, done, broadcast)
	close(releaseFirstBroadcast)
	wg.Wait()

	if len(events) != 2 || !equalTime(events[0], &filedAt) || events[1] != nil {
		t.Fatalf("broadcast filed_at sequence = %+v, want [filedAt, nil]", events)
	}
}
