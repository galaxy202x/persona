package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// fakePressureHub answers host.pressure with a scripted sequence of grades (the last repeats) and records when it
// was asked on the injected clock.
type fakePressureHub struct {
	mu      sync.Mutex
	answers []ext.Pressure
	err     error
	now     func() time.Time
	calls   []time.Time
}

func (h *fakePressureHub) HostPressure(context.Context) (ext.Pressure, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var at time.Time
	if h.now != nil {
		at = h.now()
	}
	h.calls = append(h.calls, at)
	if h.err != nil {
		return ext.Pressure{Tier: ext.PressureL0, Reasons: []string{}}, h.err
	}
	i := len(h.calls) - 1
	if i >= len(h.answers) {
		i = len(h.answers) - 1
	}
	p := h.answers[i]
	if p.Reasons == nil {
		p.Reasons = []string{}
	}
	return p, nil
}

func (h *fakePressureHub) asked() []time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

type testClock struct {
	mu  sync.Mutex
	cur time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cur
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cur = c.cur.Add(d)
}

// sleepLog records what a paced pass would wait, without sleeping.
type sleepLog struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (l *sleepLog) sleep(ctx context.Context, d time.Duration) error {
	l.mu.Lock()
	l.waits = append(l.waits, d)
	l.mu.Unlock()
	return ctx.Err()
}

func (l *sleepLog) recorded() []time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.waits)
}

// A hub without host.pressure (unsupported), a failed call and an unknown tier all run the pass as L0: no skip, no
// limits, no waits.
func TestHostPacerFailsOpen(t *testing.T) {
	for name, hub := range map[string]PressureHub{
		"older hub":  &fakePressureHub{answers: []ext.Pressure{{Tier: ext.PressureL0, Reasons: []string{ext.PressureReasonUnsupported}}}},
		"read error": &fakePressureHub{err: errors.New("host.pressure timed out")},
		"unknown tier": &fakePressureHub{answers: []ext.Pressure{{Tier: ext.PressureTier("L9"),
			Reasons: []string{ext.PressureReasonUnknownTier}}}},
		"L0": &fakePressureHub{answers: []ext.Pressure{{Tier: ext.PressureL0}}},
	} {
		t.Run(name, func(t *testing.T) {
			pacer := newHostPacer(hub)
			pc := pacer.decide(context.Background())
			if pc.Tier != ext.PressureL0 || pc.Skip || pc.MaxChunks != 0 || pc.Batch != 0 || pc.Gap != 0 || pc.SyncGap != 0 {
				t.Fatalf("pace = %+v", pc)
			}
		})
	}
	var none *hostPacer
	if pc := none.decide(context.Background()); pc.Tier != ext.PressureL0 || pc.Skip {
		t.Fatalf("nil pacer pace = %+v", pc)
	}
	if pc := newHostPacer(nil).decide(context.Background()); pc.Tier != ext.PressureL0 || pc.Skip {
		t.Fatalf("no hub pace = %+v", pc)
	}
}

// L1 slows the pass down and does less: smaller vector cap and batches with a gap, and a pause between computers.
func TestHostPacerL1Limits(t *testing.T) {
	clock := &testClock{cur: t0}
	pacer := newHostPacer(&fakePressureHub{answers: []ext.Pressure{{Tier: ext.PressureL1, Reasons: []string{"io_psi"}}}})
	pacer.Now = clock.now
	pc := pacer.decide(context.Background())
	if pc.Tier != ext.PressureL1 || pc.Skip || pc.MaxChunks != l1VecMaxChunks || pc.Batch != l1VecBatch ||
		pc.Gap != l1VecGap || pc.SyncGap != l1SyncGap {
		t.Fatalf("default L1 pace = %+v", pc)
	}
	pacer.L1MaxChunks, pacer.L1Batch, pacer.L1Gap, pacer.L1SyncGap = 10, 4, 20*time.Millisecond, 30*time.Millisecond
	pc = pacer.decide(context.Background())
	if pc.MaxChunks != 10 || pc.Batch != 4 || pc.Gap != 20*time.Millisecond || pc.SyncGap != 30*time.Millisecond {
		t.Fatalf("custom L1 pace = %+v", pc)
	}
}

