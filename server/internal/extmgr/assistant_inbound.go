package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/owneraction"
	"github.com/nwverse/persona/server/internal/rpc"
)

// hostCallNamespace is the domain-neutral prefix of in-process host actions an active claimed module may invoke.
// The extension manager never names a Health method: it authenticates the exact runtime and forwards the full
// "host.<domain>.<action>" method to the assistant, which owns the domain policy and execution.
const hostCallNamespace = "host"

// What comes in from the channels for the assistant (assistant_channels.go): the owner's messages and card presses.
// The transport took them, so none is dropped without a word: one waits for the assistant (the first seconds of a hub
// start, an assistant restarting) and is asked again when a call was cut off or timed out — the assistant takes a
// message once by its id, so asking again is safe — and only when the assistant stays away is the owner told it can't
// be reached. What the owner did is handed over with a single-use owner action: answering a card in a channel needs
// one (interactions.resolve), so the assistant can't approve a plan, allow a tool or type into a terminal by itself.

// inboundWait is how long an owner's message waits for the assistant (tests shorten it): longer than a hub start
// or an assistant restart takes.
var inboundWait = 60 * time.Second

// inboundMost is how many messages may wait at once (a plugin delivering its backlog right as the hub starts);
// beyond it the owner is told at once.
const inboundMost = 500

// inbound is what waits for the assistant, and the owner actions handed over.
type inbound struct {
	waiting atomic.Int32
	actions owneraction.Ledger
}

// toAssistant hands one of the owner's messages to the assistant (method, params): it waits for the assistant up to
// inboundWait and asks again after a cut-off or timed-out call. An error is the assistant's own refusal, or
// errAssistantOffline when it could not be reached in time.
func (h *Manager) toAssistant(method string, params any) error {
	return h.toAssistantSince(method, params, time.Now())
}

// toAssistantSince is toAssistant for a message that came at since: it waits for the assistant until inboundWait
// after that (a message that waited its turn behind others does not wait the whole time again).
func (h *Manager) toAssistantSince(method string, params any, since time.Time) error {
	in := &h.chans.in
	wait := inboundWait
	if in.waiting.Add(1) > inboundMost {
		wait = 0 // too many waiting already: say so at once
	}
	defer in.waiting.Add(-1)
	return h.callAssistantWaiting(method, params, nil, since.Add(wait), 20*time.Second)
}

var (
	// assistantOfflinePollWait is the sleep between checks while waiting for the assistant to come up.
	assistantOfflinePollWait = 100 * time.Millisecond
	// assistantRetryWait is the backoff before retrying a failed assistant call within its deadline.
	assistantRetryWait = 200 * time.Millisecond
)

// assistantCallNotDelivered reports errors that prove the assistant did not accept or begin executing the call,
// so retrying within the remaining deadline is safe even for non-idempotent actions such as feishu.card_action.
func assistantCallNotDelivered(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errAssistantOffline) || errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) {
		return true
	}
	var re *rpc.Error
	return errors.As(err, &re) && (re.Code == bus.CodeStaleConnection || re.Code == assistantwire.CodeTryAgain)
}

// assistantCallInDoubt reports transport/timeout errors where an in-flight call may already have
// started executing before the connection dropped or the per-attempt deadline elapsed.
func assistantCallInDoubt(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, rpc.ErrClosed)
}

// callAssistantWaiting calls the assistant until deadline: while it is not connected it waits, and a call that
// was not delivered retries within the remaining budget (never exceeding deadline). Idempotent methods also retry
// after an in-flight cut-off or timeout; non-idempotent feishu.card_action and channels.press and guest-starting
// larkx.guest never blind-retry once dispatched, and deterministic application errors are returned immediately without
// retrying.
func (h *Manager) callAssistantWaiting(method string, params, out any, deadline time.Time, per time.Duration) error {
	return h.callAssistantWaitingCtx(context.Background(), method, params, out, deadline, per)
}

func (h *Manager) callAssistantWaitingCtx(ctx context.Context, method string, params, out any, deadline time.Time, per time.Duration) error {
	retryInDoubt := method != assistantwire.MethodFeishuAction && method != assistantwire.MethodChannelPress && method != assistantwire.MethodLarkxDMGuest && method != assistantwire.MethodGuardedGuest
	waitSleep := func(d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return rpc.NotSent(ctx.Err())
		case <-timer.C:
			return nil
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return rpc.NotSent(err)
		}
		left := time.Until(deadline)
		if !h.assistantUp() {
			if left <= assistantOfflinePollWait {
				return errAssistantOffline
			}
			if err := waitSleep(assistantOfflinePollWait); err != nil {
				return err
			}
			continue
		}
		if left <= 0 {
			return errAssistantOffline
		}
		timeout := left
		if per > 0 && per < timeout {
			timeout = per
		}
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		err := h.callAssistant(attemptCtx, method, params, out)
		cancel()
		var re *rpc.Error
		switch {
		case err == nil:
			return nil
		case errors.As(err, &re) && re.Code != bus.CodeStaleConnection && re.Code != assistantwire.CodeTryAgain:
			return err // the assistant's answer: it refused this one
		case ctx.Err() != nil:
			if errors.Is(ctx.Err(), context.Canceled) {
				return ctx.Err()
			}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) && assistantCallNotDelivered(err) {
				return errAssistantOffline
			}
			return err
		case assistantCallNotDelivered(err):
			// Not delivered yet (offline/not-sent/stale/try_again): safe to retry within deadline.
		case retryInDoubt && assistantCallInDoubt(err):
			// Idempotent method whose attempt timed out or lost its link in flight: retry within deadline.
		default:
			return err // deterministic application error or non-retryable in-doubt start
		}
		left = time.Until(deadline)
		if left <= assistantRetryWait {
			return errAssistantOffline
		}
		if err := waitSleep(assistantRetryWait); err != nil {
			return err
		}
	}
}

// hostCall authenticates one generic host.* action from an extension's process connection and forwards it to the
// assistant. Writes require the exact active claimed target (moduleCallAllowed), including process ownership for a
// guest run, so a revoked, disabled or reinstalled runtime cannot reach host actions. The manager interprets neither
// the domain nor the payload.
func (ps *extensions) hostCall(ctx context.Context, p *extension.Extension, method string, params json.RawMessage) (any, error) {
	if ps.h == nil {
		return nil, errAssistantOffline
	}
	if !ps.h.moduleCallAllowed(ctx, p, true) {
		return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: "module provider is not active"}
	}
	ctx = assistantwire.WithExtensionCaller(ctx, p.Record.ID)
	var out json.RawMessage
	if err := ps.h.callAssistant(ctx, hostCallNamespace+"."+method, params, &out); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return struct{}{}, nil
	}
	return out, nil
}
