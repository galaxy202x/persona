package schedule

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRoundUnderWayExpiresAfterRoundTTL(t *testing.T) {
	baseNow := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ownerItems := []proto.Item{ownerItem("u1", proto.KindText, "c-words")}

	t.Run("active round at RoundTTL boundary stays scheduled and blocks owner turn", func(t *testing.T) {
		c := New(newOwnerTurnHost(ownerItems...))
		c.NoteRound("mac", "chat-1", "patrol", "", baseNow)
		c.sched.now = func() time.Time { return baseNow.Add(RoundTTL) }

		if !c.roundUnderWay("mac", "chat-1") {
			t.Fatal("roundUnderWay = false at exact RoundTTL boundary, want true")
		}
		if got := c.TurnProvenance(t.Context(), "mac", "chat-1"); got != TurnScheduled {
			t.Fatalf("TurnProvenance = %v, want TurnScheduled", got)
		}
		if c.VerifiedOwnerTurn(t.Context(), "mac", "chat-1") {
			t.Fatal("VerifiedOwnerTurn = true during live scheduled round, want false")
		}
		if !c.IsUnattended(t.Context(), "mac", "chat-1") {
			t.Fatal("IsUnattended = false during live scheduled round, want true")
		}
	})

	t.Run("expired round past RoundTTL allows interactive owner turn and prunes stale entry", func(t *testing.T) {
		c := New(newOwnerTurnHost(ownerItems...))
		c.NoteRound("mac", "chat-1", "patrol", "", baseNow)
		c.sched.now = func() time.Time { return baseNow.Add(RoundTTL + time.Second) }

		if c.roundUnderWay("mac", "chat-1") {
			t.Fatal("roundUnderWay = true after RoundTTL expired, want false")
		}
		if got := c.TurnProvenance(t.Context(), "mac", "chat-1"); got != TurnInteractive {
			t.Fatalf("TurnProvenance = %v, want TurnInteractive", got)
		}
		if !c.VerifiedOwnerTurn(t.Context(), "mac", "chat-1") {
			t.Fatal("VerifiedOwnerTurn = false after stale round expired, want true")
		}
		texts, ok := c.VerifiedOwnerTurnTexts(t.Context(), "mac", "chat-1")
		if !ok || !slices.Equal(texts, []string{ownerTurnWords}) {
			t.Fatalf("VerifiedOwnerTurnTexts = %q, %v, want %q, true", texts, ok, []string{ownerTurnWords})
		}
		if c.IsUnattended(t.Context(), "mac", "chat-1") {
			t.Fatal("IsUnattended = true after stale round expired on owner turn, want false")
		}
		c.sched.Mu.Lock()
		_, exists := c.sched.rounds[RoundKey("mac", "chat-1")]
		c.sched.Mu.Unlock()
		if exists {
			t.Fatal("stale expired round key was not pruned from sched.rounds")
		}
	})

	t.Run("expired round still classifies genuinely scheduled transcript as TurnScheduled", func(t *testing.T) {
		patrolText := prompts.MessageSourceText("Run patrol", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Patrol"})
		c := New(newOwnerTurnHost(proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: patrolText}))
		c.NoteRound("mac", "chat-1", "patrol", "", baseNow)
		c.sched.now = func() time.Time { return baseNow.Add(RoundTTL + time.Minute) }

		if got := c.TurnProvenance(t.Context(), "mac", "chat-1"); got != TurnScheduled {
			t.Fatalf("TurnProvenance = %v, want TurnScheduled from transcript", got)
		}
		if c.VerifiedOwnerTurn(t.Context(), "mac", "chat-1") {
			t.Fatal("VerifiedOwnerTurn = true for scheduled transcript, want false")
		}
	})

	t.Run("mixed expired and live rounds prunes only expired entries", func(t *testing.T) {
		c := New(newOwnerTurnHost(ownerItems...))
		c.NoteRound("mac", "chat-1", "old-task", "", baseNow)
		c.NoteRound("mac", "chat-1", "fresh-task", "", baseNow.Add(time.Hour))
		curNow := baseNow.Add(RoundTTL + time.Minute)
		c.sched.now = func() time.Time { return curNow }

		if !c.roundUnderWay("mac", "chat-1") {
			t.Fatal("roundUnderWay = false while fresh-task round is still live")
		}
		c.sched.Mu.Lock()
		remaining := append([]schedRound(nil), c.sched.rounds[RoundKey("mac", "chat-1")]...)
		c.sched.Mu.Unlock()
		if len(remaining) != 1 || remaining[0].Task != "fresh-task" {
			t.Fatalf("remaining rounds = %+v, want only fresh-task", remaining)
		}

		curNow = baseNow.Add(time.Hour + RoundTTL + time.Second)
		if c.roundUnderWay("mac", "chat-1") {
			t.Fatal("roundUnderWay = true after fresh-task round also expired")
		}
		if got := c.TurnProvenance(t.Context(), "mac", "chat-1"); got != TurnInteractive {
			t.Fatalf("TurnProvenance = %v, want TurnInteractive once all rounds expired", got)
		}
	})

	t.Run("handover-restored round expires after RoundTTL without EndRound", func(t *testing.T) {
		src := New(newOwnerTurnHost(ownerItems...))
		src.NoteRound("mac", "chat-1", "patrol", "", baseNow)
		src.sched.now = func() time.Time { return baseNow.Add(10 * time.Minute) }

		ver, payload, err := src.HandoverSnapshot(t.Context())
		if err != nil {
			t.Fatalf("HandoverSnapshot: %v", err)
		}

		dst := New(newOwnerTurnHost(ownerItems...))
		curNow := baseNow.Add(10 * time.Minute)
		dst.sched.now = func() time.Time { return curNow }
		if err := dst.HandoverRestore(t.Context(), ver, payload); err != nil {
			t.Fatalf("HandoverRestore: %v", err)
		}
		if got := dst.TurnProvenance(t.Context(), "mac", "chat-1"); got != TurnScheduled {
			t.Fatalf("before expiry: TurnProvenance = %v, want TurnScheduled", got)
		}

		curNow = baseNow.Add(RoundTTL + time.Second)
		if got := dst.TurnProvenance(t.Context(), "mac", "chat-1"); got != TurnInteractive {
			t.Fatalf("after RoundTTL expiry: TurnProvenance = %v, want TurnInteractive", got)
		}
		if !dst.VerifiedOwnerTurn(t.Context(), "mac", "chat-1") {
			t.Fatal("after RoundTTL expiry: VerifiedOwnerTurn = false, want true")
		}
	})
}

