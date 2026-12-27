package eventbus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// captured is one delivery as the subscriber saw it.
type captured struct {
	event  string
	params map[string]any
}

// recorder remembers deliveries and may block or fail them.
type recorder struct {
	mu     sync.Mutex
	events []captured
	notify func(context.Context, string, map[string]any) error
}

func (r *recorder) record(ctx context.Context, event string, params map[string]any) error {
	r.mu.Lock()
	r.events = append(r.events, captured{event: event, params: params})
	r.mu.Unlock()
	if r.notify != nil {
		return r.notify(ctx, event, params)
	}
	return nil
}

func (r *recorder) snapshot() []captured {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]captured(nil), r.events...)
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		<-time.After(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func durableSubscriber(id, extension string, topics []string, rec *recorder) Subscriber {
	return NewSubscriber(id, extension, topics, rec.record).WithDurable()
}

func delivered(t *testing.T, store *MemoryStore, id string) uint64 {
	t.Helper()
	state, ok := store.state(id)
	if !ok {
		return 0
	}
	return state.delivered
}

// A restart resumes at the durable delivery offset: delivered events are not
// sent again, and the event that was recorded but not delivered is replayed.
func TestRestartReplaysFromDurableDeliveryOffset(t *testing.T) {
	store := NewMemoryStore()
	release := make(chan struct{})
	blocked := make(chan struct{}, 1)
	var calls atomic.Int64
	first := &recorder{notify: func(ctx context.Context, _ string, _ map[string]any) error {
		if calls.Add(1) == 1 {
			return nil
		}
		select {
		case blocked <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}

	bus := New(store)
	if err := bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{"kb.changed"}, first)); err != nil {
		t.Fatal(err)
	}
	bus.Publish("kb.changed", map[string]any{"n": 1})
	waitFor(t, "the first delivery", func() bool { return delivered(t, store, "example/kb") == 1 })

	bus.Publish("kb.changed", map[string]any{"n": 2})
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("the second delivery did not start")
	}
	bus.Close()

	second := &recorder{}
	restarted := New(store)
	if err := restarted.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{"kb.changed"}, second)); err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	waitFor(t, "the replay", func() bool { return second.count() == 1 })
	events := second.snapshot()
	if n := int(events[0].params["n"].(float64)); n != 2 {
		t.Fatalf("replayed %v, want only the undelivered event 2", events)
	}
	if calls.Load() != 2 {
		t.Fatalf("the first bus delivered %d events, want 2 attempts", calls.Load())
	}
}

// One subscriber's events arrive in the order they were published.
func TestPublisherOrderPreservedPerSubscriber(t *testing.T) {
	store := NewMemoryStore()
	rec := &recorder{}
	bus := New(store)
	if err := bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{"kb.changed"}, rec)); err != nil {
		t.Fatal(err)
	}
	defer bus.Close()

	const n = 64
	for i := 0; i < n; i++ {
		bus.Publish("kb.changed", map[string]any{"n": i})
	}
	waitFor(t, "every event", func() bool { return rec.count() == n })
	for i, got := range rec.snapshot() {
		if got.event != "event.kb.changed" {
			t.Fatalf("event %d is %q", i, got.event)
		}
		if int(got.params["n"].(float64)) != i {
			t.Fatalf("event %d carries n=%v", i, got.params["n"])
		}
	}
}

// A subscriber that does not take its events holds up nobody: Publish returns,
// the other subscriber still receives every event, and the slow one loses its
// oldest waiting events.
func TestSlowSubscriberDoesNotBlockPublisher(t *testing.T) {
	store := NewMemoryStore()
	release := make(chan struct{})
	slow := &recorder{notify: func(ctx context.Context, _ string, _ map[string]any) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	fast := &recorder{}
	bus := New(store)
	if err := bus.Subscribe(t.Context(), durableSubscriber("example/slow", "example", []string{"kb.changed"}, slow).WithQueue(8)); err != nil {
		t.Fatal(err)
	}
	if err := bus.Subscribe(t.Context(), durableSubscriber("example/fast", "example", []string{"kb.changed"}, fast).WithQueue(1024)); err != nil {
		t.Fatal(err)
	}

	const n = 200
	start := time.Now()
	for i := 0; i < n; i++ {
		bus.Publish("kb.changed", map[string]any{"n": i})
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Publish waited for the slow subscriber: %v", elapsed)
	}
	waitFor(t, "the fast subscriber's events", func() bool { return fast.count() == n })

	state, ok := store.state("example/slow")
	if !ok || state.floor == 0 {
		t.Fatalf("the slow subscriber kept no gap state: %+v", state)
	}
	close(release)
	bus.Close()
}

// Revoking the subscription stops delivery at once; the waiting event is
// dropped rather than delivered after the permission comes back.
func TestPermissionRevocationStopsDelivery(t *testing.T) {
	store := NewMemoryStore()
	var revoked atomic.Bool
	rec := &recorder{}
	sub := durableSubscriber("example/kb", "example", []string{"kb.changed"}, rec).WithGuard(func(string) error {
		if revoked.Load() {
			return ErrRevoked
		}
		return nil
	})
	bus := New(store)
	if err := bus.Subscribe(t.Context(), sub); err != nil {
		t.Fatal(err)
	}
	defer bus.Close()

	bus.Publish("kb.changed", map[string]any{"n": 1})
	waitFor(t, "the allowed event", func() bool { return delivered(t, store, "example/kb") == 1 })

	revoked.Store(true)
	bus.Publish("kb.changed", map[string]any{"n": 2})
	waitFor(t, "the dropped event", func() bool { return delivered(t, store, "example/kb") == 2 })
	if got := rec.count(); got != 1 {
		t.Fatalf("the subscriber saw %d events after revocation, want 1", got)
	}
}

// An event wakes an idle subscriber: activation runs before the event is
// delivered, not after.
func TestOnEventStartsIdleProcess(t *testing.T) {
	store := NewMemoryStore()
	var active atomic.Bool
	var mu sync.Mutex
	var order []string
	say := func(step string) {
		mu.Lock()
		order = append(order, step)
		mu.Unlock()
	}
	rec := &recorder{notify: func(context.Context, string, map[string]any) error {
		if !active.Load() {
			return ErrNotRunning
		}
		say("notify")
		return nil
	}}
	sub := durableSubscriber("example/kb", "example", []string{"kb.changed"}, rec).WithActivate(func(context.Context) error {
		say("activate")
		active.Store(true)
		return nil
	})
	bus := New(store)
	if err := bus.Subscribe(t.Context(), sub); err != nil {
		t.Fatal(err)
	}
	defer bus.Close()

	bus.Publish("kb.changed", map[string]any{"n": 1})
	waitFor(t, "the delivery after activation", func() bool { return delivered(t, store, "example/kb") == 1 })
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(order, []string{"activate", "notify"}) {
		t.Fatalf("order = %v, want activation before delivery", order)
	}
}

// An offset older than the retained events is an explicit gap: the subscriber
// is told event.gap with the missing range, then receives what is retained.
func TestExpiredOffsetReturnsExplicitGap(t *testing.T) {
	store := NewMemoryStore()
	state := Subscription{
		id: "example/kb", extension: "example", topics: []string{"kb.changed"}, durable: true,
		nextSeq: 6, delivered: 0, floor: 3,
		pending: []Record{
			{seq: 4, topic: "kb.changed", payload: json.RawMessage(`{"n":4}`)},
			{seq: 5, topic: "kb.changed", payload: json.RawMessage(`{"n":5}`)},
		},
	}
	if err := store.Save(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	bus := New(store)
	err := bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{"kb.changed"}, rec))
	defer bus.Close()
	if !errors.Is(err, ErrGap) {
		t.Fatalf("Subscribe() error = %v, want ErrGap", err)
	}
	var gap *GapError
	if !errors.As(err, &gap) || gap.From() != 1 || gap.To() != 3 {
		t.Fatalf("gap = %+v, want 1..3", gap)
	}

	waitFor(t, "the gap and the retained events", func() bool { return rec.count() == 3 })
	events := rec.snapshot()
	if events[0].event != "event.gap" || events[0].params["from"] != 1 || events[0].params["to"] != 3 {
		t.Fatalf("the gap signal = %+v", events[0])
	}
	if int(events[1].params["n"].(float64)) != 4 || int(events[2].params["n"].(float64)) != 5 {
		t.Fatalf("the retained events = %+v, %+v", events[1], events[2])
	}
}

// A subscription without the explicit durable opt-in keeps the live wire and
// writes nothing at all.
func TestDisabledSubscriptionHasNoPersistentWrite(t *testing.T) {
	store := NewMemoryStore()
	rec := &recorder{}
	bus := New(store)
	if err := bus.Subscribe(t.Context(), NewSubscriber("example/kb", "example", []string{"kb.changed"}, rec.record)); err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	for i := 0; i < 10; i++ {
		bus.Publish("kb.changed", map[string]any{"n": i})
	}
	if got := store.writeCount(); got != 0 {
		t.Fatalf("a live-only subscription wrote %d times", got)
	}
	if states, _ := store.Load(t.Context()); len(states) != 0 {
		t.Fatalf("a live-only subscription kept state: %v", states)
	}
	if rec.count() != 10 {
		t.Fatalf("the live subscriber saw %d events, want 10", rec.count())
	}

	// A bus with no durable subscriber at all writes nothing either.
	empty := New(store)
	defer empty.Close()
	empty.Publish("kb.changed", map[string]any{"n": 11})
	if got := store.writeCount(); got != 0 {
		t.Fatalf("a bus without durable subscriptions wrote %d times", got)
	}
}

// The live wire is unchanged: the event name is "event."+topic and the
// payload is the one the publisher passed.
func TestLegacyLiveEventWireUnchanged(t *testing.T) {
	store := NewMemoryStore()
	rec := &recorder{}
	bus := New(store)
	if err := bus.Subscribe(t.Context(), NewSubscriber("example/kb", "example", []string{"kb.changed"}, rec.record)); err != nil {
		t.Fatal(err)
	}
	defer bus.Close()

	payload := map[string]any{"kind": "people", "id": "example-person", "what": "metadata"}
	bus.Publish("kb.changed", payload)
	events := rec.snapshot()
	if len(events) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(events))
	}
	if events[0].event != "event.kb.changed" {
		t.Fatalf("event name = %q, want event.kb.changed", events[0].event)
	}
	if !reflect.DeepEqual(events[0].params, payload) {
		t.Fatalf("payload = %v, want %v", events[0].params, payload)
	}

	// A topic that is not the host's is not delivered.
	bus.Publish("example.custom", map[string]any{"n": 1})
	if rec.count() != 1 {
		t.Fatalf("an unknown topic was delivered: %v", rec.snapshot())
	}
	if got := store.writeCount(); got != 0 {
		t.Fatalf("the live wire wrote %d times", got)
	}
}

// Each subscriber has its own offset; one subscriber's progress never moves
// another's.
func TestDeliveryOffsetsBelongToEachSubscriber(t *testing.T) {
	store := NewMemoryStore()
	one, two := &recorder{}, &recorder{}
	bus := New(store)
	if err := bus.Subscribe(t.Context(), durableSubscriber("example/one", "example", []string{"kb.changed"}, one)); err != nil {
		t.Fatal(err)
	}
	if err := bus.Subscribe(t.Context(), durableSubscriber("example/two", "example", []string{"kb.changed"}, two)); err != nil {
		t.Fatal(err)
	}
	defer bus.Close()

	bus.Publish("kb.changed", map[string]any{"n": 1})
	bus.Publish("kb.changed", map[string]any{"n": 2})
	waitFor(t, "both subscribers", func() bool { return one.count() == 2 && two.count() == 2 })
	first, _ := store.state("example/one")
	second, _ := store.state("example/two")
	if first.delivered != 2 || second.delivered != 2 || first.nextSeq != 3 || second.nextSeq != 3 {
		t.Fatalf("offsets = %+v and %+v", first, second)
	}
	if first.id == second.id {
		t.Fatal("two subscriptions share one state")
	}
}

// delayedSaveStore holds the first Save until the test releases it, so a stale
// snapshot can be overtaken by a newer one when persistence is not serialized.
type delayedSaveStore struct {
	mu            sync.Mutex
	states        map[string]Subscription
	calls         int
	active        int
	maxActive     int
	firstEntered  chan struct{}
	releaseFirst  chan struct{}
	secondWritten chan struct{}
}

func newDelayedSaveStore() *delayedSaveStore {
	return &delayedSaveStore{
		states:        map[string]Subscription{},
		firstEntered:  make(chan struct{}),
		releaseFirst:  make(chan struct{}),
		secondWritten: make(chan struct{}),
	}
}

func (s *delayedSaveStore) Load(context.Context) ([]Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Subscription, 0, len(s.states))
	for _, st := range s.states {
		out = append(out, cloneSubscription(st))
	}
	return out, nil
}

func (s *delayedSaveStore) Save(_ context.Context, sub Subscription) error {
	s.mu.Lock()
	s.calls++
	call := s.calls
	s.active++
	if s.active > s.maxActive {
		s.maxActive = s.active
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}()
	if call == 1 {
		close(s.firstEntered)
		<-s.releaseFirst
	}
	s.mu.Lock()
	s.states[sub.id] = cloneSubscription(sub)
	s.mu.Unlock()
	if call == 2 {
		close(s.secondWritten)
	}
	return nil
}

func (s *delayedSaveStore) Delete(context.Context, string) error { return nil }

func (s *delayedSaveStore) state(id string) (Subscription, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[id]
	return cloneSubscription(st), ok
}

// A delayed earlier Save must never overwrite a newer mutation: snapshot
// capture and Store.Save are serialized.
func TestConcurrentSavesNeverOverwriteNewerState(t *testing.T) {
	topic := HostTopics()[0]
	store := newDelayedSaveStore()
	bus := New(store)
	defer bus.Close()

	cfg := NewSubscriber("example/kb", "example", []string{topic},
		func(context.Context, string, map[string]any) error { return nil }).WithDurable().WithQueue(8)
	s := &subscription{cfg: cfg, capacity: 8, nextSeq: 2, wake: make(chan struct{}, 1)}
	s.pending = []Record{{seq: 1, topic: topic, payload: json.RawMessage(`{"n":1}`), at: time.Unix(1, 0).UTC()}}

	doneFirst := make(chan error, 1)
	go func() { doneFirst <- bus.save(s) }()
	select {
	case <-store.firstEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first save did not start")
	}

	// A newer mutation lands while the first save is still in progress.
	s.mu.Lock()
	s.pending = append(s.pending, Record{seq: 2, topic: topic, payload: json.RawMessage(`{"n":2}`), at: time.Unix(2, 0).UTC()})
	s.nextSeq = 3
	s.mu.Unlock()

	doneSecond := make(chan error, 1)
	go func() { doneSecond <- bus.save(s) }()
	select {
	case <-store.secondWritten:
		// Unserialized persistence let the second save finish first; the
		// delayed first save is stale.
	case <-time.After(200 * time.Millisecond):
		// Serialized persistence holds the second save behind the first.
	}
	close(store.releaseFirst)
	if err := <-doneFirst; err != nil {
		t.Fatalf("first save error = %v", err)
	}
	if err := <-doneSecond; err != nil {
		t.Fatalf("second save error = %v", err)
	}

	store.mu.Lock()
	maxActive := store.maxActive
	store.mu.Unlock()
	if maxActive != 1 {
		t.Fatalf("Store.Save concurrency = %d, want max active 1", maxActive)
	}
	st, ok := store.state("example/kb")
	if !ok {
		t.Fatal("persisted state missing")
	}
	if st.nextSeq != 3 || len(st.pending) != 2 || st.pending[1].seq != 2 {
		t.Fatalf("last persisted state = nextSeq=%d pending=%+v, want the newer state nextSeq=3 pending=[1 2]", st.nextSeq, st.pending)
	}

	// Reloading from the store after a restart must replay the newer event too.
	restarted := New(store)
	defer restarted.Close()
	rec := &recorder{}
	if err := restarted.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec)); err != nil {
		t.Fatalf("restart Subscribe() error = %v", err)
	}
	waitFor(t, "restarted replay", func() bool { return rec.count() == 2 })
	events := rec.snapshot()
	if int(events[0].params["n"].(float64)) != 1 || int(events[1].params["n"].(float64)) != 2 {
		t.Fatalf("replayed events = %+v, want n=1 then n=2", events)
	}
	waitFor(t, "restarted offset", func() bool {
		st, ok := store.state("example/kb")
		return ok && st.delivered == 2 && st.nextSeq == 3 && len(st.pending) == 0
	})
}

