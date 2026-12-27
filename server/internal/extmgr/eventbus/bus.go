// Package eventbus delivers the host's extension events, optionally durably.
//
// A durable subscription is opt-in per subscription. With none enabled the bus
// keeps the live event wire exactly as it was and writes nothing. With one
// enabled, the bus records each matching event for that subscriber before it
// returns from Publish, delivers it in order from that subscriber's own
// delivery offset, and replays what was not delivered after a restart. The
// offset belongs to one subscription; it is never a cursor shared by an
// extension or by several subscribers.
//
// A slow subscriber gets a bounded queue and loses its oldest waiting events,
// which it is told about with an explicit event.gap. A revoked permission, a
// disabled extension or a replaced process generation stops delivery instead
// of continuing with stale authority.
//
//persona:layer application
package eventbus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	// ErrNoStore means a durable subscription was asked for without a store.
	ErrNoStore = errors.New("eventbus: durable subscription needs a store")
	// ErrInvalidSubscription means a subscription is incomplete or malformed.
	ErrInvalidSubscription = errors.New("eventbus: invalid subscription")
	// ErrClosed means the bus no longer accepts subscriptions or events.
	ErrClosed = errors.New("eventbus: bus closed")
	// ErrGap means the subscriber's delivery offset is older than what the bus
	// still retains; the subscriber is told with event.gap and continues from
	// the oldest retained event.
	ErrGap = errors.New("eventbus: durable delivery offset expired")
	// ErrRevoked means the subscription may no longer be delivered to.
	ErrRevoked = errors.New("eventbus: subscription revoked")
	// ErrStaleGeneration means the subscriber's process generation changed.
	ErrStaleGeneration = errors.New("eventbus: subscriber generation changed")
	// ErrNotRunning means the subscriber's process is not running now.
	ErrNotRunning = errors.New("eventbus: subscriber is not running")
)

// GapError is the explicit signal that events were not retained for a
// subscriber. From and To are delivery sequence numbers, both inclusive.
type GapError struct {
	from, to      uint64
	topics        []string
	unknownTopics bool
}

// From is the first sequence number that is no longer retained.
func (e *GapError) From() uint64 { return e.from }

// To is the last sequence number that is no longer retained.
func (e *GapError) To() uint64 { return e.to }

// Topics names the dropped events' topics, when known.
func (e *GapError) Topics() []string { return append([]string(nil), e.topics...) }

func (e *GapError) Error() string {
	return fmt.Sprintf("%v: %d..%d are no longer retained", ErrGap, e.from, e.to)
}

// Unwrap makes errors.Is(err, ErrGap) true for a gap signal.
func (e *GapError) Unwrap() error { return ErrGap }

func (e *GapError) clone() *GapError {
	if e == nil {
		return nil
	}
	return &GapError{
		from:          e.from,
		to:            e.to,
		topics:        append([]string(nil), e.topics...),
		unknownTopics: e.unknownTopics,
	}
}

func (e *GapError) addTopic(topic string) {
	if topic == "" {
		e.unknownTopics = true
		return
	}
	for _, existing := range e.topics {
		if existing == topic {
			return
		}
	}
	e.topics = append(e.topics, topic)
}

// NotifyFunc delivers one event to a subscriber, named as the extension wire
// names it ("event."+topic for an event, "event.gap" for a gap).
type NotifyFunc func(ctx context.Context, event string, params map[string]any) error

// GuardFunc says whether delivery to the subscriber is allowed now. A
// non-nil error stops delivery and drops the waiting event; the guard is the
// caller's check of the extension's enabled state, contribution switch and
// granted scopes.
type GuardFunc func(topic string) error

// ActivateFunc starts an idle subscriber so the event can be delivered.
type ActivateFunc func(ctx context.Context) error

// GenerationFunc reports the subscriber's active process generation, 0 when
// it has none. A generation that differs from the one delivery began under
// stops delivery: the process it was meant for is gone.
type GenerationFunc func() uint64

// Subscriber is one subscription, made with NewSubscriber and its With
// methods. Durable is the explicit opt-in; false keeps the legacy live
// behavior and writes nothing.
type Subscriber struct {
	id         string
	extension  string
	topics     []string
	durable    bool
	queue      int
	guard      GuardFunc
	generation GenerationFunc
	activate   ActivateFunc
	notify     NotifyFunc
}