// L2 skips the pass and holds every pass back until retry_after_ms has passed, without asking the hub meanwhile.
func TestHostPacerL2SkipsUntilRetryAfter(t *testing.T) {
	clock := &testClock{cur: t0}
	hub := &fakePressureHub{now: clock.now, answers: []ext.Pressure{
		{Tier: ext.PressureL2, RetryAfterMS: 9000, Reasons: []string{"db_fg_wait"}},
		{Tier: ext.PressureL0},
	}}
	pacer := newHostPacer(hub)
	pacer.Now = clock.now
	if pc := pacer.decide(context.Background()); pc.Tier != ext.PressureL2 || !pc.Skip {
		t.Fatalf("L2 pace = %+v", pc)
	}
	clock.add(8999 * time.Millisecond)
	if pc := pacer.decide(context.Background()); !pc.Skip {
		t.Fatalf("before retry_after_ms: %+v", pc)
	}
	if got := hub.asked(); len(got) != 1 {
		t.Fatalf("asked %d times during the L2 wait", len(got))
	}
	clock.add(time.Millisecond)
	if pc := pacer.decide(context.Background()); pc.Tier != ext.PressureL0 || pc.Skip {
		t.Fatalf("after retry_after_ms: %+v", pc)
	}
	got := hub.asked()
	if len(got) != 2 || !got[0].Equal(t0) || !got[1].Equal(t0.Add(9000*time.Millisecond)) {
		t.Fatalf("asked at %v", got)
	}
}

// L2 keeps its wait within bounds: at least l2MinWait with no hint or a shorter one, at most l2MaxWait.
func TestHostPacerL2WaitBounds(t *testing.T) {
	for name, tc := range map[string]struct {
		retryMS int64
		want    time.Duration
	}{
		"no hint":   {0, l2MinWait},
		"below min": {1000, l2MinWait},
		"hint":      {12000, 12 * time.Second},
		"huge":      {int64(10 * time.Hour / time.Millisecond), l2MaxWait},
	} {
		t.Run(name, func(t *testing.T) {
			clock := &testClock{cur: t0}
			hub := &fakePressureHub{now: clock.now, answers: []ext.Pressure{
				{Tier: ext.PressureL2, RetryAfterMS: tc.retryMS}, {Tier: ext.PressureL0},
			}}
			pacer := newHostPacer(hub)
			pacer.Now = clock.now
			if pc := pacer.decide(context.Background()); !pc.Skip {
				t.Fatal("L2 did not skip")
			}
			clock.add(tc.want - time.Millisecond)
			if pc := pacer.decide(context.Background()); !pc.Skip {
				t.Fatalf("asked again before %s", tc.want)
			}
			clock.add(time.Millisecond)
			if pc := pacer.decide(context.Background()); pc.Skip {
				t.Fatalf("still skipped after %s", tc.want)
			}
		})
	}
}

// recordingEmbedder records the size of each embed call, for checking L1 batches; done (when set) receives each call.
type recordingEmbedder struct {
	hashEmbedder
	mu      sync.Mutex
	batches []int
	done    chan int
}

func (e *recordingEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	e.mu.Lock()
	e.batches = append(e.batches, len(texts))
	e.mu.Unlock()
	if e.done != nil {
		e.done <- len(texts)
	}
	return e.hashEmbedder.Embed(ctx, texts)
}

func (e *recordingEmbedder) sizes() []int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.batches)
}

