package channelpace

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	admissionWait     = 15 * time.Minute
	checkpointTimeout = 10 * time.Second
)

// WithTimeout runs fn with a bounded timeout derived from parent (typically the service run context).
func WithTimeout(parent context.Context, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, checkpointTimeout)
	defer cancel()
	return fn(ctx)
}

// EchoProbe wraps an echo status check with a bounded timeout derived from parent.
func EchoProbe(parent context.Context, check func(context.Context, proto.SessionEchoParams) bool) func(proto.SessionEchoParams) bool {
	return func(echo proto.SessionEchoParams) bool {
		ctx, cancel := context.WithTimeout(parent, checkpointTimeout)
		defer cancel()
		return check(ctx, echo)
	}
}

// AdoptLease stamps issued before calling prepare and persists it only when prepare succeeds.
func AdoptLease(issued *time.Time, prepare func() error) error {
	at := time.Now().UTC()
	if err := prepare(); err != nil {
		return err
	}
	*issued = at
	return nil
}

// Unconfirmed marks a delivery whose outcome cannot be established safely.
type Unconfirmed struct{}

func (Unconfirmed) Error() string { return "channel delivery could not be confirmed" }

// DispatchState is part of the revision-fenced admission checkpoint.
type DispatchState struct {
	checkSince    time.Time
	renewStart    bool
	leaseIssuedAt time.Time
	now           func() time.Time
}

// RestoreDispatch resumes the decision saved alongside the pinned turn.
func RestoreDispatch(checkSince time.Time, renewStart bool, leaseIssuedAt time.Time) DispatchState {
	return DispatchState{checkSince: checkSince, renewStart: renewStart, leaseIssuedAt: leaseIssuedAt}
}

// WatchDispatch registers machine on loop and restores the saved dispatch state.
func WatchDispatch(loop *DeliveryLoop, machine string, checkSince time.Time, renewStart bool, leaseIssuedAt time.Time) DispatchState {
	loop.Watch(machine)
	return RestoreDispatch(checkSince, renewStart, leaseIssuedAt)
}

// WithClock returns a copy of d that reads the current time from now.
func (d DispatchState) WithClock(now func() time.Time) DispatchState {
	d.now = now
	return d
}

func (d DispatchState) clock() time.Time {
	if d.now != nil {
		return d.now().UTC()
	}
	return time.Now().UTC()
}

func (d DispatchState) leaseSince(started time.Time) time.Time {
	if !d.leaseIssuedAt.IsZero() {
		return d.leaseIssuedAt
	}
	return started
}

func withinWindow(now, since time.Time, limit time.Duration) bool {
	return !since.IsZero() && now.Sub(since) < limit
}

// Checkpoint returns the durable dispatch facts for the same revision of the admission.
func (d DispatchState) Checkpoint() (time.Time, bool, time.Time) {
	return d.checkSince, d.renewStart, d.leaseIssuedAt
}

