package urgentcall

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestUrgentRetryHonorsOncallP0BreakQuiet(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	night := time.Date(2026, 12, 16, 23, 30, 0, 0, loc)

	setupEnv := func(t *testing.T, breakQuiet, triggerOn bool) (*Component, *proactiveTestHost) {
		t.Helper()
		c, h := newProactiveTestEnv(t)
		h.FakeBase.SetLocation(loc)
		set := defaultSettings()
		set.Enabled = true
		set.Quiet = &Quiet{Start: "23:00", End: "07:00"}
		set.OncallP0BreakQuiet = breakQuiet
		set.RetryMinutes = 3
		set.Triggers[assistantwire.UrgentTriggerOncall] = assistantwire.UrgentCallTriggerConfig{
			Enabled:           triggerOn,
			PushWindowMinutes: 3,
			MinSeverity:       connectorwire.OncallSeverityP1,
			TrustedSenders:    []string{"cli_example_oncall"},
		}
		if err := h.store.PutSetting(context.Background(), SettingsKey, set); err != nil {
			t.Fatal(err)
		}
		return c, h
	}

	t.Run("p0_oncall_second_ring_breaks_quiet_hours", func(t *testing.T) {
		ctx := context.Background()
		c, h := setupEnv(t, true, true)
		c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{{
			ItemKey:   "lark:oc_oncall:p0-retry",
			Source:    "larkcli",
			Title:     "P0 outage",
			Summary:   "Checkout failing",
			SenderApp: "cli_example_oncall",
			Chat:      "oc_oncall",
			ChatName:  "Oncall",
			Severity:  connectorwire.OncallSeverityP0,
			Assigned:  true,
			SentAt:    night.Add(-time.Minute),
		}}, night)

		tEsc := night.Add(3 * time.Minute)
		c.due(ctx, tEsc)
		if len(h.ringer.rings) != 1 || h.ringer.rings[0].Attempt != 1 {
			t.Fatalf("attempt 1 rings = %+v, want 1 ring at attempt 1", h.ringer.rings)
		}
		callID := h.ringer.rings[0].ID.String()

		// Attempt 1 goes unanswered and schedules StepRetry inside quiet hours.
		tMiss := tEsc.Add(urgentRingTimeout)
		c.due(ctx, tMiss)
		got, ok, err := h.store.UrgentCall(ctx, callID)
		if err != nil || !ok || got.State != CallMissed || got.Step != StepRetry {
			t.Fatalf("after missed attempt 1: ok=%v err=%v call=%+v", ok, err, got)
		}

		// At retry time (still inside quiet hours), Attempt 2 must ring.
		tRetry := tMiss.Add(3 * time.Minute)
		c.due(ctx, tRetry)
		if len(h.ringer.rings) != 2 || h.ringer.rings[1].Attempt != 2 {
			gotAfter, _, _ := h.store.UrgentCall(ctx, callID)
			t.Fatalf("P0 oncall retry suppressed during quiet hours: rings=%+v call=%+v", h.ringer.rings, gotAfter)
		}
		gotAfter, _, _ := h.store.UrgentCall(ctx, callID)
		if gotAfter.State != CallRinging || gotAfter.Attempt != 2 || gotAfter.Step != StepRingTimeout {
			t.Fatalf("after attempt 2 retry: call=%+v, want ringing attempt 2", gotAfter)
		}
	})

	t.Run("p0_oncall_retry_works_when_context_packet_missing", func(t *testing.T) {
		ctx := context.Background()
		c, h := setupEnv(t, true, true)
		retryAt := night.Add(5 * time.Minute)
		call := db.UrgentCall{
			ID:           "call_p0_evicted",
			MachineID:    "hub-box",
			Conversation: "main_conv",
			Matter:       "oncall:lark:oc_oncall:evicted",
			Title:        "P0 outage",
			Body:         "Checkout failing",
			Why:          WhyRule,
			RuleID:       string(assistantwire.UrgentTriggerOncall),
			RuleText:     "Feishu oncall P0",
			State:        CallMissed,
			Attempt:      1,
			CreatedAt:    night,
			NextAt:       &retryAt,
			Step:         StepRetry,
		}
		if err := h.store.InsertUrgentCall(ctx, call); err != nil {
			t.Fatal(err)
		}

		c.due(ctx, retryAt)
		if len(h.ringer.rings) != 1 || h.ringer.rings[0].Attempt != 2 {
			gotAfter, _, _ := h.store.UrgentCall(ctx, call.ID)
			t.Fatalf("P0 oncall retry without cached packet suppressed: rings=%+v call=%+v", h.ringer.rings, gotAfter)
		}
	})

	t.Run("suppressed_for_p1_override_off_trigger_off_and_non_oncall", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			breakQuiet bool
			triggerOn  bool
			ruleID     string
			ruleText   string
			severity   connectorwire.OncallSeverity
		}{
			{
				name:       "p0_with_override_off",
				breakQuiet: false,
				triggerOn:  true,
				ruleID:     string(assistantwire.UrgentTriggerOncall),
				ruleText:   "Feishu oncall P0",
				severity:   connectorwire.OncallSeverityP0,
			},
			{
				name:       "p0_with_trigger_off",
				breakQuiet: true,
				triggerOn:  false,
				ruleID:     string(assistantwire.UrgentTriggerOncall),
				ruleText:   "Feishu oncall P0",
				severity:   connectorwire.OncallSeverityP0,
			},
			{
				name:       "p1_with_override_on",
				breakQuiet: true,
				triggerOn:  true,
				ruleID:     string(assistantwire.UrgentTriggerOncall),
				ruleText:   "Feishu oncall P1",
				severity:   connectorwire.OncallSeverityP1,
			},
			{
				name:       "non_oncall_rule_with_override_on",
				breakQuiet: true,
				triggerOn:  true,
				ruleID:     urgentMoneyLoss,
				ruleText:   "Money loss",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := context.Background()
				c, h := setupEnv(t, tc.breakQuiet, tc.triggerOn)
				retryAt := night.Add(5 * time.Minute)
				call := db.UrgentCall{
					ID:           "call_" + tc.name,
					MachineID:    "hub-box",
					Conversation: "main_conv",
					Matter:       "matter:" + tc.name,
					Title:        "Alert",
					Body:         "Details",
					Why:          WhyRule,
					RuleID:       tc.ruleID,
					RuleText:     tc.ruleText,
					State:        CallMissed,
					Attempt:      1,
					CreatedAt:    night,
					NextAt:       &retryAt,
					Step:         StepRetry,
				}
				if tc.severity != "" {
					c.saveContextPacket(ctx, assistantwire.OutboundCallContextPacket{
						CallID:   assistantwire.UrgentCallID(call.ID),
						Purpose:  assistantwire.OutboundPurposeOncall,
						Rule:     tc.ruleID,
						RuleText: tc.ruleText,
						Severity: tc.severity,
					})
				}
				if err := h.store.InsertUrgentCall(ctx, call); err != nil {
					t.Fatal(err)
				}

				c.due(ctx, retryAt)
				if len(h.ringer.rings) != 0 {
					t.Fatalf("%s rang during quiet hours: rings=%+v", tc.name, h.ringer.rings)
				}
				got, _, _ := h.store.UrgentCall(ctx, call.ID)
				if got.Step != StepRemind {
					t.Fatalf("%s step = %q, want %q", tc.name, got.Step, StepRemind)
				}
			})
		}
	})
}
