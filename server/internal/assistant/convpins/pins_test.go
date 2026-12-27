package convpins

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestNormalizeIsAnOrderedProjectionNotALimit(t *testing.T) {
	pins := []assistantwire.ConversationPin{{ConversationID: "main", MachineID: "mac"}, {ConversationID: "side", MachineID: "mac"}, {ConversationID: "supervisor", MachineID: "mac"}, {ConversationID: "leader", MachineID: "mac"}, {ConversationID: "side", MachineID: "other"}, {ConversationID: "bad", MachineID: "mac"}, {ConversationID: "missing"}}
	for index := range Limit {
		pins = append(pins, assistantwire.ConversationPin{ConversationID: wireids.ConversationID(fmt.Sprintf("chat-%d", index)), MachineID: "mac"})
	}
	before := slices.Clone(pins)
	got := Normalize(pins, "main", "supervisor", func(id string) bool { return id != "bad" })
	if len(got) != 52 || got[0] != pins[1] || got[1] != pins[3] || !slices.Equal(got[2:], pins[7:]) || !slices.Equal(before, pins) {
		t.Fatalf("projection lost order, changed input, or truncated old data: %v", got)
	}
}

func TestPinCapacityAndConversion(t *testing.T) {
	for _, count := range []int{49, 50, 51} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			ctx := t.Context()
			write, _, err := settings.ReadForEdit(ctx, new(grouptest.Store), &struct{}{})
			if err != nil {
				t.Fatal(err)
			}
			var pins []assistantwire.ConversationPin
			for index := range count {
				pins = append(pins, assistantwire.ConversationPin{ConversationID: wireids.ConversationID(fmt.Sprintf("chat-%d", index)), MachineID: "mac"})
			}
			leaders := []string{"lead"}
			apply := func(command Command) (assistantwire.ConversationPinReceipt, error) {
				return command.Apply(ctx, write, &pins, &leaders, "main", "supervisor", func(left, right string) bool { return left == right }, func(string) (string, error) { return "mac", nil })
			}
			before := slices.Clone(pins)
			if receipt, err := apply(Command{id: "chat-2", pin: true}); err != nil || receipt.Changed || !receipt.Pinned || !slices.Equal(before, pins) {
				t.Fatal(receipt, err)
			}
			convert := Command{id: "lead", pin: true, convert: true}
			receipt, err := apply(Command{id: "lead", pin: true})
			if count >= Limit {
				if !errors.Is(err, ErrFull) || receipt.Changed || !slices.Equal(leaders, []string{"lead"}) || !slices.Equal(pins, before) {
					t.Fatal("failed pin changed identity", receipt, err)
				}
				if _, err := apply(convert); !errors.Is(err, ErrFull) || len(leaders) != 1 {
					t.Fatal(err)
				}
				return
			}
			if err != nil || !receipt.Changed || len(leaders) != 1 || pins[0].ConversationID != "lead" || !slices.Equal(pins[1:], before) {
				t.Fatal(receipt, err)
			}
			if receipt, err := apply(convert); err != nil || !receipt.Changed || len(leaders) != 0 || pins[0].ConversationID != "lead" {
				t.Fatal("conversion must end an already pinned direction", receipt, err)
			}
			if retry, err := apply(convert); err != nil || retry.Changed {
				t.Fatal(retry, err)
			}
			if _, err := apply(Command{id: "lead"}); err != nil {
				t.Fatal(err)
			}
			if _, err := apply(convert); !errors.Is(err, ErrStale) {
				t.Fatal(err)
			}
		})
	}
}

