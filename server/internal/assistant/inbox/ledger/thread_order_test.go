package ledger

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"pgregory.net/rapid"
)

func doneThreadItem(id string, at time.Time) *record.InboxItem {
	done := at
	return &record.InboxItem{ID: id, UpdatedAt: at, DoneAt: &done, DoneBy: "read"}
}

func threadIndex(items ...*record.InboxItem) *Threads {
	x := NewThreads(func(*record.InboxItem) (string, bool) { return "thread", true }, nil)
	for _, it := range items {
		x.File(it)
	}
	return x
}

// TestOpenForSameTimeDoneChoosesStableID pins the tie-break for the done item. The
// index is filled by ranging the book's item map in production, so equal-time rows
// arrive in an order that changes between collections; the chosen done row must not
// depend on that order (NewerItem already gives the open row the same id tie-break).
func TestOpenForSameTimeDoneChoosesStableID(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	a := doneThreadItem("a", at)
	b := doneThreadItem("b", at)

	for _, order := range [][]*record.InboxItem{{a, b}, {b, a}} {
		_, done := threadIndex(order...).OpenFor("thread")
		if done == nil {
			t.Fatalf("order %s,%s: no done item", order[0].ID, order[1].ID)
		}
		if done.ID != "b" {
			t.Fatalf("order %s,%s: done = %q, want %q", order[0].ID, order[1].ID, done.ID, "b")
		}
	}
}

// TestRapidOpenForDoneOrderIndependentOfInputOrder is a permutation invariant: the
// done row is selected by a total order over (UpdatedAt, id), never by the order the
// map-range-filled index happens to hold. Timestamps come from a two-value pool with
// at least three rows, so every iteration exercises an equal-time tie.
func TestRapidOpenForDoneOrderIndependentOfInputOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		const timestampValues = 2
		n := rapid.IntRange(3, 8).Draw(t, "items")
		base := time.Unix(1_800_000_000, 0).UTC()

		items := make([]*record.InboxItem, n)
		seen := make(map[time.Time]bool, timestampValues)
		hasTie := false
		for i := range n {
			at := base.Add(time.Duration(rapid.IntRange(0, timestampValues-1).Draw(t, "when")) * time.Second)
			if seen[at] {
				hasTie = true
			}
			seen[at] = true
			items[i] = doneThreadItem(fmt.Sprintf("d-%02d", i), at)
		}
		if !hasTie {
			t.Fatal("generator produced distinct timestamps; the equal-time path was not exercised")
		}

		// Spec oracle: the newest UpdatedAt wins, and an equal time is broken by the
		// greatest id (the same total order NewerItem documents).
		want := slices.MaxFunc(items, func(a, b *record.InboxItem) int {
			if !a.UpdatedAt.Equal(b.UpdatedAt) {
				if a.UpdatedAt.Before(b.UpdatedAt) {
					return -1
				}
				return 1
			}
			switch {
			case a.ID < b.ID:
				return -1
			case a.ID > b.ID:
				return 1
			default:
				return 0
			}
		})

		_, forward := threadIndex(items...).OpenFor("thread")
		reversed := slices.Clone(items)
		slices.Reverse(reversed)
		_, backward := threadIndex(reversed...).OpenFor("thread")

		if forward == nil || backward == nil {
			t.Fatal("OpenFor returned no done item")
		}
		if forward.ID != want.ID {
			t.Fatalf("forward order chose %q, want %q", forward.ID, want.ID)
		}
		if backward.ID != want.ID {
			t.Fatalf("reversed order chose %q, want %q", backward.ID, want.ID)
		}
		if forward.ID != backward.ID {
			t.Fatalf("done row depends on input order: forward=%q reversed=%q", forward.ID, backward.ID)
		}
	})
}
