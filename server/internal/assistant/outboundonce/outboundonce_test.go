package outboundonce

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The same hand-off asked twice while its card waits is one card, answered for both; once allowed it goes again
// without a card; a refusal or a different hand-off asks again.
func TestOutboundOnceAsksOncePerHandOff(t *testing.T) {
	var o Once
	ctx := context.Background()
	var asked atomic.Int32
	release := make(chan bool)
	ask := func() (bool, string, error) { asked.Add(1); return <-release, "allowed", nil }
	key := Key("lead", "agent_send", "words", "to an Agent")
	var wg sync.WaitGroup
	got := make([]bool, 2)
	for i := range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); got[i], _, _ = o.Confirm(ctx, key, ask) }()
	}
	waitFor(t, "the first card", func() bool { return asked.Load() == 1 })
	waitFor(t, "the second call to join the card", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		f := o.flight[key]
		return f != nil && f.joined == 1
	})
	release <- true
	wg.Wait()
	if asked.Load() != 1 || !got[0] || !got[1] {
		t.Fatalf("asked %d times, answers %v", asked.Load(), got)
	}
	if ok, _, err := o.Confirm(ctx, key, func() (bool, string, error) { return false, "", errors.New("asked again") }); !ok || err != nil {
		t.Fatalf("an allowed hand-off was asked about again: %v %v", ok, err)
	}
	other := Key("lead", "agent_send", "other words", "to an Agent")
	if ok, _, _ := o.Confirm(ctx, other, func() (bool, string, error) { return false, "declined", nil }); ok {
		t.Fatal("a refused hand-off went")
	}
	if ok, _, _ := o.Confirm(ctx, other, func() (bool, string, error) { return true, "allowed", nil }); !ok {
		t.Fatal("a refusal was remembered")
	}
}

// waitFor waits up to 30 seconds for ok, yielding to the goroutines it waits on.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestOutboundOnceAbnormalAskExitReleasesFlightAndWakesWaiters(t *testing.T) {
	var o Once
	key := Key("lead", "agent_send", "aborted", "to an Agent")
	started := make(chan struct{})
	exitNow := make(chan struct{})
	leaderDone := make(chan struct{})

	go func() {
		defer close(leaderDone)
		_, _, _ = o.Confirm(context.Background(), key, func() (bool, string, error) {
			close(started)
			<-exitNow
			runtime.Goexit()
			return false, "", nil
		})
	}()
	<-started

	waiterCtx, cancelWaiter := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelWaiter()
	type result struct {
		ok      bool
		outcome string
		err     error
	}
	waiterDone := make(chan result, 1)
	go func() {
		ok, outcome, err := o.Confirm(waiterCtx, key, func() (bool, string, error) {
			return true, "unexpected", nil
		})
		waiterDone <- result{ok: ok, outcome: outcome, err: err}
	}()

	waitFor(t, "waiter joined", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		f := o.flight[key]
		return f != nil && f.joined == 1
	})

	close(exitNow)
	<-leaderDone

	got := <-waiterDone
	if got.ok || got.err == nil || errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("waiter after abnormal ask exit = (%v, %q, %v), want non-timeout abort error", got.ok, got.outcome, got.err)
	}

	o.mu.Lock()
	_, stillInFlight := o.flight[key]
	o.mu.Unlock()
	if stillInFlight {
		t.Fatal("abandoned flight remained wedged in o.flight")
	}

	nextCtx, cancelNext := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelNext()
	ok, outcome, err := o.Confirm(nextCtx, key, func() (bool, string, error) {
		return true, "allowed", nil
	})
	if err != nil || !ok || outcome != "allowed" {
		t.Fatalf("subsequent Confirm after abnormal exit = (%v, %q, %v), want (true, allowed, nil)", ok, outcome, err)
	}
}

func TestOutboundOnceAlreadyDoneContextSkipsAskAndWaiterJoin(t *testing.T) {
	var o Once
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	var asked atomic.Int32
	freshKey := Key("lead", "agent_send", "canceled-fresh", "to an Agent")
	ok, outcome, err := o.Confirm(canceledCtx, freshKey, func() (bool, string, error) {
		asked.Add(1)
		return true, "allowed", nil
	})
	if ok || outcome != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Confirm on fresh key = (%v, %q, %v), want (false, \"\", context.Canceled)", ok, outcome, err)
	}
	if asked.Load() != 0 {
		t.Fatalf("canceled Confirm invoked ask %d times, want 0", asked.Load())
	}

	// Already-canceled caller on an active flight must not increment f.joined.
	flightKey := Key("lead", "agent_send", "canceled-flight", "to an Agent")
	started := make(chan struct{})
	release := make(chan struct{})
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		_, _, _ = o.Confirm(context.Background(), flightKey, func() (bool, string, error) {
			close(started)
			<-release
			return true, "allowed", nil
		})
	}()
	<-started

	ok, outcome, err = o.Confirm(canceledCtx, flightKey, func() (bool, string, error) {
		asked.Add(1)
		return true, "unexpected", nil
	})
	if ok || outcome != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Confirm on active flight = (%v, %q, %v), want (false, \"\", context.Canceled)", ok, outcome, err)
	}
	o.mu.Lock()
	f := o.flight[flightKey]
	joined := 0
	if f != nil {
		joined = f.joined
	}
	o.mu.Unlock()
	if joined != 0 {
		t.Fatalf("canceled Confirm incremented f.joined to %d, want 0", joined)
	}

	close(release)
	<-leaderDone
}

