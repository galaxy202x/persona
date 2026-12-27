package channelcall

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extmgr/owneraction"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var withButtons = channel.Item{ID: "examplechat", Capabilities: channel.Capabilities{Asks: channel.AsksButtons}}

// A press goes to the assistant with an action that answers the one card its token names; the program's word that the
// owner pressed is needed, and a channel without buttons has none to press.
func TestPress(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 678, time.UTC)
	good := wire.ChannelPressParams{Contribution: "examplechat", MessageID: "m1", Token: channel.AskToken("examplechat", "ix_1", at), Action: "always", Owner: true, Confirmed: true}
	var actions owneraction.Ledger
	var handed []assistantwire.ChannelPress
	press := func(it channel.Item, in wire.ChannelPressParams) (wire.ChannelPressResult, error) {
		raw, _ := json.Marshal(in)
		return Press(it, raw, &actions, func(p assistantwire.ChannelPress, out *wire.ChannelPressResult) (bool, bool, error) {
			handed = append(handed, p)
			*out = wire.ChannelPressResult{Status: wire.ChannelPressStatusAnswered, Text: "Allowed."}
			return false, false, nil
		}, i18n.En)
	}
	stranger, noMessage, noCard, badAction, text := good, good, good, good, withButtons
	stranger.Owner, noMessage.MessageID, noCard.Token, badAction.Action = false, "", "", "Not An Id"
	text.Capabilities.Asks = channel.AsksText
	for name, c := range map[string]struct {
		it channel.Item
		in wire.ChannelPressParams
	}{"not the owner": {withButtons, stranger}, "no message": {withButtons, noMessage}, "no card": {withButtons, noCard}, "no such action id": {withButtons, badAction},
		"a channel that asks in text": {text, good}} {
		if out, err := press(c.it, c.in); err == nil || len(handed) != 0 || actions.Len() != 0 {
			t.Errorf("%s: %+v, handed %+v, %d actions", name, out, handed, actions.Len())
		}
	}
	if _, err := Press(withButtons, json.RawMessage(`{"owner":"yes"}`), &actions, nil, i18n.En); err == nil {
		t.Error("params that do not read were taken")
	}

	if out, err := press(withButtons, good); err != nil || out.Status != wire.ChannelPressStatusAnswered || out.Text != "Allowed." || len(handed) != 1 {
		t.Fatalf("%+v, %v, handed %+v", out, err, handed)
	}
	p := handed[0]
	if want := (assistantwire.ChannelPress{Channel: "examplechat", MessageID: "m1", Token: good.Token, Button: "always", Confirmed: true, Action: p.Action}); p != want {
		t.Fatalf("handed over %+v, want %+v", p, want)
	}
	if err := actions.Take(p.Action, "examplechat", "ix_1", proto.IxPermission, at.Add(time.Second)); !errors.Is(err, owneraction.ErrNone) {
		t.Fatalf("the action answers a later asking: %v", err)
	}
	if err := actions.Take(p.Action, "examplechat", "ix_1", proto.IxPermission, at); err != nil {
		t.Fatalf("the action does not answer its card: %v", err)
	}
}

// Without an answer a press may have counted: it is handed over once, and the owner is told to look first.
func TestPressWithoutAnAnswer(t *testing.T) {
	raw, _ := json.Marshal(wire.ChannelPressParams{Contribution: "examplechat", MessageID: "m1", Token: "t", Action: "allow", Owner: true})
	for name, c := range map[string]struct {
		undelivered, inDoubt bool
		status               wire.ChannelPressStatus
	}{
		"not delivered": {undelivered: true, status: wire.ChannelPressStatusRefused},
		"in doubt":      {inDoubt: true, status: wire.ChannelPressStatusProcessing},
		"refused":       {},
	} {
		handed := 0
		out, err := Press(withButtons, raw, &owneraction.Ledger{}, func(assistantwire.ChannelPress, *wire.ChannelPressResult) (bool, bool, error) {
			handed++
			return c.undelivered, c.inDoubt, errors.New("away")
		}, i18n.En)
		if out.Status != c.status || (err != nil) != (c.status == "") || (out.Text == "") != (c.status == "") || handed != 1 {
			t.Errorf("%s: %+v, %v, handed over %d times", name, out, err, handed)
		}
	}
}