// NewSubscriber returns a live subscription for one extension's contribution.
// It writes nothing until WithDurable is called.
func NewSubscriber(id, extension string, topics []string, notify NotifyFunc) Subscriber {
	return Subscriber{id: id, extension: extension, topics: append([]string(nil), topics...), notify: notify}
}

// WithDurable is the explicit opt-in to durable delivery and recording.
func (s Subscriber) WithDurable() Subscriber { s.durable = true; return s }

// WithQueue bounds the events waiting for a slow subscriber; 0 uses
// DefaultQueue. When it is full the oldest waiting event is dropped.
func (s Subscriber) WithQueue(n int) Subscriber { s.queue = n; return s }

// WithGuard sets the check made before every delivery.
func (s Subscriber) WithGuard(f GuardFunc) Subscriber { s.guard = f; return s }

// WithGeneration sets the process generation delivery is fenced to.
func (s Subscriber) WithGeneration(f GenerationFunc) Subscriber { s.generation = f; return s }

// WithActivate sets how an idle subscriber is started for an event.
func (s Subscriber) WithActivate(f ActivateFunc) Subscriber { s.activate = f; return s }

// DefaultQueue is the number of events a durable subscriber may have waiting.
const DefaultQueue = 256

// retryDelay is how long a worker waits before retrying an event whose
// subscriber is not ready yet.
const retryDelay = 20 * time.Millisecond

// Option changes a bus before it is used.
type Option func(*Bus)

// WithLogf receives store and delivery problems. The bus never fails a
// publisher because a log line could not be written.
func WithLogf(logf func(string, ...any)) Option {
	return func(b *Bus) {
		if logf != nil {
			b.logf = logf
		}
	}
}

// Bus routes host events to its subscribers. Its zero value is not usable;
// call New.
type Bus struct {
	store Store
	logf  func(string, ...any)
	now   func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	subs     map[string]*subscription
	starting map[string]*startingSub
	closed   bool

	// saveMu serializes snapshot capture and Store.Save so a stale snapshot
	// can never be written after a newer one. Callers never hold b.mu or s.mu
	// when acquiring it, and subscriber callbacks run without it.
	saveMu sync.Mutex
}

// New returns a bus. A nil store disables durable subscriptions; live
// subscribers still work.
func New(store Store, opts ...Option) *Bus {
	ctx, cancel := context.WithCancel(context.Background())
	b := &Bus{store: store, now: time.Now, ctx: ctx, cancel: cancel, subs: map[string]*subscription{},
		starting: map[string]*startingSub{}, logf: func(string, ...any) {}}
	for _, opt := range opts {
		opt(b)
	}
	return b
}

// subscription is one subscriber's queue and durable delivery offset.
// pending holds the waiting events; inflight is the single event the worker is
// delivering now, kept apart so overflow never evicts it.
type subscription struct {
	cfg      Subscriber
	capacity int

	mu        sync.Mutex
	pending   []Record
	inflight  *Record
	nextSeq   uint64
	delivered uint64
	floor     uint64
	gap       *GapError
	gen       uint64
	closed    bool
	wake      chan struct{}
}

func (s *subscription) wants(topic string) bool {
	for _, t := range s.cfg.topics {
		if t == topic {
			return true
		}
	}
	return false
}

// startingSub holds the events published while a subscription is still
// starting. The subscription is not in b.subs until Store.Load, restore and
// the initial save finish, so Publish buffers matching events here instead of
// dropping them. Once done is set, Publish records directly into s.
//
// The buffer is bounded like the live delivery queue: overflow drops the
// oldest buffered event and counts it, with its topic, so the drop becomes a
// gap once Store.Load supplies the restored sequence numbers.
type startingSub struct {
	s        *subscription
	mu       sync.Mutex
	buffered []bufferedEvent
	dropped  int
	topics   []string
	done     bool
	failed   bool
}

// bufferedEvent is one event captured before the subscription could record it.
type bufferedEvent struct {
	topic   string
	payload json.RawMessage
	at      time.Time
}

func (st *startingSub) wants(topic string) bool { return st.s.wants(topic) }

// fail drops any buffered events and makes later Publish calls ignore this
// starting subscription.
func (st *startingSub) fail() {
	st.mu.Lock()
	st.failed = true
	st.buffered = nil
	st.dropped = 0
	st.topics = nil
	st.mu.Unlock()
}

