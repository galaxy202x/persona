package convpins

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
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