// Overflow while an event is in flight drops only waiting events. Acknowledging
// the in-flight event before and after further publishes and overflows keeps
// exact ack semantics, bounded queue memory and no false gap for delivered
// sequences.
func TestOverflowDuringInFlightDeliveryPreservesAckAndGap(t *testing.T) {
	topic := HostTopics()[0]
	store := NewMemoryStore()
	rec := &recorder{}
	gates := map[string]chan struct{}{
		"e1": make(chan struct{}),
		"e5": make(chan struct{}),
	}
	started := make(chan string, 2)
	notify := func(ctx context.Context, event string, params map[string]any) error {
		if event == "event."+topic {
			if tag, _ := params["tag"].(string); tag != "" {
				if gate, ok := gates[tag]; ok {
					started <- tag
					select {
					case <-gate:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
			}
		}
		return rec.record(ctx, event, params)
	}
	bus := New(store)
	defer bus.Close()
	sub := NewSubscriber("example/kb", "example", []string{topic}, notify).WithDurable().WithQueue(2)
	if err := bus.Subscribe(t.Context(), sub); err != nil {
		t.Fatal(err)
	}
	waitStarted := func(want string) {
		t.Helper()
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("started delivery = %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("delivery %s did not start", want)
		}
	}
	type subSnapshot struct {
		delivered uint64
		waiting   int
		inflight  uint64
		nextSeq   uint64
		gap       *GapError
	}
	snapshot := func() subSnapshot {
		bus.mu.Lock()
		s := bus.subs["example/kb"]
		bus.mu.Unlock()
		if s == nil {
			t.Fatal("subscription missing")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		var inflight uint64
		if s.inflight != nil {
			inflight = s.inflight.seq
		}
		return subSnapshot{delivered: s.delivered, waiting: len(s.pending), inflight: inflight, nextSeq: s.nextSeq, gap: s.gap.clone()}
	}

	// Phase 1: e1 is in flight; e2 fills the queue; e3,e4 overflow it.
	bus.Publish(topic, map[string]any{"tag": "e1"})
	waitStarted("e1")
	for i := 2; i <= 4; i++ {
		bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
	}
	snap := snapshot()
	if snap.delivered != 0 || snap.waiting != 1 || snap.inflight != 1 || snap.nextSeq != 5 {
		t.Fatalf("phase 1 state = %+v, want delivered 0, waiting 1, in-flight 1, nextSeq 5", snap)
	}
	if snap.gap == nil || snap.gap.From() != 2 || snap.gap.To() != 3 {
		t.Fatalf("phase 1 gap = %+v, want 2..3", snap.gap)
	}
	st, ok := store.state("example/kb")
	if !ok || st.nextSeq != 5 || st.delivered != 0 || st.floor != 3 || len(st.pending) != 2 {
		t.Fatalf("phase 1 persisted state = %+v ok=%v, want nextSeq 5 delivered 0 floor 3 pending 2", st, ok)
	}
	if st.pending[0].seq != 1 || st.pending[1].seq != 4 {
		t.Fatalf("phase 1 persisted pending = %+v, want sequences [1 4] with in-flight head retained", st.pending)
	}
	close(gates["e1"])
	waitFor(t, "phase 1 acknowledgement and gap", func() bool {
		snap := snapshot()
		return snap.delivered == 4 && snap.waiting == 0 && snap.inflight == 0 && snap.nextSeq == 5
	})
	waitFor(t, "phase 1 recorded events", func() bool { return rec.count() == 3 })

	// Phase 2: e5 is in flight after the earlier ack; e6 fills the queue; e7,e8 overflow it.
	bus.Publish(topic, map[string]any{"tag": "e5"})
	waitStarted("e5")
	for i := 6; i <= 8; i++ {
		bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
	}
	snap = snapshot()
	if snap.delivered != 4 || snap.waiting != 1 || snap.inflight != 5 || snap.nextSeq != 9 {
		t.Fatalf("phase 2 state = %+v, want delivered 4, waiting 1, in-flight 5, nextSeq 9", snap)
	}
	if snap.gap == nil || snap.gap.From() != 6 || snap.gap.To() != 7 {
		t.Fatalf("phase 2 gap = %+v, want 6..7", snap.gap)
	}
	st, ok = store.state("example/kb")
	if !ok || st.nextSeq != 9 || st.delivered != 4 || st.floor != 7 || len(st.pending) != 2 {
		t.Fatalf("phase 2 persisted state = %+v ok=%v, want nextSeq 9 delivered 4 floor 7 pending 2", st, ok)
	}
	if st.pending[0].seq != 5 || st.pending[1].seq != 8 {
		t.Fatalf("phase 2 persisted pending = %+v, want sequences [5 8] with in-flight head retained", st.pending)
	}
	close(gates["e5"])
	waitFor(t, "phase 2 acknowledgement and gap", func() bool {
		snap := snapshot()
		return snap.delivered == 8 && snap.waiting == 0 && snap.inflight == 0 && snap.nextSeq == 9
	})
	waitFor(t, "phase 2 recorded events", func() bool { return rec.count() == 6 })

	type wantEvent struct {
		event    string
		tag      string
		from, to int
	}
	wants := []wantEvent{
		{event: "event." + topic, tag: "e1"},
		{event: "event.gap", from: 2, to: 3},
		{event: "event." + topic, tag: "e4"},
		{event: "event." + topic, tag: "e5"},
		{event: "event.gap", from: 6, to: 7},
		{event: "event." + topic, tag: "e8"},
	}
	events := rec.snapshot()
	if len(events) != len(wants) {
		t.Fatalf("recorded events = %d, want %d: %+v", len(events), len(wants), events)
	}
	for i, want := range wants {
		got := events[i]
		if got.event != want.event {
			t.Fatalf("event %d = %q, want %q", i, got.event, want.event)
		}
		if want.event == "event.gap" {
			if got.params["from"] != want.from || got.params["to"] != want.to {
				t.Fatalf("gap event %d = %v, want %d..%d", i, got.params, want.from, want.to)
			}
			if (want.from <= 1 && 1 <= want.to) || (want.from <= 5 && 5 <= want.to) {
				t.Fatalf("gap %d..%d falsely covers an in-flight delivered sequence", want.from, want.to)
			}
		} else if got.params["tag"] != want.tag {
			t.Fatalf("event %d tag = %v, want %s", i, got.params["tag"], want.tag)
		}
	}
	st, _ = store.state("example/kb")
	if st.delivered != 8 || st.nextSeq != 9 || st.floor != 7 || len(st.pending) != 0 {
		t.Fatalf("final persisted state = delivered=%d nextSeq=%d floor=%d pending=%d, want 8 9 7 0",
			st.delivered, st.nextSeq, st.floor, len(st.pending))
	}
}

// Overflow while an event is in flight survives a restart without turning the
// in-flight sequence into a false gap: the persisted head is delivered before
// the gap that follows it.
func TestInFlightOverflowSurvivesRestartWithoutFalseGap(t *testing.T) {
	topic := HostTopics()[0]
	store := NewMemoryStore()
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	notify := func(ctx context.Context, event string, params map[string]any) error {
		if event == "event."+topic && params["tag"] == "e1" {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-gate:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	bus := New(store)
	if err := bus.Subscribe(t.Context(), NewSubscriber("example/kb", "example", []string{topic}, notify).WithDurable().WithQueue(2)); err != nil {
		t.Fatal(err)
	}
	bus.Publish(topic, map[string]any{"tag": "e1"})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight delivery did not start")
	}
	for i := 2; i <= 4; i++ {
		bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
	}
	bus.Close()

	st, ok := store.state("example/kb")
	if !ok || st.delivered != 0 || st.floor != 3 || st.nextSeq != 5 || len(st.pending) != 2 {
		t.Fatalf("persisted state after close = %+v ok=%v, want delivered 0 floor 3 nextSeq 5 pending 2", st, ok)
	}
	if st.pending[0].seq != 1 || st.pending[1].seq != 4 {
		t.Fatalf("persisted pending = %+v, want sequences [1 4]", st.pending)
	}

	rec := &recorder{}
	restarted := New(store)
	defer restarted.Close()
	err := restarted.Subscribe(t.Context(), NewSubscriber("example/kb", "example", []string{topic}, rec.record).WithDurable().WithQueue(2))
	if !errors.Is(err, ErrGap) {
		t.Fatalf("restart Subscribe() error = %v, want ErrGap", err)
	}
	var gap *GapError
	if !errors.As(err, &gap) || gap.From() != 2 || gap.To() != 3 {
		t.Fatalf("restart gap = %+v, want 2..3 with in-flight sequence 1 retained", gap)
	}
	waitFor(t, "restart replay", func() bool { return rec.count() == 3 })
	events := rec.snapshot()
	if events[0].event != "event."+topic || events[0].params["tag"] != "e1" {
		t.Fatalf("first replayed event = %+v, want e1", events[0])
	}
	if events[1].event != "event.gap" || events[1].params["from"] != 2 || events[1].params["to"] != 3 {
		t.Fatalf("second replayed event = %+v, want gap 2..3", events[1])
	}
	if events[2].params["tag"] != "e4" {
		t.Fatalf("retained replayed event = %+v, want e4", events[2])
	}
	waitFor(t, "restart final offset", func() bool {
		st, ok := store.state("example/kb")
		return ok && st.delivered == 4 && st.nextSeq == 5 && st.floor == 3 && len(st.pending) == 0
	})
}

// assertCoverage checks that every sequence in from..to is accounted for
// exactly once by event.gap ranges and delivered event tags eN.
func assertCoverage(t *testing.T, events []captured, topic string, from, to int) {
	t.Helper()
	covered := map[int]int{}
	for _, ev := range events {
		switch ev.event {
		case "event.gap":
			gapFrom, _ := ev.params["from"].(int)
			gapTo, _ := ev.params["to"].(int)
			for seq := gapFrom; seq <= gapTo; seq++ {
				covered[seq]++
			}
		case "event." + topic:
			tag, _ := ev.params["tag"].(string)
			var seq int
			if _, err := fmt.Sscanf(tag, "e%d", &seq); err != nil {
				t.Fatalf("unexpected event tag %q", tag)
			}
			covered[seq]++
		default:
			t.Fatalf("unexpected event %q", ev.event)
		}
	}
	for seq := from; seq <= to; seq++ {
		if covered[seq] != 1 {
			t.Fatalf("sequence %d covered %d times in range %d..%d, want exactly once: %+v",
				seq, covered[seq], from, to, events)
		}
	}
}

func cloneMemoryStore(src *MemoryStore) *MemoryStore {
	src.mu.Lock()
	defer src.mu.Unlock()
	dst := NewMemoryStore()
	for id, st := range src.states {
		dst.states[id] = cloneSubscription(st)
	}
	return dst
}

// gatedSaveStore blocks a chosen Save call until released, so a later save can
// wait on the bus save lock while Close cancels the worker.
type gatedSaveStore struct {
	mu           sync.Mutex
	states       map[string]Subscription
	calls        int
	blockCall    int
	blockEntered chan struct{}
	releaseBlock chan struct{}
}

func newGatedSaveStore(blockCall int) *gatedSaveStore {
	return &gatedSaveStore{
		states:       map[string]Subscription{},
		blockCall:    blockCall,
		blockEntered: make(chan struct{}),
		releaseBlock: make(chan struct{}),
	}
}

func (s *gatedSaveStore) Load(context.Context) ([]Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Subscription, 0, len(s.states))
	for _, st := range s.states {
		out = append(out, cloneSubscription(st))
	}
	return out, nil
}

func (s *gatedSaveStore) Save(_ context.Context, sub Subscription) error {
	s.mu.Lock()
	s.calls++
	call := s.calls
	s.mu.Unlock()
	if call == s.blockCall {
		close(s.blockEntered)
		<-s.releaseBlock
	}
	s.mu.Lock()
	s.states[sub.id] = cloneSubscription(sub)
	s.mu.Unlock()
	return nil
}

func (s *gatedSaveStore) Delete(context.Context, string) error { return nil }

func (s *gatedSaveStore) state(id string) (Subscription, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[id]
	return cloneSubscription(st), ok
}

// A Publish that already passed the closed checks waits on the slow Save lock
// while Close cancels the worker. The unacknowledged in-flight head must stay
// in the persisted queue, with and without earlier overflow drops.
func TestCloseDuringBlockedPublishSaveKeepsInflightHead(t *testing.T) {
	topic := HostTopics()[0]
	cases := []struct {
		name       string
		capacity   int
		wantFloor  uint64
		wantGap    bool
		wantGapTo  uint64
		wantEvents int
	}{
		{name: "no-drop", capacity: 4, wantFloor: 0, wantEvents: 4},
		{name: "with-drop", capacity: 3, wantFloor: 2, wantGap: true, wantGapTo: 2, wantEvents: 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newGatedSaveStore(4)
			notifyStarted := make(chan struct{}, 1)
			notify := func(ctx context.Context, event string, params map[string]any) error {
				if event == "event."+topic && params["tag"] == "e1" {
					select {
					case notifyStarted <- struct{}{}:
					default:
					}
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			}
			bus := New(store)
			if err := bus.Subscribe(t.Context(), NewSubscriber("example/kb", "example", []string{topic}, notify).WithDurable().WithQueue(tc.capacity)); err != nil {
				t.Fatal(err)
			}
			bus.Publish(topic, map[string]any{"tag": "e1"})
			select {
			case <-notifyStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("e1 did not enter notify")
			}
			bus.Publish(topic, map[string]any{"tag": "e2"})
			e3Done := make(chan struct{})
			go func() {
				bus.Publish(topic, map[string]any{"tag": "e3"})
				close(e3Done)
			}()
			select {
			case <-store.blockEntered:
			case <-time.After(5 * time.Second):
				t.Fatal("blocked Save did not start")
			}
			e4Done := make(chan struct{})
			go func() {
				bus.Publish(topic, map[string]any{"tag": "e4"})
				close(e4Done)
			}()
			waitFor(t, "e4 enqueued behind the blocked save", func() bool {
				bus.mu.Lock()
				s := bus.subs["example/kb"]
				bus.mu.Unlock()
				if s == nil {
					return false
				}
				s.mu.Lock()
				defer s.mu.Unlock()
				return s.nextSeq == 5
			})
			bus.Close()
			close(store.releaseBlock)
			select {
			case <-e3Done:
			case <-time.After(5 * time.Second):
				t.Fatal("e3 publish did not finish")
			}
			select {
			case <-e4Done:
			case <-time.After(5 * time.Second):
				t.Fatal("e4 publish did not finish")
			}

			st, ok := store.state("example/kb")
			if !ok {
				t.Fatal("persisted state missing")
			}
			if st.delivered != 0 || st.floor != tc.wantFloor || st.nextSeq != 5 {
				t.Fatalf("persisted state = delivered %d floor %d nextSeq %d, want 0 %d 5",
					st.delivered, st.floor, st.nextSeq, tc.wantFloor)
			}
			foundHead := false
			for _, rec := range st.pending {
				if rec.seq == 1 {
					foundHead = true
				}
			}
			if !foundHead {
				t.Fatalf("persisted pending = %+v, missing unacknowledged in-flight seq 1", st.pending)
			}

			rec := &recorder{}
			restarted := New(store)
			defer restarted.Close()
			err := restarted.Subscribe(t.Context(), NewSubscriber("example/kb", "example", []string{topic}, rec.record).WithDurable().WithQueue(tc.capacity))
			if tc.wantGap {
				if !errors.Is(err, ErrGap) {
					t.Fatalf("restart Subscribe() error = %v, want ErrGap", err)
				}
				var gap *GapError
				if !errors.As(err, &gap) || gap.From() != 2 || gap.To() != tc.wantGapTo {
					t.Fatalf("restart gap = %+v, want 2..%d", gap, tc.wantGapTo)
				}
			} else if err != nil {
				t.Fatalf("restart Subscribe() error = %v", err)
			}
			waitFor(t, "restart replay", func() bool { return rec.count() == tc.wantEvents })
			events := rec.snapshot()
			if events[0].event != "event."+topic || events[0].params["tag"] != "e1" {
				t.Fatalf("first replayed event = %+v, want e1 payload", events[0])
			}
			assertCoverage(t, events, topic, 1, 4)
			waitFor(t, "restart final offset", func() bool {
				st, ok := store.state("example/kb")
				return ok && st.delivered == 4 && st.nextSeq == 5 && len(st.pending) == 0
			})
		})
	}
}

// Overflow during a blocked gap delivery widens the gap past the range being
// delivered. The partial acknowledgement keeps the widened remainder, and a
// restart before and after the partial acknowledgement resumes without
// duplicating or dropping a sequence.
func TestPartialAckGapKeepsWidenedRemainderAcrossRestart(t *testing.T) {
	topic := HostTopics()[0]
	store := NewMemoryStore()
	rec := &recorder{}
	e1Started := make(chan struct{}, 1)
	releaseE1 := make(chan struct{})
	firstGapStarted := make(chan struct{}, 1)
	releaseFirstGap := make(chan struct{})
	secondGapStarted := make(chan struct{}, 1)
	releaseSecondGap := make(chan struct{})
	notify := func(ctx context.Context, event string, params map[string]any) error {
		switch event {
		case "event." + topic:
			if params["tag"] == "e1" {
				e1Started <- struct{}{}
				select {
				case <-releaseE1:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		case "event.gap":
			from, _ := params["from"].(int)
			to, _ := params["to"].(int)
			switch {
			case from == 2 && to == 4:
				firstGapStarted <- struct{}{}
				select {
				case <-releaseFirstGap:
				case <-ctx.Done():
					return ctx.Err()
				}
			case from == 5 && to == 6:
				secondGapStarted <- struct{}{}
				select {
				case <-releaseSecondGap:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		return rec.record(ctx, event, params)
	}
	bus := New(store)
	defer bus.Close()
	if err := bus.Subscribe(t.Context(), NewSubscriber("example/kb", "example", []string{topic}, notify).WithDurable().WithQueue(4)); err != nil {
		t.Fatal(err)
	}
	bus.Publish(topic, map[string]any{"tag": "e1"})
	select {
	case <-e1Started:
	case <-time.After(5 * time.Second):
		t.Fatal("e1 did not start")
	}
	for i := 2; i <= 7; i++ {
		bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
	}
	close(releaseE1)
	select {
	case <-firstGapStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first gap 2..4 did not start")
	}
	// The first gap 2..4 is blocked; overflow drops 5 and 6 and widens it to 2..6.
	for i := 8; i <= 10; i++ {
		bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
	}
	bus.mu.Lock()
	s := bus.subs["example/kb"]
	bus.mu.Unlock()
	if s == nil {
		t.Fatal("subscription missing")
	}
	s.mu.Lock()
	gap := s.gap.clone()
	delivered, waiting, nextSeq := s.delivered, len(s.pending), s.nextSeq
	s.mu.Unlock()
	if gap == nil || gap.From() != 2 || gap.To() != 6 {
		t.Fatalf("widened gap = %+v, want 2..6", gap)
	}
	if delivered != 1 || waiting != 4 || nextSeq != 11 {
		t.Fatalf("in-memory state = delivered %d waiting %d nextSeq %d, want 1 4 11", delivered, waiting, nextSeq)
	}
	st, ok := store.state("example/kb")
	if !ok || st.delivered != 1 || st.floor != 6 || st.nextSeq != 11 || len(st.pending) != 4 {
		t.Fatalf("persisted state before partial ackGap = %+v ok=%v, want delivered 1 floor 6 nextSeq 11 pending 4", st, ok)
	}

	// Restart before the partial ackGap: replay the full widened gap 2..6, then e7..e10.
	recBefore := &recorder{}
	restartedBefore := New(cloneMemoryStore(store))
	err := restartedBefore.Subscribe(t.Context(), NewSubscriber("example/kb", "example", []string{topic}, recBefore.record).WithDurable().WithQueue(4))
	if !errors.Is(err, ErrGap) {
		t.Fatalf("restart before partial ackGap Subscribe() error = %v, want ErrGap", err)
	}
	var gapErr *GapError
	if !errors.As(err, &gapErr) || gapErr.From() != 2 || gapErr.To() != 6 {
		t.Fatalf("restart before partial ackGap gap = %+v, want 2..6", gapErr)
	}
	waitFor(t, "restart before partial ackGap replay", func() bool { return recBefore.count() == 5 })
	restartedBefore.Close()
	eventsBefore := recBefore.snapshot()
	if eventsBefore[0].event != "event.gap" || eventsBefore[0].params["from"] != 2 || eventsBefore[0].params["to"] != 6 {
		t.Fatalf("first event before partial ackGap restart = %+v, want gap 2..6", eventsBefore[0])
	}
	assertCoverage(t, eventsBefore, topic, 2, 10)

	// Release the blocked 2..4 gap; ackGap(4) must keep the widened remainder 5..6.
	close(releaseFirstGap)
	select {
	case <-secondGapStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("second gap 5..6 did not start")
	}
	st, ok = store.state("example/kb")
	if !ok || st.delivered != 4 || st.floor != 6 || st.nextSeq != 11 || len(st.pending) != 4 {
		t.Fatalf("persisted state after partial ackGap = %+v ok=%v, want delivered 4 floor 6 nextSeq 11 pending 4", st, ok)
	}

	// Restart after the partial ackGap: replay only the remainder 5..6, then e7..e10.
	recAfter := &recorder{}
	restartedAfter := New(cloneMemoryStore(store))
	err = restartedAfter.Subscribe(t.Context(), NewSubscriber("example/kb", "example", []string{topic}, recAfter.record).WithDurable().WithQueue(4))
	if !errors.Is(err, ErrGap) {
		t.Fatalf("restart after partial ackGap Subscribe() error = %v, want ErrGap", err)
	}
	gapErr = nil
	if !errors.As(err, &gapErr) || gapErr.From() != 5 || gapErr.To() != 6 {
		t.Fatalf("restart after partial ackGap gap = %+v, want 5..6", gapErr)
	}
	waitFor(t, "restart after partial ackGap replay", func() bool { return recAfter.count() == 5 })
	restartedAfter.Close()
	eventsAfter := recAfter.snapshot()
	if eventsAfter[0].event != "event.gap" || eventsAfter[0].params["from"] != 5 || eventsAfter[0].params["to"] != 6 {
		t.Fatalf("first event after partial ackGap restart = %+v, want gap 5..6", eventsAfter[0])
	}
	assertCoverage(t, eventsAfter, topic, 5, 10)

	close(releaseSecondGap)
	waitFor(t, "original final offset", func() bool {
		st, ok := store.state("example/kb")
		return ok && st.delivered == 10 && st.nextSeq == 11 && st.floor == 6 && len(st.pending) == 0
	})
	waitFor(t, "original recorded events", func() bool { return rec.count() == 7 })
	events := rec.snapshot()
	type gapRange struct{ from, to int }
	var gaps []gapRange
	var tags []int
	for _, ev := range events {
		if ev.event == "event.gap" {
			from, _ := ev.params["from"].(int)
			to, _ := ev.params["to"].(int)
			gaps = append(gaps, gapRange{from, to})
			continue
		}
		tag, _ := ev.params["tag"].(string)
		var seq int
		if _, err := fmt.Sscanf(tag, "e%d", &seq); err != nil {
			t.Fatalf("unexpected event tag %q", tag)
		}
		tags = append(tags, seq)
	}
	if len(gaps) != 2 || gaps[0] != (gapRange{2, 4}) || gaps[1] != (gapRange{5, 6}) {
		t.Fatalf("delivered gaps = %+v, want [2..4 5..6]", gaps)
	}
	wantTags := []int{1, 7, 8, 9, 10}
	if !reflect.DeepEqual(tags, wantTags) {
		t.Fatalf("delivered tags = %v, want %v", tags, wantTags)
	}
	assertCoverage(t, events, topic, 1, 10)
}

// startupGate is one deterministic gate on a store call. The call closes
// entered and waits for release, with no timers involved.
type startupGate struct {
	entered chan struct{}
	release chan struct{}
}

func newStartupGate() *startupGate {
	return &startupGate{entered: make(chan struct{}), release: make(chan struct{})}
}

// startupGateStore blocks the next Load or chosen Save calls until the test
// releases them, and can fail the next Load or one Save call. Every gate and
// failure is one-shot so a retry with the same ID runs without extra setup.
type startupGateStore struct {
	mu      sync.Mutex
	states  map[string]Subscription
	loads   int
	saves   int
	active  int
	maxSave int

	loadGate     *startupGate
	loadErr      error
	saveGates    map[int]*startupGate
	failSaveCall int
	saveErr      error
}

func newStartupGateStore() *startupGateStore {
	return &startupGateStore{states: map[string]Subscription{}, saveGates: map[int]*startupGate{}}
}

func (s *startupGateStore) seed(st Subscription) {
	s.mu.Lock()
	s.states[st.id] = cloneSubscription(st)
	s.mu.Unlock()
}

func (s *startupGateStore) blockLoad() *startupGate {
	g := newStartupGate()
	s.mu.Lock()
	s.loadGate = g
	s.mu.Unlock()
	return g
}

func (s *startupGateStore) failLoad(err error) {
	s.mu.Lock()
	s.loadErr = err
	s.mu.Unlock()
}

func (s *startupGateStore) blockSave(call int) *startupGate {
	g := newStartupGate()
	s.mu.Lock()
	s.saveGates[call] = g
	s.mu.Unlock()
	return g
}

func (s *startupGateStore) failSave(call int, err error) {
	s.mu.Lock()
	s.failSaveCall = call
	s.saveErr = err
	s.mu.Unlock()
}

func (s *startupGateStore) Load(context.Context) ([]Subscription, error) {
	s.mu.Lock()
	s.loads++
	gate := s.loadGate
	s.loadGate = nil
	err := s.loadErr
	s.loadErr = nil
	s.mu.Unlock()
	if gate != nil {
		close(gate.entered)
		<-gate.release
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Subscription, 0, len(s.states))
	for _, st := range s.states {
		out = append(out, cloneSubscription(st))
	}
	return out, nil
}

func (s *startupGateStore) Save(_ context.Context, sub Subscription) error {
	s.mu.Lock()
	s.saves++
	call := s.saves
	gate := s.saveGates[call]
	delete(s.saveGates, call)
	fail := call == s.failSaveCall
	err := s.saveErr
	if fail {
		s.failSaveCall = 0
		s.saveErr = nil
	}
	s.active++
	if s.active > s.maxSave {
		s.maxSave = s.active
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}()
	if gate != nil {
		close(gate.entered)
		<-gate.release
	}
	if fail {
		return err
	}
	s.mu.Lock()
	s.states[sub.id] = cloneSubscription(sub)
	s.mu.Unlock()
	return nil
}

func (s *startupGateStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	delete(s.states, id)
	s.mu.Unlock()
	return nil
}

func (s *startupGateStore) state(id string) (Subscription, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[id]
	return cloneSubscription(st), ok
}

func (s *startupGateStore) maxSaveConcurrency() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxSave
}

func awaitSignal(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func awaitErr(t *testing.T, what string, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return nil
	}
}

func startupTag(t *testing.T, rec Record) string {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.payload, &payload); err != nil {
		t.Fatalf("record payload %s: %v", rec.payload, err)
	}
	tag, _ := payload["tag"].(string)
	return tag
}

func gatedStartupRecorder(started chan<- struct{}, release <-chan struct{}) *recorder {
	return &recorder{notify: func(ctx context.Context, _ string, _ map[string]any) error {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
}

// A Publish that lands while Subscribe is blocked in Store.Load must be
// recorded after any restored state with the restored nextSeq, persisted, and
// delivered once the worker starts.
func TestSubscribeRecordsPublishesDuringLoad(t *testing.T) {
	topic := HostTopics()[0]

	t.Run("fresh", func(t *testing.T) {
		store := newStartupGateStore()
		loadGate := store.blockLoad()
		releaseNotify := make(chan struct{})
		notifyStarted := make(chan struct{}, 1)
		rec := gatedStartupRecorder(notifyStarted, releaseNotify)
		bus := New(store)
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec))
		}()
		awaitSignal(t, "Load to start", loadGate.entered)

		pubDone := make(chan struct{})
		go func() {
			bus.Publish(topic, map[string]any{"tag": "during-load"})
			close(pubDone)
		}()
		awaitSignal(t, "Publish during Load to return", pubDone)
		close(loadGate.release)
		if err := awaitErr(t, "Subscribe", subErr); err != nil {
			t.Fatalf("Subscribe() error = %v", err)
		}
		awaitSignal(t, "first delivery to start", notifyStarted)

		st, ok := store.state("example/kb")
		if !ok || st.nextSeq != 2 || st.delivered != 0 || len(st.pending) != 1 {
			t.Fatalf("persisted state = %+v ok=%v, want nextSeq 2 delivered 0 pending 1", st, ok)
		}
		if st.pending[0].seq != 1 || startupTag(t, st.pending[0]) != "during-load" {
			t.Fatalf("persisted pending = %+v, want seq 1 during-load", st.pending[0])
		}
		close(releaseNotify)
		waitFor(t, "delivery of the event published during Load", func() bool { return rec.count() == 1 })
		got := rec.snapshot()
		if got[0].event != "event."+topic || got[0].params["tag"] != "during-load" {
			t.Fatalf("delivery = %+v, want event.%s during-load", got[0], topic)
		}
		waitFor(t, "final offset", func() bool {
			st, ok := store.state("example/kb")
			return ok && st.delivered == 1 && st.nextSeq == 2 && len(st.pending) == 0
		})
		bus.Close()
	})

	t.Run("restart", func(t *testing.T) {
		store := newStartupGateStore()
		store.seed(Subscription{
			id: "example/kb", extension: "example", topics: []string{topic}, durable: true,
			nextSeq: 5, delivered: 2,
			pending: []Record{
				{seq: 3, topic: topic, payload: json.RawMessage(`{"tag":"restored-3"}`), at: time.Unix(1, 0).UTC()},
				{seq: 4, topic: topic, payload: json.RawMessage(`{"tag":"restored-4"}`), at: time.Unix(2, 0).UTC()},
			},
		})
		loadGate := store.blockLoad()
		releaseNotify := make(chan struct{})
		notifyStarted := make(chan struct{}, 1)
		rec := gatedStartupRecorder(notifyStarted, releaseNotify)
		bus := New(store)
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec))
		}()
		awaitSignal(t, "Load to start", loadGate.entered)

		pubDone := make(chan struct{})
		go func() {
			bus.Publish(topic, map[string]any{"tag": "during-load"})
			close(pubDone)
		}()
		awaitSignal(t, "Publish during Load to return", pubDone)
		close(loadGate.release)
		if err := awaitErr(t, "Subscribe", subErr); err != nil {
			t.Fatalf("Subscribe() error = %v", err)
		}
		awaitSignal(t, "first delivery to start", notifyStarted)

		st, ok := store.state("example/kb")
		if !ok || st.nextSeq != 6 || st.delivered != 2 || len(st.pending) != 3 {
			t.Fatalf("persisted state = %+v ok=%v, want nextSeq 6 delivered 2 pending 3", st, ok)
		}
		wantPending := []struct {
			seq uint64
			tag string
		}{{3, "restored-3"}, {4, "restored-4"}, {5, "during-load"}}
		for i, want := range wantPending {
			if st.pending[i].seq != want.seq || startupTag(t, st.pending[i]) != want.tag {
				t.Fatalf("persisted pending[%d] = seq %d tag %q, want seq %d tag %q",
					i, st.pending[i].seq, startupTag(t, st.pending[i]), want.seq, want.tag)
			}
		}
		close(releaseNotify)
		waitFor(t, "restored and new deliveries", func() bool { return rec.count() == 3 })
		got := rec.snapshot()
		wantTags := []string{"restored-3", "restored-4", "during-load"}
		for i, want := range wantTags {
			if got[i].event != "event."+topic || got[i].params["tag"] != want {
				t.Fatalf("delivery %d = %+v, want tag %s", i, got[i], want)
			}
		}
		waitFor(t, "final offset", func() bool {
			st, ok := store.state("example/kb")
			return ok && st.delivered == 5 && st.nextSeq == 6 && len(st.pending) == 0
		})
		bus.Close()
	})
}

// A Publish that lands while Subscribe is blocked in the initial Store.Save
// must be recorded after the restored state, persisted without stale overwrite,
// and delivered once the worker starts.
func TestSubscribeRecordsPublishesDuringInitialSave(t *testing.T) {
	topic := HostTopics()[0]

	t.Run("fresh", func(t *testing.T) {
		store := newStartupGateStore()
		saveGate := store.blockSave(1)
		releaseNotify := make(chan struct{})
		notifyStarted := make(chan struct{}, 1)
		rec := gatedStartupRecorder(notifyStarted, releaseNotify)
		bus := New(store)
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec))
		}()
		awaitSignal(t, "initial Save to start", saveGate.entered)

		pubDone := make(chan struct{})
		go func() {
			bus.Publish(topic, map[string]any{"tag": "during-save"})
			close(pubDone)
		}()
		awaitSignal(t, "Publish during Save to return", pubDone)
		close(saveGate.release)
		if err := awaitErr(t, "Subscribe", subErr); err != nil {
			t.Fatalf("Subscribe() error = %v", err)
		}
		awaitSignal(t, "first delivery to start", notifyStarted)

		st, ok := store.state("example/kb")
		if !ok || st.nextSeq != 2 || st.delivered != 0 || len(st.pending) != 1 {
			t.Fatalf("persisted state = %+v ok=%v, want nextSeq 2 delivered 0 pending 1", st, ok)
		}
		if st.pending[0].seq != 1 || startupTag(t, st.pending[0]) != "during-save" {
			t.Fatalf("persisted pending = %+v, want seq 1 during-save", st.pending[0])
		}
		if got := store.maxSaveConcurrency(); got != 1 {
			t.Fatalf("Store.Save concurrency = %d, want 1", got)
		}
		close(releaseNotify)
		waitFor(t, "delivery of the event published during Save", func() bool { return rec.count() == 1 })
		got := rec.snapshot()
		if got[0].event != "event."+topic || got[0].params["tag"] != "during-save" {
			t.Fatalf("delivery = %+v, want event.%s during-save", got[0], topic)
		}
		waitFor(t, "final offset", func() bool {
			st, ok := store.state("example/kb")
			return ok && st.delivered == 1 && st.nextSeq == 2 && len(st.pending) == 0
		})
		bus.Close()
	})

	t.Run("restart", func(t *testing.T) {
		store := newStartupGateStore()
		store.seed(Subscription{
			id: "example/kb", extension: "example", topics: []string{topic}, durable: true,
			nextSeq: 4, delivered: 1,
			pending: []Record{
				{seq: 2, topic: topic, payload: json.RawMessage(`{"tag":"restored-2"}`), at: time.Unix(1, 0).UTC()},
				{seq: 3, topic: topic, payload: json.RawMessage(`{"tag":"restored-3"}`), at: time.Unix(2, 0).UTC()},
			},
		})
		saveGate := store.blockSave(1)
		releaseNotify := make(chan struct{})
		notifyStarted := make(chan struct{}, 1)
		rec := gatedStartupRecorder(notifyStarted, releaseNotify)
		bus := New(store)
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec))
		}()
		awaitSignal(t, "initial Save to start", saveGate.entered)

		pubDone := make(chan struct{})
		go func() {
			bus.Publish(topic, map[string]any{"tag": "during-save"})
			close(pubDone)
		}()
		awaitSignal(t, "Publish during Save to return", pubDone)
		close(saveGate.release)
		if err := awaitErr(t, "Subscribe", subErr); err != nil {
			t.Fatalf("Subscribe() error = %v", err)
		}
		awaitSignal(t, "first delivery to start", notifyStarted)

		st, ok := store.state("example/kb")
		if !ok || st.nextSeq != 5 || st.delivered != 1 || len(st.pending) != 3 {
			t.Fatalf("persisted state = %+v ok=%v, want nextSeq 5 delivered 1 pending 3", st, ok)
		}
		wantPending := []struct {
			seq uint64
			tag string
		}{{2, "restored-2"}, {3, "restored-3"}, {4, "during-save"}}
		for i, want := range wantPending {
			if st.pending[i].seq != want.seq || startupTag(t, st.pending[i]) != want.tag {
				t.Fatalf("persisted pending[%d] = seq %d tag %q, want seq %d tag %q",
					i, st.pending[i].seq, startupTag(t, st.pending[i]), want.seq, want.tag)
			}
		}
		if got := store.maxSaveConcurrency(); got != 1 {
			t.Fatalf("Store.Save concurrency = %d, want 1", got)
		}
		close(releaseNotify)
		waitFor(t, "restored and new deliveries", func() bool { return rec.count() == 3 })
		got := rec.snapshot()
		wantTags := []string{"restored-2", "restored-3", "during-save"}
		for i, want := range wantTags {
			if got[i].event != "event."+topic || got[i].params["tag"] != want {
				t.Fatalf("delivery %d = %+v, want tag %s", i, got[i], want)
			}
		}
		waitFor(t, "final offset", func() bool {
			st, ok := store.state("example/kb")
			return ok && st.delivered == 4 && st.nextSeq == 5 && len(st.pending) == 0
		})
		bus.Close()
	})
}

