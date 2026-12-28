package clientop

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type channelStore interface {
	SendClaimer
	SettleSend(context.Context, string, string) error
}

type channelClaimStore interface {
	SendReader
	ClaimChannelSend(context.Context, string, string, string) (*db.ChannelSend, error)
}

func claimChannel(ctx context.Context, store channelStore, id, machine, session string) (func(context.Context, string) error, string, error) {
	durable, ok := store.(channelClaimStore)
	if !ok {
		// In-memory stores lack the PostgreSQL claim token.
		state, err := SendReceipt(ctx, store, id, machine, session, true)
		return func(ctx context.Context, state string) error { return store.SettleSend(ctx, id, state) }, state, err
	}
	for {
		claim, err := durable.ClaimChannelSend(ctx, id, machine, session)
		if err != nil {
			return nil, "", err
		}
		if claim != nil {
			return claim.Settle, "", nil
		}
		state, err := SendReceipt(ctx, store, id, machine, session, false)
		if state != "" || err != nil {
			return nil, state, err
		}
		// The previous owner removed its refused claim between statements.
		// A read can never grant dispatch. Compete for a new token.
	}
}

// BeginChannelSend yields a single settlement callback only to the winner.
// Previously accepted and uncertain sends do not enter node dispatch.
func BeginChannelSend(ctx context.Context, store channelStore, id, machine, session string) (func(error) error, json.RawMessage, error) {
	settle, state, err := claimChannel(ctx, store, id, machine, session)
	switch {
	case errors.Is(err, ErrSendTarget):
		return nil, nil, &rpc.Error{Code: "client_msg_id_reused", Message: err.Error(), Data: json.RawMessage(`{"delivered":"none"}`)}
	case err != nil:
		return nil, nil, rpc.NotSent(err)
	case state == db.SendStateDelivered:
		return nil, json.RawMessage(`{"sent_before":true}`), nil
	case state != "":
		return nil, nil, &rpc.Error{Code: assistantwire.CodeChannelSendInDoubt, Message: i18n.T(i18n.From(ctx), "hub-assistant_channels.send_in_doubt"),
			Data: json.RawMessage(`{"delivered":"unknown"}`)}
	}
	return func(err error) error {
		return settle(context.WithoutCancel(ctx), channelOutcome(err))
	}, nil, nil
}

// Only definitive negative evidence authorizes reclaim. A transport error
// with an unrecognized code does not establish whether the node wrote input.
func channelOutcome(err error) string {
	switch apierr.ClassifyDeliveryError(err) {
	case apierr.DeliveryNotReachedTransient:
		return ""
	case apierr.DeliveryInDoubt:
		return db.SendStateUnknown
	}
	if state := SendOutcome(err); state != "" {
		return state
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		// The classifier has already ruled out malformed and positive receipts.
		if parseDeliveryMeta(re).Delivered == "none" {
			return ""
		}
		switch re.Code {
		case proto.CodeAgentStopped, "dialog_open", "input_draft", "not_delivered":
			return ""
		}
	}
	if errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) || errors.Is(err, apierr.ErrOffline) {
		return ""
	}
	return db.SendStateUnknown
}