// bufferLocked adds one event to the bounded startup buffer. Like the live
// queue, a full buffer drops its oldest waiting event and records the drop for
// the gap reported once startup commits. The caller holds st.mu.
func (st *startingSub) bufferLocked(ev bufferedEvent) {
	limit := st.s.capacity
	if len(st.buffered) >= limit {
		if len(st.buffered) > 0 {
			dropped := st.buffered[0]
			st.buffered[0] = bufferedEvent{}
			st.buffered = st.buffered[1:]
			st.recordDropLocked(dropped.topic)
			st.buffered = append(st.buffered, ev)
		} else {
			st.recordDropLocked(ev.topic)
		}
		return
	}
	st.buffered = append(st.buffered, ev)
}

// recordDropLocked counts one overflowed startup event and keeps its topic for
// the gap signal. Startup sequence numbers are assigned when the buffer drains
// after Store.Load, so only the count and distinct topics are kept here. The
// caller holds st.mu.
func (st *startingSub) recordDropLocked(topic string) {
	st.dropped++
	if topic == "" {
		return
	}
	for _, existing := range st.topics {
		if existing == topic {
			return
		}
	}
	st.topics = append(st.topics, topic)
}

// drainLocked moves the startup buffer into s. When startup overflowed, the
// buffer is full, so every existing pending event is older than the retained
// startup events and is evicted first. Overflowed startup events then take the
// next contiguous sequence range and are recorded in one step, and retained
// events are appended through the live queue's bounded overflow rule. Startup
// topics are added after restored pending drops so gap topics follow sequence
// order. The caller holds st.mu and s.mu. It returns how many startup events
// were accounted for.
func (st *startingSub) drainLocked() int {
	s := st.s
	if st.dropped > 0 {
		for len(s.pending) > 0 {
			dropped := s.pending[0]
			s.pending[0] = Record{}
			s.pending = s.pending[1:]
			s.recordDropLocked(dropped)
		}
		s.pending = nil
		from := s.nextSeq
		to := from + uint64(st.dropped) - 1
		s.recordDropRangeLocked(from, to)
		s.nextSeq = to + 1
	}
	moved := st.dropped
	for _, ev := range st.buffered {
		s.appendLocked(ev.topic, ev.payload, ev.at)
		moved++
	}
	if st.dropped > 0 && s.gap != nil {
		if len(st.topics) == 0 {
			s.gap.unknownTopics = true
		}
		for _, topic := range st.topics {
			s.gap.addTopic(topic)
		}
	}
	st.buffered = nil
	st.dropped = 0
	st.topics = nil
	return moved
}

