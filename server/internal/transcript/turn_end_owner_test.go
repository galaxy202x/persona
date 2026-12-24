package transcript

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func itemIDs(items []proto.Item) (ids []string) {
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids
}

// The records that do not end the turn they stand in go, the rest stay as they were, and the page given is not changed.
func TestTurnEndsOfAnotherTurnAreLeftOut(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	text := func(id, role string, sec int) proto.Item {
		return proto.Item{ID: id, Role: role, Kind: proto.KindText, Text: "x", TS: at.Add(time.Duration(sec) * time.Second)}
	}
	end := func(id, input string, sec int) proto.Item {
		return proto.Item{ID: id, Role: "system", Kind: "turn_duration", TS: at.Add(time.Duration(sec) * time.Second), TurnDuration: &proto.TurnDuration{UserItemID: input}}
	}
	page := []proto.Item{end("d0", "u0", 0), text("u1", "user", 1), text("a1", "assistant", 2), end("d1", "u1", 3), text("u2", "user", 4), text("a2", "assistant", 5), end("late", "u1", 6), end("unnamed", "", 7), end("d2", "u2", 8)}
	before := itemIDs(page)

	if got, want := itemIDs(WithoutEarlierTurnEnds(page)), []string{"d0", "u1", "a1", "d1", "u2", "a2", "unnamed", "d2"}; !slices.Equal(got, want) {
		t.Errorf("WithoutEarlierTurnEnds = %v, want %v", got, want)
	}
	finished := at.Add(7 * time.Second)
	for _, tc := range []struct {
		name       string
		compaction *proto.Compaction
		want       []string
	}{
		{"none", nil, before},
		{"finished", &proto.Compaction{State: proto.CompactionDone, StartedAt: at.Add(6 * time.Second), FinishedAt: &finished}, []string{"d0", "u1", "a1", "d1", "u2", "a2", "d2"}},
		{"running", &proto.Compaction{State: proto.CompactionRunning, StartedAt: at.Add(6 * time.Second)}, []string{"d0", "u1", "a1", "d1", "u2", "a2"}},
		{"running since nobody knows when", &proto.Compaction{State: proto.CompactionRunning}, []string{"u1", "a1", "u2", "a2"}},
	} {
		if got := itemIDs(WithoutCompactionEnds(proto.Session{Compaction: tc.compaction}, page)); !slices.Equal(got, tc.want) {
			t.Errorf("WithoutCompactionEnds with a compaction %s = %v, want %v", tc.name, got, tc.want)
		}
	}
	if !slices.Equal(itemIDs(page), before) {
		t.Errorf("the page itself changed: %v", itemIDs(page))
	}
}
