package hubedge

import (
	"cmp"
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A slot's side of a switch, past the control messages (docs/operations/hub-restart.md "Blue-green switching: the
// hub's edge"): a released slot moves its clients' connections to the next slot before it stops (Drain), and a slot
// that just started holds its clients' requests until its built-in manager is on the bus (AwaitManager).

// Policy budgets, not measurements.
const (
	// DrainWait bounds how long a released slot lets the requests it is answering finish before its stop goes on
	// and its manager stops; it comes before the hub's own stop budget.
	DrainWait = 2 * time.Second
	// ManagerWait bounds how long client requests wait for the built-in manager's first bus connection, counted from
	// the first request that waits.
	ManagerWait = 5 * time.Second
)

// drain is the HTTP servers a slot answers on, and their connections with a request under way, for its release.
type drain struct {
	mu      sync.Mutex
	servers []*http.Server
	busy    map[net.Conn]struct{} // connections answering a request (http.StateActive)
	idle    chan struct{}         // closed once busy is empty, while Drain waits
	begun   bool
	within  time.Duration // DrainWait when zero (tests set it)
}

// Serve records an HTTP server this slot answers on, before it serves: a release drains it first (Drain). It takes
// over srv.ConnState and calls a hook that was already set.
func (s *Slot) Serve(srv *http.Server) {
	if s == nil {
		return
	}
	d := &s.drain
	d.mu.Lock()
	d.servers = append(d.servers, srv)
	d.mu.Unlock()
	hook := srv.ConnState
	srv.ConnState = func(c net.Conn, state http.ConnState) {
		d.track(c, state)
		if hook != nil {
			hook(c, state)
		}
	}
}

func (d *drain) track(c net.Conn, state http.ConnState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if state == http.StateActive {
		if d.busy == nil {
			d.busy = map[net.Conn]struct{}{}
		}
		d.busy[c] = struct{}{}
		return
	}
	delete(d.busy, c) // new (nothing read yet), idle, hijacked (a websocket, which the stop closes) or closed
	if len(d.busy) == 0 && d.idle != nil {
		close(d.idle)
		d.idle = nil
	}
}

// Drain is a released slot's first step, before its stop. The edge holds new connections, but a connection a client
// already has stays on this slot, so the servers Serve recorded begin their graceful shutdown now: they stop
// listening, send HTTP/2 GOAWAY, close idle HTTP/1 connections and close an answering one after its answer. A
// client's next request then opens a new connection, which the edge holds for the next slot. Drain returns once the
// requests already under way are answered, DrainWait at most, so they finish while the manager is still up. Later
// calls, a slot that recorded no server and a nil slot (the hub listens itself) return at once.
func (s *Slot) Drain() {
	if s == nil {
		return
	}
	d := &s.drain
	d.mu.Lock()
	if d.begun || len(d.servers) == 0 {
		d.begun = true
		d.mu.Unlock()
		return
	}
	d.begun = true
	servers, within := slices.Clone(d.servers), cmp.Or(d.within, DrainWait)
	d.mu.Unlock()
	// A context that has already ended: Shutdown closes the listeners, starts GOAWAY and closes the idle connections,
	// then returns instead of polling. The answering connections close after their answers (keep-alives are off).
	done, cancel := context.WithCancel(context.Background())
	cancel()
	for _, srv := range servers {
		_ = srv.Shutdown(done)
	}
	// Check busy connections only after Shutdown has closed listeners and idle connections so a connection that became
	// active during Shutdown (or replaced an earlier active one) is always waited on.
	d.mu.Lock()
	var idle chan struct{}
	if len(d.busy) > 0 {
		idle = make(chan struct{})
		d.idle = idle
	}
	d.mu.Unlock()
	if idle == nil {
		return
	}
	timer := time.NewTimer(within)
	defer timer.Stop()
	select {
	case <-idle:
	case <-timer.C:
		d.mu.Lock()
		if d.idle == idle {
			d.idle = nil
		}
		d.mu.Unlock()
	}
}

// AfterDrain returns at once unless Drain closed this slot's servers; then it returns when ctx ends. A server's Serve
// that returned http.ErrServerClosed for the drain waits here for the stop that follows the release.
func (s *Slot) AfterDrain(ctx context.Context) {
	if s == nil {
		return
	}
	s.drain.mu.Lock()
	begun := s.drain.begun && len(s.drain.servers) > 0
	s.drain.mu.Unlock()
	if begun {
		<-ctx.Done()
	}
}

// arrival tracks initial startup separately from read readiness during a slot switch.
type arrival struct {
	mu        sync.Mutex
	wait      chan struct{} // open while requests wait; nil when there is nothing to wait for
	done      bool          // the initial wait completed
	timer     *time.Timer
	readUntil time.Time // fixed at activation, including for a separately supervised manager
	changed   chan struct{}
	within    time.Duration // ManagerWait when zero (tests set it)
}

// ExpectManager makes client requests wait for ManagerArrived when this slot starts its built-in manager itself
// (builtin). A slot says Ready as soon as it listens, and the manager dials the hub through the edge's port, so it can
// only connect once the edge routes clients here. Call it before the hub listens; on a nil slot it does nothing.
func (s *Slot) ExpectManager(builtin bool) {
	if s == nil {
		return
	}
	a := &s.arrival
	a.mu.Lock()
	defer a.mu.Unlock()
	if s.Standby && !a.done && a.readUntil.IsZero() {
		a.readUntil = time.Now().Add(DefaultChildHandoverHold)
	}
	if builtin && !a.done && a.wait == nil {
		a.wait = make(chan struct{})
	}
}

// ManagerArrived releases the one-shot startup wait and wakes readers to check the current connection.
func (s *Slot) ManagerArrived() { s.finishStartup(false) }

func (s *Slot) finishStartup(expired bool) {
	if s == nil {
		return
	}
	a := &s.arrival
	a.mu.Lock()
	defer a.mu.Unlock()
	if expired && !a.done {
		// Never add a second wait after initial admission exhausted its budget.
		a.readUntil = time.Time{}
	}
	a.done = true
	a.wakeReaders()
	if a.wait != nil {
		close(a.wait)
		a.wait = nil
	}
	if a.timer != nil {
		a.timer.Stop()
	}
}

// AwaitManager returns once the expected manager arrived, ctx ended, or the wait ran out (ManagerWait after the first
// request waited). After that no request waits again: a manager that does not come is answered as away, as before.
func (s *Slot) AwaitManager(ctx context.Context) {
	if s == nil {
		return
	}
	a := &s.arrival
	a.mu.Lock()
	wait := a.wait
	if wait != nil && a.timer == nil {
		a.timer = time.AfterFunc(cmp.Or(a.within, ManagerWait), func() { s.finishStartup(true) })
	}
	a.mu.Unlock()
	if wait == nil {
		return
	}
	select {
	case <-wait:
	case <-ctx.Done():
	}
}

// ManagerReadChanged wakes readers after a handshake or the first device report on a new connection.
func (s *Slot) ManagerReadChanged() {
	if s == nil || !s.Standby {
		return
	}
	a := &s.arrival
	a.mu.Lock()
	defer a.mu.Unlock()
	a.wakeReaders()
}

func (a *arrival) wakeReaders() {
	if a.changed != nil {
		close(a.changed)
		a.changed = nil
	}
}

// AwaitManagerRead covers a service reconnecting to the new slot and then restarting on its own.
// The window belongs to the promoted slot. Neither a disconnect nor another request can extend it.
// Returning true outside the window leaves ordinary offline and cold-start handling to the caller.
func (s *Slot) AwaitManagerRead(r *http.Request, id string, ready func() bool) bool {
	if s == nil || !s.Standby || r.Method != http.MethodGet || id != assistantwire.AssistantID {
		return true
	}
	a := &s.arrival
	a.mu.Lock()
	until := a.readUntil
	a.mu.Unlock()
	if !time.Now().Before(until) {
		return true
	}
	if ready() {
		return r.Context().Err() == nil
	}
	if limit := time.Now().Add(ManagerWait); limit.Before(until) {
		until = limit
	}
	for r.Context().Err() == nil && time.Now().Before(until) {
		// Subscribe before checking current state. A wake may already refer to a departed manager.
		a.mu.Lock()
		if a.changed == nil {
			a.changed = make(chan struct{})
		}
		changed := a.changed
		a.mu.Unlock()
		if ready() {
			return true
		}
		if WaitManagerSignal(r.Context(), changed, s.released, until, context.DeadlineExceeded) != nil {
			return false
		}
	}
	return false
}

// WaitManagerSignal waits for a connection or inventory change, bounded by both caller and handoff.
func WaitManagerSignal(ctx context.Context, changed, released <-chan struct{}, until time.Time, timeout error) error {
	if !time.Now().Before(until) {
		return timeout
	}
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case <-changed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-released:
		return context.Canceled
	case <-timer.C:
		return timeout
	}
}

// Logger prefixes the slot's lines with its name: two slots write to the same journal while they hand over. A nil
// slot (the hub listens itself) writes them as they are.
func (s *Slot) Logger() *log.Logger {
	prefix := ""
	if s != nil {
		prefix = "[slot " + s.Name + "] "
	}
	return log.New(os.Stderr, prefix, log.LstdFlags)
}