func (s *subscription) kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Subscribe registers one subscription. A durable subscription loads its
// retained state and starts from that subscriber's own delivery offset. When
// the offset is older than the retained events, Subscribe returns a *GapError
// (errors.Is(err, ErrGap)) and the subscriber still runs: it is first told
// with event.gap, then receives what is retained.
//
// Events published while Load, restore and the initial save run are buffered in
// a bounded queue the size of the subscription's queue and recorded after the
// restored state, with the restored nextSeq, before the worker starts. Overflow
// drops the oldest buffered event and is reported as a gap. A failed start
// drops them and frees the ID for another call.
func (b *Bus) Subscribe(ctx context.Context, cfg Subscriber) error {
	if err := validate(cfg); err != nil {
		return err
	}
	if cfg.durable && b.store == nil {
		return ErrNoStore
	}
	capacity := cfg.queue
	if capacity <= 0 {
		capacity = DefaultQueue
	}
	s := &subscription{cfg: cfg, capacity: capacity, wake: make(chan struct{}, 1)}
	st := &startingSub{s: s}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return ErrClosed
	}
	if _, exists := b.subs[cfg.id]; exists {
		b.mu.Unlock()
		return fmt.Errorf("%w: %q is already subscribed", ErrInvalidSubscription, cfg.id)
	}
	if b.starting == nil {
		b.starting = map[string]*startingSub{}
	}
	if _, exists := b.starting[cfg.id]; exists {
		b.mu.Unlock()
		return fmt.Errorf("%w: %q is already subscribed", ErrInvalidSubscription, cfg.id)
	}
	b.starting[cfg.id] = st
	b.mu.Unlock()

	committed := false
	defer func() {
		if !committed {
			b.abortStarting(cfg.id, st)
		}
	}()

	var gapErr *GapError
	if cfg.durable {
		states, err := b.store.Load(ctx)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if b.isClosed() {
			return ErrClosed
		}
		for _, state := range states {
			if state.id == cfg.id && state.extension == cfg.extension {
				s.restore(state)
				break
			}
		}
		if s.nextSeq == 0 {
			s.nextSeq = 1
		}
		// Record events published while Load ran after the restored state.
		st.mu.Lock()
		s.mu.Lock()
		st.drainLocked()
		s.mu.Unlock()
		st.mu.Unlock()
		if err := b.save(s); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	// Events published while the initial save ran are still buffered; record
	// them after the restored state and persist them before the worker starts.
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return ErrClosed
	}
	if _, exists := b.subs[cfg.id]; exists {
		b.mu.Unlock()
		return fmt.Errorf("%w: %q is already subscribed", ErrInvalidSubscription, cfg.id)
	}
	st.mu.Lock()
	s.mu.Lock()
	drained := st.drainLocked()
	if s.gap != nil {
		gapErr = s.gap.clone()
	} else {
		gapErr = nil
	}
	s.mu.Unlock()
	st.done = true
	st.mu.Unlock()
	b.mu.Unlock()

	if cfg.durable && drained > 0 {
		if err := b.save(s); err != nil {
			return err
		}
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return ErrClosed
	}
	if _, exists := b.subs[cfg.id]; exists {
		b.mu.Unlock()
		return fmt.Errorf("%w: %q is already subscribed", ErrInvalidSubscription, cfg.id)
	}
	delete(b.starting, cfg.id)
	b.subs[cfg.id] = s
	committed = true
	if cfg.durable {
		b.wg.Add(1)
	}
	b.mu.Unlock()

	if cfg.durable {
		go b.run(s)
		s.kick()
	}
	if gapErr != nil {
		return gapErr
	}
	return nil
}

// abortStarting rolls back an unfinished subscription. Buffered events are
// dropped and the ID is free for a later Subscribe.
func (b *Bus) abortStarting(id string, st *startingSub) {
	st.fail()
	b.mu.Lock()
	if b.starting[id] == st {
		delete(b.starting, id)
	}
	b.mu.Unlock()
	st.s.mu.Lock()
	st.s.closed = true
	st.s.mu.Unlock()
}

func (b *Bus) isClosed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closed
}

func (b *Bus) remove(id string) {
	b.mu.Lock()
	delete(b.subs, id)
	delete(b.starting, id)
	b.mu.Unlock()
}

func (s *subscription) restore(state Subscription) {
	s.nextSeq = state.nextSeq
	s.delivered = state.delivered
	s.floor = state.floor
	s.pending = cloneRecords(state.pending)
	s.inflight = nil
	for _, r := range s.pending {
		if r.seq >= s.nextSeq {
			s.nextSeq = r.seq + 1
		}
	}
	s.rebuildGap()
	// A restored queue can exceed the current capacity after a capacity
	// change. Keep the newest events and record the oldest as dropped, matching
	// the live queue's bounded overflow rule.
	for len(s.pending) > s.capacity {
		dropped := s.pending[0]
		s.pending[0] = Record{}
		s.pending = s.pending[1:]
		s.recordDropLocked(dropped)
	}
	if len(s.pending) == 0 {
		s.pending = nil
	}
}

// rebuildGap derives the unreported dropped range from the retained state.
// Retained events below floor can only be a restored in-flight head, which is
// delivered before the gap that follows it.
func (s *subscription) rebuildGap() {
	s.gap = nil
	if s.delivered >= s.floor {
		return
	}
	start := s.delivered + 1
	i := 0
	for i < len(s.pending) && s.pending[i].seq < start {
		i++
	}
	for start <= s.floor && i < len(s.pending) && s.pending[i].seq == start {
		start++
		i++
	}
	if start <= s.floor {
		s.gap = &GapError{from: start, to: s.floor, unknownTopics: true}
	}
}