// Under L1 the vector refresh embeds at most MaxChunks exchanges in batches of at most Batch, waiting Gap between
// batches; the rest are embedded by the next refresh. The waits use the injected sleep, never the clock.
func TestVectorRefreshAtL1EmbedsFewerInSpacedBatches(t *testing.T) {
	sessions := t.TempDir()
	for _, id := range []string{"s1", "s2", "s3", "s4", "s5"} {
		writeSession(t, sessions, id, "/w/p", "question "+id, "answer "+id, t0)
	}
	st := &State{SessionDirs: []string{sessions}}
	clock := &testClock{cur: t0}
	hub := &fakePressureHub{now: clock.now, answers: []ext.Pressure{{Tier: ext.PressureL1, Reasons: []string{"io_psi"}}}}
	pacer := newHostPacer(hub)
	pacer.Now = clock.now
	pacer.L1MaxChunks, pacer.L1Batch, pacer.L1Gap = 3, 2, 50*time.Millisecond
	waits := &sleepLog{}
	pacer.Sleep = waits.sleep

	v := newVecService()
	v.configure(t.TempDir(), semanticHash, "", "")
	emb := &recordingEmbedder{hashEmbedder: hashEmbedder{dim: hashDim}}
	v.idx.emb = emb

	pc := pacer.decide(context.Background())
	if err := v.refreshAt(context.Background(), st, nil, pc); err != nil {
		t.Fatal(err)
	}
	if got := emb.sizes(); !slices.Equal(got, []int{2, 1}) {
		t.Fatalf("first L1 pass batches = %v, want [2 1]", got)
	}
	if got := waits.recorded(); !slices.Equal(got, []time.Duration{50 * time.Millisecond}) {
		t.Fatalf("first L1 pass waits = %v", got)
	}
	if got := v.index().stats().Chunks; got != 3 {
		t.Fatalf("first L1 pass embedded %d chunks, want 3", got)
	}
	if !clock.now().Equal(t0) {
		t.Fatalf("the pass read the wall clock: %v", clock.now())
	}

	// The next pass finishes what the first left, in one batch, so no gap is needed.
	if err := v.refreshAt(context.Background(), st, nil, pc); err != nil {
		t.Fatal(err)
	}
	if got := emb.sizes(); !slices.Equal(got, []int{2, 1, 2}) {
		t.Fatalf("second L1 pass batches = %v", got)
	}
	if got := waits.recorded(); len(got) != 1 {
		t.Fatalf("second L1 pass waited again: %v", got)
	}
	if got := v.index().stats().Chunks; got != 5 {
		t.Fatalf("after the second pass %d chunks, want 5", got)
	}

	// At L0 the same work goes in one batch and waits for nothing.
	v2 := newVecService()
	v2.configure(t.TempDir(), semanticHash, "", "")
	emb2 := &recordingEmbedder{hashEmbedder: hashEmbedder{dim: hashDim}}
	v2.idx.emb = emb2
	waits2 := &sleepLog{}
	l0pacer := newHostPacer(&fakePressureHub{answers: []ext.Pressure{{Tier: ext.PressureL0}}})
	l0pacer.Sleep = waits2.sleep
	if err := v2.refreshAt(context.Background(), st, nil, l0pacer.decide(context.Background())); err != nil {
		t.Fatal(err)
	}
	if got := emb2.sizes(); !slices.Equal(got, []int{5}) || len(waits2.recorded()) != 0 {
		t.Fatalf("L0 batches = %v waits = %v", got, waits2.recorded())
	}
}

