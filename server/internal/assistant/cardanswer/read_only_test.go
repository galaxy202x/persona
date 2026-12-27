package cardanswer

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// An answer to a card to read is refused with where to give it: in Orca for a card Orca alone takes the answer to, in
// the agent's own terminal for any other.
func TestReadOnlySaysWhereToAnswer(t *testing.T) {
	for _, tc := range []struct {
		ix   proto.Interaction
		want string
	}{
		{proto.Interaction{Kind: proto.IxPermission, TerminalOnly: true, AnswerIn: proto.AnswerAppOrca}, "card-answer_in.orca"},
		{proto.Interaction{Kind: proto.IxQuestion, TerminalOnly: true}, "assistant-codex_delivery.terminal_only"},
		{proto.Interaction{Kind: proto.IxScreen, TerminalOnly: true}, "assistant-codex_delivery.terminal_review"},
	} {
		err := ReadOnly(tc.ix)
		if want := i18n.T(i18n.Default, tc.want); err.Error() != want || !IsReadOnly(err) {
			t.Errorf("%s in %q: %v, want %q", tc.ix.Kind, tc.ix.AnswerIn, err, want)
		}
	}
	if IsReadOnly(errors.New("something else")) {
		t.Error("any error reads as a card to read")
	}
}

// A terminal's card can be put away by whoever has it, and by nothing else: not with a choice, not by the assistant, and
// not a card another app takes the answer to.
func TestHandsBackOnlyPutsATerminalCardAway(t *testing.T) {
	yes := true
	terminal := proto.Interaction{Kind: proto.IxScreen, TerminalOnly: true}
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
		r    proto.Resolution
		want bool
	}{
		{"handed back", terminal, proto.Resolution{Dismiss: true}, true},
		{"a choice", terminal, proto.Resolution{Option: "2"}, false},
		{"keys", terminal, proto.Resolution{Keys: []string{"enter"}}, false},
		{"allowed", terminal, proto.Resolution{Allow: &yes}, false},
		{"handed back with an empty form", terminal, proto.Resolution{Dismiss: true, Answers: map[string]string{}}, true},
		{"handed back, and why", terminal, proto.Resolution{Dismiss: true, Reason: proto.DismissedInChat}, true},
		{"handed back with a choice", terminal, proto.Resolution{Dismiss: true, Option: "2"}, false},
		{"handed back with words", terminal, proto.Resolution{Dismiss: true, Text: "yes"}, false},
		{"handed back with keys", terminal, proto.Resolution{Dismiss: true, PreKeys: []string{"2"}}, false},
		{"handed back and allowed", terminal, proto.Resolution{Dismiss: true, Allow: &yes}, false},
		{"by the assistant", terminal, proto.Resolution{Dismiss: true, AnsweredBy: proto.AnsweredByAssistant}, false},
		{"a question of the thread", proto.Interaction{Kind: proto.IxQuestion, TerminalOnly: true}, proto.Resolution{Dismiss: true}, false},
		{"a card for Orca", proto.Interaction{Kind: proto.IxScreen, TerminalOnly: true, AnswerIn: proto.AnswerAppOrca}, proto.Resolution{Dismiss: true}, false},
	} {
		if got := HandsBack(tc.ix, tc.r); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}