// A failed startup rolls back cleanly while a concurrent Publish is in flight:
// Subscribe returns the store error, Publish does not block, no half-registered
// subscription remains, and a later Subscribe with the same ID succeeds.
func TestSubscribeRollbackOnStartupFailure(t *testing.T) {
	topic := HostTopics()[0]
	sentinel := errors.New("startup store failure")

	t.Run("load error", func(t *testing.T) {
		store := newStartupGateStore()
		loadGate := store.blockLoad()
		store.failLoad(sentinel)
		bus := New(store)
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, &recorder{}))
		}()
		awaitSignal(t, "Load to start", loadGate.entered)
		pubDone := make(chan struct{})
		go func() {
			bus.Publish(topic, map[string]any{"tag": "during-failed-load"})
			close(pubDone)
		}()
		awaitSignal(t, "Publish during failing Load to return", pubDone)
		close(loadGate.release)
		if err := awaitErr(t, "Subscribe", subErr); !errors.Is(err, sentinel) {
			t.Fatalf("Subscribe() error = %v, want %v", err, sentinel)
		}
		if got := bus.DurableSubscriptions(); got != 0 {
			t.Fatalf("DurableSubscriptions() = %d after failed Load, want 0", got)
		}
		bus.mu.Lock()
		starting := len(bus.starting)
		bus.mu.Unlock()
		if starting != 0 {
			t.Fatalf("starting entries = %d after failed Load, want 0", starting)
		}

		rec := &recorder{}
		if err := bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec)); err != nil {
			t.Fatalf("Subscribe() after failed Load rollback = %v", err)
		}
		bus.Publish(topic, map[string]any{"tag": "after-rollback"})
		waitFor(t, "delivery after resubscribe", func() bool { return rec.count() == 1 })
		if got := rec.snapshot()[0]; got.event != "event."+topic || got.params["tag"] != "after-rollback" {
			t.Fatalf("delivery after resubscribe = %+v, want after-rollback", got)
		}
		bus.Close()
	})

	t.Run("save error", func(t *testing.T) {
		store := newStartupGateStore()
		saveGate := store.blockSave(1)
		store.failSave(1, sentinel)
		bus := New(store)
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, &recorder{}))
		}()
		awaitSignal(t, "initial Save to start", saveGate.entered)
		pubDone := make(chan struct{})
		go func() {
			bus.Publish(topic, map[string]any{"tag": "during-failed-save"})
			close(pubDone)
		}()
		awaitSignal(t, "Publish during failing Save to return", pubDone)
		close(saveGate.release)
		if err := awaitErr(t, "Subscribe", subErr); !errors.Is(err, sentinel) {
			t.Fatalf("Subscribe() error = %v, want %v", err, sentinel)
		}
		if got := bus.DurableSubscriptions(); got != 0 {
			t.Fatalf("DurableSubscriptions() = %d after failed Save, want 0", got)
		}
		bus.mu.Lock()
		starting := len(bus.starting)
		bus.mu.Unlock()
		if starting != 0 {
			t.Fatalf("starting entries = %d after failed Save, want 0", starting)
		}

		rec := &recorder{}
		if err := bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec)); err != nil {
			t.Fatalf("Subscribe() after failed Save rollback = %v", err)
		}
		bus.Publish(topic, map[string]any{"tag": "after-rollback"})
		waitFor(t, "delivery after resubscribe", func() bool { return rec.count() == 1 })
		if got := rec.snapshot()[0]; got.event != "event."+topic || got.params["tag"] != "after-rollback" {
			t.Fatalf("delivery after resubscribe = %+v, want after-rollback", got)
		}
		bus.Close()
	})

	t.Run("context canceled during Load", func(t *testing.T) {
		store := newStartupGateStore()
		loadGate := store.blockLoad()
		bus := New(store)
		ctx, cancel := context.WithCancel(context.Background())
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(ctx, durableSubscriber("example/kb", "example", []string{topic}, &recorder{}))
		}()
		awaitSignal(t, "Load to start", loadGate.entered)
		cancel()
		close(loadGate.release)
		if err := awaitErr(t, "Subscribe", subErr); !errors.Is(err, context.Canceled) {
			t.Fatalf("Subscribe() error = %v, want context.Canceled", err)
		}
		bus.mu.Lock()
		starting := len(bus.starting)
		bus.mu.Unlock()
		if starting != 0 {
			t.Fatalf("starting entries = %d after canceled Load, want 0", starting)
		}
		rec := &recorder{}
		if err := bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec)); err != nil {
			t.Fatalf("Subscribe() after canceled Load = %v", err)
		}
		bus.Publish(topic, map[string]any{"tag": "after-cancel"})
		waitFor(t, "delivery after canceled Load", func() bool { return rec.count() == 1 })
		bus.Close()
	})

	t.Run("context canceled during initial save", func(t *testing.T) {
		store := newStartupGateStore()
		saveGate := store.blockSave(1)
		bus := New(store)
		ctx, cancel := context.WithCancel(context.Background())
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(ctx, durableSubscriber("example/kb", "example", []string{topic}, &recorder{}))
		}()
		awaitSignal(t, "initial Save to start", saveGate.entered)
		cancel()
		close(saveGate.release)
		if err := awaitErr(t, "Subscribe", subErr); !errors.Is(err, context.Canceled) {
			t.Fatalf("Subscribe() error = %v, want context.Canceled", err)
		}
		bus.mu.Lock()
		starting := len(bus.starting)
		bus.mu.Unlock()
		if starting != 0 {
			t.Fatalf("starting entries = %d after canceled Save, want 0", starting)
		}
		rec := &recorder{}
		if err := bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec)); err != nil {
			t.Fatalf("Subscribe() after canceled Save = %v", err)
		}
		bus.Publish(topic, map[string]any{"tag": "after-cancel"})
		waitFor(t, "delivery after canceled Save", func() bool { return rec.count() == 1 })
		bus.Close()
	})
}