// The periodic vector loop skips a refresh at L2 and asks the hub again only after retry_after_ms; the next refresh
// then runs normally. No wall-clock sleep is used for the L2 wait.
func TestVectorLoopSkipsAtL2UntilRetryAfter(t *testing.T) {
	clock := &testClock{cur: t0}
	hub := &fakePressureHub{now: clock.now, answers: []ext.Pressure{
		{Tier: ext.PressureL2, RetryAfterMS: 7000, Reasons: []string{"db_fg_wait"}},
		{Tier: ext.PressureL0},
	}}
	pacer := newHostPacer(hub)
	pacer.Now = clock.now
	waits := &sleepLog{}
	pacer.Sleep = waits.sleep
	decided := make(chan pace, 8)
	pacer.AfterDecide = func(pc pace) { decided <- pc }

	sessions := t.TempDir()
	writeSession(t, sessions, "sess-new", "/w/p", "new conversation after L2", "answer", t0)
	v := newVecService()
	v.configure(t.TempDir(), semanticHash, "", "")
	v.setPacer(pacer)
	committed := make(chan struct{}, 1)
	v.afterCommit = func() { committed <- struct{}{} }
	stCalls := make(chan struct{}, 4)
	st := func() *State {
		stCalls <- struct{}{}
		return &State{SessionDirs: []string{sessions}}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := make(chan struct{})
	first, every := make(chan time.Time), make(chan time.Time)
	done := make(chan struct{})
	go func() {
		v.runLoop(ctx, stop, first, every, st, nil, pacer)
		close(done)
	}()

	first <- t0
	if pc := <-decided; pc.Tier != ext.PressureL2 || !pc.Skip {
		t.Fatalf("first pass pace = %+v", pc)
	}
	every <- t0 // still inside the L2 wait: skipped without asking the hub
	if pc := <-decided; pc.Tier != ext.PressureL2 || !pc.Skip || len(hub.asked()) != 1 {
		t.Fatalf("pass inside the L2 wait: pace = %+v, asks = %d", pc, len(hub.asked()))
	}
	clock.add(7000 * time.Millisecond)
	every <- t0 // the wait is over: asks again and refreshes
	if pc := <-decided; pc.Tier != ext.PressureL0 || pc.Skip {
		t.Fatalf("pass after the L2 wait: pace = %+v", pc)
	}
	select {
	case <-committed:
	case <-time.After(10 * time.Second):
		t.Fatal("no refresh after the L2 wait")
	}
	if got := hub.asked(); len(got) != 2 || !got[1].Equal(t0.Add(7000*time.Millisecond)) {
		t.Fatalf("asked at %v", got)
	}
	if n := len(stCalls); n != 1 {
		t.Fatalf("state read %d times, want 1 (the skipped pass does not read it)", n)
	}
	if n := v.index().stats().Chunks; n == 0 {
		t.Fatal("the refresh after the L2 wait indexed nothing")
	}
	if got := waits.recorded(); len(got) != 0 {
		t.Fatalf("the L2 wait slept: %v", got)
	}
	close(stop)
	<-done
}

// The periodic vector loop at L1 embeds in paces spaced by the injected sleep.
func TestVectorLoopAtL1UsesInjectedGap(t *testing.T) {
	clock := &testClock{cur: t0}
	hub := &fakePressureHub{now: clock.now, answers: []ext.Pressure{{Tier: ext.PressureL1, Reasons: []string{"io_psi"}}}}
	pacer := newHostPacer(hub)
	pacer.Now = clock.now
	pacer.L1MaxChunks, pacer.L1Batch, pacer.L1Gap = 2, 1, 3*time.Millisecond
	waits := &sleepLog{}
	pacer.Sleep = waits.sleep

	sessions := t.TempDir()
	writeSession(t, sessions, "sess-a", "/w/p", "alpha question", "alpha answer", t0)
	writeSession(t, sessions, "sess-b", "/w/p", "beta question", "beta answer", t0)
	v := newVecService()
	v.configure(t.TempDir(), semanticHash, "", "")
	v.setPacer(pacer)
	idx := v.index()
	emb := &recordingEmbedder{hashEmbedder: hashEmbedder{dim: hashDim}, done: make(chan int, 8)}
	idx.emb = emb

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := make(chan struct{})
	first, every := make(chan time.Time), make(chan time.Time)
	done := make(chan struct{})
	go func() {
		v.runLoop(ctx, stop, first, every, func() *State { return &State{SessionDirs: []string{sessions}} }, nil, pacer)
		close(done)
	}()
	first <- t0
	for i, want := range []int{1, 1} {
		select {
		case n := <-emb.done:
			if n != want {
				t.Fatalf("batch %d has %d exchanges, want %d", i, n, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the L1 refresh did not embed")
		}
	}
	if got := waits.recorded(); !slices.Equal(got, []time.Duration{3 * time.Millisecond}) {
		t.Fatalf("waits = %v, want [3ms]", got)
	}
	close(stop)
	<-done
}

// signalingNodes is fakeNodes that reports every node call on a channel, so tests wait on events, not on the clock.
type signalingNodes struct {
	*fakeNodes
	ch chan string
}

func (s *signalingNodes) Call(ctx context.Context, machine, method string, params, out any) error {
	err := s.fakeNodes.Call(ctx, machine, method, params, out)
	if strings.HasSuffix(method, "sac.index") {
		s.ch <- method
	}
	return err
}

func receiveN(t *testing.T, ch chan string, n int) {
	t.Helper()
	for i := range n {
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out waiting for node call %d of %d", i+1, n)
		}
	}
}

// The periodic sync loop at L1 pauses between the computers it syncs.
func TestSyncLoopAtL1PausesBetweenComputers(t *testing.T) {
	tf := newTestFleet(t)
	clock := &testClock{cur: t0}
	hub := &fakePressureHub{now: clock.now, answers: []ext.Pressure{{Tier: ext.PressureL1, Reasons: []string{"io_psi"}}}}
	pacer := newHostPacer(hub)
	pacer.Now = clock.now
	pacer.L1SyncGap = 25 * time.Millisecond
	waits := &sleepLog{}
	pacer.Sleep = waits.sleep
	tf.f.pacer = pacer
	calls := &signalingNodes{fakeNodes: tf.nodes, ch: make(chan string, 8)}
	tf.f.nodes = calls

	stop := make(chan struct{})
	first, every := make(chan time.Time), make(chan time.Time)
	done := make(chan struct{})
	go func() {
		tf.f.runSyncLoop(stop, first, every)
		close(done)
	}()
	first <- t0
	receiveN(t, calls.ch, 2)
	if got := waits.recorded(); !slices.Equal(got, []time.Duration{25 * time.Millisecond}) {
		t.Fatalf("waits = %v, want [25ms]", got)
	}
	close(stop)
	<-done
}

// The periodic sync loop at L2 skips the sync and asks the hub again only after retry_after_ms.
func TestSyncLoopSkipsAtL2UntilRetryAfter(t *testing.T) {
	tf := newTestFleet(t)
	clock := &testClock{cur: t0}
	hub := &fakePressureHub{now: clock.now, answers: []ext.Pressure{
		{Tier: ext.PressureL2, RetryAfterMS: 8000, Reasons: []string{"db_fg_wait"}},
		{Tier: ext.PressureL0},
	}}
	pacer := newHostPacer(hub)
	pacer.Now = clock.now
	pacer.Sleep = (&sleepLog{}).sleep
	decided := make(chan pace, 8)
	pacer.AfterDecide = func(pc pace) { decided <- pc }
	tf.f.pacer = pacer
	calls := &signalingNodes{fakeNodes: tf.nodes, ch: make(chan string, 8)}
	tf.f.nodes = calls

	stop := make(chan struct{})
	first, every := make(chan time.Time), make(chan time.Time)
	done := make(chan struct{})
	go func() {
		tf.f.runSyncLoop(stop, first, every)
		close(done)
	}()
	first <- t0
	if pc := <-decided; pc.Tier != ext.PressureL2 || !pc.Skip {
		t.Fatalf("first pass pace = %+v", pc)
	}
	every <- t0 // inside the L2 wait: skipped without asking the hub
	if pc := <-decided; !pc.Skip || len(hub.asked()) != 1 {
		t.Fatalf("pass inside the L2 wait: pace = %+v, asks = %d", pc, len(hub.asked()))
	}
	clock.add(8000 * time.Millisecond)
	every <- t0 // asks again and syncs
	if pc := <-decided; pc.Tier != ext.PressureL0 || pc.Skip {
		t.Fatalf("pass after the L2 wait: pace = %+v", pc)
	}
	receiveN(t, calls.ch, 2)
	if got := hub.asked(); len(got) != 2 || !got[1].Equal(t0.Add(8000*time.Millisecond)) {
		t.Fatalf("asked at %v", got)
	}
	close(stop)
	<-done
}
