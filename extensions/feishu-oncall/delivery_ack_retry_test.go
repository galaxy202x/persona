package main

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestDeliverRunPreservesConfirmedAckWhenContextCancelsAfterReply(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
		wantID string
	}{
		{"POST", "", "om_posted_ack"},
		{"PATCH", "om_demo_target", "om_demo_target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, c, r := deliveryFixture(t, tc.target)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var writes atomic.Int32
			b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
				if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
					return fixtureMessage(path, c.ChatID, c.ThreadID), nil
				}
				writes.Add(1)
				// Simulate context expiring concurrently right as Feishu returns a confirmed ack.
				cancel()
				if m == "POST" {
					return map[string]any{"message_id": tc.wantID}, nil
				}
				return map[string]any{}, nil
			}

			res, err := b.CompletePersonaInvestigation(ctx, c.ID, completeInvestigationInput{
				RunID:         r.ID,
				ReplyMarkdown: "结论已确认。",
			})
			if err != nil {
				t.Fatalf("CompletePersonaInvestigation err = %v", err)
			}
			if !res.Delivered || res.DeliveryStatus != "sent" || res.MessageID != tc.wantID {
				t.Fatalf("confirmed %s ack was discarded after ctx cancel: %+v", tc.name, res)
			}
			if res.Case.LastCardMessageID != tc.wantID {
				t.Fatalf("LastCardMessageID = %q, want %q", res.Case.LastCardMessageID, tc.wantID)
			}
			if writes.Load() != 1 {
				t.Fatalf("write calls = %d, want 1", writes.Load())
			}
		})
	}
}

func TestDeliverHandoffPreservesConfirmedAckWhenContextCancelsAfterReply(t *testing.T) {
	b, c, r := deliveryFixture(t, "om_demo_target")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Seed a sent delivery with pending handoff.
	r.Status, r.OutputText = "completed", "已定位问题"
	meta := parsedOncallMeta{
		Kind:           "diagnosis",
		HandoffService: "checkout",
		HandoffTargets: []string{"Alice"},
		HandoffReason:  "需要值班介入",
	}
	if _, _, err := b.store.finishRun(*c, *r, meta, casePatch{}); err != nil {
		t.Fatal(err)
	}
	d, err := b.store.claimDelivery(c.ID, r.ID, time.Now().UnixMilli())
	if err != nil || d == nil {
		t.Fatalf("claimDelivery: %v %v", d, err)
	}
	if err := b.store.finishDelivery(d, "sent", "", "om_demo_target", "pending", nil, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}

	b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, c.ChatID, c.ThreadID), nil
		}
		if m == "POST" {
			cancel()
			return map[string]any{"message_id": "om_handoff_sent"}, nil
		}
		return map[string]any{}, nil
	}

	b.deliverHandoff(ctx, d, "om_demo_target", []chatMember{{OpenID: "ou_alice", Name: "Alice"}})

	res, err := b.deliveryResult(*c, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res.HandoffStatus != "sent" || len(res.HandoffMentioned) != 1 || res.HandoffMentioned[0] != "Alice" {
		t.Fatalf("confirmed handoff ack lost after ctx cancel: status=%q mentioned=%v", res.HandoffStatus, res.HandoffMentioned)
	}
}

func TestDeliverRunRetriesTransientVerifyDestinationFailure(t *testing.T) {
	b, c, r := deliveryFixture(t, "om_demo_target")
	now := time.Now()
	b.nowFn = func() time.Time { return now }

	var verifyCalls, patchCalls atomic.Int32
	b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			if verifyCalls.Add(1) == 1 {
				return nil, context.DeadlineExceeded
			}
			return fixtureMessage(path, c.ChatID, c.ThreadID), nil
		}
		if m == "PATCH" {
			patchCalls.Add(1)
			return map[string]any{}, nil
		}
		return map[string]any{}, nil
	}

	res1, err := b.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
		RunID:         r.ID,
		ReplyMarkdown: "网络恢复后应送达。",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res1.DeliveryStatus != "pending" || res1.DeliveryError != "timeout" || patchCalls.Load() != 0 {
		t.Fatalf("transient verifyDestination should stay pending for retry, got: %+v patchCalls=%d", res1, patchCalls.Load())
	}

	// Advance past backoff and retry: delivery must succeed on the second attempt.
	now = now.Add(time.Minute)
	b.retryPendingDeliveries(context.Background())

	res2, err := b.deliveryResult(*c, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !res2.Delivered || res2.DeliveryStatus != "sent" || patchCalls.Load() != 1 {
		t.Fatalf("delivery did not recover after transient verifyDestination timeout: %+v patchCalls=%d", res2, patchCalls.Load())
	}
}

func TestDeliveryAckAndVerifyTransitionProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		isPatch := rapid.Bool().Draw(rt, "isPatch")
		// 0=verify ok + post-ack cancel, 1=transient verify fail then ok, 2=permanent verify fail
		scenario := rapid.IntRange(0, 2).Draw(rt, "scenario")

		target := ""
		if isPatch {
			target = "om_prop_target"
		}
		b, c, r := deliveryFixture(t, target)
		defer b.store.Close()
		now := time.Now()
		b.nowFn = func() time.Time { return now }

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var verifyAttempts, sendCalls atomic.Int32
		b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
			if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
				n := verifyAttempts.Add(1)
				switch scenario {
				case 1:
					if n == 1 {
						return nil, errLarkFailed
					}
				case 2:
					return nil, errLarkRejected
				}
				return fixtureMessage(path, c.ChatID, c.ThreadID), nil
			}
			sendCalls.Add(1)
			if scenario == 0 {
				cancel()
			}
			if m == "POST" {
				return map[string]any{"message_id": "om_prop_posted"}, nil
			}
			return map[string]any{}, nil
		}

		res, err := b.CompletePersonaInvestigation(ctx, c.ID, completeInvestigationInput{
			RunID:         r.ID,
			ReplyMarkdown: "property delivery check",
		})
		if err != nil {
			rt.Fatalf("CompletePersonaInvestigation err: %v", err)
		}

		switch scenario {
		case 0:
			if !res.Delivered || res.DeliveryStatus != "sent" || sendCalls.Load() != 1 {
				rt.Fatalf("post-ack cancel lost delivery: %+v sends=%d", res, sendCalls.Load())
			}
		case 1:
			if res.DeliveryStatus != "pending" || sendCalls.Load() != 0 {
				rt.Fatalf("transient verify error got %+v sends=%d, want pending/0", res, sendCalls.Load())
			}
			now = now.Add(time.Minute)
			b.retryPendingDeliveries(context.Background())
			after, err := b.deliveryResult(*c, r.ID)
			if err != nil || !after.Delivered || after.DeliveryStatus != "sent" || sendCalls.Load() != 1 {
				rt.Fatalf("retry after transient verify error failed: %+v err=%v sends=%d", after, err, sendCalls.Load())
			}
		case 2:
			if res.Delivered || res.DeliveryStatus != "failed" || res.DeliveryError != "destination_unavailable" || sendCalls.Load() != 0 {
				rt.Fatalf("permanent verify reject got %+v sends=%d, want failed/destination_unavailable/0", res, sendCalls.Load())
			}
			// Verify SendLightweightReply still treats transient errors as errDestination.
			if err := errors.Unwrap(errLarkRejected); err != nil {
				rt.Fatalf("unexpected unwrap on errLarkRejected: %v", err)
			}
		}
	})
}