// Close must not deadlock or race the WaitGroup against a Subscribe blocked in
// Load or Save: Close returns while the store is still gated, and Subscribe
// finishes with ErrClosed once the store call completes.
func TestCloseDuringSubscribeStartup(t *testing.T) {
	topic := HostTopics()[0]

	t.Run("during Load", func(t *testing.T) {
		store := newStartupGateStore()
		loadGate := store.blockLoad()
		bus := New(store)
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, &recorder{}))
		}()
		awaitSignal(t, "Load to start", loadGate.entered)
		closeDone := make(chan struct{})
		go func() {
			bus.Close()
			close(closeDone)
		}()
		awaitSignal(t, "Close while Load is blocked", closeDone)
		close(loadGate.release)
		if err := awaitErr(t, "Subscribe", subErr); !errors.Is(err, ErrClosed) {
			t.Fatalf("Subscribe() error = %v, want ErrClosed", err)
		}
		if got := bus.DurableSubscriptions(); got != 0 {
			t.Fatalf("DurableSubscriptions() = %d after Close during Load, want 0", got)
		}
		bus.mu.Lock()
		starting := len(bus.starting)
		bus.mu.Unlock()
		if starting != 0 {
			t.Fatalf("starting entries = %d after Close during Load, want 0", starting)
		}
	})

	t.Run("during initial Save", func(t *testing.T) {
		store := newStartupGateStore()
		saveGate := store.blockSave(1)
		bus := New(store)
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, &recorder{}))
		}()
		awaitSignal(t, "initial Save to start", saveGate.entered)
		closeDone := make(chan struct{})
		go func() {
			bus.Close()
			close(closeDone)
		}()
		awaitSignal(t, "Close while initial Save is blocked", closeDone)
		close(saveGate.release)
		if err := awaitErr(t, "Subscribe", subErr); !errors.Is(err, ErrClosed) {
			t.Fatalf("Subscribe() error = %v, want ErrClosed", err)
		}
		if got := bus.DurableSubscriptions(); got != 0 {
			t.Fatalf("DurableSubscriptions() = %d after Close during Save, want 0", got)
		}
		bus.mu.Lock()
		starting := len(bus.starting)
		bus.mu.Unlock()
		if starting != 0 {
			t.Fatalf("starting entries = %d after Close during Save, want 0", starting)
		}
	})

	t.Run("during save after drain", func(t *testing.T) {
		store := newStartupGateStore()
		saveGate1 := store.blockSave(1)
		saveGate2 := store.blockSave(2)
		bus := New(store)
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, &recorder{}))
		}()
		awaitSignal(t, "initial Save to start", saveGate1.entered)
		bus.Publish(topic, map[string]any{"tag": "during-save"})
		close(saveGate1.release)
		awaitSignal(t, "post-drain Save to start", saveGate2.entered)
		closeDone := make(chan struct{})
		go func() {
			bus.Close()
			close(closeDone)
		}()
		awaitSignal(t, "Close while post-drain Save is blocked", closeDone)
		close(saveGate2.release)
		if err := awaitErr(t, "Subscribe", subErr); !errors.Is(err, ErrClosed) {
			t.Fatalf("Subscribe() error = %v, want ErrClosed", err)
		}
		if got := bus.DurableSubscriptions(); got != 0 {
			t.Fatalf("DurableSubscriptions() = %d after Close during post-drain Save, want 0", got)
		}
		bus.mu.Lock()
		starting := len(bus.starting)
		bus.mu.Unlock()
		if starting != 0 {
			t.Fatalf("starting entries = %d after Close during post-drain Save, want 0", starting)
		}
	})
}