// Publish tells every matching subscriber about topic. A durable subscriber's
// event is recorded before Publish returns, so a restart replays it. Publish
// never waits for a subscriber to finish delivering.
func (b *Bus) Publish(topic string, payload map[string]any) {
	if !IsHostTopic(topic) {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	matched := make([]*subscription, 0, len(b.subs))
	for _, s := range b.subs {
		if s.wants(topic) {
			matched = append(matched, s)
		}
	}
	starting := make([]*startingSub, 0, len(b.starting))
	for _, st := range b.starting {
		if st.s.cfg.durable && st.wants(topic) {
			starting = append(starting, st)
		}
	}
	b.mu.Unlock()

	for _, s := range matched {
		if s.cfg.durable {
			b.enqueue(s, topic, payload)
		}
	}
	if len(starting) > 0 {
		b.publishStarting(starting, topic, payload)
	}
	// The live wire stays synchronous, exactly as it was before durable
	// subscriptions existed: no queue, no write and the same event name.
	for _, s := range matched {
		if !s.cfg.durable {
			b.deliverLive(s, topic, payload)
		}
	}
}

// publishStarting records one event for durable subscriptions that are still
// starting. While startup is in progress the event is buffered for the
// subscription to drain after restore; once startup has committed its restored
// state it is recorded directly.
func (b *Bus) publishStarting(starting []*startingSub, topic string, payload map[string]any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		for _, st := range starting {
			b.logf("eventbus: %s: cannot record %s: %v", st.s.cfg.id, topic, err)
		}
		return
	}
	now := b.now()
	for _, st := range starting {
		st.mu.Lock()
		switch {
		case st.failed:
			st.mu.Unlock()
		case st.done:
			s := st.s
			st.mu.Unlock()
			b.enqueueRaw(s, topic, raw, now)
		default:
			st.bufferLocked(bufferedEvent{topic: topic, payload: raw, at: now})
			st.mu.Unlock()
		}
	}
}

func (b *Bus) enqueue(s *subscription, topic string, payload map[string]any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		b.logf("eventbus: %s: cannot record %s: %v", s.cfg.id, topic, err)
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.appendLocked(topic, raw, b.now())
	s.mu.Unlock()

	if err := b.save(s); err != nil {
		b.logf("eventbus: %s: cannot persist %s: %v", s.cfg.id, topic, err)
	}
	s.kick()
}

// enqueueRaw records an event whose payload is already marshaled.
func (b *Bus) enqueueRaw(s *subscription, topic string, raw json.RawMessage, at time.Time) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.appendLocked(topic, raw, at)
	s.mu.Unlock()

	if err := b.save(s); err != nil {
		b.logf("eventbus: %s: cannot persist %s: %v", s.cfg.id, topic, err)
	}
	s.kick()
}

// appendLocked records one event, assigning the next sequence and applying the
// bounded-queue overflow rule. The caller holds s.mu.
func (s *subscription) appendLocked(topic string, raw json.RawMessage, at time.Time) {
	rec := Record{seq: s.nextSeq, topic: topic, payload: raw, at: at}
	s.nextSeq++
	// The in-flight event occupies one queue slot; overflow drops the oldest
	// waiting event and never the one already being delivered. When a
	// capacity-1 queue holds only the in-flight head, the new event overflows.
	limit := s.capacity
	if s.inflight != nil {
		limit--
	}
	if limit < 0 {
		limit = 0
	}
	if limit == 0 {
		for len(s.pending) > 0 {
			dropped := s.pending[0]
			s.pending[0] = Record{}
			s.pending = s.pending[1:]
			s.recordDropLocked(dropped)
		}
		s.pending = nil
		s.recordDropLocked(rec)
		return
	}
	for len(s.pending) >= limit {
		dropped := s.pending[0]
		s.pending[0] = Record{}
		s.pending = s.pending[1:]
		s.recordDropLocked(dropped)
	}
	s.pending = append(s.pending, rec)
}

// recordDropLocked advances floor and widens the unreported gap for one
// dropped event. The caller holds s.mu.
func (s *subscription) recordDropLocked(dropped Record) {
	if dropped.seq > s.floor {
		s.floor = dropped.seq
	}
	if s.gap == nil {
		s.gap = &GapError{from: dropped.seq, to: s.floor}
	}
	if dropped.seq < s.gap.from {
		s.gap.from = dropped.seq
	}
	if dropped.seq > s.gap.to {
		s.gap.to = dropped.seq
	}
	if s.floor > s.gap.to {
		s.gap.to = s.floor
	}
	s.gap.addTopic(dropped.topic)
}

