package botcard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestInboundBusGateImmediateWhenConnected(t *testing.T) {
	var gate InboundBusGate
	prev, release := gate.Reserve()
	defer release()
	waited, err := gate.Await(context.Background(), prev, func() bool { return true }, func(context.Context) error {
		t.Fatal("waitConnected should not be called when already connected")
		return nil
	}, 5*time.Second, time.Now, nil, nil)
	if err != nil || waited {
		t.Fatalf("Await = (waited=%v, err=%v), want (false, nil)", waited, err)
	}
}

func TestInboundBusGateFIFOAndRecovery(t *testing.T) {
	var gate InboundBusGate
	connected := false
	var mu sync.Mutex
	ready := make(chan struct{})
	isConnected := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return connected
	}
	waitConnected := func(ctx context.Context) error {
		select {
		case <-ready:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	var order []string
	var orderMu sync.Mutex
	entered := make(chan string, 3)
	var wg sync.WaitGroup
	for _, id := range []string{"m1", "m2", "m3"} {
		prev, release := gate.Reserve()
		wg.Add(1)
		go func(id string, prev <-chan struct{}, release func()) {
			defer wg.Done()
			defer release()
			entered <- id
			waited, err := gate.Await(context.Background(), prev, isConnected, waitConnected, 5*time.Second, time.Now, nil, nil)
			if err != nil {
				t.Errorf("%s: Await err = %v", id, err)
				return
			}
			if !waited {
				t.Errorf("%s: expected waited=true while disconnected", id)
			}
			orderMu.Lock()
			order = append(order, id)
			orderMu.Unlock()
		}(id, prev, release)
	}
	for range 3 {
		<-entered
	}

	mu.Lock()
	connected = true
	mu.Unlock()
	close(ready)
	wg.Wait()

	want := []string{"m1", "m2", "m3"}
	if !slices.Equal(order, want) {
		t.Fatalf("delivery order = %v, want %v", order, want)
	}
}

func TestInboundBusGateDistinguishesBusAndPrevReasons(t *testing.T) {
	var gate InboundBusGate
	var mu sync.Mutex
	connected := false
	ready := make(chan struct{})
	isConnected := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return connected
	}
	waitConnected := func(ctx context.Context) error {
		select {
		case <-ready:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	// Arrival 1 enters while disconnected -> reason="bus", and stays holding release after reconnect until released.
	prev1, release1 := gate.Reserve()
	m1Reason := make(chan string, 1)
	m1Resumed := make(chan struct{})
	m1AllowFinish := make(chan struct{})
	go func() {
		defer release1()
		_, _ = gate.Await(context.Background(), prev1, isConnected, waitConnected, 5*time.Second, time.Now,
			func(reason string, _ time.Duration) { m1Reason <- reason }, nil)
		close(m1Resumed)
		<-m1AllowFinish
	}()
	if got := <-m1Reason; got != "bus" {
		t.Fatalf("arrival 1 wait reason = %q, want bus", got)
	}

	// Reconnect bus while arrival 1 is still finishing delivery.
	mu.Lock()
	connected = true
	mu.Unlock()
	close(ready)
	<-m1Resumed

	// Arrival 2 arrives after reconnect while arrival 1 still holds release -> reason="prev" (not "bus").
	prev2, release2 := gate.Reserve()
	m2Reason := make(chan string, 1)
	m2Done := make(chan struct{})
	go func() {
		defer release2()
		_, _ = gate.Await(context.Background(), prev2, isConnected, waitConnected, 5*time.Second, time.Now,
			func(reason string, _ time.Duration) { m2Reason <- reason }, nil)
		close(m2Done)
	}()
	if got := <-m2Reason; got != "prev" {
		t.Fatalf("arrival 2 wait reason = %q, want prev", got)
	}
	close(m1AllowFinish)
	<-m2Done
}

func TestInboundBusGateTimeoutAndCancel(t *testing.T) {
	var gate InboundBusGate
	ctx, cancel := context.WithCancel(context.Background())
	prev, release := gate.Reserve()
	defer release()
	cancel()
	waited, err := gate.Await(ctx, prev, func() bool { return false }, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}, 5*time.Second, time.Now, nil, nil)
	if !waited || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel Await = (waited=%v, err=%v), want (true, context.Canceled)", waited, err)
	}

	prev2, release2 := gate.Reserve()
	defer release2()
	waited, err = gate.Await(context.Background(), prev2, func() bool { return false }, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}, time.Millisecond, time.Now, nil, nil)
	if !waited || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout Await = (waited=%v, err=%v), want (true, context.DeadlineExceeded)", waited, err)
	}
}