// startupEntry returns the starting subscription registered under id, or nil.
func startupEntry(bus *Bus, id string) *startingSub {
	bus.mu.Lock()
	defer bus.mu.Unlock()
	return bus.starting[id]
}

// startupSnapshot copies a starting subscription's bounded buffer state.
func startupSnapshot(st *startingSub) (buffered []bufferedEvent, dropped int, topics []string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return append([]bufferedEvent(nil), st.buffered...), st.dropped, append([]string(nil), st.topics...)
}

// bufferedTags decodes the payload tag of each buffered startup event.
func bufferedTags(t *testing.T, events []bufferedEvent) []string {
	t.Helper()
	tags := make([]string, len(events))
	for i, ev := range events {
		var payload map[string]any
		if err := json.Unmarshal(ev.payload, &payload); err != nil {
			t.Fatalf("buffered event %d payload %s: %v", i, ev.payload, err)
		}
		tag, _ := payload["tag"].(string)
		tags[i] = tag
	}
	return tags
}

// The startup buffer is bounded by the subscription's effective queue
// capacity. A burst during a blocked Store.Load keeps at most capacity events,
// drops the oldest ones, and reports the exact dropped range as a gap once the
// restored state is known.
func TestSubscribeStartupBufferBoundedDuringLoad(t *testing.T) {
	hostTopics := HostTopics()
	if len(hostTopics) < 2 {
		t.Fatalf("need at least two host topics, got %v", hostTopics)
	}
	topic, other := hostTopics[0], hostTopics[1]
	cases := []struct {
		name     string
		queue    int
		capacity int
	}{
		{name: "capacity-1", queue: 1, capacity: 1},
		{name: "capacity-2", queue: 2, capacity: 2},
		{name: "capacity-3", queue: 3, capacity: 3},
		{name: "capacity-4", queue: 4, capacity: 4},
		{name: "default", queue: 0, capacity: DefaultQueue},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newStartupGateStore()
			loadGate := store.blockLoad()
			rec := &recorder{}
			bus := New(store)
			subErr := make(chan error, 1)
			go func() {
				subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec).WithQueue(tc.queue))
			}()
			awaitSignal(t, "Load to start", loadGate.entered)
			st := startupEntry(bus, "example/kb")
			if st == nil {
				t.Fatal("starting subscription entry missing during Load")
			}

			const extra = 3
			total := tc.capacity + extra
			var wantBuffered []string
			for i := 1; i <= total; i++ {
				bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
				// Non-matching host topics are not buffered for this subscription.
				bus.Publish(other, map[string]any{"tag": fmt.Sprintf("x%d", i)})
				buffered, dropped, _ := startupSnapshot(st)
				if len(buffered) > tc.capacity {
					t.Fatalf("after publish %d: buffered len = %d, want <= %d", i, len(buffered), tc.capacity)
				}
				if want := max(0, i-tc.capacity); dropped != want {
					t.Fatalf("after publish %d: dropped = %d, want %d", i, dropped, want)
				}
				start := max(1, i-tc.capacity+1)
				wantBuffered = wantBuffered[:0]
				for seq := start; seq <= i; seq++ {
					wantBuffered = append(wantBuffered, fmt.Sprintf("e%d", seq))
				}
				if i <= tc.capacity+1 || i == total {
					if got := bufferedTags(t, buffered); !reflect.DeepEqual(got, wantBuffered) {
						t.Fatalf("after publish %d: buffered tags = %v, want %v", i, got, wantBuffered)
					}
				}
			}

			close(loadGate.release)
			err := awaitErr(t, "Subscribe", subErr)
			wantDropped := extra
			if !errors.Is(err, ErrGap) {
				t.Fatalf("Subscribe() error = %v, want ErrGap", err)
			}
			var gap *GapError
			if !errors.As(err, &gap) || gap.From() != 1 || gap.To() != uint64(wantDropped) {
				t.Fatalf("Subscribe() gap = %+v, want 1..%d", gap, wantDropped)
			}
			if topics := gap.Topics(); !reflect.DeepEqual(topics, []string{topic}) {
				t.Fatalf("gap topics = %v, want [%s]", topics, topic)
			}

			wantEvents := tc.capacity + 1 // gap plus retained events
			waitFor(t, "startup deliveries", func() bool { return rec.count() == wantEvents })
			events := rec.snapshot()
			if events[0].event != "event.gap" || events[0].params["from"] != 1 || events[0].params["to"] != wantDropped {
				t.Fatalf("first delivery = %+v, want gap 1..%d", events[0], wantDropped)
			}
			if topics, ok := events[0].params["topics"].([]string); !ok || !reflect.DeepEqual(topics, []string{topic}) {
				t.Fatalf("gap delivery topics = %v, want [%s]", events[0].params["topics"], topic)
			}
			for i := 1; i < len(events); i++ {
				wantTag := fmt.Sprintf("e%d", wantDropped+i)
				if events[i].event != "event."+topic || events[i].params["tag"] != wantTag {
					t.Fatalf("delivery %d = %+v, want event.%s %s", i, events[i], topic, wantTag)
				}
			}
			waitFor(t, "final offset", func() bool {
				state, ok := store.state("example/kb")
				return ok && state.delivered == uint64(total) && state.nextSeq == uint64(total+1) &&
					state.floor == uint64(wantDropped) && len(state.pending) == 0
			})
			bus.Close()
		})
	}
}

// A burst during the blocked initial Store.Save is bounded the same way. Its
// overflow gap merges with the live queue overflow that drops the earlier
// pending event during the commit drain.
func TestSubscribeStartupBufferBoundedDuringInitialSave(t *testing.T) {
	topic := HostTopics()[0]
	const capacity = 3
	store := newStartupGateStore()
	loadGate := store.blockLoad()
	saveGate := store.blockSave(1)
	rec := &recorder{}
	bus := New(store)
	subErr := make(chan error, 1)
	go func() {
		subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec).WithQueue(capacity))
	}()
	awaitSignal(t, "Load to start", loadGate.entered)
	st := startupEntry(bus, "example/kb")
	if st == nil {
		t.Fatal("starting subscription entry missing during Load")
	}
	// One event lands during Load and becomes pending with sequence 1.
	bus.Publish(topic, map[string]any{"tag": "e1"})
	close(loadGate.release)
	awaitSignal(t, "initial Save to start", saveGate.entered)

	// Five events land during the initial Save: the buffer keeps the newest
	// three and drops the oldest two.
	for i := 2; i <= 6; i++ {
		bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
		buffered, dropped, _ := startupSnapshot(st)
		if len(buffered) > capacity {
			t.Fatalf("after publish e%d: buffered len = %d, want <= %d", i, len(buffered), capacity)
		}
		if want := max(0, i-1-capacity); dropped != want {
			t.Fatalf("after publish e%d: dropped = %d, want %d", i, dropped, want)
		}
	}
	buffered, dropped, topics := startupSnapshot(st)
	if len(buffered) != capacity || dropped != 2 {
		t.Fatalf("buffered=%d dropped=%d before commit, want %d and 2", len(buffered), dropped, capacity)
	}
	if got := bufferedTags(t, buffered); !reflect.DeepEqual(got, []string{"e4", "e5", "e6"}) {
		t.Fatalf("buffered tags = %v, want [e4 e5 e6]", got)
	}
	if !reflect.DeepEqual(topics, []string{topic}) {
		t.Fatalf("dropped topics = %v, want [%s]", topics, topic)
	}

	close(saveGate.release)
	err := awaitErr(t, "Subscribe", subErr)
	if !errors.Is(err, ErrGap) {
		t.Fatalf("Subscribe() error = %v, want ErrGap", err)
	}
	// The live queue drops e1 while draining e4..e6, so the gap starts at 1.
	var gap *GapError
	if !errors.As(err, &gap) || gap.From() != 1 || gap.To() != 3 {
		t.Fatalf("Subscribe() gap = %+v, want 1..3", gap)
	}
	waitFor(t, "startup deliveries", func() bool { return rec.count() == 4 })
	events := rec.snapshot()
	if events[0].event != "event.gap" || events[0].params["from"] != 1 || events[0].params["to"] != 3 {
		t.Fatalf("first delivery = %+v, want gap 1..3", events[0])
	}
	for i, want := range []string{"e4", "e5", "e6"} {
		got := events[i+1]
		if got.event != "event."+topic || got.params["tag"] != want {
			t.Fatalf("delivery %d = %+v, want event.%s %s", i+1, got, topic, want)
		}
	}
	waitFor(t, "final offset", func() bool {
		state, ok := store.state("example/kb")
		return ok && state.delivered == 6 && state.nextSeq == 7 && state.floor == 3 && len(state.pending) == 0
	})
	st.mu.Lock()
	done, leftBuffered, leftDropped, leftTopics := st.done, len(st.buffered), st.dropped, len(st.topics)
	st.mu.Unlock()
	if !done || leftBuffered != 0 || leftDropped != 0 || leftTopics != 0 {
		t.Fatalf("after commit: done=%v buffered=%d dropped=%d topics=%d, want done and empty",
			done, leftBuffered, leftDropped, leftTopics)
	}
	bus.Close()
}

// Startup overflow merges with a restored state's pending queue and existing
// gap: the restored in-flight head is dropped by the live queue, the restored
// gap and the startup drop range join into one contiguous gap, and every
// sequence is covered exactly once.
func TestSubscribeStartupOverflowGapMergesWithRestoredState(t *testing.T) {
	topic := HostTopics()[0]
	const capacity = 3
	store := newStartupGateStore()
	store.seed(Subscription{
		id: "example/kb", extension: "example", topics: []string{topic}, durable: true,
		nextSeq: 5, delivered: 0, floor: 3,
		pending: []Record{
			{seq: 1, topic: topic, payload: json.RawMessage(`{"tag":"r1"}`), at: time.Unix(1, 0).UTC()},
			{seq: 4, topic: topic, payload: json.RawMessage(`{"tag":"r4"}`), at: time.Unix(2, 0).UTC()},
		},
	})
	loadGate := store.blockLoad()
	rec := &recorder{}
	bus := New(store)
	subErr := make(chan error, 1)
	go func() {
		subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec).WithQueue(capacity))
	}()
	awaitSignal(t, "Load to start", loadGate.entered)
	st := startupEntry(bus, "example/kb")
	if st == nil {
		t.Fatal("starting subscription entry missing during Load")
	}
	for i := 1; i <= 5; i++ {
		bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
		buffered, dropped, _ := startupSnapshot(st)
		if len(buffered) > capacity {
			t.Fatalf("after publish e%d: buffered len = %d, want <= %d", i, len(buffered), capacity)
		}
		if want := max(0, i-capacity); dropped != want {
			t.Fatalf("after publish e%d: dropped = %d, want %d", i, dropped, want)
		}
	}
	close(loadGate.release)
	err := awaitErr(t, "Subscribe", subErr)
	if !errors.Is(err, ErrGap) {
		t.Fatalf("Subscribe() error = %v, want ErrGap", err)
	}
	var gap *GapError
	if !errors.As(err, &gap) || gap.From() != 1 || gap.To() != 6 {
		t.Fatalf("Subscribe() gap = %+v, want 1..6", gap)
	}
	if topics := gap.Topics(); !reflect.DeepEqual(topics, []string{topic}) {
		t.Fatalf("gap topics = %v, want [%s]", topics, topic)
	}
	waitFor(t, "merged gap and retained deliveries", func() bool { return rec.count() == 4 })
	events := rec.snapshot()
	if events[0].event != "event.gap" || events[0].params["from"] != 1 || events[0].params["to"] != 6 {
		t.Fatalf("first delivery = %+v, want gap 1..6", events[0])
	}
	for i, want := range []string{"e3", "e4", "e5"} {
		got := events[i+1]
		if got.event != "event."+topic || got.params["tag"] != want {
			t.Fatalf("delivery %d = %+v, want event.%s %s", i+1, got, topic, want)
		}
	}
	waitFor(t, "final offset", func() bool {
		state, ok := store.state("example/kb")
		return ok && state.delivered == 9 && state.nextSeq == 10 && state.floor == 6 && len(state.pending) == 0
	})
	bus.Close()
}

// Repeated overflow bursts across Store.Load and the initial Store.Save extend
// the same gap monotonically instead of freezing or resetting it.
func TestSubscribeStartupRepeatedOverflowExtendsGap(t *testing.T) {
	topic := HostTopics()[0]
	const capacity = 2
	store := newStartupGateStore()
	loadGate := store.blockLoad()
	saveGate := store.blockSave(1)
	rec := &recorder{}
	bus := New(store)
	subErr := make(chan error, 1)
	go func() {
		subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec).WithQueue(capacity))
	}()
	awaitSignal(t, "Load to start", loadGate.entered)
	st := startupEntry(bus, "example/kb")
	if st == nil {
		t.Fatal("starting subscription entry missing during Load")
	}
	// Burst during Load: a1..a4, overflowing by two.
	for i := 1; i <= 4; i++ {
		bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("a%d", i)})
	}
	close(loadGate.release)
	awaitSignal(t, "initial Save to start", saveGate.entered)

	// Two bursts during the initial Save: b1..b3 then c1..c2. Each overflow
	// extends the gap instead of resetting it.
	for i := 1; i <= 3; i++ {
		bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("b%d", i)})
		buffered, dropped, _ := startupSnapshot(st)
		if len(buffered) > capacity {
			t.Fatalf("after b%d: buffered len = %d, want <= %d", i, len(buffered), capacity)
		}
		if want := max(0, i-capacity); dropped != want {
			t.Fatalf("after b%d: dropped = %d, want %d", i, dropped, want)
		}
	}
	for i := 1; i <= 2; i++ {
		bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("c%d", i)})
		buffered, dropped, _ := startupSnapshot(st)
		if len(buffered) > capacity {
			t.Fatalf("after c%d: buffered len = %d, want <= %d", i, len(buffered), capacity)
		}
		if want := max(0, 3+i-capacity); dropped != want {
			t.Fatalf("after c%d: dropped = %d, want %d", i, dropped, want)
		}
	}
	if buffered, _, _ := startupSnapshot(st); !reflect.DeepEqual(bufferedTags(t, buffered), []string{"c1", "c2"}) {
		t.Fatalf("buffered before commit = %v, want [c1 c2]", bufferedTags(t, buffered))
	}
	close(saveGate.release)
	err := awaitErr(t, "Subscribe", subErr)
	if !errors.Is(err, ErrGap) {
		t.Fatalf("Subscribe() error = %v, want ErrGap", err)
	}
	var gap *GapError
	if !errors.As(err, &gap) || gap.From() != 1 || gap.To() != 7 {
		t.Fatalf("Subscribe() gap = %+v, want 1..7", gap)
	}
	waitFor(t, "startup deliveries", func() bool { return rec.count() == 3 })
	events := rec.snapshot()
	if events[0].event != "event.gap" || events[0].params["from"] != 1 || events[0].params["to"] != 7 {
		t.Fatalf("first delivery = %+v, want gap 1..7", events[0])
	}
	for i, want := range []string{"c1", "c2"} {
		got := events[i+1]
		if got.event != "event."+topic || got.params["tag"] != want {
			t.Fatalf("delivery %d = %+v, want event.%s %s", i+1, got, topic, want)
		}
	}
	waitFor(t, "final offset", func() bool {
		state, ok := store.state("example/kb")
		return ok && state.delivered == 9 && state.nextSeq == 10 && state.floor == 7 && len(state.pending) == 0
	})
	bus.Close()
}