// recordDropRangeLocked advances floor and widens the unreported gap for a
// contiguous range of dropped sequences [from, to], matching recording each
// sequence in order in O(1). The caller holds s.mu.
func (s *subscription) recordDropRangeLocked(from, to uint64) {
	if to > s.floor {
		s.floor = to
	}
	if s.gap == nil {
		s.gap = &GapError{from: from, to: s.floor}
	}
	if from < s.gap.from {
		s.gap.from = from
	}
	if to > s.gap.to {
		s.gap.to = to
	}
	if s.floor > s.gap.to {
		s.gap.to = s.floor
	}
}

func (b *Bus) deliverLive(s *subscription, topic string, payload map[string]any) {
	if err := b.guard(s, topic); err != nil {
		return
	}
	if err := s.cfg.notify(b.ctx, eventName(topic), payload); err != nil {
		b.logf("eventbus: %s: live %s: %v", s.cfg.id, topic, err)
	}
}

// run delivers one subscription's queue in order. It is the only goroutine
// that removes an event or advances the offset.
func (b *Bus) run(s *subscription) {
	defer b.wg.Done()
	defer s.clearInflight()
	for {
		select {
		case <-b.ctx.Done():
			return
		case <-s.wake:
		}
		for b.ctx.Err() == nil {
			rec, gap, ok := s.nextDelivery()
			if !ok {
				break
			}
			if gap != nil {
				if !b.deliverGap(s, gap) {
					return
				}
				continue
			}
			if err := b.guard(s, rec.topic); err != nil {
				s.drop(rec.seq)
				b.persist(s, "a dropped event")
				continue
			}
			if !b.generationAllowed(s) {
				s.drop(rec.seq)
				b.persist(s, "a dropped event")
				continue
			}
			err := s.cfg.notify(b.ctx, eventName(rec.topic), decode(rec.payload))
			if err != nil && s.cfg.activate != nil && b.ctx.Err() == nil {
				activateErr := s.cfg.activate(b.ctx)
				switch {
				case activateErr == nil:
					if b.guard(s, rec.topic) != nil || !b.generationAllowed(s) {
						s.drop(rec.seq)
						b.persist(s, "a dropped event")
						continue
					}
					err = s.cfg.notify(b.ctx, eventName(rec.topic), decode(rec.payload))
				case errors.Is(activateErr, ErrRevoked), errors.Is(activateErr, ErrStaleGeneration):
					s.drop(rec.seq)
					b.persist(s, "a dropped event")
					continue
				}
			}
			if err != nil {
				if b.ctx.Err() != nil {
					return
				}
				select {
				case <-b.ctx.Done():
					return
				case <-time.After(retryDelay):
				}
				continue
			}
			s.ack(rec.seq)
			b.persist(s, "the delivery offset")
		}
	}
}

func (b *Bus) persist(s *subscription, what string) {
	if err := b.save(s); err != nil {
		b.logf("eventbus: %s: cannot persist %s: %v", s.cfg.id, what, err)
	}
}

func (b *Bus) deliverGap(s *subscription, gap *GapError) bool {
	for {
		topics, allowed := b.gapTopicsAllowed(s, gap)
		if !allowed || !b.gapGenerationAllowed(s) {
			s.ackGap(gap.to)
			b.persist(s, "a dropped gap")
			return true
		}
		err := s.cfg.notify(b.ctx, "event.gap", gapParams(gap, topics))
		if err != nil && s.cfg.activate != nil && b.ctx.Err() == nil {
			activateErr := s.cfg.activate(b.ctx)
			switch {
			case activateErr == nil:
				topics, allowed = b.gapTopicsAllowed(s, gap)
				if !allowed || !b.gapGenerationAllowed(s) {
					s.ackGap(gap.to)
					b.persist(s, "a dropped gap")
					return true
				}
				err = s.cfg.notify(b.ctx, "event.gap", gapParams(gap, topics))
			case errors.Is(activateErr, ErrRevoked), errors.Is(activateErr, ErrStaleGeneration):
				s.ackGap(gap.to)
				b.persist(s, "a dropped gap")
				return true
			}
		}
		if err == nil {
			break
		}
		select {
		case <-b.ctx.Done():
			return false
		case <-time.After(retryDelay):
		}
	}
	s.ackGap(gap.to)
	b.persist(s, "the gap offset")
	return true
}

