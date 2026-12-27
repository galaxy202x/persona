package hooks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrDisconnected: the hub connection ended while a hook waited (the node is going away).
var ErrDisconnected = errors.New("node going away")

// Unavailable reports whether interaction.create failed while the node's manager or hub link was temporarily
// unavailable. Those errors must not become an ordinary dismiss for a card that can be asked again with the same id:
// the runtime would otherwise turn it into a permission cancellation, which agents read as a user denial. A caller
// deadline or cancellation is not included: that is the ask ending or being withdrawn, not a hub restart.
func Unavailable(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case nodeproto.ErrHubAway, "hub_stopping", "state_loading", "unavailable":
			return true
		}
	}
	return errors.Is(err, rpc.ErrClosed) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed)
}

// InteractionID is the same for every attempt of one hook call, so a hook that reconnects after a restart finds
// its interaction again: the tool call it is about, else the hook process's own id.
func InteractionID(in hookwire.Input, attempt string) string {
	key := string(in.SessionID) + "\x00" + in.HookEventName + "\x00" + in.ToolName + "\x00"
	switch {
	case in.HookEventName == "Elicitation":
		// One tool can ask multiple questions; only this hook attempt identifies a form request.
		if attempt == "" {
			return "ix_" + uuid.NewString()[:12]
		}
		key += in.MCPServerName + "\x00" + string(in.ElicitationID) + "\x00attempt:" + attempt
	case in.ToolUseID != "":
		key += string(in.ToolUseID)
	case attempt != "":
		key += "attempt:" + attempt
	default: // an older hook that does not reconnect
		return "ix_" + uuid.NewString()[:12]
	}
	sum := sha256.Sum256([]byte(key))
	return "ix_" + hex.EncodeToString(sum[:])[:16]
}

// SecondCard is ix as the second confirmation of one tool call: a Bash command can need the owner's answer on content
// taint and another on the write boundary. The hub takes a card with the id and creation time of an earlier one for
// that card asked again, and gives its answer, so the second has an id of its own. It is made from the first's, the
// same on every attempt, whether or not the first was asked. Without an id, the gate that asks makes one.
func SecondCard(ix proto.Interaction) proto.Interaction {
	if ix.ID != "" {
		sum := sha256.Sum256([]byte(ix.ID + "\x00second"))
		ix.ID = "ix_" + hex.EncodeToString(sum[:])[:16]
	}
	return ix
}

type TerminalDecision = atomic.Bool
type TerminalKey struct{}

type occurrence struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
}

func Withdraw(peer *rpc.Peer, ix proto.Interaction) error {
	if peer == nil {
		return rpc.ErrClosed
	}
	return peer.Notify("interaction.cancel", occurrence{ix.ID, ix.CreatedAt})
}

// waiting is a card whose ask can go on under the next hub connection or the next node (resident.CardTimes). up is
// called before the hub hears of it, over once Authorize finishes (err is ErrDisconnected when the ask was cut off).
type waiting struct {
	up   func(proto.Interaction)
	over func(answered bool, err error)
}

type waitingKey struct{}

// WithWaiting gives the ask under ctx callbacks for when the card goes up and when Authorize finishes.
func WithWaiting(ctx context.Context, up func(proto.Interaction), over func(answered bool, err error)) context.Context {
	return context.WithValue(ctx, waitingKey{}, waiting{up: up, over: over})
}

type nodeLifeKey struct{}

// WithNodeLife says that life, over ctx, ends when this node stops or its hub connection does. An ask under ctx that
// ends then was not given up by whoever asked: its card stays up, and the next node is asked with the same id.
func WithNodeLife(ctx, life context.Context) context.Context {
	return context.WithValue(ctx, nodeLifeKey{}, life)
}

func nodeLifeOver(ctx context.Context) bool {
	life, _ := ctx.Value(nodeLifeKey{}).(context.Context)
	return life != nil && life.Err() != nil
}

// Authorize waits only on a live peer. A retry preserves the interaction occurrence.
// A local decision withdraws it even if the RPC has already started.
func (a *Authorizer) Authorize(ctx context.Context, peer *rpc.Peer, ix proto.Interaction, origin string) (proto.Resolution, bool, error) {
	card, waits := ctx.Value(waitingKey{}).(waiting)
	if waits && peer != nil && card.up != nil {
		card.up(ix)
	}
	res, answered, err := a.authorize(ctx, peer, ix, origin)
	if waits && card.over != nil {
		card.over(answered, err)
	}
	return res, answered, err
}

func (a *Authorizer) authorize(ctx context.Context, peer *rpc.Peer, ix proto.Interaction, origin string) (proto.Resolution, bool, error) {
	if peer == nil { // no hub: nobody to ask
		if d, _ := ctx.Value(TerminalKey{}).(*TerminalDecision); d != nil && d.Load() {
			return proto.Resolution{}, false, nil // answered in the terminal while the hub was away
		}
		if ix.Resumable {
			return proto.Resolution{}, false, ErrDisconnected // ask the next manager/node with the same id
		}
		return proto.Resolution{}, false, nil
	}
	ctx, cancel := context.WithDeadline(ctx, ix.ExpiresAt)
	defer cancel()
	var res proto.Resolution
	params := struct {
		Interaction proto.Interaction `json:"interaction"`
		Origin      string            `json:"origin,omitempty"`
	}{ix, origin}
	err := peer.Call(ctx, "interaction.create", params, &res)
	if err != nil {
		select {
		case <-peer.Done():
			if ix.Resumable {
				return res, false, ErrDisconnected
			}
			return res, false, nil
		default:
		}
		if errors.Is(err, rpc.ErrClosed) {
			return res, false, ErrDisconnected
		}
		if d, _ := ctx.Value(TerminalKey{}).(*TerminalDecision); d != nil && d.Load() {
			_ = peer.Notify("interaction.dismiss", occurrence{ix.ID, ix.CreatedAt}) // answered in the terminal (planthen.go)
			return res, false, nil
		}
		if ix.Resumable && (ctx.Err() == nil && Unavailable(err) || nodeLifeOver(ctx)) {
			return res, false, ErrDisconnected // keep the card and ask again with the same id
		}
		_ = peer.Notify("interaction.cancel", occurrence{ix.ID, ix.CreatedAt})
		return res, false, nil
	}
	if res.Cancel && (ix.Kind != proto.IxQuestion || !ix.CanCancel || !res.IsQuestionCancel()) {
		return proto.Resolution{}, false, fmt.Errorf("invalid question cancellation")
	}
	if res.Dismiss {
		return res, false, nil
	}
	return res, true, nil
}

type writeBoundaryVouchedKey struct{}

// WithWriteBoundaryVouched marks ctx as vouched for the main conversation's write boundary.
func WithWriteBoundaryVouched(ctx context.Context) context.Context {
	return context.WithValue(ctx, writeBoundaryVouchedKey{}, true)
}

// ProtectedOrVouched reports whether ctx is protected by the main write boundary hook flag or vouched.
func ProtectedOrVouched(ctx context.Context) bool {
	if vouched, _ := ctx.Value(writeBoundaryVouchedKey{}).(bool); vouched {
		return true
	}
	return Protected(ctx)
}
