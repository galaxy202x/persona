package transcript

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSettledTurnMaskAndActiveTurnStartSeq(t *testing.T) {
	t.Run("subsequent user input settles prior turns only", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "reply 1"},
			{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "turn 2"},
			{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "streaming 2"},
		}
		got := SettledTurnMask(items)
		want := []bool{true, true, false, false}
		if !slices.Equal(got, want) {
			t.Fatalf("mask = %v, want %v", got, want)
		}
		beforeSeq, throughSeq, ok := ActiveTurnStartSeq(items)
		if !ok || beforeSeq != 3 || throughSeq != 0 {
			t.Fatalf("ActiveTurnStartSeq = (%d, %d, %v), want (3, 0, true)", beforeSeq, throughSeq, ok)
		}
	})

	t.Run("wake input settles prior turn while mid-turn queued and tool results do not", func(t *testing.T) {
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "reply 1"},
			{ID: "w2#0", Seq: 3, Role: "user", Kind: proto.KindText, Wake: true, Text: "bg wake"},
			{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "working"},
			{ID: "u2q#0", Seq: 5, Role: "user", Kind: proto.KindText, Queued: true, Text: "mid-turn steer"},
			{ID: "tr#0", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
			{ID: "ti#0", Seq: 7, Role: "user", Kind: proto.KindImage, ToolUseID: "t1"},
			{ID: "bg#0", Seq: 8, Role: "user", Kind: proto.KindText, Task: &proto.TaskNote{TaskID: "bg1"}, Text: "mid-turn note"},
			{ID: "a2b#0", Seq: 9, Role: "assistant", Kind: proto.KindText, Text: "still working"},
		}
		got := SettledTurnMask(items)
		want := []bool{true, true, false, false, false, false, false, false, false}
		if !slices.Equal(got, want) {
			t.Fatalf("mask = %v, want %v", got, want)
		}
		beforeSeq, throughSeq, ok := ActiveTurnStartSeq(items)
		if !ok || beforeSeq != 3 || throughSeq != 0 {
			t.Fatalf("ActiveTurnStartSeq = (%d, %d, %v), want (3, 0, true)", beforeSeq, throughSeq, ok)
		}
	})

	t.Run("matching turn_duration settles same-seq agy reply and ignores late duration for earlier turn", func(t *testing.T) {
		closedSameSeq := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "reply 1"},
			{ID: "a1#turn_duration", Seq: 2, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "u1#0"}},
		}
		if got := SettledTurnMask(closedSameSeq); !slices.Equal(got, []bool{true, true, false}) {
			t.Fatalf("same-seq turn_duration mask = %v, want [true true false]", got)
		}
		beforeSeq, throughSeq, ok := ActiveTurnStartSeq(closedSameSeq)
		if !ok || beforeSeq != 0 || throughSeq != 2 {
			t.Fatalf("ActiveTurnStartSeq(closedSameSeq) = (%d, %d, %v), want (0, 2, true)", beforeSeq, throughSeq, ok)
		}

		lateDuration := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "reply 1"},
			{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "turn 2"},
			{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "streaming 2"},
			{ID: "d1#0", Seq: 5, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "u1#0"}},
		}
		if got := SettledTurnMask(lateDuration); !slices.Equal(got, []bool{true, true, false, false, false}) {
			t.Fatalf("late turn_duration mask = %v, want [true true false false false]", got)
		}
		beforeSeq, throughSeq, ok = ActiveTurnStartSeq(lateDuration)
		if !ok || beforeSeq != 3 || throughSeq != 0 {
			t.Fatalf("ActiveTurnStartSeq(lateDuration) = (%d, %d, %v), want (3, 0, true)", beforeSeq, throughSeq, ok)
		}
	})

	t.Run("retired segments always settle and unsequenced user items do not close higher seq cards", func(t *testing.T) {
		retired := []proto.Item{
			{ID: "a0#0", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "old", RetiredSegment: true},
		}
		if got := SettledTurnMask(retired); !slices.Equal(got, []bool{true}) {
			t.Fatalf("retired mask = %v, want [true]", got)
		}

		unsequencedUser := []proto.Item{
			{ID: "a1#0", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "card"},
			{ID: "user-text", Seq: 0, Role: "user", Kind: proto.KindText, Text: "user"},
		}
		if got := SettledTurnMask(unsequencedUser); !slices.Equal(got, []bool{false, false}) {
			t.Fatalf("unsequenced user mask = %v, want [false false]", got)
		}

		if beforeSeq, throughSeq, ok := ActiveTurnStartSeq([]proto.Item{{ID: "a1#0", Seq: 7, Role: "assistant", Kind: proto.KindText}}); ok || beforeSeq != 0 || throughSeq != 0 {
			t.Fatalf("assistant-only live tail should fail closed, got (%d, %d, %v)", beforeSeq, throughSeq, ok)
		}
	})

	t.Run("multi-item user input preserves first UserItemID for turn_duration", func(t *testing.T) {
		// Antigravity/Codex user turn with text + image sharing Seq: turn_duration references first item ID.
		textAndImage := []proto.Item{
			{ID: "1@abc#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "explain this screenshot"},
			{ID: "1@abc#media0", Seq: 1, Role: "user", Kind: proto.KindImage},
			{ID: "2@abc#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "looks like a bug"},
			{ID: "2@abc#turn_duration", Seq: 2, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "1@abc#0"}},
		}
		if got := SettledTurnMask(textAndImage); !slices.Equal(got, []bool{true, true, true, false}) {
			t.Fatalf("text+image turn_duration mask = %v, want [true true true false]", got)
		}
		beforeSeq, throughSeq, ok := ActiveTurnStartSeq(textAndImage)
		if !ok || beforeSeq != 0 || throughSeq != 2 {
			t.Fatalf("ActiveTurnStartSeq(textAndImage) = (%d, %d, %v), want (0, 2, true)", beforeSeq, throughSeq, ok)
		}

		// Multi-image user prompt without text: turn_duration references first image item ID.
		multiImage := []proto.Item{
			{ID: "1@img#media0", Seq: 1, Role: "user", Kind: proto.KindImage},
			{ID: "1@img#media1", Seq: 1, Role: "user", Kind: proto.KindImage},
			{ID: "2@img#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "compared both"},
			{ID: "2@img#turn_duration", Seq: 2, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "1@img#media0"}},
		}
		if got := SettledTurnMask(multiImage); !slices.Equal(got, []bool{true, true, true, false}) {
			t.Fatalf("multi-image turn_duration mask = %v, want [true true true false]", got)
		}
		beforeSeq, throughSeq, ok = ActiveTurnStartSeq(multiImage)
		if !ok || beforeSeq != 0 || throughSeq != 2 {
			t.Fatalf("ActiveTurnStartSeq(multiImage) = (%d, %d, %v), want (0, 2, true)", beforeSeq, throughSeq, ok)
		}

		// Late turn_duration from turn 1 must still be ignored after a multi-item turn 2 starts.
		lateAfterMulti := []proto.Item{
			{ID: "1@abc#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "1@abc#media0", Seq: 1, Role: "user", Kind: proto.KindImage},
			{ID: "2@abc#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "reply 1"},
			{ID: "3@abc#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "turn 2"},
			{ID: "3@abc#media0", Seq: 3, Role: "user", Kind: proto.KindImage},
			{ID: "4@abc#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "streaming 2"},
			{ID: "d1#0", Seq: 5, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "1@abc#0"}},
		}
		if got := SettledTurnMask(lateAfterMulti); !slices.Equal(got, []bool{true, true, true, false, false, false, false}) {
			t.Fatalf("late duration after multi-item turn 2 mask = %v, want [true true true false false false false]", got)
		}
		beforeSeq, throughSeq, ok = ActiveTurnStartSeq(lateAfterMulti)
		if !ok || beforeSeq != 3 || throughSeq != 0 {
			t.Fatalf("ActiveTurnStartSeq(lateAfterMulti) = (%d, %d, %v), want (3, 0, true)", beforeSeq, throughSeq, ok)
		}

		// Unsequenced (Seq==0) multi-item open user prompt must not mark its first part settled,
		// and a matching turn_duration settles the whole prompt and reply.
		openUnseqMulti := []proto.Item{
			{ID: "u1#0", Seq: 0, Role: "user", Kind: proto.KindText, Text: "open prompt"},
			{ID: "u1#media0", Seq: 0, Role: "user", Kind: proto.KindImage},
			{ID: "a1#0", Seq: 0, Role: "assistant", Kind: proto.KindText, Text: "still streaming"},
		}
		if got := SettledTurnMask(openUnseqMulti); !slices.Equal(got, []bool{false, false, false}) {
			t.Fatalf("open unsequenced multi-item prompt mask = %v, want [false false false]", got)
		}
		closedUnseqMulti := append(slices.Clone(openUnseqMulti), proto.Item{
			ID: "a1#turn_duration", Seq: 0, Role: "system", Kind: "turn_duration",
			TurnDuration: &proto.TurnDuration{UserItemID: "u1#0"},
		})
		if got := SettledTurnMask(closedUnseqMulti); !slices.Equal(got, []bool{true, true, true, false}) {
			t.Fatalf("closed unsequenced multi-item prompt mask = %v, want [true true true false]", got)
		}
	})

	t.Run("real system-notice and tool-result Wake items settle prior turns and isolate late turn_duration", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			wake  proto.Item
			reply proto.Item
		}{
			{
				name:  "antigravity system notice wake sharing reply seq",
				wake:  proto.Item{ID: "2@abc#-1", Seq: 3, Role: "system", Kind: proto.KindNotice, Wake: true, Text: BackgroundTaskUpdate},
				reply: proto.Item{ID: "3@abc#text", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "handling wake"},
			},
			{
				name:  "claude tool_result task wake",
				wake:  proto.Item{ID: "w3#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_1", Task: &proto.TaskNote{TaskID: "bg1"}, Wake: true, Text: "subagent done"},
				reply: proto.Item{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "handling wake"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				items := []proto.Item{
					{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "turn 1"},
					{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "reply 1"},
					tc.wake,
					tc.reply,
				}
				if got := SettledTurnMask(items); !slices.Equal(got, []bool{true, true, false, false}) {
					t.Fatalf("mask = %v, want [true true false false]", got)
				}
				beforeSeq, throughSeq, ok := ActiveTurnStartSeq(items)
				if !ok || beforeSeq != 3 || throughSeq != 0 {
					t.Fatalf("ActiveTurnStartSeq = (%d, %d, %v), want (3, 0, true)", beforeSeq, throughSeq, ok)
				}

				// Wake-only live tail still exposes beforeSeq=3 instead of failing closed.
				beforeSeq, throughSeq, ok = ActiveTurnStartSeq([]proto.Item{tc.wake, tc.reply})
				if !ok || beforeSeq != 3 || throughSeq != 0 {
					t.Fatalf("ActiveTurnStartSeq(wake tail) = (%d, %d, %v), want (3, 0, true)", beforeSeq, throughSeq, ok)
				}

				// Late turn_duration referencing turn 1's UserItemID must not close the open wake turn.
				withLateEnd := append(slices.Clone(items), proto.Item{
					ID: "d1#0", Seq: 5, Role: "system", Kind: "turn_duration",
					TurnDuration: &proto.TurnDuration{UserItemID: "u1#0"},
				})
				if got := SettledTurnMask(withLateEnd); !slices.Equal(got, []bool{true, true, false, false, false}) {
					t.Fatalf("withLateEnd mask = %v, want [true true false false false]", got)
				}
				beforeSeq, throughSeq, ok = ActiveTurnStartSeq(withLateEnd)
				if !ok || beforeSeq != 3 || throughSeq != 0 {
					t.Fatalf("ActiveTurnStartSeq(withLateEnd) = (%d, %d, %v), want (3, 0, true)", beforeSeq, throughSeq, ok)
				}
			})
		}

		// Queued wake item must still remain inside the open turn.
		queuedWake := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "working"},
			{ID: "w#0", Seq: 3, Role: "system", Kind: proto.KindNotice, Wake: true, Queued: true},
		}
		if got := SettledTurnMask(queuedWake); !slices.Equal(got, []bool{false, false, false}) {
			t.Fatalf("queuedWake mask = %v, want [false false false]", got)
		}
	})

	t.Run("turn_duration naming mid-turn queued user input closes the turn across all helpers", func(t *testing.T) {
		t0 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
		open := []proto.Item{
			{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "turn 1"},
			{ID: "a1#0", Seq: 2, TS: t0.Add(time.Second), Role: "assistant", Kind: proto.KindText, Text: "working"},
			{ID: "q1#0", Seq: 3, TS: t0.Add(2 * time.Second), Role: "user", Kind: proto.KindText, Queued: true, Text: "mid-turn steer"},
			{ID: "a1b#0", Seq: 4, TS: t0.Add(3 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "done with steer"},
		}
		// While open, the mid-turn queued steer must not settle earlier items.
		if got := SettledTurnMask(open); !slices.Equal(got, []bool{false, false, false, false}) {
			t.Fatalf("open mask = %v, want [false false false false]", got)
		}
		if beforeSeq, throughSeq, ok := ActiveTurnStartSeq(open); !ok || beforeSeq != 1 || throughSeq != 0 {
			t.Fatalf("ActiveTurnStartSeq(open) = (%d, %d, %v), want (1, 0, true)", beforeSeq, throughSeq, ok)
		}

		// Once turn_duration closes the turn by naming the mid-turn queued user item,
		// SettledTurnMask, ActiveTurnStartSeq, WithoutEarlierTurnEnds, and TurnsBegunBy must all recognize it.
		closed := append(slices.Clone(open), proto.Item{
			ID: "d1#0", Seq: 5, TS: t0.Add(4 * time.Second), Role: "system", Kind: "turn_duration",
			TurnDuration: &proto.TurnDuration{UserItemID: "q1#0"},
		})
		if got := WithoutEarlierTurnEnds(closed); len(got) != len(closed) {
			t.Fatalf("WithoutEarlierTurnEnds dropped valid queued-input turn_duration: len=%d, want %d", len(got), len(closed))
		}
		if got := SettledTurnMask(closed); !slices.Equal(got, []bool{true, true, true, true, false}) {
			t.Fatalf("closed mask = %v, want [true true true true false]", got)
		}
		if beforeSeq, throughSeq, ok := ActiveTurnStartSeq(closed); !ok || beforeSeq != 0 || throughSeq != 5 {
			t.Fatalf("ActiveTurnStartSeq(closed) = (%d, %d, %v), want (0, 5, true)", beforeSeq, throughSeq, ok)
		}

		// An autonomous follow-up reply after the closed turn and after cutoff must be trimmed by TurnsBegunBy.
		withAutonomousAfter := append(slices.Clone(closed), proto.Item{
			ID: "a2#0", Seq: 6, TS: t0.Add(10 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "autonomous follow-up",
		})
		begun, later := TurnsBegunBy(withAutonomousAfter, t0.Add(5*time.Second))
		if !later || len(begun) != len(closed) {
			t.Fatalf("TurnsBegunBy = (len=%d, later=%v), want (len=%d, true)", len(begun), later, len(closed))
		}

		// A late turn_duration naming turn 1's queued steer arriving after turn 2 starts must still be ignored.
		lateInTurn2 := append(slices.Clone(open),
			proto.Item{ID: "u2#0", Seq: 5, TS: t0.Add(5 * time.Second), Role: "user", Kind: proto.KindText, Text: "turn 2"},
			proto.Item{ID: "a2#0", Seq: 6, TS: t0.Add(6 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "streaming 2"},
			proto.Item{
				ID: "d1-late#0", Seq: 7, TS: t0.Add(7 * time.Second), Role: "system", Kind: "turn_duration",
				TurnDuration: &proto.TurnDuration{UserItemID: "q1#0"},
			},
		)
		if got := SettledTurnMask(lateInTurn2); !slices.Equal(got, []bool{true, true, true, true, false, false, false}) {
			t.Fatalf("lateInTurn2 mask = %v, want [true true true true false false false]", got)
		}
		if beforeSeq, throughSeq, ok := ActiveTurnStartSeq(lateInTurn2); !ok || beforeSeq != 5 || throughSeq != 0 {
			t.Fatalf("ActiveTurnStartSeq(lateInTurn2) = (%d, %d, %v), want (5, 0, true)", beforeSeq, throughSeq, ok)
		}
	})
}