func TestIsInboundNotDeliveredRejectsInFlightErrors(t *testing.T) {
	for _, err := range []error{
		ErrDeviceInventoryUnavailable,
		rpc.ErrNotSent,
		rpc.ErrNotWritten,
		&rpc.Error{Code: "stale_connection", Message: "stale"},
		&rpc.Error{Code: assistantwire.CodeTryAgain, Message: "retry"},
		errors.New("not connected to the hub"),
		errors.New("hub stopping"),
	} {
		if !IsInboundNotDelivered(err) {
			t.Fatalf("IsInboundNotDelivered(%v) = false, want true", err)
		}
	}
	for _, err := range []error{
		nil,
		context.Canceled,
		context.DeadlineExceeded,
		errors.New("context deadline exceeded"),
		errors.New("read tcp: connection reset by peer"),
		errors.New("HTTP 503 service unavailable"),
		ErrNoAssistantMachine,
		WrapUserError("chat_off", "chat is off"),
	} {
		if IsInboundNotDelivered(err) {
			t.Fatalf("IsInboundNotDelivered(%v) = true, want false (ambiguous or non-retryable)", err)
		}
	}
}

type retryBusHostStub struct {
	mu           sync.Mutex
	connected    bool
	ready        chan struct{}
	waitCalls    int
	sleepCalls   []time.Duration
	onWaitCalled func()
}

func (h *retryBusHostStub) HubConnected() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.connected
}