func TestUnpinEndsActiveDirectionAtomically(t *testing.T) {
	ctx := t.Context()
	write, _, err := settings.ReadForEdit(ctx, new(grouptest.Store), &struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	pins := []assistantwire.ConversationPin{{ConversationID: "lead", MachineID: "mac"}, {ConversationID: "other", MachineID: "mac"}}
	leaders := []string{"lead", "keep"}
	cmd := Command{id: "lead"}
	receipt, err := cmd.Apply(ctx, write, &pins, &leaders, "main", "supervisor", func(l, r string) bool { return l == r }, func(string) (string, error) { return "mac", nil })
	if err != nil || !receipt.Changed || receipt.Pinned || !receipt.Ended {
		t.Fatalf("unpin active direction = (%+v, %v), want changed=true pinned=false ended=true", receipt, err)
	}
	if slices.Contains(leaders, "lead") || !slices.Equal(leaders, []string{"keep"}) {
		t.Fatalf("leaders after unpin = %v, want [keep]", leaders)
	}
	if len(pins) != 1 || pins[0].ConversationID != "other" {
		t.Fatalf("pins after unpin = %+v, want [other]", pins)
	}
	var endedID string
	var published bool
	cmd.Finish(receipt, func(id string) { endedID = id }, func() { published = true })
	if endedID != "lead" || published {
		t.Fatalf("Finish called end=%q publish=%v, want end=lead publish=false", endedID, published)
	}

	// Retry unpin on already unpinned non-leader is a no-op.
	retry, err := cmd.Apply(ctx, write, &pins, &leaders, "main", "supervisor", func(l, r string) bool { return l == r }, func(string) (string, error) { return "mac", nil })
	if err != nil || retry.Changed || retry.Ended {
		t.Fatalf("retry unpin = (%+v, %v), want no-op", retry, err)
	}

	// Unpinning an unpinned active direction still ends the direction cleanly.
	unpinnedLead := Command{id: "keep"}
	receipt2, err := unpinnedLead.Apply(ctx, write, &pins, &leaders, "main", "supervisor", func(l, r string) bool { return l == r }, func(string) (string, error) { return "mac", nil })
	if err != nil || !receipt2.Changed || !receipt2.Ended || len(leaders) != 0 {
		t.Fatalf("unpin unpinned active direction = (%+v, %v), leaders=%v", receipt2, err, leaders)
	}
}

func TestEligible(t *testing.T) {
	row := proto.Session{Assistant: true, Manager: "assistant"}
	for _, origin := range []string{"aside", "subagent", "meeting", "weekly_review"} {
		if Eligible(row, "assistant", origin, "") {
			t.Errorf("accepted %s", origin)
		}
	}
	if Eligible(row, "other", "", "") || Eligible(row, "assistant", "task", assistantwire.PurposeOwnerWordsProgress) || !Eligible(row, "assistant", "task", "scheduled") {
		t.Fatal("ownership or internal work classification")
	}
	for _, denied := range []proto.Session{{}, {Assistant: true, Space: "work"}, {Assistant: true, Archived: true}} {
		if Eligible(denied, "assistant", "", "") {
			t.Fatalf("accepted %+v", denied)
		}
	}
}

func TestTargetRequiresOneAuthoritativeCopy(t *testing.T) {
	lookup := func(machine string) (proto.Session, bool) {
		return proto.Session{Assistant: true, SessionID: "chat", MachineID: machine}, true
	}
	for _, test := range []struct {
		primary, owner, want string
		machines             []string
	}{
		{"home", "", "", []string{"left", "right"}},
		{"home", "right", "right", []string{"left", "right"}},
		{"left", "", "left", []string{"left", "right"}},
		{"home", "former", "right", []string{"right"}},
	} {
		target, err := Target("chat", test.primary, test.owner, test.machines, nil, func(left, right string) bool { return left == right }, lookup)
		if target.MachineID != test.want || (err != nil) != (test.want == "") {
			t.Fatalf("%+v: %s, %v", test, target.MachineID, err)
		}
	}
}

func TestPromoteDirectionLimitLocalized(t *testing.T) {
	ctx := t.Context()
	write, _, err := settings.ReadForEdit(ctx, new(grouptest.Store), &struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	var pins []assistantwire.ConversationPin
	leaders := []string{"lead-0", "lead-1"}
	added, err := Promote(ctx, write, &pins, &leaders, "lead-2", "mac", 2, func(left, right string) bool { return left == right })
	if added || err == nil {
		t.Fatalf("Promote at limit = (%v, %v), want error", added, err)
	}
	sentinel := errors.New("conflict")
	wrapped := WrapLocalized(sentinel, DirectionLimitError(100))
	if !errors.Is(wrapped, sentinel) {
		t.Fatal("WrapLocalized dropped sentinel")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		want := i18n.T(lang, "assistant-conversations.direction_limit", i18n.Args{"max": 2})
		if got := i18n.Localize(err, lang); got != want {
			t.Fatalf("%s Promote limit error = %q, want %q", lang, got, want)
		}
		want100 := i18n.T(lang, "assistant-conversations.direction_limit", i18n.Args{"max": 100})
		if got := i18n.Localize(wrapped, lang); got != want100 {
			t.Fatalf("%s WrapLocalized error = %q, want %q", lang, got, want100)
		}
	}
}

type outsideOnlyStore struct {
	*grouptest.Store
	outside map[string]db.OutsideDirection
	err     error
}

func (s *outsideOnlyStore) OutsideDirections(context.Context) (map[string]db.OutsideDirection, error) {
	return s.outside, s.err
}

func TestApplyLeadersAutoPinsNewDirectionsRespectingOrthogonalityAndLimit(t *testing.T) {
	ctx := t.Context()
	same := func(left, right string) bool { return left == right }
	hostOf := func(m map[string]string) func(string) string {
		return func(id string) string {
			if mid, ok := m[id]; ok {
				return mid
			}
			return "mac"
		}
	}

	t.Run("newly added leaders auto-pin once, preserve existing pin order, drop placement, and never bounce back unpinned leaders", func(t *testing.T) {
		store := &outsideOnlyStore{
			Store:   new(grouptest.Store),
			outside: map[string]db.OutsideDirection{"dir-out": {MachineID: "mac", SessionID: "agent-1"}},
		}
		write, _, err := settings.ReadForEdit(ctx, store, &struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		pins := []assistantwire.ConversationPin{
			{ConversationID: "other-pin", MachineID: "mac"},
			{ConversationID: "already-pinned", MachineID: "mac"},
		}
		placed := []assistantwire.ConversationPlacement{
			{ConversationID: "new-a", MachineID: "mac"},
			{ConversationID: "keep-placed", MachineID: "mac"},
		}
		leaders := []string{"unpinned-existing", "dir-out"}
		next := []string{"unpinned-existing", "dir-out", "new-a", "already-pinned", "new-b"}

		err = ApplyLeaders(ctx, write, &pins, &placed, &leaders, next, same, hostOf(map[string]string{
			"new-b": "mac-2",
		}))
		if err != nil {
			t.Fatalf("ApplyLeaders failed: %v", err)
		}
		if !slices.Equal(leaders, next) {
			t.Fatalf("leaders = %v, want %v", leaders, next)
		}
		wantPins := []assistantwire.ConversationPin{
			{ConversationID: "new-a", MachineID: "mac"},
			{ConversationID: "new-b", MachineID: "mac-2"},
			{ConversationID: "other-pin", MachineID: "mac"},
			{ConversationID: "already-pinned", MachineID: "mac"},
		}
		if !slices.Equal(pins, wantPins) {
			t.Fatalf("pins = %+v, want %+v", pins, wantPins)
		}
		if len(placed) != 1 || placed[0].ConversationID != "keep-placed" {
			t.Fatalf("placed = %+v, want only keep-placed", placed)
		}

		// Reordering leaders or removing a leader must never bounce back unpinned-existing or drop removed pin.
		reordered := []string{"new-b", "unpinned-existing", "dir-out", "already-pinned"}
		if err := ApplyLeaders(ctx, write, &pins, &placed, &leaders, reordered, same, hostOf(nil)); err != nil {
			t.Fatalf("ApplyLeaders reorder/remove failed: %v", err)
		}
		if !slices.Equal(leaders, reordered) {
			t.Fatalf("leaders after reorder = %v, want %v", leaders, reordered)
		}
		if !slices.Equal(pins, wantPins) {
			t.Fatalf("pins changed on reorder/remove: got %+v, want %+v", pins, wantPins)
		}
	})

	t.Run("outside direction and empty machine are skipped without failing", func(t *testing.T) {
		store := &outsideOnlyStore{
			Store:   new(grouptest.Store),
			outside: map[string]db.OutsideDirection{"dir-out": {MachineID: "mac", SessionID: "agent-1"}},
		}
		write, _, err := settings.ReadForEdit(ctx, store, &struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		var pins []assistantwire.ConversationPin
		var leaders []string
		err = ApplyLeaders(ctx, write, &pins, nil, &leaders, []string{"dir-out", "no-host"}, same, func(string) string { return "   " })
		if err != nil {
			t.Fatalf("ApplyLeaders failed: %v", err)
		}
		if len(pins) != 0 || !slices.Equal(leaders, []string{"dir-out", "no-host"}) {
			t.Fatalf("pins=%+v leaders=%v", pins, leaders)
		}
	})

	t.Run("capacity limit never blocks leader updates and fills only remaining slots", func(t *testing.T) {
		store := new(grouptest.Store)
		if err := store.PutSetting(ctx, archive.Key, map[string]any{"archived-pin": map[string]string{"machine_id": "mac"}}); err != nil {
			t.Fatal(err)
		}
		write, _, err := settings.ReadForEdit(ctx, store, &struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		// 49 active pins + 1 stale archived pin: 1 slot available for the first new leader, second is skipped gracefully.
		pins := make([]assistantwire.ConversationPin, 0, Limit)
		for i := range Limit - 1 {
			pins = append(pins, assistantwire.ConversationPin{ConversationID: wireids.ConversationID(fmt.Sprintf("p-%d", i)), MachineID: "mac"})
		}
		pins = append(pins, assistantwire.ConversationPin{ConversationID: "archived-pin", MachineID: "mac"})
		var leaders []string
		if err := ApplyLeaders(ctx, write, &pins, nil, &leaders, []string{"new-1", "new-2"}, same, hostOf(nil)); err != nil {
			t.Fatalf("ApplyLeaders near limit failed: %v", err)
		}
		if !slices.Equal(leaders, []string{"new-1", "new-2"}) {
			t.Fatalf("leaders = %v, want [new-1 new-2]", leaders)
		}
		if len(pins) != Limit || pins[0].ConversationID != "new-1" || HasPin(pins, "new-2") || HasPin(pins, "archived-pin") {
			t.Fatalf("pins near limit = len %d first=%v hasNew2=%v", len(pins), pins[0], HasPin(pins, "new-2"))
		}

		// Already full (50/50): adding a third leader still succeeds without mutating pins.
		before := slices.Clone(pins)
		if err := ApplyLeaders(ctx, write, &pins, nil, &leaders, []string{"new-1", "new-2", "new-3"}, same, hostOf(nil)); err != nil {
			t.Fatalf("ApplyLeaders at limit failed: %v", err)
		}
		if !slices.Equal(leaders, []string{"new-1", "new-2", "new-3"}) || !slices.Equal(pins, before) {
			t.Fatalf("at limit mutated pins or dropped leader: leaders=%v", leaders)
		}
	})

	t.Run("archived or deleted leader fails atomically without mutating state", func(t *testing.T) {
		store := new(grouptest.Store)
		if err := store.PutSetting(ctx, archive.Key, map[string]any{"arch-1": map[string]string{"machine_id": "mac"}}); err != nil {
			t.Fatal(err)
		}
		if err := store.PutSetting(ctx, db.ConversationDeletionsKey, map[string]any{
			`["mac","del-1"]`: map[string]string{"machine_id": "mac", "session_id": "del-1"},
		}); err != nil {
			t.Fatal(err)
		}
		write, _, err := settings.ReadForEdit(ctx, store, &struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			bad  string
			want error
		}{{"arch-1", ErrArchived}, {"del-1", ErrDeleted}} {
			pins := []assistantwire.ConversationPin{{ConversationID: "keep", MachineID: "mac"}}
			placed := []assistantwire.ConversationPlacement{{ConversationID: "good", MachineID: "mac"}}
			leaders := []string{"old"}
			err := ApplyLeaders(ctx, write, &pins, &placed, &leaders, []string{"old", "good", tc.bad}, same, hostOf(nil))
			if !errors.Is(err, tc.want) {
				t.Fatalf("%s: err = %v, want %v", tc.bad, err, tc.want)
			}
			if !slices.Equal(leaders, []string{"old"}) || len(pins) != 1 || pins[0].ConversationID != "keep" || len(placed) != 1 {
				t.Fatalf("%s: mutated state on error: leaders=%v pins=%+v placed=%+v", tc.bad, leaders, pins, placed)
			}
		}
	})
}
