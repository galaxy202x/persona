package inturn

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// One claim can be in flight for a session. No payload is stored here.
// Finish runs outside the book lock, with the claim still excluding a drain.
type flight struct {
	machine, receipt string
	finish           func(bool)
	timer            *time.Timer
	manualCancel     context.CancelFunc
}

func (b *Book[T]) Busy(session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.flights[session] != nil
}

// Begin and End are paired manual exclusions. A session-only End cannot
// release a pickup or receipt, which always have their own identity.
func (b *Book[T]) Begin(session string) bool {
	return b.start(context.Background(), session, true) != nil
}

func (b *Book[T]) End(session string) {
	b.mu.Lock()
	f := b.flights[session]
	b.mu.Unlock()
	if f != nil && f.manualCancel != nil {
		f.manualCancel()
		b.end(session, f)
	}
}

func (b *Book[T]) end(session string, f *flight) {
	b.mu.Lock()
	if b.flights[session] == f {
		delete(b.flights, session)
	}
	b.mu.Unlock()
}

// Expiry must free the slot even when the dependency ignores cancellation.
// Stopping the callback under the book lock transfers ownership to settlement.
type pickup struct {
	ctx    context.Context
	cancel context.CancelFunc
	stop   func() bool
	flight *flight
}

func (b *Book[T]) start(ctx context.Context, session string, manual bool) *pickup {
	b.mu.Lock()
	defer b.mu.Unlock()
	if session == "" || b.flights[session] != nil || ctx.Err() != nil {
		return nil
	}
	if b.flights == nil {
		b.flights = map[string]*flight{}
	}
	ctx, cancel := context.WithTimeout(ctx, claimTimeout)
	f := &flight{}
	if manual {
		f.manualCancel = cancel
	}
	stop := context.AfterFunc(ctx, func() { b.end(session, f) })
	b.flights[session] = f
	return &pickup{ctx, cancel, stop, f}
}

func (b *Book[T]) settleLocked(session string, p *pickup) bool {
	return b.flights[session] == p.flight && p.stop() && p.ctx.Err() == nil
}

// Inline keeps the slot until synchronous settlement completes. Only
// reversible reservations may be made before the ownership check.
func (b *Book[T]) Inline(ctx context.Context, session string, take func(context.Context) func(bool) string) string {
	p := b.start(ctx, session, false)
	if p == nil {
		return ""
	}
	defer p.cancel()
	defer b.end(session, p.flight)
	finish := take(p.ctx)
	b.mu.Lock()
	current := b.settleLocked(session, p)
	b.mu.Unlock()
	return finish(current)
}

// Resolve accepts exactly one completion, from the original machine and
// session. Delayed or repeated acknowledgements cannot settle a later pull.
func (b *Book[T]) resolve(machine, session, receipt string, expected *flight) bool {
	b.mu.Lock()
	f := b.flights[session]
	if f == nil || (expected != nil && f != expected) || f.machine != machine || f.receipt != receipt || f.finish == nil {
		b.mu.Unlock()
		return false
	}
	finish := f.finish
	f.finish = nil
	f.timer.Stop()
	b.mu.Unlock()
	defer b.end(session, f)
	finish(expected == nil)
	return true
}

const claimTimeout = 5 * time.Second

// Pull shares the result budget and claim lock with MCP. A reply that
// never reached the hook releases its claims on cancellation or expiry.
func (b *Book[T]) Pull(ctx context.Context, machine string, q assistantwire.InTurnQuery, take func(context.Context, int) (string, bool, func(bool))) (assistantwire.InTurnReply, error) {
	var reply assistantwire.InTurnReply
	session := q.SessionID.String()
	if session == "" || machine == "" || q.Used < 0 {
		return reply, errors.New("invalid in-turn request")
	}
	if q.Receipt != "" {
		b.resolve(machine, session, q.Receipt, nil)
		return reply, nil
	}
	if err := ctx.Err(); err != nil {
		return reply, err
	}
	budget := MaxInlineToolResultBytes - q.Used
	if budget <= 0 {
		reply.More = true
		return reply, nil
	}
	p := b.start(ctx, session, false)
	if p == nil {
		reply.More = true
		return reply, ctx.Err()
	}
	defer p.cancel()
	registered := false
	var finish func(bool)
	defer func() {
		if !registered {
			defer b.end(session, p.flight)
			if finish != nil {
				finish(false)
			}
		}
	}()
	block, more, finish := take(p.ctx, budget)
	if block == "" || p.ctx.Err() != nil {
		// A full budget cannot fit this head. Leave it to the turn-end
		// drain. A receipt may leave more room on the next tool call.
		reply.More = more && (q.Used > 0 || p.ctx.Err() != nil)
		return reply, p.ctx.Err()
	}
	var key [16]byte
	rand.Read(key[:])
	receipt := hex.EncodeToString(key[:])
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.settleLocked(session, p) {
		return reply, context.Canceled
	}
	if finish == nil {
		finish = func(bool) {}
	}
	f := p.flight
	f.machine, f.receipt, f.finish = machine, receipt, finish
	f.timer = time.AfterFunc(claimTimeout, func() { b.resolve(machine, session, receipt, f) })
	registered = true
	return assistantwire.InTurnReply{Block: block, More: more, Receipt: receipt}, nil
}

type notifier interface {
	NodeAnnounced(string, string) bool
	Notify(devicewire.NodeEvent)
}

// Signal goes through the same authenticated one-way path as MCP wait
// updates. Older nodes never receive an event or need to acknowledge one.
func (b *Book[T]) Signal(devices any, machine, session string, pending func() bool) {
	d, ok := devices.(notifier)
	if !ok || session == "" || machine == "" || !d.NodeAnnounced(machine, nodeproto.InTurnHook) {
		return
	}
	// Read and enqueue in the same order. A delayed clear must not erase
	// a newer hold. No book or relay lock is held across Notify.
	b.signals.Lock()
	defer b.signals.Unlock()
	raw, _ := json.Marshal(assistantwire.InTurnSignal{SessionID: wireids.SessionID(session), Pending: pending()})
	d.Notify(devicewire.NodeEvent{MachineID: machine, Event: assistantwire.EventInTurn, Params: raw})
}