func (h *retryBusHostStub) WaitHubConnected(ctx context.Context) error {
	h.mu.Lock()
	h.waitCalls++
	ch := h.ready
	cb := h.onWaitCalled
	h.mu.Unlock()
	if cb != nil {
		cb()
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *retryBusHostStub) InboundSleep(_ context.Context, d time.Duration) error {
	h.mu.Lock()
	h.sleepCalls = append(h.sleepCalls, d)
	h.mu.Unlock()
	return nil
}

func TestRetryInboundWaitsForBusReconnectMidRetry(t *testing.T) {
	host := &retryBusHostStub{connected: true, ready: make(chan struct{})}
	host.onWaitCalled = func() {
		host.mu.Lock()
		host.connected = true
		close(host.ready)
		host.mu.Unlock()
	}
	attempts := 0
	err := RetryInbound(context.Background(), host, DefaultInboundRetryDelays, 5*time.Second, "start_run", IsInboundNotDelivered, nil, func() error {
		attempts++
		if attempts == 1 {
			// Half-open TCP drop detected mid-call: bus transitions to disconnected on attempt 1 failure.
			host.mu.Lock()
			host.connected = false
			host.mu.Unlock()
			return rpc.ErrNotSent
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RetryInbound err = %v, want nil", err)
	}
	if attempts != 2 || host.waitCalls != 1 || len(host.sleepCalls) != 0 {
		t.Fatalf("attempts=%d waitCalls=%d sleepCalls=%v, want 2/1/[]", attempts, host.waitCalls, host.sleepCalls)
	}
}

func TestRetryTransientBoundedBackoffAndCancel(t *testing.T) {
	var sleeps []time.Duration
	fakeSleep := func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	attempts := 0
	err := RetryTransient(context.Background(), DefaultInboundRetryDelays, fakeSleep, nil, nil, func() error {
		attempts++
		if attempts < 4 {
			return ErrDeviceInventoryUnavailable
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RetryTransient err = %v, want nil", err)
	}
	wantSleeps := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	if !slices.Equal(sleeps, wantSleeps) {
		t.Fatalf("sleeps = %v, want %v", sleeps, wantSleeps)
	}

	// Non-transient error must not retry.
	sleeps = nil
	attempts = 0
	permanent := WrapUserError("agents_off", "agents are off")
	err = RetryTransient(context.Background(), DefaultInboundRetryDelays, fakeSleep, nil, nil, func() error {
		attempts++
		return permanent
	})
	if !errors.Is(err, permanent) || attempts != 1 || len(sleeps) != 0 {
		t.Fatalf("non-transient retry = (err=%v, attempts=%d, sleeps=%v)", err, attempts, sleeps)
	}

	// Context cancellation stops retrying immediately.
	ctx, cancel := context.WithCancel(context.Background())
	attempts = 0
	err = RetryTransient(ctx, DefaultInboundRetryDelays, func(_ context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}, nil, nil, func() error {
		attempts++
		return ErrDeviceInventoryUnavailable
	})
	if !errors.Is(err, ErrDeviceInventoryUnavailable) || attempts != 1 {
		t.Fatalf("canceled retry = (err=%v, attempts=%d)", err, attempts)
	}
}

func TestClassifyInboundFailureAndFormatExternalNotSent(t *testing.T) {
	rawLeak := errors.New("pq: password authentication failed for internal_table token=secret_xyz")
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		text, code, alert := ClassifyInboundFailure(lang, rawLeak, false)
		if !alert || code != "delivery_failed" {
			t.Fatalf("lang %s raw error: code=%q alert=%v", lang, code, alert)
		}
		if strings.Contains(text, "pq:") || strings.Contains(text, "secret_xyz") {
			t.Fatalf("lang %s leaked raw error: %q", lang, text)
		}

		trText, trCode, trAlert := ClassifyInboundFailure(lang, errors.New("not connected to the hub"), true)
		if !trAlert || trCode != "bus_disconnected" {
			t.Fatalf("lang %s bus disconnect: code=%q alert=%v", lang, trCode, trAlert)
		}
		if strings.Contains(trText, "not connected to the hub") {
			t.Fatalf("lang %s leaked raw bus error: %q", lang, trText)
		}
		if ext := FormatExternalNotSent(lang, rawLeak); strings.Contains(ext, "secret_xyz") {
			t.Fatalf("lang %s FormatExternalNotSent leaked raw error: %q", lang, ext)
		}
	}

	// Explicit business refusal keeps its message and does not alert the owner.
	refusal := WrapUserError("file_too_large", "file report.pdf is too large")
	text, code, alert := ClassifyInboundFailure(i18n.En, refusal, false)
	if alert || code != "file_too_large" || text != "file report.pdf is too large" {
		t.Fatalf("refusal = (text=%q, code=%q, alert=%v)", text, code, alert)
	}

	// True missing machine alerts the owner with no_machine code and plain user-facing copy.
	noMachine := WrapLocalizedError(ErrNoAssistantMachine, i18n.T(i18n.En, "assistant-feishu.no_assistant_machine"))
	text, code, alert = ClassifyInboundFailure(i18n.En, noMachine, false)
	if !alert || code != "no_machine" || text == "" {
		t.Fatalf("noMachine = (text=%q, code=%q, alert=%v)", text, code, alert)
	}
}

func TestRetryInboundRespectsSharedBusDeadline(t *testing.T) {
	var gate InboundBusGate
	gate.setDeadline("om_budget", time.Now().Add(-time.Second))
	host := &retryBusHostStub{
		connected: false,
		ready:     make(chan struct{}),
		onWaitCalled: func() {
			t.Fatal("WaitHubConnected must not be called once the shared bus budget is exhausted")
		},
	}
	ctx, cancel := InboundContext(&gate, "om_budget", time.Minute, 55*time.Second, time.Now)
	defer cancel()
	attempts := 0
	err := RetryInbound(ctx, host, []time.Duration{time.Millisecond}, 55*time.Second, "start_run", IsInboundNotDelivered, nil, func() error {
		attempts++
		return rpc.ErrNotSent
	})
	if !errors.Is(err, rpc.ErrNotSent) || attempts != 2 || host.waitCalls != 0 {
		t.Fatalf("shared budget retry = (err=%v, attempts=%d, waitCalls=%d), want ErrNotSent, attempts=2, waitCalls=0", err, attempts, host.waitCalls)
	}
}

func TestBotAllowedSaysWhatIsOffInTheOwnersLanguage(t *testing.T) {
	if err := BotAllowed(i18n.Ja, false, false, false); err == nil || !strings.Contains(err.Error(), "Larkボット") {
		t.Fatal(err)
	}
}

func TestInboundHintDueClampsBackwardClockAndHonorsKeep(t *testing.T) {
	var mu sync.Mutex
	var hinted map[string]time.Time
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	every := 10 * time.Minute

	// Non-positive keep must return false without allocating.
	if InboundHintDue(&mu, &hinted, t0, "k0", every, 0) {
		t.Fatal("InboundHintDue with keep=0 returned true")
	}
	if hinted != nil {
		t.Fatal("InboundHintDue allocated map when keep <= 0")
	}

	// Fill table to capacity (keep=2).
	if !InboundHintDue(&mu, &hinted, t0, "k1", every, 2) {
		t.Fatal("expected first hint for k1")
	}
	if !InboundHintDue(&mu, &hinted, t0, "k2", every, 2) {
		t.Fatal("expected first hint for k2")
	}

	// Backward wall-clock jump of 2 hours.
	tBack := t0.Add(-2 * time.Hour)
	if InboundHintDue(&mu, &hinted, tBack, "k1", every, 2) {
		t.Fatal("backward clock must not bypass rate limit for k1 immediately")
	}
	// Table is full at tBack so new key k3 is throttled until every elapses from tBack.
	if InboundHintDue(&mu, &hinted, tBack.Add(every-time.Second), "k3", every, 2) {
		t.Fatal("new key k3 admitted before clamped slots expired")
	}
	// Once every elapses from tBack, clamped entries expire and both k1 and k3 are admitted.
	if !InboundHintDue(&mu, &hinted, tBack.Add(every), "k1", every, 2) {
		t.Fatal("k1 remained suppressed beyond every after backward clock step")
	}
	if !InboundHintDue(&mu, &hinted, tBack.Add(every), "k3", every, 2) {
		t.Fatal("k3 remained starved because backward-clock slots stayed pinned")
	}
}

func TestInboundContextHandlesNilGate(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ctx, cancel := InboundContext(nil, "om_direct", time.Minute, 15*time.Second, func() time.Time { return now })
	defer cancel()
	got, ok := ctx.Value(inboundBusDeadlineKey{}).(time.Time)
	want := now.Add(15 * time.Second)
	if !ok || !got.Equal(want) {
		t.Fatalf("InboundContext(nil) deadline = (%v, %v), want (%v, true)", got, ok, want)
	}
}

func TestSelectThreadRoutesClearsErrorWhenCandidateSucceeds(t *testing.T) {
	cands := []assistantwire.ChatTarget{
		{Kind: assistantwire.ChatAgent, MachineID: "m1", SessionID: "s1"},
		{Kind: assistantwire.ChatMain},
	}
	routes, err := SelectThreadRoutes(
		i18n.En,
		cands,
		func(c assistantwire.ChatTarget) error {
			if c.Kind == assistantwire.ChatAgent {
				return WrapUserError("agents_off", "agents are off")
			}
			return nil
		},
		func(string) bool { return true },
		func(assistantwire.ChatTarget) error { return nil },
	)
	if err != nil {
		t.Fatalf("SelectThreadRoutes returned stale err = %v despite valid fallback route %+v", err, routes)
	}
	if len(routes) != 1 || routes[0].Kind != assistantwire.ChatMain {
		t.Fatalf("SelectThreadRoutes routes = %+v, want [main]", routes)
	}
}

func TestRapidInboundDeliveryInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. InboundHintDue enforces len(hinted) <= max(0, keep) and bounds suppression to <= every across backward jumps.
		var mu sync.Mutex
		var hinted map[string]time.Time
		every := time.Duration(rapid.IntRange(1, 60).Draw(rt, "everySec")) * time.Second
		keep := rapid.IntRange(0, 4).Draw(rt, "keep")
		now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for range steps {
			delta := time.Duration(rapid.IntRange(-7200, 120).Draw(rt, "deltaSec")) * time.Second
			now = now.Add(delta)
			key := rapid.SampledFrom([]string{"a", "b", "c", "d", "e"}).Draw(rt, "key")
			ok := InboundHintDue(&mu, &hinted, now, key, every, keep)
			if keep <= 0 && ok {
				rt.Fatalf("InboundHintDue admitted key %q with keep=%d", key, keep)
			}
			if len(hinted) > max(keep, 0) {
				rt.Fatalf("len(hinted) = %d > keep=%d", len(hinted), keep)
			}
			for k, at := range hinted {
				if at.After(now) {
					rt.Fatalf("future timestamp remained after InboundHintDue: key=%q at=%v now=%v", k, at, now)
				}
			}
		}
		if keep > 0 {
			// After advancing by every from the latest observation, all entries must expire and a hint must succeed.
			if !InboundHintDue(&mu, &hinted, now.Add(every), "fresh", every, keep) {
				rt.Fatalf("fresh key was not admitted after advancing every=%s", every)
			}
		}

		// 2. SelectThreadRoutes returns nil error iff at least one route succeeds.
		n := rapid.IntRange(0, 5).Draw(rt, "nCands")
		cands := make([]assistantwire.ChatTarget, n)
		allowOK := make([]bool, n)
		resolveOK := make([]bool, n)
		wantCount := 0
		for i := range n {
			cands[i] = assistantwire.ChatTarget{Kind: assistantwire.ChatAgent, SessionID: string(rune('a' + i))}
			allowOK[i] = rapid.Bool().Draw(rt, "allow")
			resolveOK[i] = rapid.Bool().Draw(rt, "resolve")
			if allowOK[i] && resolveOK[i] {
				wantCount++
			}
		}
		routes, err := SelectThreadRoutes(
			i18n.En,
			cands,
			func(c assistantwire.ChatTarget) error {
				idx := int(c.SessionID[0] - 'a')
				if !allowOK[idx] {
					return errors.New("not allowed")
				}
				return nil
			},
			func(string) bool { return true },
			func(c assistantwire.ChatTarget) error {
				idx := int(c.SessionID[0] - 'a')
				if !resolveOK[idx] {
					return errors.New("resolve failed")
				}
				return nil
			},
		)
		if len(routes) != wantCount {
			rt.Fatalf("SelectThreadRoutes len = %d, want %d", len(routes), wantCount)
		}
		if (len(routes) > 0) != (err == nil) {
			rt.Fatalf("SelectThreadRoutes inconsistency: len(routes)=%d err=%v", len(routes), err)
		}
	})
}

func TestInboundNodeRefusalNeedsProofBeforeRetry(t *testing.T) {
	for _, code := range []string{"node_restarting", "machine_offline", "node_reconnecting", "busy", "conversation_busy", "compacting"} {
		err := &rpc.Error{Code: code}
		if !IsInboundTransient(err) || !IsInboundNotDelivered(err) {
			t.Errorf("temporary refusal %s did not retry", code)
		}
		err.Data = []byte(`{"delivered":"unknown"}`)
		if IsInboundNotDelivered(err) || IsInboundTransient(err) {
			t.Errorf("ambiguous %s allowed replay", code)
		}
	}
	for _, err := range []error{
		errors.New("context deadline exceeded"),
		rpc.ErrClosed,
		io.EOF,
		fmt.Errorf("HTTP 502 bad gateway: %w", rpc.ErrClosed),
		errors.New("HTTP 502 bad gateway"),
		errors.New("HTTP 503 service unavailable"),
		errors.New("read tcp: connection reset by peer"),
	} {
		if !IsInboundTransient(err) {
			t.Errorf("IsInboundTransient(%v) = false, want true", err)
		}
	}
	if IsInboundTransient(rpc.ErrDropped) {
		t.Error("ErrDropped must not be treated as inbound transient")
	}
	for _, err := range []error{
		&rpc.Error{Code: "busy", Data: []byte(`{"delivered":""}`)},
		&rpc.Error{Code: "busy", Data: []byte("null")},
		&rpc.Error{Code: "busy", Data: []byte("   ")},
		&rpc.Error{Code: "busy", Data: []byte(`{"delivered":"no\u006ee"}`)},
		&rpc.Error{Code: assistantwire.CodeDeliveryUnknown},
	} {
		if IsInboundTransient(err) || IsInboundNotDelivered(err) {
			t.Errorf("in-doubt error %v allowed inbound retry", err)
		}
	}
	for _, err := range []error{
		fmt.Errorf("wrapped: %w", rpc.ErrNotWritten),
		errors.New("send failed: NOT CONNECTED TO THE HUB"),
		errors.New("relay: Hub Stopping during call"),
	} {
		if !IsInboundNotDelivered(err) {
			t.Errorf("IsInboundNotDelivered(%v) = false, want true", err)
		}
	}
	for _, err := range []error{
		errors.Join(rpc.ErrNotWritten, rpc.ErrDropped),
		errors.Join(rpc.ErrNotWritten, context.DeadlineExceeded),
		fmt.Errorf("not connected to the hub: %w", rpc.ErrDropped),
	} {
		if IsInboundNotDelivered(err) {
			t.Errorf("IsInboundNotDelivered(%v) = true, want false", err)
		}
	}
}