func gapParams(gap *GapError, topics []string) map[string]any {
	params := map[string]any{"from": int(gap.from), "to": int(gap.to)}
	if len(topics) > 0 {
		params["topics"] = topics
	}
	return params
}

// gapTopicsAllowed filters gap.topics through the subscription guard and reports
// whether any relevant topic remains permitted for delivery. When part of the
// gap has unknown topics (for example a range reconstructed after a restart and
// widened by over-capacity pending evictions), revoking only the known topics
// falls back to checking all configured topics so allowed missing events still
// trigger resynchronization without leaking revoked topic names.
func (b *Bus) gapTopicsAllowed(s *subscription, gap *GapError) ([]string, bool) {
	if s.cfg.guard == nil {
		return gap.topics, true
	}
	var allowed []string
	for _, topic := range gap.topics {
		if b.guard(s, topic) == nil {
			allowed = append(allowed, topic)
		}
	}
	if len(allowed) > 0 {
		return allowed, true
	}
	if len(gap.topics) > 0 && !gap.unknownTopics {
		return nil, false
	}
	if len(s.cfg.topics) == 0 {
		return nil, b.guard(s, "") == nil
	}
	for _, topic := range s.cfg.topics {
		if b.guard(s, topic) == nil {
			return nil, true
		}
	}
	return nil, false
}

// gapGenerationAllowed checks whether the current process generation is still
// compatible with an already-bound generation without latching a new generation
// on event.gap (preserving DeliverGapStart's unchanged-gen invariant).
func (b *Bus) gapGenerationAllowed(s *subscription) bool {
	if s.cfg.generation == nil {
		return true
	}
	current := s.cfg.generation()
	if current == 0 {
		return s.cfg.activate != nil
	}
	s.mu.Lock()
	gen := s.gen
	s.mu.Unlock()
	return gen == 0 || gen == current
}

func (b *Bus) guard(s *subscription, topic string) error {
	if s.cfg.guard == nil {
		return nil
	}
	if err := s.cfg.guard(topic); err != nil {
		if errors.Is(err, ErrRevoked) || errors.Is(err, ErrStaleGeneration) {
			return err
		}
		return ErrRevoked
	}
	return nil
}

// generationAllowed fences delivery to the process generation it began under.
// A subscriber that was idle when delivery began (0) adopts the generation
// that activation brought up; a different nonzero generation is stale.
func (b *Bus) generationAllowed(s *subscription) bool {
	if s.cfg.generation == nil {
		return true
	}
	current := s.cfg.generation()
	if current == 0 {
		return s.cfg.activate != nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen == 0 {
		s.gen = current
		return true
	}
	return s.gen == current
}

// nextDelivery returns the next item for the worker and moves a waiting event
// into the in-flight slot so overflow can never evict it. A retry returns the
// same in-flight event until it is acknowledged or dropped.
func (s *subscription) nextDelivery() (Record, *GapError, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight != nil {
		return *s.inflight, nil, true
	}
	if s.gap != nil && (len(s.pending) == 0 || s.pending[0].seq > s.gap.from) {
		return Record{}, s.gap.clone(), true
	}
	if len(s.pending) == 0 {
		return Record{}, nil, false
	}
	rec := s.pending[0]
	s.pending = s.pending[1:]
	s.inflight = &rec
	return rec, nil, true
}

// clearInflight returns an unacknowledged in-flight event to the front of the
// waiting queue when the worker exits, so a concurrent save or a restart never
// loses the head.
func (s *subscription) clearInflight() {
	s.mu.Lock()
	if s.inflight != nil {
		s.pending = append([]Record{*s.inflight}, s.pending...)
		s.inflight = nil
	}
	s.mu.Unlock()
}

func (s *subscription) peek() (Record, *GapError, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight != nil {
		return *s.inflight, nil, true
	}
	if s.gap != nil && (len(s.pending) == 0 || s.pending[0].seq > s.gap.from) {
		return Record{}, s.gap.clone(), true
	}
	if len(s.pending) == 0 {
		return Record{}, nil, false
	}
	return s.pending[0], nil, true
}

// ack removes the delivered event and advances this subscriber's offset.
func (s *subscription) ack(seq uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.inflight != nil && s.inflight.seq == seq:
		s.inflight = nil
	case len(s.pending) > 0 && s.pending[0].seq == seq:
		s.pending = s.pending[1:]
	default:
		return
	}
	if seq > s.delivered {
		s.delivered = seq
	}
}

