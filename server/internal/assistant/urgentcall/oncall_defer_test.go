package urgentcall

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
)

type deferFlakyStore struct {
	*fakeStoreWithCalls
	mu              sync.Mutex
	failCallsErr    error
	onFailCalls     func()
	failSettingsErr error
	onFailSettings  func()
}

func (s *deferFlakyStore) UrgentCallsSince(ctx context.Context, since time.Time) ([]db.UrgentCall, error) {
	s.mu.Lock()
	err := s.failCallsErr
	hook := s.onFailCalls
	s.onFailCalls = nil
	s.mu.Unlock()
	if err != nil {
		if hook != nil {
			hook()
		}
		return nil, err
	}
	return s.fakeStoreWithCalls.UrgentCallsSince(ctx, since)
}

func (s *deferFlakyStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == SettingsKey {
		s.mu.Lock()
		err := s.failSettingsErr
		hook := s.onFailSettings
		s.onFailSettings = nil
		s.mu.Unlock()
		if err != nil {
			if hook != nil {
				hook()
			}
			return false, err
		}
	}
	return s.fakeStoreWithCalls.Setting(ctx, key, out)
}

type deferFlakyHost struct {
	*proactiveTestHost
	flaky *deferFlakyStore
}

func (h *deferFlakyHost) Store() platform.Store { return h.flaky }

func newDeferTestEnv(t *testing.T) (*Component, *deferFlakyHost) {
	t.Helper()
	_, inner := newProactiveTestEnv(t)
	st := &deferFlakyStore{fakeStoreWithCalls: inner.store}
	h := &deferFlakyHost{proactiveTestHost: inner, flaky: st}
	c := New(h)

	set := defaultSettings()
	set.Enabled = true
	set.Triggers[assistantwire.UrgentTriggerOncall] = assistantwire.UrgentCallTriggerConfig{
		Enabled:           true,
		PushWindowMinutes: 3,
		MinSeverity:       connectorwire.OncallSeverityP1,
		TrustedSenders:    []string{"cli_example_oncall"},
	}
	if err := inner.store.PutSetting(context.Background(), SettingsKey, set); err != nil {
		t.Fatal(err)
	}
	return c, h
}

