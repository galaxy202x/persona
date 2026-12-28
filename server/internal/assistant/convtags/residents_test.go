package convtags

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestSyncResidentSeatsDepartsBeforePromotionsAtCap(t *testing.T) {
	const capLimit = 200
	groups := []assistantwire.ConversationGroup{{Tag: "work", Color: "blue"}}
	leaders := make([]string, capLimit)
	prevRecords := Records{}
	nextRecords := Records{}

	// Fill all 200 resident seats; "z-leaving" sorts AFTER "a-entering".
	for i := range capLimit - 1 {
		id := fmt.Sprintf("m-stay-%03d", i)
		leaders[i] = id
		prevRecords.put("mac", id, []string{"work"}, "user")
		nextRecords.put("mac", id, []string{"work"}, "user")
	}
	leaders[capLimit-1] = "z-leaving"
	prevRecords.put("mac", "z-leaving", []string{"work"}, "user")
	// In the same batch: "z-leaving" leaves "work", while "a-entering" enters "work".
	nextRecords.put("mac", "a-entering", []string{"work"}, "user")

	var pins []assistantwire.ConversationPin
	var placed []assistantwire.ConversationPlacement
	tr, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, groups, prevRecords, nextRecords,
		[]string{"a-entering", "z-leaving"},
		&leaders, &pins, &placed, capLimit,
		func(*[]assistantwire.ConversationPin, string) bool { return false },
		func([]assistantwire.ConversationPin, string) bool { return false },
		func(*[]assistantwire.ConversationPlacement, string) bool { return false },
		func(ls *[]string, id string) bool {
			if !slices.Contains(*ls, id) {
				return false
			}
			*ls = slices.DeleteFunc(slices.Clone(*ls), func(x string) bool { return x == id })
			return true
		},
		func(id string) (string, bool, error) { return "mac", true, nil },
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	)
	if err != nil {
		t.Fatalf("SyncResidentSeats at cap with 1 leave + 1 enter failed: %v", err)
	}
	if !tr.ProfileChanged() {
		t.Fatal("expected ProfileChanged=true")
	}
	if len(leaders) != capLimit {
		t.Fatalf("leaders len = %d, want %d", len(leaders), capLimit)
	}
	if slices.Contains(leaders, "z-leaving") {
		t.Fatal("z-leaving still in leaders")
	}
	if !slices.Contains(leaders, "a-entering") {
		t.Fatal("a-entering not promoted into leaders")
	}
	if !slices.Equal(tr.ended, []string{"z-leaving"}) || tr.promoted["a-entering"] != "mac" {
		t.Fatalf("transition mismatch: ended=%v promoted=%v", tr.ended, tr.promoted)
	}

	// Adding one more when still at cap and nobody leaves still returns ErrResidentLimit.
	nextRecords2 := Records{}
	for k, v := range nextRecords {
		nextRecords2[k] = v
	}
	nextRecords2.put("mac", "b-over-cap", []string{"work"}, "user")
	if _, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, groups, nextRecords, nextRecords2,
		[]string{"b-over-cap"},
		&leaders, &pins, &placed, capLimit,
		func(*[]assistantwire.ConversationPin, string) bool { return false },
		func([]assistantwire.ConversationPin, string) bool { return false },
		func(*[]assistantwire.ConversationPlacement, string) bool { return false },
		func(ls *[]string, id string) bool { return false },
		func(id string) (string, bool, error) { return "mac", true, nil },
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	); !errors.Is(err, ErrResidentLimit) {
		t.Fatalf("over cap error = %v, want ErrResidentLimit", err)
	}
}

func TestSyncResidentSeatsPropagatesTransientCanPromoteError(t *testing.T) {
	groups := []assistantwire.ConversationGroup{{Tag: "work", Color: "blue"}}
	prevRecords := Records{}
	nextRecords := Records{}
	nextRecords.put("mac", "chat-1", []string{"work"}, "user")
	leaders := []string{}
	var pins []assistantwire.ConversationPin
	var placed []assistantwire.ConversationPlacement

	_, err := SyncResidentSeats(
		context.Background(), "main", "bg",
		groups, groups, prevRecords, nextRecords,
		[]string{"chat-1"},
		&leaders, &pins, &placed, 200,
		func(*[]assistantwire.ConversationPin, string) bool { return false },
		func([]assistantwire.ConversationPin, string) bool { return false },
		func(*[]assistantwire.ConversationPlacement, string) bool { return false },
		func(*[]string, string) bool { return false },
		func(string) (string, bool, error) { return "", false, ErrResidentUnavailable },
		func(string) (bool, error) { return false, nil },
		func(int) error { return ErrResidentLimit },
	)
	if !errors.Is(err, ErrResidentUnavailable) {
		t.Fatalf("err = %v, want ErrResidentUnavailable", err)
	}
	if len(leaders) != 0 {
		t.Fatalf("leaders mutated on error: %v", leaders)
	}
}

func TestBookIsGroupedFailsClosedWhenUnreadable(t *testing.T) {
	h := &tagBookHost{platformtest.NewBase(t)}
	h.Store().(*platformtest.MemStore).FailKey(BookKey, errors.New("synthetic tag book read failure"))
	b := new(Book[struct{}])
	groups := []assistantwire.ConversationGroup{{Tag: "work", Color: "blue"}}
	if grouped, ok := b.IsGrouped(t.Context(), h, groups, nil, "chat-1"); ok || grouped {
		t.Fatalf("unreadable tag book: IsGrouped = (%v, %v), want (false, false)", grouped, ok)
	}
	// With no effective groups at all, no tag book read is required and ok is true.
	if grouped, ok := b.IsGrouped(t.Context(), h, nil, nil, "chat-1"); !ok || grouped {
		t.Fatalf("no effective groups: IsGrouped = (%v, %v), want (false, true)", grouped, ok)
	}
}
