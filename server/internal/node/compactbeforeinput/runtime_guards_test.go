package compactbeforeinput

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestWaitInputNilArgsAndNoGoroutineLeak(t *testing.T) {
	t.Run("nil_ctx_done_closed", func(t *testing.T) {
		done := make(chan struct{})
		close(done)
		called := false
		wantErr := errors.New("boom")
		err := WaitInput(nil, done, nil, func() error {
			called = true
			return wantErr
		})
		if !called || !errors.Is(err, wantErr) {
			t.Fatalf("WaitInput(nil ctx, closed done) = (%v, called=%v), want (%v, true)", err, called, wantErr)
		}
	})

	t.Run("nil_finish_done_closed", func(t *testing.T) {
		done := make(chan struct{})
		close(done)
		if err := WaitInput(context.Background(), done, nil, nil); err != nil {
			t.Fatalf("WaitInput(nil finish, closed done) = %v, want nil", err)
		}
	})

	t.Run("nil_done_does_not_leak_goroutine_on_checkpoint", func(t *testing.T) {
		checkpoint := make(chan struct{})
		close(checkpoint)
		before := runtime.NumGoroutine()
		for range 20 {
			if err := WaitInput(context.Background(), nil, checkpoint, func() error { return nil }); err != nil {
				t.Fatalf("WaitInput(nil done, closed checkpoint) = %v, want nil", err)
			}
		}
		runtime.Gosched()
		after := runtime.NumGoroutine()
		if after > before+5 {
			t.Fatalf("WaitInput(nil done) leaked goroutines: before=%d after=%d", before, after)
		}
	})

	t.Run("nil_finish_does_not_panic_after_checkpoint", func(t *testing.T) {
		done := make(chan struct{})
		checkpoint := make(chan struct{})
		close(checkpoint)
		if err := WaitInput(context.Background(), done, checkpoint, nil); err != nil {
			t.Fatalf("WaitInput(nil finish, closed checkpoint) = %v, want nil", err)
		}
		close(done)
	})
}

func TestRuntimeSettlementNilAndZeroValue(t *testing.T) {
	var nilSettle *RuntimeSettlement
	if nilSettle.Notify("g1", "", true) {
		t.Fatal("nil Notify = true, want false")
	}
	nilSettle.Settle("err", "kind")
	nilSettle.Observe(proto.Session{Status: proto.StatusDone, Rev: 2})
	if err := nilSettle.Await(nil, time.Minute, i18n.Default); err == nil {
		t.Fatal("nil Await = nil, want error")
	}

	var zero RuntimeSettlement
	zero.Settle("err", "kind")
	start := time.Now()
	if err := zero.Await(nil, time.Minute, i18n.Default); err == nil {
		t.Fatal("zero-value Await = nil, want immediate error")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("zero-value Await blocked for %v instead of failing immediately", time.Since(start))
	}
}

func TestAgyQuotaGateNilReceiverAndRestoreClonesScopes(t *testing.T) {
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	var nilGate *AgyQuotaGate
	nilGate.Restore(&devicewire.AgyIdleQuotas{}, nil, nil)
	if ready, retry := nilGate.Ready("scope", proto.Session{}, now); ready || retry {
		t.Fatalf("nil Ready = (%v, %v), want (false, false)", ready, retry)
	}
	if _, ok := nilGate.Reserve("scope", now); ok {
		t.Fatal("nil Reserve = ok, want false")
	}
	nilGate.Finish(AgyQuotaPermit{scope: "scope", probe: true}, "s1", now, true, false)
	nilGate.Flush()

	var g AgyQuotaGate
	scopes := map[string]devicewire.AgyIdleQuota{
		"acct": {Failures: 2, FailedAt: now, RetrySession: "s1"},
	}
	snap := devicewire.AgyIdleQuotas{Revision: 1, Scopes: scopes}
	g.Restore(&snap, nil, nil)

	// Mutating the caller's Scopes map after Restore must not alter gate state.
	delete(scopes, "acct")
	if ready, _ := g.Ready("acct", proto.Session{SessionID: "s1", UpdatedAt: now}, now.Add(time.Minute)); ready {
		t.Fatal("mutating caller Scopes map cleared restored quota cooldown")
	}
}

func TestRapidRuntimeSettlementAndAgyQuotaCooldown(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tagged := rapid.Bool().Draw(rt, "tagged")
		gen := ""
		if tagged {
			gen = "gen-1"
		}
		base := proto.Session{Rev: 1, Status: proto.StatusIdle}
		s := NewRuntimeSettlement(base, rapid.Bool().Draw(rt, "silent"), gen)

		wrongGen := rapid.Bool().Draw(rt, "wrongGen")
		if wrongGen {
			if s.Notify("other-gen", "", true) {
				rt.Fatal("Notify matched wrong generation")
			}
		}

		checkpoint := rapid.Bool().Draw(rt, "checkpoint")
		failure := ""
		if rapid.Bool().Draw(rt, "hasFailure") {
			failure = "compact failed"
		}
		if !s.Notify(gen, failure, checkpoint) {
			rt.Fatal("Notify with matching generation returned false")
		}
		// A second Notify before Await must not overwrite the first terminal settlement.
		s.Notify(gen, "late error", false)

		err := s.Await(nil, time.Second, i18n.Default)
		wantErr := failure != "" || (tagged && !checkpoint)
		if (err != nil) != wantErr {
			rt.Fatalf("Await err=%v wantErr=%v (tagged=%v failure=%q checkpoint=%v)", err, wantErr, tagged, failure, checkpoint)
		}
		if err != nil && err.Error() == "late error" {
			rt.Fatalf("Await returned second settlement %v instead of first", err)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		var g AgyQuotaGate
		t0 := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
		failures := rapid.IntRange(1, 6).Draw(rt, "failures")
		snap := devicewire.AgyIdleQuotas{
			Scopes: map[string]devicewire.AgyIdleQuota{
				"acct": {Failures: failures, FailedAt: t0, LastStart: t0, RetrySession: "s1"},
			},
		}
		g.Restore(&snap, nil, nil)
		// Mutate caller map to verify isolation on every draw.
		snap.Scopes["acct"] = devicewire.AgyIdleQuota{}

		waitMin := rapid.IntRange(0, 150).Draw(rt, "waitMin")
		now := t0.Add(time.Duration(waitMin) * time.Minute)
		wantCooldown := cooldown(failures)
		wantReady := now.Sub(t0) >= wantCooldown && now.Sub(t0) >= probeLease
		gotReady, _ := g.Ready("acct", proto.Session{SessionID: "s1", UpdatedAt: t0}, now)
		if gotReady != wantReady {
			rt.Fatalf("Ready(failures=%d, wait=%dm) = %v, want %v (cooldown=%v)", failures, waitMin, gotReady, wantReady, wantCooldown)
		}
	})
}