// Startup failures, cancellation and Close free the bounded startup buffer and
// remove the starting entry, leaving no buffered events behind.
func TestSubscribeStartupBufferReleasedOnFailureAndClose(t *testing.T) {
	topic := HostTopics()[0]
	sentinel := errors.New("startup failure")
	const capacity = 2

	cases := []struct {
		name    string
		block   string
		outcome string
	}{
		{name: "load-error", block: "load", outcome: "error"},
		{name: "load-cancel", block: "load", outcome: "cancel"},
		{name: "load-close", block: "load", outcome: "close"},
		{name: "save-error", block: "save", outcome: "error"},
		{name: "save-cancel", block: "save", outcome: "cancel"},
		{name: "save-close", block: "save", outcome: "close"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newStartupGateStore()
			var gate *startupGate
			if tc.block == "load" {
				gate = store.blockLoad()
				if tc.outcome == "error" {
					store.failLoad(sentinel)
				}
			} else {
				gate = store.blockSave(1)
				if tc.outcome == "error" {
					store.failSave(1, sentinel)
				}
			}
			rec := &recorder{}
			bus := New(store)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			subErr := make(chan error, 1)
			go func() {
				subErr <- bus.Subscribe(ctx, durableSubscriber("example/kb", "example", []string{topic}, rec).WithQueue(capacity))
			}()
			awaitSignal(t, tc.block+" to start", gate.entered)
			st := startupEntry(bus, "example/kb")
			if st == nil {
				t.Fatal("starting subscription entry missing")
			}
			// Overflow the startup buffer before the outcome.
			for i := 1; i <= capacity+3; i++ {
				bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
				buffered, dropped, _ := startupSnapshot(st)
				if len(buffered) > capacity {
					t.Fatalf("after publish %d: buffered len = %d, want <= %d", i, len(buffered), capacity)
				}
				if want := max(0, i-capacity); dropped != want {
					t.Fatalf("after publish %d: dropped = %d, want %d", i, dropped, want)
				}
			}

			switch tc.outcome {
			case "cancel":
				cancel()
				close(gate.release)
			case "close":
				closed := make(chan struct{})
				go func() {
					bus.Close()
					close(closed)
				}()
				awaitSignal(t, "Close while blocked", closed)
				close(gate.release)
			default:
				close(gate.release)
			}
			err := awaitErr(t, "Subscribe", subErr)
			switch tc.outcome {
			case "error":
				if !errors.Is(err, sentinel) {
					t.Fatalf("Subscribe() error = %v, want %v", err, sentinel)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("Subscribe() error = %v, want context.Canceled", err)
				}
			case "close":
				if !errors.Is(err, ErrClosed) {
					t.Fatalf("Subscribe() error = %v, want ErrClosed", err)
				}
			}
			buffered, dropped, topics := startupSnapshot(st)
			st.mu.Lock()
			failed, done := st.failed, st.done
			st.mu.Unlock()
			if !failed || done {
				t.Fatalf("starting state failed=%v done=%v, want failed true done false", failed, done)
			}
			if len(buffered) != 0 || dropped != 0 || len(topics) != 0 {
				t.Fatalf("startup state after %s: buffered=%d dropped=%d topics=%v, want empty",
					tc.outcome, len(buffered), dropped, topics)
			}
			if entry := startupEntry(bus, "example/kb"); entry != nil {
				t.Fatal("starting entry leaked after failure")
			}
			if got := bus.DurableSubscriptions(); got != 0 {
				t.Fatalf("DurableSubscriptions() = %d, want 0", got)
			}
			// Publishing after the failed start neither panics nor delivers.
			bus.Publish(topic, map[string]any{"tag": "after-failure"})
			if got := rec.count(); got != 0 {
				t.Fatalf("deliveries after failed start = %d, want 0", got)
			}
			bus.Close()
		})
	}
}

// seedShrunkRestored seeds a subscription whose restored pending queue is
// larger than the capacity the new subscription uses.
func seedShrunkRestored(store *startupGateStore, topic string, pendingN int) {
	state := Subscription{
		id: "example/kb", extension: "example", topics: []string{topic}, durable: true,
		nextSeq: uint64(pendingN) + 1, delivered: 0, floor: 0,
	}
	for i := 1; i <= pendingN; i++ {
		seq := uint64(i)
		state.pending = append(state.pending, Record{
			seq: seq, topic: topic, payload: json.RawMessage(fmt.Sprintf(`{"tag":"r%d"}`, seq)), at: time.Unix(int64(seq), 0).UTC(),
		})
	}
	store.seed(state)
}

// startupDrainState is a snapshot of the subscription queue after a startup
// drain, used to check boundedness and gap disjointness before delivery.
type startupDrainState struct {
	pending   []uint64
	gapFrom   uint64
	gapTo     uint64
	hasGap    bool
	floor     uint64
	nextSeq   uint64
	delivered uint64
}

func snapshotStartupDrain(s *subscription) startupDrainState {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := startupDrainState{floor: s.floor, nextSeq: s.nextSeq, delivered: s.delivered}
	for _, rec := range s.pending {
		st.pending = append(st.pending, rec.seq)
	}
	if s.gap != nil {
		st.hasGap = true
		st.gapFrom, st.gapTo = s.gap.from, s.gap.to
	}
	return st
}

func assertStartupDrainDisjoint(t *testing.T, st startupDrainState, capacity int) {
	t.Helper()
	if len(st.pending) > capacity {
		t.Fatalf("pending len = %d, want <= %d", len(st.pending), capacity)
	}
	for i, seq := range st.pending {
		if i > 0 && seq <= st.pending[i-1] {
			t.Fatalf("pending sequence not increasing: %d after %d", seq, st.pending[i-1])
		}
		if st.hasGap && seq >= st.gapFrom && seq <= st.gapTo {
			t.Fatalf("pending seq %d overlaps gap %d..%d", seq, st.gapFrom, st.gapTo)
		}
	}
}

// A restored queue larger than the new subscription's capacity is trimmed to
// the newest events, and any startup burst drains without duplicating or
// losing sequences: the gap range is disjoint from retained events and every
// sequence is covered exactly once.
func TestSubscribeStartupCapacityShrinkGapDisjoint(t *testing.T) {
	topic := HostTopics()[0]
	cases := []struct {
		name     string
		capacity int
		pendingN int
		during   string
		burst    int
	}{
		{name: "load-overflow", capacity: 2, pendingN: 5, during: "load", burst: 3},
		{name: "save-overflow", capacity: 2, pendingN: 5, during: "save", burst: 3},
		{name: "load-overflow-capacity-one", capacity: 1, pendingN: 3, during: "load", burst: 2},
		{name: "one-event-no-overflow", capacity: 2, pendingN: 5, during: "load", burst: 1},
		{name: "no-startup-events", capacity: 2, pendingN: 5, during: "none", burst: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			allTags := make([]string, 0, tc.pendingN+tc.burst)
			for i := 1; i <= tc.pendingN; i++ {
				allTags = append(allTags, fmt.Sprintf("r%d", i))
			}
			for i := 1; i <= tc.burst; i++ {
				allTags = append(allTags, fmt.Sprintf("e%d", i))
			}
			dropped := max(0, len(allTags)-tc.capacity)
			wantEvents := allTags[dropped:]
			wantNext := uint64(len(allTags) + 1)

			store := newStartupGateStore()
			seedShrunkRestored(store, topic, tc.pendingN)
			var loadGate *startupGate
			var saveGate1, saveGate2 *startupGate
			switch tc.during {
			case "load":
				loadGate = store.blockLoad()
				saveGate1 = store.blockSave(1)
			case "save":
				saveGate1 = store.blockSave(1)
				saveGate2 = store.blockSave(2)
			case "none":
				saveGate1 = store.blockSave(1)
			}
			rec := &recorder{}
			bus := New(store)
			subErr := make(chan error, 1)
			go func() {
				subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec).WithQueue(tc.capacity))
			}()
			switch tc.during {
			case "load":
				awaitSignal(t, "Load to start", loadGate.entered)
				st := startupEntry(bus, "example/kb")
				if st == nil {
					t.Fatal("starting subscription entry missing during Load")
				}
				for i := 1; i <= tc.burst; i++ {
					bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
					buffered, stDropped, _ := startupSnapshot(st)
					if len(buffered) > tc.capacity {
						t.Fatalf("after e%d: buffered len = %d, want <= %d", i, len(buffered), tc.capacity)
					}
					if want := max(0, i-tc.capacity); stDropped != want {
						t.Fatalf("after e%d: dropped = %d, want %d", i, stDropped, want)
					}
				}
				close(loadGate.release)
				awaitSignal(t, "initial Save to start", saveGate1.entered)
			case "save":
				awaitSignal(t, "initial Save to start", saveGate1.entered)
				st := startupEntry(bus, "example/kb")
				if st == nil {
					t.Fatal("starting subscription entry missing during initial Save")
				}
				for i := 1; i <= tc.burst; i++ {
					bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
					buffered, stDropped, _ := startupSnapshot(st)
					if len(buffered) > tc.capacity {
						t.Fatalf("after e%d: buffered len = %d, want <= %d", i, len(buffered), tc.capacity)
					}
					if want := max(0, i-tc.capacity); stDropped != want {
						t.Fatalf("after e%d: dropped = %d, want %d", i, stDropped, want)
					}
				}
				close(saveGate1.release)
				awaitSignal(t, "post-drain Save to start", saveGate2.entered)
			case "none":
				awaitSignal(t, "initial Save to start", saveGate1.entered)
			}
			// Inspect the queue after the drain that ran before the blocked Save.
			st := startupEntry(bus, "example/kb")
			if st == nil {
				t.Fatal("starting subscription entry missing at drain inspection")
			}
			drain := snapshotStartupDrain(st.s)
			assertStartupDrainDisjoint(t, drain, tc.capacity)
			if len(drain.pending) != len(wantEvents) {
				t.Fatalf("pending len = %d, want %d (seqs %v)", len(drain.pending), len(wantEvents), drain.pending)
			}
			for i := range wantEvents {
				wantSeq := uint64(dropped + 1 + i)
				if drain.pending[i] != wantSeq {
					t.Fatalf("pending[%d] seq = %d, want %d", i, drain.pending[i], wantSeq)
				}
			}
			if drain.nextSeq != wantNext {
				t.Fatalf("nextSeq = %d, want %d", drain.nextSeq, wantNext)
			}
			if drain.floor != uint64(dropped) {
				t.Fatalf("floor = %d, want %d", drain.floor, dropped)
			}
			if dropped > 0 {
				if !drain.hasGap || drain.gapFrom != 1 || drain.gapTo != uint64(dropped) {
					t.Fatalf("gap = %+v, want 1..%d", drain, dropped)
				}
			} else if drain.hasGap {
				t.Fatalf("gap = %d..%d, want none", drain.gapFrom, drain.gapTo)
			}
			if tc.during == "save" {
				close(saveGate2.release)
			} else {
				close(saveGate1.release)
			}
			err := awaitErr(t, "Subscribe", subErr)
			if dropped > 0 {
				if !errors.Is(err, ErrGap) {
					t.Fatalf("Subscribe() error = %v, want ErrGap", err)
				}
				var gap *GapError
				if !errors.As(err, &gap) || gap.From() != 1 || gap.To() != uint64(dropped) {
					t.Fatalf("Subscribe() gap = %+v, want 1..%d", gap, dropped)
				}
			} else if err != nil {
				t.Fatalf("Subscribe() error = %v, want nil", err)
			}
			wantDeliveries := len(wantEvents)
			if dropped > 0 {
				wantDeliveries++
			}
			waitFor(t, "startup deliveries", func() bool { return rec.count() == wantDeliveries })
			events := rec.snapshot()
			idx := 0
			if dropped > 0 {
				if events[0].event != "event.gap" || events[0].params["from"] != 1 || events[0].params["to"] != dropped {
					t.Fatalf("first delivery = %+v, want gap 1..%d", events[0], dropped)
				}
				idx = 1
			}
			seen := map[string]bool{}
			for i, wantTag := range wantEvents {
				got := events[idx+i]
				if got.event != "event."+topic || got.params["tag"] != wantTag {
					t.Fatalf("delivery %d = %+v, want event.%s %s", idx+i, got, topic, wantTag)
				}
				if seen[wantTag] {
					t.Fatalf("event %s delivered twice", wantTag)
				}
				seen[wantTag] = true
			}
			waitFor(t, "final offset", func() bool {
				state, ok := store.state("example/kb")
				return ok && state.delivered == uint64(len(allTags)) && state.nextSeq == wantNext &&
					state.floor == uint64(dropped) && len(state.pending) == 0
			})
			bus.Close()
		})
	}
}

// startupBlockingPayload blocks json.Marshal inside Publish so a test can
// abort the starting subscription before publishStarting locks its state.
type startupBlockingPayload struct {
	entered     chan struct{}
	release     chan struct{}
	enteredOnce sync.Once
	releaseOnce sync.Once
}

func newStartupBlockingPayload() *startupBlockingPayload {
	return &startupBlockingPayload{entered: make(chan struct{}), release: make(chan struct{})}
}

func (p *startupBlockingPayload) MarshalJSON() ([]byte, error) {
	p.enteredOnce.Do(func() { close(p.entered) })
	<-p.release
	return []byte(`{}`), nil
}

func (p *startupBlockingPayload) unblock() {
	p.releaseOnce.Do(func() { close(p.release) })
}

