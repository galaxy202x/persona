package channelcall

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/owneraction"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// PressWait is how long a press waits for an assistant that is not there: someone is looking at the button.
const PressWait = 10 * time.Second

// Hand hands a press to the assistant (channels.press) once and reads its answer into result. With an error, undelivered
// says that the assistant surely did not get it, and inDoubt that it may have counted.
type Hand func(p assistantwire.ChannelPress, result *wire.ChannelPressResult) (undelivered, inDoubt bool, err error)

// Press takes the owner's press of a button in channel it (channel.press's params) to the assistant, with a single-use
// action for the one card its token names. The program says who pressed; without its word that it was the owner nothing is
// issued.
func Press(it channel.Item, params json.RawMessage, actions *owneraction.Ledger, hand Hand, l i18n.Lang) (wire.ChannelPressResult, error) {
	var in wire.ChannelPressParams
	if err := json.Unmarshal(params, &in); err != nil {
		return wire.ChannelPressResult{}, err
	}
	in.Contribution = it.ID
	if raw, err := json.Marshal(in); err != nil {
		return wire.ChannelPressResult{}, err
	} else if err := wire.ValidateParams(channel.InPlugin(channel.MPress), raw); err != nil {
		return wire.ChannelPressResult{}, err
	}
	if it.Capabilities.Asks != channel.AsksButtons {
		return wire.ChannelPressResult{}, &rpc.Error{Code: extension.CodeNoCapability, Message: "channel " + it.ID + " has no buttons"}
	}
	if !in.Owner {
		return wire.ChannelPressResult{}, owneraction.ErrNone
	}
	var out wire.ChannelPressResult
	undelivered, inDoubt, err := hand(assistantwire.ChannelPress{Channel: it.ID, MessageID: assistantwire.ChannelMessageID(in.MessageID), Token: in.Token,
		Button: in.Action, Confirmed: in.Confirmed, Action: actions.CardPress(it.ID, in.Token)}, &out)
	switch {
	case err == nil:
		return out, nil
	case undelivered:
		return wire.ChannelPressResult{Status: wire.ChannelPressStatusRefused, Text: i18n.T(l, "channel-asks.press_try_again")}, nil
	case inDoubt:
		return wire.ChannelPressResult{Status: wire.ChannelPressStatusProcessing, Text: i18n.T(l, "channel-asks.press_unknown")}, nil
	}
	return wire.ChannelPressResult{}, err
}
