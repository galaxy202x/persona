// Package outboundonce decides what may leave a conversation and asks the owner about it once. Gate holds the whole
// decision: who the caller is, whether the hand-off stays inside its privacy boundary, what the words carry, and the
// card when the owner has to say. The same hand-off asked again while its card waits joins that card, and one the owner
// allowed goes again without a card for a while. The package holds the hand-offs in flight and the allowed ones in
// memory; the facts come from its ports (ports.go), which the assistant's root package fills
// (docs/server/architecture.md "The assistant root package").
//
//persona:layer application
package outboundonce

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

var errConfirmAborted = errors.New("outbound confirmation aborted")

// One card per hand-off (Gate.Confirm): a conversation that sends the same thing again while its card waits (a
// retry after a hub restart cut the call, a model that called twice) joins the card already on the phone instead of
// raising a second, and the same hand-off the owner allowed a moment ago is not asked about again. The owner saw the
// words and the target on the first card; the second card only repeated it.

// allowedFor is how long an allowed hand-off goes again without a card.
const allowedFor = 30 * time.Minute

type Once struct {
	mu      sync.Mutex
	allowed map[string]time.Time
	flight  map[string]*flight
}

type flight struct {
	done           chan struct{}
	joined         int // calls waiting on this card besides the one asking (under Once.mu)
	ok             bool
	outcome        string // how the card ended (proto.Resolution.Outcome)
	err            error
	leaderCanceled bool // true when ask returned the leader's own context error
}

// Key identifies a hand-off and, when supplied, its exact proposal and privacy authority.
func Key(self, tool, text, summary string, scope ...string) string {
	h := sha256.New()
	for _, p := range append([]string{self, tool, text, summary}, scope...) {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// Confirm answers hand-off key, with how its card ended: at once when it was allowed within allowedFor (no
// card, outcome ""), else with the answer of the card already asking about it, else with ask's (and remembers an allow).
func (o *Once) Confirm(ctx context.Context, key string, ask func() (bool, string, error)) (bool, string, error) {
	return o.confirm(ctx, key, true, ask)
}

// ConfirmOnce coalesces concurrent calls waiting on the same card without caching an allow for later calls.
func (o *Once) ConfirmOnce(ctx context.Context, key string, ask func() (bool, string, error)) (bool, string, error) {
	return o.confirm(ctx, key, false, ask)
}

func (o *Once) confirm(ctx context.Context, key string, remember bool, ask func() (bool, string, error)) (bool, string, error) {
	for {
		if err := ctx.Err(); err != nil {
			return false, "", err
		}
		now := time.Now()
		o.mu.Lock()
		if o.allowed == nil {
			o.allowed, o.flight = map[string]time.Time{}, map[string]*flight{}
		}
		for k, at := range o.allowed {
			if now.Sub(at) > allowedFor {
				delete(o.allowed, k)
			}
		}
		if remember {
			if _, ok := o.allowed[key]; ok {
				o.mu.Unlock()
				return true, "", nil
			}
		}
		if f, ok := o.flight[key]; ok {
			f.joined++
			o.mu.Unlock()
			select {
			case <-f.done:
				if f.leaderCanceled && ctx.Err() == nil {
					continue
				}
				return f.ok, f.outcome, f.err
			case <-ctx.Done():
				return false, "", ctx.Err()
			}
		}
		f := &flight{done: make(chan struct{})}
		o.flight[key] = f
		o.mu.Unlock()

		finished := false
		defer func() {
			if !finished {
				f.err = errConfirmAborted
				o.mu.Lock()
				if o.flight[key] == f {
					delete(o.flight, key)
				}
				o.mu.Unlock()
				close(f.done)
			}
		}()

		f.ok, f.outcome, f.err = ask()
		if ctxErr := ctx.Err(); f.err != nil && ctxErr != nil {
			cause := context.Cause(ctx)
			f.leaderCanceled = errors.Is(f.err, ctxErr) || (cause != nil && errors.Is(f.err, cause))
		}
		finished = true
		o.mu.Lock()
		if o.flight[key] == f {
			delete(o.flight, key)
		}
		if remember && f.err == nil && f.ok {
			o.allowed[key] = time.Now()
		}
		o.mu.Unlock()
		close(f.done)
		return f.ok, f.outcome, f.err
	}
}