func TestRapidRoundUnderWayTTLProperty(t *testing.T) {
	baseNow := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	patrolText := prompts.MessageSourceText("Run patrol", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Patrol"})
	ttlSec := int(RoundTTL / time.Second)

	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(0, 4).Draw(rt, "roundCount")
		transcriptScheduled := rapid.Bool().Draw(rt, "transcriptScheduled")

		items := []proto.Item{ownerItem("u1", proto.KindText, "c-words")}
		if transcriptScheduled {
			items = []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: patrolText}}
		}
		c := New(newOwnerTurnHost(items...))
		c.sched.now = func() time.Time { return baseNow }

		var entries []schedRound
		var wantLiveTasks []string
		for i := range count {
			ageSec := rapid.IntRange(-600, ttlSec*2).Draw(rt, fmt.Sprintf("ageSec_%d", i))
			taskID := fmt.Sprintf("task-%d", i)
			entries = append(entries, schedRound{
				Task: taskID,
				at:   baseNow.Add(-time.Duration(ageSec) * time.Second),
			})
			if ageSec <= ttlSec {
				wantLiveTasks = append(wantLiveTasks, taskID)
			}
		}
		if len(entries) > 0 {
			c.sched.rounds = map[string][]schedRound{
				RoundKey("mac", "chat-1"): entries,
			}
		}

		wantUnderWay := len(wantLiveTasks) > 0
		if got := c.roundUnderWay("mac", "chat-1"); got != wantUnderWay {
			rt.Fatalf("roundUnderWay = %v, want %v (liveTasks=%v)", got, wantUnderWay, wantLiveTasks)
		}

		c.sched.Mu.Lock()
		gotRounds, exists := c.sched.rounds[RoundKey("mac", "chat-1")]
		var gotTasks []string
		for _, r := range gotRounds {
			gotTasks = append(gotTasks, r.Task)
		}
		c.sched.Mu.Unlock()

		if exists != wantUnderWay || !slices.Equal(gotTasks, wantLiveTasks) {
			rt.Fatalf("pruned rounds = (exists=%v tasks=%v), want (exists=%v tasks=%v)", exists, gotTasks, wantUnderWay, wantLiveTasks)
		}

		wantProv := TurnInteractive
		if wantUnderWay || transcriptScheduled {
			wantProv = TurnScheduled
		}
		if got := c.TurnProvenance(context.Background(), "mac", "chat-1"); got != wantProv {
			rt.Fatalf("TurnProvenance = %v, want %v (underWay=%v scheduled=%v)", got, wantProv, wantUnderWay, transcriptScheduled)
		}
		wantVerified := !wantUnderWay && !transcriptScheduled
		if got := c.VerifiedOwnerTurn(context.Background(), "mac", "chat-1"); got != wantVerified {
			rt.Fatalf("VerifiedOwnerTurn = %v, want %v", got, wantVerified)
		}
		wantUnattended := wantUnderWay || transcriptScheduled
		if got := c.IsUnattended(context.Background(), "mac", "chat-1"); got != wantUnattended {
			rt.Fatalf("IsUnattended = %v, want %v", got, wantUnattended)
		}
	})
}
