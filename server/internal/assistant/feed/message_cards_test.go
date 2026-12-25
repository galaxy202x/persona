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

func TestMessageCardSyncerSerializesWithConcurrentCardWrite(t *testing.T) {
	at := time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC)
	filedAt := at.Add(time.Minute)
	var storeMu sync.Mutex
	cardBody := json.RawMessage(`{"draft":"reply"}`)
	kept := func(refs []string) []assistantwire.FeedItem {
		storeMu.Lock()
		defer storeMu.Unlock()
		if !slices.Contains(refs, "item-1") {
			return nil
		}
		return []assistantwire.FeedItem{{
			ID: "card-1", Conversation: "conv-1", At: at, Kind: feedMessage, Ref: "item-1",
			Body: append([]byte(nil), cardBody...),
		}}
	}

	var syncer MessageCardSyncer
	syncEntered := make(chan struct{})
	releaseSync := make(chan struct{})
	var enteredOnce sync.Once
	done := func(_ context.Context, _ []string, sentOnly bool) map[string]time.Time {
		if sentOnly {
			enteredOnce.Do(func() {
				close(syncEntered)
				<-releaseSync
			})
			return nil
		}
		return map[string]time.Time{"item-1": filedAt}
	}

	var eventsMu sync.Mutex
	var events []string
	record := func(body json.RawMessage) {
		eventsMu.Lock()
		events = append(events, string(body))
		eventsMu.Unlock()
	}
	broadcast := func(_ context.Context, _ string, it assistantwire.FeedItem) {
		record(it.Body)
	}

	// Case 1: SyncRefs reads first and pauses before broadcast; concurrent dismiss via WithRef must wait
	// until SyncRefs finishes broadcasting so the dismissed state is emitted last and never overwritten.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		syncer.SyncInboxRows(t.Context(), []db.InboxRow{{ID: "item-1"}}, nil, nil, kept, done, broadcast)
	}()

	<-syncEntered
	dismissed := make(chan struct{})
	go func() {
		defer close(dismissed)
		syncer.WithRef("item-1", func() {
			storeMu.Lock()
			cardBody = json.RawMessage(`{"draft":"reply","dismissed_at":"2026-12-25T05:02:00Z"}`)
			body := append([]byte(nil), cardBody...)
			storeMu.Unlock()
			record(body)
		})
	}()

	// Give WithRef time to block on the lane; it must not overtake SyncRefs.
	select {
	case <-dismissed:
		t.Fatal("WithRef completed before SyncRefs released the ref lane")
	case <-time.After(30 * time.Millisecond):
	}
	close(releaseSync)
	wg.Wait()
	<-dismissed

	if len(events) != 2 {
		t.Fatalf("events = %v, want 2 ordered broadcasts", events)
	}
	if !bytes.Contains([]byte(events[0]), []byte(`"filed_at"`)) || bytes.Contains([]byte(events[0]), []byte(`"dismissed_at"`)) {
		t.Fatalf("first event = %s, want pre-dismiss filed sync", events[0])
	}
	if !bytes.Contains([]byte(events[1]), []byte(`"dismissed_at"`)) {
		t.Fatalf("second event = %s, want dismissed write last", events[1])
	}

	// Case 2: WithRef marks the card sent first; SyncRefs arriving mid-write waits and sees sent_at, so it skips broadcasting.
	events = nil
	writeEntered := make(chan struct{})
	releaseWrite := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		syncer.WithRef("item-1", func() {
			close(writeEntered)
			<-releaseWrite
			storeMu.Lock()
			cardBody = json.RawMessage(`{"draft":"reply","sent_at":"2026-12-25T05:03:00Z"}`)
			body := append([]byte(nil), cardBody...)
			storeMu.Unlock()
			record(body)
		})
	}()

	<-writeEntered
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		syncer.SyncInboxRows(t.Context(), []db.InboxRow{{ID: "item-1"}}, nil, nil, kept, func(_ context.Context, _ []string, sentOnly bool) map[string]time.Time {
			if sentOnly {
				return nil
			}
			return map[string]time.Time{"item-1": filedAt}
		}, broadcast)
	}()

	select {
	case <-syncDone:
		t.Fatal("SyncRefs completed while WithRef still held the ref lane")
	case <-time.After(30 * time.Millisecond):
	}
	close(releaseWrite)
	wg.Wait()
	<-syncDone

	if len(events) != 1 || !bytes.Contains([]byte(events[0]), []byte(`"sent_at"`)) {
		t.Fatalf("events after concurrent send = %v, want single sent_at broadcast with stale sync skipped", events)
	}
}

func TestMessageCardSyncerConcurrentLaneLifecycleAndPanicRecovery(t *testing.T) {
	at := time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC)
	filedAt := at.Add(time.Minute)
	var syncer MessageCardSyncer

	kept := func(refs []string) []assistantwire.FeedItem {
		if !slices.Contains(refs, "item-1") {
			return nil
		}
		return []assistantwire.FeedItem{card("c1", feedMessage, "item-1", at, map[string]string{"draft": "reply"})}
	}
	done := func(_ context.Context, _ []string, sentOnly bool) map[string]time.Time {
		if sentOnly {
			return nil
		}
		return map[string]time.Time{"item-1": filedAt}
	}

	// Concurrent SyncRefs and WithRef on the same ref must never overlap or split across two lanes.
	var inFlight atomic.Int32
	var overlap atomic.Bool
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 60 {
				syncer.WithRef("item-1", func() {
					if inFlight.Add(1) != 1 {
						overlap.Store(true)
					}
					time.Sleep(20 * time.Microsecond)
					inFlight.Add(-1)
				})
			}
		}()
		go func() {
			defer wg.Done()
			for range 60 {
				syncer.SyncInboxRows(t.Context(), []db.InboxRow{{ID: "item-1"}}, nil, nil, kept, done, func(_ context.Context, _ string, _ assistantwire.FeedItem) {
					if inFlight.Add(1) != 1 {
						overlap.Store(true)
					}
					time.Sleep(20 * time.Microsecond)
					inFlight.Add(-1)
				})
			}
		}()
	}
	wg.Wait()
	if overlap.Load() {
		t.Fatal("concurrent SyncRefs and WithRef overlapped on the same ref lane")
	}
	syncer.mu.Lock()
	remaining := len(syncer.lanes)
	syncer.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("leaked %d sync lanes after idle", remaining)
	}

	// A panic inside SyncRefs must release execMu, clear active/again, and remove the idle lane.
	var panicked bool
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		syncer.SyncInboxRows(t.Context(), []db.InboxRow{{ID: "item-1"}}, nil, nil, kept, done, func(_ context.Context, _ string, _ assistantwire.FeedItem) {
			panic("boom")
		})
	}()
	if !panicked {
		t.Fatal("expected panic from broadcast")
	}
	syncer.mu.Lock()
	remaining = len(syncer.lanes)
	syncer.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("leaked %d sync lanes after panic", remaining)
	}

	var ranWithRef, ranSync bool
	syncer.WithRef("item-1", func() { ranWithRef = true })
	syncer.SyncInboxRows(t.Context(), []db.InboxRow{{ID: "item-1"}}, nil, nil, kept, done, func(_ context.Context, _ string, _ assistantwire.FeedItem) {
		ranSync = true
	})
	if !ranWithRef || !ranSync {
		t.Fatalf("post-panic recovery failed: ranWithRef=%v ranSync=%v", ranWithRef, ranSync)
	}
}
