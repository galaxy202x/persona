package tuisubmit

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// WaitingType is the bridge's line about the owner's messages it has not started typing, after each change ("waiting"),
// with the one it took back ("withdrawn"). WithdrawRequest is the control request for the latter, by message_uuid.
const (
	WaitingType     = "persona_input_waiting"
	WithdrawRequest = "persona_withdraw_input"
)

// Withdrawal is the client_msg_id a session.queue.withdraw call names.
func Withdrawal(params json.RawMessage) string {
	var p struct {
		ID string `json:"client_msg_id"`
	}
	_ = json.Unmarshal(params, &p)
	return p.ID
}

// OwnerInput is an owner's message the node wrote to a bridge. MidTurn: while a turn ran, which ends without it.
type OwnerInput struct {
	token, id, text string
	images          []proto.Image
	midTurn         bool
}

func NewOwnerInput(token, id, text string, images []proto.Image, midTurn bool) OwnerInput {
	return OwnerInput{token: token, id: id, text: text, images: images, midTurn: midTurn}
}

// Withdrawable is what of written the owner can still take back: the messages the bridge says wait. Once typed, a
// message is in Claude Code's own queue, where nothing names it. One that began a turn is not offered either: nothing
// would end that turn.
func Withdrawable(written []OwnerInput, waiting []string) []proto.QueuedInput {
	out := []proto.QueuedInput{}
	for _, in := range written {
		if in.midTurn && slices.Contains(waiting, in.token) {
			out = append(out, proto.QueuedInput{ClientMsgID: wireids.ClientMsgID(in.id), Text: in.text})
		}
	}
	return out
}

// TakeBack withdraws the message id of written. The bridge decides, between this and starting to type it. control
// sends it a request, and refuse makes a coded refusal.
func TakeBack(ctx context.Context, written []OwnerInput, id string, control func(context.Context, map[string]any) (json.RawMessage, error),
	refuse func(code, message string) error) (proto.QueueEdit, error) {
	var in OwnerInput
	for _, w := range written { // the last attempt
		if w.id == id {
			in = w
		}
	}
	if in.token == "" {
		return proto.QueueEdit{}, refuse("queue_changed", "the queue changed meanwhile: look again")
	}
	var answer struct {
		Withdrawn bool `json:"withdrawn"`
		Untracked bool `json:"untracked"` // the bridge has no journal, so it takes nothing back
	}
	if in.midTurn {
		raw, err := control(ctx, map[string]any{"subtype": WithdrawRequest, "message_uuid": in.token})
		if err != nil {
			return proto.QueueEdit{}, err
		}
		_ = json.Unmarshal(raw, &answer)
	}
	if answer.Untracked {
		return proto.QueueEdit{}, refuse("queue_edit_unsupported", "this Claude Code runs without its input journal: its messages go in, in order")
	}
	if !answer.Withdrawn {
		return proto.QueueEdit{}, refuse("queue_taken", "Claude Code has that message already")
	}
	out := proto.QueueEdit{ClientMsgID: wireids.ClientMsgID(in.id), Queue: []string{in.text}}
	if len(in.images) > 0 {
		out.Images = [][]proto.Image{in.images}
	}
	return out, nil
}