// A failed post-drain Save rolls the starting subscription back, frees the ID
// and leaves no delivery worker behind.
func TestSubscribePostDrainSaveErrorRollsBack(t *testing.T) {
	topic := HostTopics()[0]
	sentinel := errors.New("post-drain save failure")
	store := newStartupGateStore()
	saveGate1 := store.blockSave(1)
	saveGate2 := store.blockSave(2)
	store.failSave(2, sentinel)
	rec := &recorder{}
	bus := New(store)
	subErr := make(chan error, 1)
	go func() {
		subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec).WithQueue(2))
	}()
	awaitSignal(t, "initial Save to start", saveGate1.entered)
	st := startupEntry(bus, "example/kb")
	if st == nil {
		t.Fatal("starting entry missing during initial Save")
	}
	bus.Publish(topic, map[string]any{"tag": "e1"})
	bus.Publish(topic, map[string]any{"tag": "e2"})
	close(saveGate1.release)
	awaitSignal(t, "post-drain Save to start", saveGate2.entered)
	close(saveGate2.release)
	err := awaitErr(t, "Subscribe", subErr)
	if !errors.Is(err, sentinel) {
		t.Fatalf("Subscribe() error = %v, want %v", err, sentinel)
	}
	buffered, dropped, topics := startupSnapshot(st)
	st.mu.Lock()
	failed, done := st.failed, st.done
	st.mu.Unlock()
	if !failed || !done {
		t.Fatalf("starting state failed=%v done=%v, want true true", failed, done)
	}
	if len(buffered) != 0 || dropped != 0 || len(topics) != 0 {
		t.Fatalf("buffer after failed post-drain Save: buffered=%d dropped=%d topics=%v", len(buffered), dropped, topics)
	}
	if entry := startupEntry(bus, "example/kb"); entry != nil {
		t.Fatalf("starting entry leaked: %+v", entry)
	}
	if got := bus.DurableSubscriptions(); got != 0 {
		t.Fatalf("DurableSubscriptions() = %d, want 0", got)
	}
	if got := rec.count(); got != 0 {
		t.Fatalf("deliveries after failed start = %d, want 0", got)
	}
	state, ok := store.state("example/kb")
	if !ok || state.nextSeq != 1 || state.delivered != 0 || len(state.pending) != 0 {
		t.Fatalf("persisted state after failed post-drain Save = %+v ok=%v, want empty fresh state", state, ok)
	}
	retry := &recorder{}
	if err := bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, retry).WithQueue(2)); err != nil {
		t.Fatalf("retry Subscribe() error = %v", err)
	}
	bus.Publish(topic, map[string]any{"tag": "after-retry"})
	waitFor(t, "delivery after retry", func() bool { return retry.count() == 1 })
	if got := retry.snapshot()[0]; got.event != "event."+topic || got.params["tag"] != "after-retry" {
		t.Fatalf("retry delivery = %+v, want after-retry", got)
	}
	bus.Close()
}

// A Publish that lands in the commit window after the buffer drained but while
// the post-drain Save is blocked records directly through the done path,
// without losing order or letting the earlier snapshot overwrite it.
func TestSubscribeCommitWindowPublishUsesDonePath(t *testing.T) {
	topic := HostTopics()[0]
	store := newStartupGateStore()
	saveGate1 := store.blockSave(1)
	saveGate2 := store.blockSave(2)
	rec := &recorder{}
	bus := New(store)
	subErr := make(chan error, 1)
	go func() {
		subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec).WithQueue(4))
	}()
	awaitSignal(t, "initial Save to start", saveGate1.entered)
	bus.Publish(topic, map[string]any{"tag": "e1"})
	close(saveGate1.release)
	awaitSignal(t, "post-drain Save to start", saveGate2.entered)
	st := startupEntry(bus, "example/kb")
	if st == nil {
		t.Fatal("starting entry missing during post-drain Save")
	}
	st.mu.Lock()
	done := st.done
	st.mu.Unlock()
	if !done {
		t.Fatal("starting entry is not marked done during post-drain Save")
	}
	var wg sync.WaitGroup
	for i, tag := range []string{"e2", "e3"} {
		wg.Add(1)
		go func(tag string) {
			defer wg.Done()
			bus.Publish(topic, map[string]any{"tag": tag})
		}(tag)
		wantNext := uint64(2 + i + 1)
		waitFor(t, "commit-window publish append "+tag, func() bool {
			st.s.mu.Lock()
			defer st.s.mu.Unlock()
			return st.s.nextSeq == wantNext
		})
	}
	close(saveGate2.release)
	if err := awaitErr(t, "Subscribe", subErr); err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	wg.Wait()
	waitFor(t, "commit-window deliveries", func() bool { return rec.count() == 3 })
	events := rec.snapshot()
	for i, want := range []string{"e1", "e2", "e3"} {
		if events[i].event != "event."+topic || events[i].params["tag"] != want {
			t.Fatalf("delivery %d = %+v, want event.%s %s", i, events[i], topic, want)
		}
	}
	waitFor(t, "final offset", func() bool {
		state, ok := store.state("example/kb")
		return ok && state.delivered == 3 && state.nextSeq == 4 && state.floor == 0 && len(state.pending) == 0
	})
	bus.Close()
}

// A Publish captured before startup aborts drops its event once abort marks the
// starting subscription failed, even when it runs after the failed post-drain
// Save.
func TestSubscribeCommitWindowPublishFailedPath(t *testing.T) {
	topic := HostTopics()[0]
	sentinel := errors.New("post-drain save failure")
	store := newStartupGateStore()
	saveGate1 := store.blockSave(1)
	saveGate2 := store.blockSave(2)
	store.failSave(2, sentinel)
	rec := &recorder{}
	bus := New(store)
	subErr := make(chan error, 1)
	go func() {
		subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec).WithQueue(4))
	}()
	awaitSignal(t, "initial Save to start", saveGate1.entered)
	bus.Publish(topic, map[string]any{"tag": "e1"})
	close(saveGate1.release)
	awaitSignal(t, "post-drain Save to start", saveGate2.entered)
	st := startupEntry(bus, "example/kb")
	if st == nil {
		t.Fatal("starting entry missing during post-drain Save")
	}
	payload := newStartupBlockingPayload()
	defer payload.unblock()
	pubDone := make(chan struct{})
	go func() {
		bus.Publish(topic, map[string]any{"tag": "late", "gate": payload})
		close(pubDone)
	}()
	awaitSignal(t, "commit-window Publish to enter marshal", payload.entered)
	close(saveGate2.release)
	err := awaitErr(t, "Subscribe", subErr)
	if !errors.Is(err, sentinel) {
		t.Fatalf("Subscribe() error = %v, want %v", err, sentinel)
	}
	payload.unblock()
	awaitSignal(t, "commit-window Publish to return", pubDone)
	if entry := startupEntry(bus, "example/kb"); entry != nil {
		t.Fatalf("starting entry leaked: %+v", entry)
	}
	buffered, dropped, topics := startupSnapshot(st)
	st.mu.Lock()
	failed, done := st.failed, st.done
	st.mu.Unlock()
	if !failed || !done {
		t.Fatalf("starting state failed=%v done=%v, want true true", failed, done)
	}
	if len(buffered) != 0 || dropped != 0 || len(topics) != 0 {
		t.Fatalf("buffer after failed commit-window Publish: buffered=%d dropped=%d topics=%v", len(buffered), dropped, topics)
	}
	if got := bus.DurableSubscriptions(); got != 0 {
		t.Fatalf("DurableSubscriptions() = %d, want 0", got)
	}
	if got := rec.count(); got != 0 {
		t.Fatalf("deliveries after failed start = %d, want 0", got)
	}
	state, ok := store.state("example/kb")
	if !ok || state.nextSeq != 1 || state.delivered != 0 || len(state.pending) != 0 {
		t.Fatalf("persisted state after failed start = %+v ok=%v, want empty fresh state", state, ok)
	}
	retry := &recorder{}
	if err := bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, retry).WithQueue(4)); err != nil {
		t.Fatalf("retry Subscribe() error = %v", err)
	}
	bus.Publish(topic, map[string]any{"tag": "after-retry"})
	waitFor(t, "delivery after retry", func() bool { return retry.count() == 1 })
	bus.Close()
}

// An unmarshalable payload during startup or after commit is logged and never
// recorded or delivered.
func TestPublishUnmarshalablePayloadLogsWithoutRecording(t *testing.T) {
	topic := HostTopics()[0]
	store := newStartupGateStore()
	loadGate := store.blockLoad()
	var mu sync.Mutex
	var logs []string
	rec := &recorder{}
	bus := New(store, WithLogf(func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}))
	subErr := make(chan error, 1)
	go func() {
		subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, rec))
	}()
	awaitSignal(t, "Load to start", loadGate.entered)
	st := startupEntry(bus, "example/kb")
	if st == nil {
		t.Fatal("starting entry missing during Load")
	}
	bad := map[string]any{"bad": make(chan int)}
	bus.Publish(topic, bad)
	buffered, dropped, topics := startupSnapshot(st)
	if len(buffered) != 0 || dropped != 0 || len(topics) != 0 {
		t.Fatalf("startup buffer changed on marshal error: buffered=%d dropped=%d topics=%v", len(buffered), dropped, topics)
	}
	close(loadGate.release)
	if err := awaitErr(t, "Subscribe", subErr); err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	bus.Publish(topic, bad)
	state, ok := store.state("example/kb")
	if !ok || state.nextSeq != 1 || state.delivered != 0 || len(state.pending) != 0 {
		t.Fatalf("persisted state after marshal errors = %+v ok=%v, want empty fresh state", state, ok)
	}
	if got := rec.count(); got != 0 {
		t.Fatalf("deliveries after marshal errors = %d, want 0", got)
	}
	mu.Lock()
	n := len(logs)
	mu.Unlock()
	if n < 2 {
		t.Fatalf("logged %d marshal errors, want at least 2", n)
	}
	bus.Close()
}

// The bounded startup buffer also drops the new event at capacity zero and
// counts a dropped event with an empty topic.
func TestStartingSubBufferCapacityZeroDrops(t *testing.T) {
	st := &startingSub{s: &subscription{capacity: 0}}
	st.bufferLocked(bufferedEvent{topic: "", payload: json.RawMessage(`{"tag":"e1"}`)})
	st.bufferLocked(bufferedEvent{topic: "kb.changed", payload: json.RawMessage(`{"tag":"e2"}`)})
	buffered, dropped, topics := startupSnapshot(st)
	if len(buffered) != 0 || dropped != 2 || !reflect.DeepEqual(topics, []string{"kb.changed"}) {
		t.Fatalf("capacity zero buffer: buffered=%d dropped=%d topics=%v, want 0 2 [kb.changed]", len(buffered), dropped, topics)
	}
}

// recordDropRangeLocked matches recording each sequence in the range one at a
// time, including existing gaps and floors.
func TestRecordDropRangeMatchesSequentialDrops(t *testing.T) {
	cases := []struct {
		name        string
		delivered   uint64
		floor       uint64
		pendingSeqs []uint64
		gap         *GapError
		from, to    uint64
	}{
		{name: "no-gap", delivered: 0, floor: 0, from: 1, to: 5},
		{name: "existing-gap-extends", delivered: 0, floor: 3, gap: &GapError{from: 1, to: 3}, from: 4, to: 7},
		{name: "gap-behind-floor", delivered: 0, floor: 10, gap: &GapError{from: 5, to: 8}, from: 11, to: 12},
		{name: "range-below-gap", delivered: 2, floor: 6, gap: &GapError{from: 3, to: 6}, from: 1, to: 2},
		{name: "range-wider-than-gap", delivered: 0, floor: 4, gap: &GapError{from: 2, to: 3}, from: 1, to: 6},
		{name: "floor-ahead-of-gap", delivered: 0, floor: 10, gap: &GapError{from: 5, to: 8}, from: 6, to: 7},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mk := func() *subscription {
				s := &subscription{delivered: tc.delivered, floor: tc.floor, gap: tc.gap.clone()}
				for _, seq := range tc.pendingSeqs {
					s.pending = append(s.pending, Record{seq: seq})
				}
				return s
			}
			rangeSub, seqSub := mk(), mk()
			rangeSub.recordDropRangeLocked(tc.from, tc.to)
			for seq := tc.from; seq <= tc.to; seq++ {
				seqSub.recordDropLocked(Record{seq: seq})
			}
			if rangeSub.floor != seqSub.floor || (rangeSub.gap == nil) != (seqSub.gap == nil) {
				t.Fatalf("range state floor=%d gap=%+v, sequential floor=%d gap=%+v", rangeSub.floor, rangeSub.gap, seqSub.floor, seqSub.gap)
			}
			if rangeSub.gap != nil && (rangeSub.gap.from != seqSub.gap.from || rangeSub.gap.to != seqSub.gap.to) {
				t.Fatalf("range gap = %d..%d, sequential gap = %d..%d", rangeSub.gap.from, rangeSub.gap.to, seqSub.gap.from, seqSub.gap.to)
			}
		})
	}
}

// appendLocked with a zero waiting-slot limit evicts any leftover pending
// events in order before dropping the new event, and clamps a negative limit.
func TestAppendLockedLimitZeroEvictsPending(t *testing.T) {
	topic := HostTopics()[0]
	cases := []struct {
		name      string
		capacity  int
		inflight  *Record
		pending   []uint64
		nextSeq   uint64
		wantNext  uint64
		wantFloor uint64
		wantFrom  uint64
		wantTo    uint64
	}{
		{
			name: "capacity-one-inflight", capacity: 1, inflight: &Record{seq: 1, topic: topic},
			pending: []uint64{2, 3}, nextSeq: 4, wantNext: 5, wantFloor: 4, wantFrom: 2, wantTo: 4,
		},
		{
			name: "capacity-zero-inflight", capacity: 0, inflight: &Record{seq: 1, topic: topic},
			pending: []uint64{2}, nextSeq: 3, wantNext: 4, wantFloor: 3, wantFrom: 2, wantTo: 3,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &subscription{capacity: tc.capacity, nextSeq: tc.nextSeq, inflight: tc.inflight, wake: make(chan struct{}, 1)}
			for _, seq := range tc.pending {
				s.pending = append(s.pending, Record{
					seq: seq, topic: topic, payload: json.RawMessage(`{}`), at: time.Unix(int64(seq), 0).UTC(),
				})
			}
			s.appendLocked(topic, json.RawMessage(`{"tag":"e"}`), time.Unix(9, 0).UTC())
			if len(s.pending) != 0 {
				t.Fatalf("pending len = %d, want 0", len(s.pending))
			}
			if s.nextSeq != tc.wantNext || s.floor != tc.wantFloor {
				t.Fatalf("nextSeq=%d floor=%d, want %d %d", s.nextSeq, s.floor, tc.wantNext, tc.wantFloor)
			}
			if s.gap == nil || s.gap.from != tc.wantFrom || s.gap.to != tc.wantTo {
				t.Fatalf("gap = %+v, want %d..%d", s.gap, tc.wantFrom, tc.wantTo)
			}
		})
	}
}

type failingSaveStore struct{ err error }

func (f failingSaveStore) Load(context.Context) ([]Subscription, error) { return nil, nil }
func (f failingSaveStore) Save(context.Context, Subscription) error     { return f.err }
func (f failingSaveStore) Delete(context.Context, string) error         { return nil }