// DispatchStart separates the overall admission wait window (15m) from each
// start lease's replay window (channel.QueuedMost, 10m). Renewals check the 15m
// window before calling renew, stamp lease_issued_at before the RPC, and commit
// the new lease before issuing start. An in-flight start with a valid epoch may
// retrieve its cached receipt within its own 10m lease window even past 15m,
// but must never mint a replacement lease.
func (d DispatchState) DispatchStart(started time.Time, hasEpoch, replay bool, renew func() (bool, error),
	start func() (proto.Session, error), save func(DispatchState) error, lang func() i18n.Lang) (proto.Session, error) {
	inFlight := replay && !d.renewStart
	if d.renewStart {
		issuedAt := d.clock()
		if !withinWindow(issuedAt, started, admissionWait) {
			return proto.Session{}, fmt.Errorf("%s%w", i18n.T(lang(), "assistant-channels_plugin.not_started"), errors.New("channel start wait window expired"))
		}
		newHasEpoch, err := renew()
		if err != nil {
			return proto.Session{}, retryPreparationAt(err, started, d.clock())
		}
		hasEpoch = newHasEpoch
		d.leaseIssuedAt = issuedAt
		d.renewStart = false
		if err := save(d); err != nil {
			return proto.Session{}, err
		}
	} else if inFlight {
		if !hasEpoch || !withinWindow(d.clock(), d.leaseSince(started), channel.QueuedMost) {
			return proto.Session{}, Unconfirmed{}
		}
	}
	sess, err := start()
	if err == nil {
		if sess.SessionID == "" {
			return sess, Unconfirmed{}
		}
		return sess, nil
	}
	now := d.clock()
	leaseSince := d.leaseSince(started)
	switch apierr.ClassifyDeliveryError(err) {
	case apierr.DeliveryNotReachedTransient:
		if inFlight {
			if hasEpoch && withinWindow(now, leaseSince, channel.QueuedMost) {
				return sess, NewRetry(err)
			}
			return sess, fmt.Errorf("%w: %w", Unconfirmed{}, err)
		}
		if withinWindow(now, started, admissionWait) {
			d.renewStart = true
			if saveErr := save(d); saveErr != nil {
				return sess, saveErr
			}
			return sess, NewRetry(err)
		}
	case apierr.DeliveryInDoubt:
		if hasEpoch && !isStartEpochExpired(err) && withinWindow(now, leaseSince, channel.QueuedMost) {
			return sess, NewRetry(err)
		}
		return sess, fmt.Errorf("%w: %w", Unconfirmed{}, err)
	}
	return sess, fmt.Errorf("%s%w", i18n.T(lang(), "assistant-channels_plugin.not_started"), err)
}

func isStartEpochExpired(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == assistantwire.CodeChannelStartEpoch
}

// DispatchSend keeps the original target and idempotency key on every attempt.
// After an ambiguous write the checkpoint switches the worker to echo reads,
// including after a process restart. On replay, it checks echo before sending;
// on a DeliveryInDoubt failure it commits check_since before re-checking echo.
func (d DispatchState) DispatchSend(run channel.Run, replay bool, send func() error, save func(DispatchState) error,
	seen func(proto.SessionEchoParams) bool) error {
	if len(run.MsgIDs) == 0 || run.MsgIDs[0] == "" {
		return Unconfirmed{}
	}
	echo := proto.SessionEchoParams{SessionID: wireids.SessionID(run.SessionID), ClientMsgID: wireids.ClientMsgID(run.MsgIDs[0])}
	if d.checkSince.IsZero() {
		if replay && seen != nil && seen(echo) {
			return nil
		}
		err := send()
		if err == nil {
			return nil
		}
		now := d.clock()
		switch apierr.ClassifyDeliveryError(err) {
		case apierr.DeliveryNotReachedTransient:
			if replay && seen != nil && seen(echo) {
				return nil
			}
			if withinWindow(now, run.Started, admissionWait) {
				return NewRetry(err)
			}
			return err
		case apierr.DeliveryInDoubt:
			d.checkSince = now
			if err := save(d); err != nil {
				return err
			}
			if seen != nil && seen(echo) {
				return nil
			}
			if withinWindow(d.clock(), d.checkSince, 3*time.Minute) {
				return NewRetry(Unconfirmed{})
			}
			return Unconfirmed{}
		default:
			if replay && seen != nil && seen(echo) {
				return nil
			}
			return err
		}
	}
	if seen != nil && seen(echo) {
		return nil
	}
	if withinWindow(d.clock(), d.checkSince, 3*time.Minute) {
		return NewRetry(Unconfirmed{})
	}
	return Unconfirmed{}
}

// RetryPreparation covers read-only target resolution and lease acquisition before a write.
func RetryPreparation(err error, since time.Time) error {
	return retryPreparationAt(err, since, time.Now().UTC())
}

func retryPreparationAt(err error, since, now time.Time) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	decision := apierr.ClassifyDeliveryError(err)
	if (decision == apierr.DeliveryNotReachedTransient || decision == apierr.DeliveryInDoubt) && withinWindow(now, since, admissionWait) {
		return NewRetry(err)
	}
	return err
}

// ObserveSince returns accepted when recorded, or falls back to the first observation time for legacy rows.
func ObserveSince(observed *time.Time, accepted time.Time) time.Time {
	if !accepted.IsZero() {
		return accepted
	}
	if observed.IsZero() {
		*observed = time.Now().UTC()
	}
	return *observed
}