func TestDeferOrFallbackDueRespectsConcurrentRemovalAndHandledPresence(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	makeInput := func(key string) assistantwire.UrgentCallOncallInput {
		return assistantwire.UrgentCallOncallInput{
			ItemKey:   key,
			Source:    "larkcli",
			Title:     "P0 outage",
			Summary:   "Checkout 5xx spike",
			SenderApp: "cli_example_oncall",
			Chat:      "oc_oncall",
			ChatName:  "Oncall",
			Severity:  connectorwire.OncallSeverityP0,
			Assigned:  true,
			SentAt:    t0.Add(-time.Minute),
		}
	}

	t.Run("does_not_resurrect_escalation_removed_during_transient_error", func(t *testing.T) {
		ctx := context.Background()
		c, h := newDeferTestEnv(t)
		const key = "lark:oc_oncall:concurrent-handled"
		c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{makeInput(key)}, t0)
		if len(h.pushes) != 1 {
			t.Fatalf("setup pushes=%d, want 1", len(h.pushes))
		}

		tEsc := t0.Add(3 * time.Minute)
		h.flaky.mu.Lock()
		h.flaky.failCallsErr = errors.New("transient calls read error")
		h.flaky.onFailCalls = func() {
			// Owner handles the alert concurrently while processPendingEscalations is failing its DB read.
			handled := makeInput(key)
			handled.Handled = true
			c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{handled}, tEsc)
		}
		h.flaky.mu.Unlock()

		next := c.processPendingEscalations(ctx, tEsc)
		if !next.IsZero() {
			t.Fatalf("next = %v, want zero because escalation was concurrently removed", next)
		}
		rt, err := c.loadRuntime(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rt.Pending) != 0 {
			t.Fatalf("deferOrFallbackDue resurrected removed escalation: pending=%+v", rt.Pending)
		}

		// Recovery of the DB must not dial the already-handled alert.
		h.flaky.mu.Lock()
		h.flaky.failCallsErr = nil
		h.flaky.mu.Unlock()
		c.processPendingEscalations(ctx, tEsc.Add(escalationRetryBackoff))
		if len(h.ringer.rings) != 0 {
			t.Fatalf("resurrected escalation rang phone: rings=%+v", h.ringer.rings)
		}
	})

	t.Run("does_not_push_fallback_when_exhausted_escalation_already_removed", func(t *testing.T) {
		ctx := context.Background()
		c, h := newDeferTestEnv(t)
		const key = "lark:oc_oncall:exhausted-removed"
		c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{makeInput(key)}, t0)

		// Advance to the final escalation attempt.
		if err := c.mutateRuntime(ctx, func(rt *urgentRuntime) bool {
			rt.Pending[0].Attempts = maxEscalationAttempts - 1
			return true
		}); err != nil {
			t.Fatal(err)
		}
		pushesBefore := len(h.pushes)
		tEsc := t0.Add(3 * time.Minute)
		h.flaky.mu.Lock()
		h.flaky.failCallsErr = errors.New("transient calls read error")
		h.flaky.onFailCalls = func() {
			handled := makeInput(key)
			handled.Handled = true
			c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{handled}, tEsc)
		}
		h.flaky.mu.Unlock()

		c.processPendingEscalations(ctx, tEsc)
		if len(h.pushes) != pushesBefore {
			t.Fatalf("sent fallback push for concurrently removed escalation: pushes=%+v", h.pushes[pushesBefore:])
		}
	})

	t.Run("skips_retry_and_fallback_when_presence_reports_item_handled", func(t *testing.T) {
		for _, attempts := range []int{0, maxEscalationAttempts - 1} {
			ctx := context.Background()
			c, h := newDeferTestEnv(t)
			const key = "lark:oc_oncall:presence-handled"
			c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{makeInput(key)}, t0)
			if attempts > 0 {
				if err := c.mutateRuntime(ctx, func(rt *urgentRuntime) bool {
					rt.Pending[0].Attempts = attempts
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			pushesBefore := len(h.pushes)
			h.presence = assistantwire.UrgentCallPresence{ItemHandled: true}
			h.flaky.mu.Lock()
			h.flaky.failSettingsErr = errors.New("transient settings read error")
			h.flaky.mu.Unlock()

			tEsc := t0.Add(3 * time.Minute)
			next := c.processPendingEscalations(ctx, tEsc)
			if !next.IsZero() {
				t.Fatalf("attempts=%d: next=%v, want zero for handled alert", attempts, next)
			}
			rt, err := c.loadRuntime(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(rt.Pending, func(p pendingOncallEscalation) bool { return p.Key == key }) {
				t.Fatalf("attempts=%d: handled alert remained pending: %+v", attempts, rt.Pending)
			}
			if len(h.pushes) != pushesBefore {
				t.Fatalf("attempts=%d: sent fallback push for handled alert: %+v", attempts, h.pushes[pushesBefore:])
			}
		}
	})

	t.Run("unhandled_escalation_still_retries_and_falls_back_on_exhaustion", func(t *testing.T) {
		ctx := context.Background()
		c, h := newDeferTestEnv(t)
		const key = "lark:oc_oncall:unhandled-exhausted"
		c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{makeInput(key)}, t0)
		pushesBefore := len(h.pushes)

		h.flaky.mu.Lock()
		h.flaky.failCallsErr = errors.New("transient calls read error")
		h.flaky.mu.Unlock()

		tEsc := t0.Add(3 * time.Minute)
		for i := range maxEscalationAttempts - 1 {
			next := c.processPendingEscalations(ctx, tEsc.Add(time.Duration(i)*escalationRetryBackoff))
			if next.IsZero() {
				t.Fatalf("attempt %d returned zero next time", i+1)
			}
		}
		if len(h.pushes) != pushesBefore {
			t.Fatalf("premature fallback push before max attempts: %+v", h.pushes[pushesBefore:])
		}
		next := c.processPendingEscalations(ctx, tEsc.Add(time.Duration(maxEscalationAttempts-1)*escalationRetryBackoff))
		if !next.IsZero() {
			t.Fatalf("exhausted attempt returned non-zero next=%v", next)
		}
		if len(h.pushes) != pushesBefore+1 || h.pushes[pushesBefore].RelatedKey != "oncall:fallback:"+key {
			t.Fatalf("expected 1 fallback push on exhaustion, got %+v", h.pushes[pushesBefore:])
		}
	})
}