// enqueue and enqueueRaw log Save errors without losing the queued event, and
// both return without recording when the subscription is closed.
func TestEnqueueClosedAndSaveErrorBranches(t *testing.T) {
	topic := HostTopics()[0]
	var mu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	bus := New(failingSaveStore{err: errors.New("save failed")}, WithLogf(logf))
	defer bus.Close()
	cfg := NewSubscriber("example/kb", "example", []string{topic}, func(context.Context, string, map[string]any) error {
		return nil
	}).WithDurable()
	s := &subscription{cfg: cfg, capacity: 2, nextSeq: 1, wake: make(chan struct{}, 1)}
	bus.enqueue(s, topic, map[string]any{"tag": "e1"})
	select {
	case <-s.wake:
	default:
		t.Fatal("enqueue did not kick the worker")
	}
	bus.enqueueRaw(s, topic, json.RawMessage(`{"tag":"e2"}`), time.Unix(2, 0).UTC())
	select {
	case <-s.wake:
	default:
		t.Fatal("enqueueRaw did not kick the worker")
	}
	if s.nextSeq != 3 || len(s.pending) != 2 {
		t.Fatalf("open subscription state nextSeq=%d pending=%d, want 3 2", s.nextSeq, len(s.pending))
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	bus.enqueue(s, topic, map[string]any{"tag": "e3"})
	bus.enqueueRaw(s, topic, json.RawMessage(`{"tag":"e4"}`), time.Unix(3, 0).UTC())
	if s.nextSeq != 3 || len(s.pending) != 2 {
		t.Fatalf("closed subscription state nextSeq=%d pending=%d, want 3 2", s.nextSeq, len(s.pending))
	}
	mu.Lock()
	n := len(logs)
	mu.Unlock()
	if n != 2 {
		t.Fatalf("logged %d save errors, want 2: %v", n, logs)
	}
}

// A durable subscription without a store is refused, and a second Subscribe
// with an ID already starting is refused without disturbing the first start.
func TestSubscribeNoStoreAndDuplicateStartingID(t *testing.T) {
	topic := HostTopics()[0]
	noStoreBus := New(nil)
	if err := noStoreBus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, &recorder{})); !errors.Is(err, ErrNoStore) {
		t.Fatalf("durable Subscribe without store error = %v, want ErrNoStore", err)
	}
	noStoreBus.Close()

	store := newStartupGateStore()
	loadGate := store.blockLoad()
	bus := New(store)
	subErr := make(chan error, 1)
	go func() {
		subErr <- bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, &recorder{}))
	}()
	awaitSignal(t, "Load to start", loadGate.entered)
	err := bus.Subscribe(t.Context(), durableSubscriber("example/kb", "example", []string{topic}, &recorder{}))
	if !errors.Is(err, ErrInvalidSubscription) {
		t.Fatalf("duplicate starting Subscribe() error = %v, want ErrInvalidSubscription", err)
	}
	close(loadGate.release)
	if err := awaitErr(t, "first Subscribe", subErr); err != nil {
		t.Fatalf("first Subscribe() error = %v", err)
	}
	bus.Close()
}

func TestDeliverGapActivatesIdleSubscriber(t *testing.T) {
	topic := HostTopics()[0]
	store := NewMemoryStore()
	state := Subscription{
		id: "example/gap-idle", extension: "example", topics: []string{topic}, durable: true,
		nextSeq: 5, delivered: 0, floor: 3,
		pending: []Record{
			{seq: 4, topic: topic, payload: json.RawMessage(`{"n":4}`)},
		},
	}
	if err := store.Save(t.Context(), state); err != nil {
		t.Fatal(err)
	}

	var active atomic.Bool
	var mu sync.Mutex
	var order []string
	var deliveredEvents []captured
	sub := NewSubscriber("example/gap-idle", "example", []string{topic}, func(_ context.Context, event string, params map[string]any) error {
		if !active.Load() {
			return ErrNotRunning
		}
		mu.Lock()
		order = append(order, event)
		deliveredEvents = append(deliveredEvents, captured{event: event, params: params})
		mu.Unlock()
		return nil
	}).WithDurable().WithActivate(func(context.Context) error {
		mu.Lock()
		order = append(order, "activate")
		mu.Unlock()
		active.Store(true)
		return nil
	})

	bus := New(store)
	defer bus.Close()
	if err := bus.Subscribe(t.Context(), sub); !errors.Is(err, ErrGap) {
		t.Fatalf("Subscribe() error = %v, want ErrGap", err)
	}

	waitFor(t, "activation, gap, and retained event", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(deliveredEvents) == 2
	})
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(order, []string{"activate", "event.gap", "event." + topic}) {
		t.Fatalf("order = %v, want [activate event.gap event.%s]", order, topic)
	}
	if deliveredEvents[0].params["from"] != 1 || deliveredEvents[0].params["to"] != 3 {
		t.Fatalf("gap params = %v, want from=1 to=3", deliveredEvents[0].params)
	}
	if int(deliveredEvents[1].params["n"].(float64)) != 4 {
		t.Fatalf("retained event = %v, want n=4", deliveredEvents[1].params)
	}
}

func TestDeliverGapDropsWhenRevokedOrStale(t *testing.T) {
	topics := HostTopics()
	topicA, topicB := topics[0], topics[1]

	t.Run("revoked guard drops gap without notifying", func(t *testing.T) {
		store := NewMemoryStore()
		state := Subscription{
			id: "example/gap-revoked", extension: "example", topics: []string{topicA}, durable: true,
			nextSeq: 4, delivered: 0, floor: 3,
		}
		if err := store.Save(t.Context(), state); err != nil {
			t.Fatal(err)
		}
		rec := &recorder{}
		sub := durableSubscriber("example/gap-revoked", "example", []string{topicA}, rec).
			WithGuard(func(string) error { return ErrRevoked })
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(t.Context(), sub); !errors.Is(err, ErrGap) {
			t.Fatalf("Subscribe() error = %v, want ErrGap", err)
		}
		waitFor(t, "revoked gap offset persisted", func() bool {
			return delivered(t, store, "example/gap-revoked") == 3
		})
		if rec.count() != 0 {
			t.Fatalf("revoked subscriber received %+v, want 0 notifications", rec.snapshot())
		}
	})

	t.Run("partial revocation filters gap topics", func(t *testing.T) {
		store := NewMemoryStore()
		var gate atomic.Bool
		gate.Store(true)
		rec := &recorder{notify: func(ctx context.Context, event string, params map[string]any) error {
			if event == "event."+topicA && params["hold"] == true {
				waitFor(t, "release hold", func() bool { return !gate.Load() })
			}
			return nil
		}}
		var revokeA atomic.Bool
		sub := durableSubscriber("example/gap-partial", "example", []string{topicA, topicB}, rec).
			WithQueue(1).
			WithGuard(func(topic string) error {
				if topic == topicA && revokeA.Load() {
					return ErrRevoked
				}
				return nil
			})
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(t.Context(), sub); err != nil {
			t.Fatal(err)
		}
		// Hold seq 1 in flight, then overflow seq 2 (topicA) and seq 3 (topicB).
		bus.Publish(topicA, map[string]any{"hold": true})
		waitFor(t, "seq 1 in flight", func() bool { return rec.count() == 1 })
		bus.Publish(topicA, map[string]any{"n": 2})
		bus.Publish(topicB, map[string]any{"n": 3})
		bus.Publish(topicB, map[string]any{"n": 4})
		revokeA.Store(true)
		gate.Store(false)

		waitFor(t, "filtered gap and retained event", func() bool {
			return delivered(t, store, "example/gap-partial") == 4
		})
		var gapEvent *captured
		for _, ev := range rec.snapshot() {
			if ev.event == "event.gap" {
				c := ev
				gapEvent = &c
				break
			}
		}
		if gapEvent == nil {
			t.Fatalf("expected event.gap in %+v", rec.snapshot())
		}
		if got, _ := gapEvent.params["topics"].([]string); !reflect.DeepEqual(got, []string{topicB}) {
			t.Fatalf("gap topics = %v, want [%s] (revoked %s must be filtered)", got, topicB, topicA)
		}
	})

	t.Run("restored unknown gap widened by revoked pending trim still delivers for allowed topic", func(t *testing.T) {
		store := NewMemoryStore()
		// Persisted state has an unreported gap 1..2 whose topics are unknown, plus
		// two retained pending records (seq 3 on topicA, seq 4 on topicB).
		// Restoring with queue capacity 1 trims seq 3 (topicA) into the existing gap,
		// leaving gap 1..3 with known topic [topicA] plus unknown range 1..2.
		// Even when topicA is revoked, topicB remains allowed so event.gap must still
		// be delivered (without leaking revoked topicA in params["topics"]).
		state := Subscription{
			id: "example/gap-partial-unknown", extension: "example", topics: []string{topicA, topicB}, durable: true,
			nextSeq: 5, delivered: 0, floor: 2,
			pending: []Record{
				{seq: 3, topic: topicA, payload: json.RawMessage(`{"n":3}`)},
				{seq: 4, topic: topicB, payload: json.RawMessage(`{"n":4}`)},
			},
		}
		if err := store.Save(t.Context(), state); err != nil {
			t.Fatal(err)
		}
		rec := &recorder{}
		sub := durableSubscriber("example/gap-partial-unknown", "example", []string{topicA, topicB}, rec).
			WithQueue(1).
			WithGuard(func(topic string) error {
				if topic == topicA {
					return ErrRevoked
				}
				return nil
			})
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(t.Context(), sub); !errors.Is(err, ErrGap) {
			t.Fatalf("Subscribe() error = %v, want ErrGap", err)
		}
		waitFor(t, "gap and retained allowed event delivered", func() bool {
			return delivered(t, store, "example/gap-partial-unknown") == 4
		})
		events := rec.snapshot()
		if len(events) != 2 || events[0].event != "event.gap" || events[1].event != "event."+topicB {
			t.Fatalf("events = %+v, want [event.gap, event.%s]", events, topicB)
		}
		if events[0].params["from"] != 1 || events[0].params["to"] != 3 {
			t.Fatalf("gap range = %v..%v, want 1..3", events[0].params["from"], events[0].params["to"])
		}
		if _, leaked := events[0].params["topics"]; leaked {
			t.Fatalf("revoked topic leaked in gap params: %+v", events[0].params)
		}
	})

	t.Run("activate ErrRevoked drops gap instead of spinning", func(t *testing.T) {
		store := NewMemoryStore()
		state := Subscription{
			id: "example/gap-act-revoked", extension: "example", topics: []string{topicA}, durable: true,
			nextSeq: 4, delivered: 0, floor: 3,
		}
		if err := store.Save(t.Context(), state); err != nil {
			t.Fatal(err)
		}
		var activations atomic.Int32
		sub := NewSubscriber("example/gap-act-revoked", "example", []string{topicA}, func(context.Context, string, map[string]any) error {
			return ErrNotRunning
		}).WithDurable().WithActivate(func(context.Context) error {
			activations.Add(1)
			return ErrRevoked
		})
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(t.Context(), sub); !errors.Is(err, ErrGap) {
			t.Fatalf("Subscribe() error = %v, want ErrGap", err)
		}
		waitFor(t, "revoked activate drops gap", func() bool {
			return delivered(t, store, "example/gap-act-revoked") == 3
		})
		if activations.Load() != 1 {
			t.Fatalf("activations = %d, want 1", activations.Load())
		}
	})

	t.Run("stale generation drops gap without notifying", func(t *testing.T) {
		store := NewMemoryStore()
		var gen atomic.Uint64
		gen.Store(1)
		hold := make(chan struct{})
		entered := make(chan struct{}, 1)
		var mu sync.Mutex
		var seen []captured
		sub := NewSubscriber("example/gap-stale", "example", []string{topicA}, func(_ context.Context, event string, params map[string]any) error {
			mu.Lock()
			seen = append(seen, captured{event: event, params: params})
			mu.Unlock()
			if params["hold"] == true {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-hold
			}
			return nil
		}).WithDurable().WithQueue(1).WithGeneration(gen.Load)

		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(t.Context(), sub); err != nil {
			t.Fatal(err)
		}
		bus.Publish(topicA, map[string]any{"hold": true})
		awaitSignal(t, "seq 1 in flight under gen 1", entered)
		// Overflow queue while seq 1 holds in-flight, creating a gap at seq 2.
		bus.Publish(topicA, map[string]any{"n": 2})
		bus.Publish(topicA, map[string]any{"n": 3})
		// Replace process generation before releasing seq 1.
		gen.Store(2)
		close(hold)

		waitFor(t, "stale gap and event dropped", func() bool {
			return delivered(t, store, "example/gap-stale") == 3
		})
		mu.Lock()
		defer mu.Unlock()
		if len(seen) != 1 || seen[0].event != "event."+topicA {
			t.Fatalf("stale generation received %+v, want only initial seq 1", seen)
		}
	})
}

func TestPostActivationReChecksGenerationAndLatches(t *testing.T) {
	topic := HostTopics()[0]

	t.Run("first activation latches generation for subsequent events", func(t *testing.T) {
		store := NewMemoryStore()
		var gen atomic.Uint64
		var mu sync.Mutex
		var seen []int
		sub := NewSubscriber("example/act-latch", "example", []string{topic}, func(_ context.Context, _ string, params map[string]any) error {
			if gen.Load() == 0 {
				return ErrNotRunning
			}
			mu.Lock()
			seen = append(seen, int(params["n"].(float64)))
			mu.Unlock()
			return nil
		}).WithDurable().WithGeneration(gen.Load).WithActivate(func(context.Context) error {
			gen.Store(1)
			return nil
		})

		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(t.Context(), sub); err != nil {
			t.Fatal(err)
		}
		bus.Publish(topic, map[string]any{"n": 1})
		waitFor(t, "event 1 delivered after activation", func() bool {
			return delivered(t, store, "example/act-latch") == 1
		})

		// Process restarts into generation 2; event 2 must be fenced out as stale
		// because generation 1 was latched when activation delivered event 1.
		gen.Store(2)
		bus.Publish(topic, map[string]any{"n": 2})
		waitFor(t, "stale event 2 dropped", func() bool {
			return delivered(t, store, "example/act-latch") == 2
		})
		mu.Lock()
		defer mu.Unlock()
		if !reflect.DeepEqual(seen, []int{1}) {
			t.Fatalf("delivered events = %v, want [1] only (event 2 must drop under gen 2)", seen)
		}
	})

	t.Run("generation change during activate blocks post-activation notify", func(t *testing.T) {
		store := NewMemoryStore()
		var gen atomic.Uint64
		gen.Store(1)
		var failNext atomic.Bool
		var mu sync.Mutex
		var seen []int
		sub := NewSubscriber("example/act-stale", "example", []string{topic}, func(_ context.Context, _ string, params map[string]any) error {
			if failNext.Swap(false) {
				return ErrNotRunning
			}
			mu.Lock()
			seen = append(seen, int(params["n"].(float64)))
			mu.Unlock()
			return nil
		}).WithDurable().WithGeneration(gen.Load).WithActivate(func(context.Context) error {
			// Activation brings up a new generation 2 after generation 1 already ran.
			gen.Store(2)
			return nil
		})

		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(t.Context(), sub); err != nil {
			t.Fatal(err)
		}
		bus.Publish(topic, map[string]any{"n": 1})
		waitFor(t, "event 1 latched gen 1", func() bool {
			return delivered(t, store, "example/act-stale") == 1
		})

		failNext.Store(true)
		bus.Publish(topic, map[string]any{"n": 2})
		waitFor(t, "event 2 dropped after stale activation", func() bool {
			return delivered(t, store, "example/act-stale") == 2
		})
		mu.Lock()
		defer mu.Unlock()
		if !reflect.DeepEqual(seen, []int{1}) {
			t.Fatalf("delivered events = %v, want [1] only (post-activate retry must not deliver to gen 2)", seen)
		}
	})
}
