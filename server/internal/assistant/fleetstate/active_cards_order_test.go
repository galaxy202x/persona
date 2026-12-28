package fleetstate_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func orderViews(ids []string, at time.Time, claimed ...bool) []fleetstate.ActiveCardView {
	out := make([]fleetstate.ActiveCardView, 0, len(ids))
	for i, id := range ids {
		isClaimed := false
		if i < len(claimed) {
			isClaimed = claimed[i]
		}
		ix := proto.Interaction{ID: id, CreatedAt: at, ToolName: "Bash"}
		out = append(out, fleetstate.NewActiveCardView(
			ix, ix, at, isClaimed, false, false, false,
			false, false, false, false, 0,
		))
	}
	return out
}

type fatalf interface {
	Fatalf(format string, args ...any)
}

func assertInteractionOrder(t fatalf, label string, cards []proto.Interaction) {
	for i := 1; i < len(cards); i++ {
		prev, cur := cards[i-1], cards[i]
		if prev.CreatedAt.After(cur.CreatedAt) ||
			(prev.CreatedAt.Equal(cur.CreatedAt) && prev.ID > cur.ID) {
			t.Fatalf("%s not ordered by (created_at, id): %s before %s", label, prev.ID, cur.ID)
		}
	}
}

func cardIDs(cards []proto.Interaction) []string {
	ids := make([]string, len(cards))
	for i, ix := range cards {
		ids[i] = ix.ID
	}
	return ids
}

// Two cards can carry the same node timestamp; the transport list must still have
// one deterministic order regardless of the random order active cards are read.
func TestPendingCardsSnapshotSameTimestampOrdersByID(t *testing.T) {
	at := time.Unix(1_800_000_000, 0).UTC()
	views := orderViews([]string{"ix-b", "ix-a", "ix-c"}, at)

	out, told, receivedAt := fleetstate.BuildPendingCardsSnapshot(views, nil, "session_review", nil)
	if got := cardIDs(out); !slices.Equal(got, []string{"ix-a", "ix-b", "ix-c"}) {
		t.Fatalf("snapshot ids = %v, want [ix-a ix-b ix-c]", got)
	}
	if len(told) != 0 || len(receivedAt) != len(views) {
		t.Fatalf("told=%v receivedAt=%v, want no told and %d receive times", told, receivedAt, len(views))
	}
	assertInteractionOrder(t, "snapshot", out)
}

func TestUnclaimedDisplayCardsSameTimestampOrdersByID(t *testing.T) {
	at := time.Unix(1_800_000_000, 0).UTC()
	views := orderViews([]string{"ix-b", "ix-a", "ix-c"}, at)

	got := fleetstate.UnclaimedDisplayCards(views, true)
	if ids := cardIDs(got); !slices.Equal(ids, []string{"ix-a", "ix-b", "ix-c"}) {
		t.Fatalf("display ids = %v, want [ix-a ix-b ix-c]", ids)
	}
	assertInteractionOrder(t, "display", got)
}

// The projected order is a total order over (created_at, id), so feeding the same
// cards in any order must yield the same transport list. Timestamps are drawn from
// a two-value pool with at least three cards, guaranteeing an equal-timestamp tie in
// every iteration; the reverse permutation must produce the identical sequence.
func TestRapidCardProjectionOrderIndependentOfInputOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		const timestampValues = 2
		n := rapid.IntRange(3, 8).Draw(t, "cards")
		base := time.Unix(1_800_000_000, 0).UTC()

		views := make([]fleetstate.ActiveCardView, n)
		var timestamps []time.Time
		for i := range n {
			offset := rapid.IntRange(0, timestampValues-1).Draw(t, "when")
			at := base.Add(time.Duration(offset) * time.Second)
			timestamps = append(timestamps, at)
			ix := proto.Interaction{ID: fmt.Sprintf("ix-%02d", i), CreatedAt: at, ToolName: "Bash"}
			views[i] = fleetstate.NewActiveCardView(
				ix, ix, at, false, false, false, false,
				false, false, false, false, 0,
			)
		}

		seen := make(map[time.Time]bool, n)
		hasTie := false
		for _, at := range timestamps {
			if seen[at] {
				hasTie = true
				break
			}
			seen[at] = true
		}
		if !hasTie {
			t.Fatalf("generator produced distinct timestamps; equal-time path not exercised")
		}

		out, _, receivedAt := fleetstate.BuildPendingCardsSnapshot(views, nil, "session_review", nil)
		if len(out) != n || len(receivedAt) != n {
			t.Fatalf("snapshot size out=%d received=%d, want %d", len(out), len(receivedAt), n)
		}
		assertInteractionOrder(t, "snapshot", out)

		reversed := slices.Clone(views)
		slices.Reverse(reversed)
		outReversed, _, _ := fleetstate.BuildPendingCardsSnapshot(reversed, nil, "session_review", nil)
		if !slices.Equal(cardIDs(out), cardIDs(outReversed)) {
			t.Fatalf("snapshot order depends on input order:\n%v\n%v", cardIDs(out), cardIDs(outReversed))
		}

		display := fleetstate.UnclaimedDisplayCards(views, true)
		if len(display) != n {
			t.Fatalf("display size = %d, want %d", len(display), n)
		}
		assertInteractionOrder(t, "display", display)
		displayReversed := fleetstate.UnclaimedDisplayCards(reversed, true)
		if !slices.Equal(cardIDs(display), cardIDs(displayReversed)) {
			t.Fatalf("display order depends on input order:\n%v\n%v", cardIDs(display), cardIDs(displayReversed))
		}
	})
}