// drop forgets an event the subscriber must not receive (revoked or stale),
// advancing the offset so a restart does not deliver it later.
func (s *subscription) drop(seq uint64) {
	s.ack(seq)
}

// ackGap records delivery of the reported gap range. If overflow widened the
// gap while it was being delivered, the remaining range stays pending for the
// next delivery.
func (s *subscription) ackGap(to uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gap != nil {
		switch {
		case to >= s.gap.to:
			s.gap = nil
		case to >= s.gap.from:
			s.gap.from = to + 1
		}
	}
	if to > s.delivered {
		s.delivered = to
	}
	if to > s.floor {
		s.floor = to
	}
}

func (s *subscription) state() Subscription {
	topics := append([]string(nil), s.cfg.topics...)
	sort.Strings(topics)
	var pending []Record
	if s.inflight != nil {
		pending = make([]Record, 0, len(s.pending)+1)
		pending = append(pending, cloneRecord(*s.inflight))
		for _, r := range s.pending {
			pending = append(pending, cloneRecord(r))
		}
	} else {
		pending = cloneRecords(s.pending)
	}
	return Subscription{
		id: s.cfg.id, extension: s.cfg.extension, topics: topics, durable: s.cfg.durable,
		nextSeq: s.nextSeq, delivered: s.delivered, floor: s.floor, pending: pending,
	}
}

// save records the subscriber's queue and offset. saveMu serializes snapshot
// capture and Store.Save: a later save always captures a state at least as new
// as an earlier one, so an older snapshot can never overwrite a newer one.
// The caller must not hold s.mu or b.mu.
func (b *Bus) save(s *subscription) error {
	b.saveMu.Lock()
	defer b.saveMu.Unlock()
	s.mu.Lock()
	state := s.state()
	s.mu.Unlock()
	return b.store.Save(b.ctx, state)
}

// Close stops every worker. Events already recorded for durable subscribers
// stay in the store for the next bus.
func (b *Bus) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	subs := make([]*subscription, 0, len(b.subs))
	for _, s := range b.subs {
		subs = append(subs, s)
	}
	b.mu.Unlock()

	for _, s := range subs {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
	}
	b.cancel()
	for _, s := range subs {
		s.kick()
	}
	b.wg.Wait()
}

// DurableSubscriptions is the number of durable subscriptions registered now.
func (b *Bus) DurableSubscriptions() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, s := range b.subs {
		if s.cfg.durable {
			n++
		}
	}
	return n
}

func validate(cfg Subscriber) error {
	switch {
	case cfg.id == "" || len(cfg.id) > 128:
		return fmt.Errorf("%w: id", ErrInvalidSubscription)
	case cfg.extension == "" || len(cfg.extension) > 64:
		return fmt.Errorf("%w: extension", ErrInvalidSubscription)
	case len(cfg.topics) == 0:
		return fmt.Errorf("%w: no topics", ErrInvalidSubscription)
	case cfg.notify == nil:
		return fmt.Errorf("%w: no notifier", ErrInvalidSubscription)
	}
	for _, topic := range cfg.topics {
		if !IsHostTopic(topic) {
			return fmt.Errorf("%w: %q is not a host topic", ErrInvalidSubscription, topic)
		}
	}
	if strings.ContainsAny(cfg.id, " \t\r\n") {
		return fmt.Errorf("%w: id has whitespace", ErrInvalidSubscription)
	}
	return nil
}

func eventName(topic string) string { return "event." + topic }

func decode(raw json.RawMessage) map[string]any {
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		return map[string]any{}
	}
	return out
}

func cloneRecord(r Record) Record {
	return Record{seq: r.seq, topic: r.topic, payload: append(json.RawMessage(nil), r.payload...), at: r.at}
}

func cloneRecords(in []Record) []Record {
	if len(in) == 0 {
		return nil
	}
	out := make([]Record, len(in))
	for i, r := range in {
		out[i] = cloneRecord(r)
	}
	return out
}