func TestOutboundOnceConfirmOnceCoalescesWithoutCaching(t *testing.T) {
	var o Once
	ctx := context.Background()
	var asked atomic.Int32
	release := make(chan bool)
	ask := func() (bool, string, error) { asked.Add(1); return <-release, "allowed", nil }
	key := Key("lead", "agent_send", "words", "desktop")

	var wg sync.WaitGroup
	got := make([]bool, 2)
	for i := range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); got[i], _, _ = o.ConfirmOnce(ctx, key, ask) }()
	}
	waitFor(t, "first card", func() bool { return asked.Load() == 1 })
	waitFor(t, "second caller to join flight", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		f := o.flight[key]
		return f != nil && f.joined == 1
	})
	release <- true
	wg.Wait()
	if asked.Load() != 1 || !got[0] || !got[1] {
		t.Fatalf("concurrent ConfirmOnce: asked=%d got=%v", asked.Load(), got)
	}

	ok, outcome, err := o.ConfirmOnce(ctx, key, func() (bool, string, error) {
		asked.Add(1)
		return false, "declined", nil
	})
	if ok || outcome != "declined" || err != nil || asked.Load() != 2 {
		t.Fatalf("later ConfirmOnce reused stale allow: ok=%v outcome=%q err=%v asked=%d", ok, outcome, err, asked.Load())
	}
}

func TestRecipientArchivedResumeAndConfirmProposal(t *testing.T) {
	ctx := context.Background()
	dev := assistantwire.Device{ID: "box", Name: "Box", Reachable: true, Online: true}

	stoppedArchived := proto.Session{
		SessionID:    "stop0001",
		MachineID:    "box",
		Agent:        "codex",
		SourceKind:   "codex_history",
		Archived:     true,
		Status:       proto.StatusOffline,
		Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true},
	}
	if IndependentDesktop(stoppedArchived) {
		t.Fatal("archived stopped codex_history without desktop surface should not classify as independent desktop")
	}
	archiveOnly := NewSessionLookup(
		func(context.Context, string, string) (proto.Session, bool) { return proto.Session{}, false },
		false, nil,
		func(context.Context, string) ([]proto.Session, error) { return []proto.Session{stoppedArchived}, nil },
	)
	if _, err := Bind(ctx, dev, stoppedArchived, "", false, archiveOnly); err == nil {
		t.Fatal("non-resume Bind accepted archive-only row")
	}
	r, err := Bind(ctx, dev, stoppedArchived, "", true, archiveOnly)
	if err != nil {
		t.Fatalf("archived stopped resume Bind failed: %v", err)
	}
	if desktop, _ := r.Desktop("Box", "", "Resuming", "fix", "summary"); desktop != nil {
		t.Fatalf("unexpected desktop confirmation for archived stopped codex_history: %+v", desktop)
	}
	if err := r.Check(ctx, dev, stoppedArchived); err != nil {
		t.Fatalf("archived stopped resume Check failed: %v", err)
	}

	archivedDesktop := stoppedArchived
	archivedDesktop.AgentSurface = transcript.SurfaceDesktop
	if !IndependentDesktop(archivedDesktop) {
		t.Fatal("explicit desktop archived row should classify as independent desktop")
	}
	desktopLookup := NewSessionLookup(
		func(context.Context, string, string) (proto.Session, bool) { return proto.Session{}, false },
		true,
		func(string, string) (proto.Session, bool) {
			return archivedDesktop, true
		},
		nil,
	)
	dr, err := Bind(ctx, dev, archivedDesktop, "", true, desktopLookup)
	if err != nil {
		t.Fatalf("archived stopped desktop Bind failed: %v", err)
	}
	desktop, summary := dr.Desktop("Box", "", "Resuming", "fix", "summary")
	if desktop == nil || summary == "summary" {
		t.Fatalf("expected desktop confirmation for archived stopped desktop chat, got desktop=%+v summary=%q", desktop, summary)
	}
	if err := dr.Check(ctx, dev, archivedDesktop); err != nil {
		t.Fatalf("archived stopped desktop Check failed: %v", err)
	}

	var o Once
	var asks int
	ask := func() (bool, string, error) { asks++; return true, "allowed", nil }
	raw := json.RawMessage(`{"machine":"box","session_id":"desk1","text":"Review"}`)
	agentProp := NewProposal("main", "agent_send", "Review", "summary", raw, &archivedDesktop)
	if ok, _, err := o.ConfirmProposal(ctx, agentProp, "", "box", "desk1", ask); !ok || err != nil {
		t.Fatalf("first agent_send desktop ConfirmProposal: ok=%v err=%v", ok, err)
	}
	if ok, _, err := o.ConfirmProposal(ctx, agentProp, "", "box", "desk1", ask); !ok || err != nil {
		t.Fatalf("second agent_send desktop ConfirmProposal: ok=%v err=%v", ok, err)
	}
	if asks != 2 {
		t.Fatalf("agent_send desktop ConfirmProposal asks = %d, want 2", asks)
	}

	a2aProp := NewProposal("main", "a2a_send", "Review", "summary", raw, &archivedDesktop)
	if ok, _, err := o.ConfirmProposal(ctx, a2aProp, "", "box", "desk1", ask); !ok || err != nil {
		t.Fatalf("first a2a_send desktop ConfirmProposal: ok=%v err=%v", ok, err)
	}
	if ok, _, err := o.ConfirmProposal(ctx, a2aProp, "", "box", "desk1", ask); !ok || err != nil {
		t.Fatalf("second a2a_send desktop ConfirmProposal: ok=%v err=%v", ok, err)
	}
	if asks != 3 {
		t.Fatalf("a2a_send desktop ConfirmProposal asks = %d, want 3", asks)
	}
}

