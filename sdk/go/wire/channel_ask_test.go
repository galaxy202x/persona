package wire

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// channel.send can carry the buttons of a question (ask): the card's token and at most 6 actions, each an
// ordinary MessagingAction. What does not hold to that is refused by the schema.
func TestChannelSendAsk(t *testing.T) {
	actions := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf(`{"id":"o%d","title":"Option %d"}`, i, i))
		}
		return "[" + strings.Join(out, ",") + "]"
	}
	send := func(ask string) json.RawMessage {
		return json.RawMessage(`{"contribution":"examplechat","ref":"ask:1","text":"Which one?","kind":"ask","ask":` + ask + `}`)
	}
	for name, ask := range map[string]string{
		"one action":  `{"token":"t","actions":` + actions(1) + `}`,
		"six actions": `{"token":"t","actions":` + actions(6) + `}`,
		"confirmed":   `{"token":"t","actions":[{"id":"always","title":"Always allow","destructive":true,"confirm":"Sure?"}]}`,
	} {
		if err := ValidateParams("channel.send", send(ask)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, ask := range map[string]string{
		"no token":      `{"actions":` + actions(1) + `}`,
		"empty token":   `{"token":"","actions":` + actions(1) + `}`,
		"no actions":    `{"token":"t"}`,
		"empty actions": `{"token":"t","actions":[]}`,
		"seven actions": `{"token":"t","actions":` + actions(7) + `}`,
		"untitled":      `{"token":"t","actions":[{"id":"o0"}]}`,
		"long title":    `{"token":"t","actions":[{"id":"o0","title":"` + strings.Repeat("a", 21) + `"}]}`,
		"bad action id": `{"token":"t","actions":[{"id":"O 0","title":"A"}]}`,
	} {
		if err := ValidateParams("channel.send", send(ask)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// A message without buttons is byte for byte what it was before ask existed.
func TestChannelSendWithoutAskIsUnchanged(t *testing.T) {
	const want = `{"contribution":"examplechat","ref":"r1","text":"Hello","kind":"answer","reply_to":"m1"}`
	got, err := json.Marshal(ChannelSendParams{Contribution: "examplechat", Ref: "r1", Text: "Hello", Kind: ChannelSendKindAnswer, ReplyTo: "m1"})
	if err != nil || string(got) != want {
		t.Fatalf("got %s (%v), want %s", got, err, want)
	}
}