func TestOutboundOnceLeaderContextCancelLetsLiveWaitersRetry(t *testing.T) {
	var o Once
	key := Key("lead", "agent_send", "retry-after-leader-cancel", "to an Agent")

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderStarted := make(chan struct{})
	var asks atomic.Int32

	type result struct {
		ok      bool
		outcome string
		err     error
	}
	leaderRes := make(chan result, 1)
	go func() {
		ok, outcome, err := o.Confirm(leaderCtx, key, func() (bool, string, error) {
			asks.Add(1)
			close(leaderStarted)
			<-leaderCtx.Done()
			return false, "", leaderCtx.Err()
		})
		leaderRes <- result{ok: ok, outcome: outcome, err: err}
	}()
	<-leaderStarted

	retryStarted := make(chan struct{}, 2)
	releaseRetry := make(chan struct{})
	waiterRes := make([]chan result, 2)
	for i := range waiterRes {
		waiterRes[i] = make(chan result, 1)
		ch := waiterRes[i]
		go func() {
			ok, outcome, err := o.Confirm(context.Background(), key, func() (bool, string, error) {
				asks.Add(1)
				retryStarted <- struct{}{}
				<-releaseRetry
				return true, "allowed", nil
			})
			ch <- result{ok: ok, outcome: outcome, err: err}
		}()
	}

	waitFor(t, "both waiters joined leader flight", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		f := o.flight[key]
		return f != nil && f.joined == 2
	})

	cancelLeader()
	lGot := <-leaderRes
	if lGot.ok || !errors.Is(lGot.err, context.Canceled) {
		t.Fatalf("leader result = %+v, want context.Canceled", lGot)
	}

	select {
	case <-retryStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("live waiters did not retry after leader context canceled")
	}
	waitFor(t, "second live waiter joined promoted flight", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		f := o.flight[key]
		return f != nil && f.joined == 1
	})
	close(releaseRetry)

	for i, ch := range waiterRes {
		got := <-ch
		if !got.ok || got.outcome != "allowed" || got.err != nil {
			t.Fatalf("waiter %d = %+v, want (true, allowed, nil)", i, got)
		}
	}
	if asks.Load() != 2 {
		t.Fatalf("asks = %d, want 2 (original canceled leader + one coalesced retry)", asks.Load())
	}
}

func TestOutboundOnceDownstreamTimeoutDoesNotRetryWhenLeaderAlive(t *testing.T) {
	var o Once
	key := Key("lead", "agent_send", "downstream-timeout", "to an Agent")

	started := make(chan struct{})
	release := make(chan struct{})
	var asks atomic.Int32

	type result struct {
		ok      bool
		outcome string
		err     error
	}
	leaderRes := make(chan result, 1)
	go func() {
		ok, outcome, err := o.Confirm(context.Background(), key, func() (bool, string, error) {
			asks.Add(1)
			close(started)
			<-release
			return false, "", context.DeadlineExceeded
		})
		leaderRes <- result{ok: ok, outcome: outcome, err: err}
	}()
	<-started

	waiterRes := make(chan result, 1)
	go func() {
		ok, outcome, err := o.Confirm(context.Background(), key, func() (bool, string, error) {
			asks.Add(1)
			return true, "unexpected", nil
		})
		waiterRes <- result{ok: ok, outcome: outcome, err: err}
	}()

	waitFor(t, "waiter joined leader flight", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		f := o.flight[key]
		return f != nil && f.joined == 1
	})
	close(release)

	if lGot := <-leaderRes; lGot.ok || !errors.Is(lGot.err, context.DeadlineExceeded) {
		t.Fatalf("leader result = %+v, want context.DeadlineExceeded", lGot)
	}
	if wGot := <-waiterRes; wGot.ok || !errors.Is(wGot.err, context.DeadlineExceeded) {
		t.Fatalf("waiter result = %+v, want context.DeadlineExceeded without retry", wGot)
	}
	if asks.Load() != 1 {
		t.Fatalf("asks = %d, want 1", asks.Load())
	}
}
