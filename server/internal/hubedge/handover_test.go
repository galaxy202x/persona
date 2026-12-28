package hubedge

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// drainServer is one slot's HTTP server for the drain tests: closed is closed once it saw a connection close.
type drainServer struct {
	*httptest.Server
	closeOnce sync.Once
	closed    chan struct{}
}

// newDrainServer starts a server that answers name after handler; s records it (nil: a next slot, not drained).
func newDrainServer(t *testing.T, s *Slot, name string, tls bool, handler http.HandlerFunc) *drainServer {
	t.Helper()
	d := &drainServer{closed: make(chan struct{})}
	d.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handler != nil {
			handler(w, r)
		}
		_, _ = io.WriteString(w, name)
	}))
	d.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			d.closeOnce.Do(func() { close(d.closed) })
		}
	}
	s.Serve(d.Config)
	if tls {
		d.EnableHTTP2 = true
		d.StartTLS()
	} else {
		d.Start()
	}
	t.Cleanup(d.Close)
	return d
}

// edgeClient dials where route says, as a client behind the edge does: a new connection goes to the slot that serves.
func edgeClient(srv *httptest.Server, route *atomic.Value) *http.Client {
	transport := srv.Client().Transport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, route.Load().(string))
	}
	return &http.Client{Transport: transport, Timeout: 10 * time.Second}
}

func drainGet(client *http.Client, url string) (string, int, error) {
	response, err := client.Get(url)
	if err != nil {
		return "", 0, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return string(body), response.ProtoMajor, err
}

func waitClosed(t *testing.T, d *drainServer, why string) {
	t.Helper()
	select {
	case <-d.closed:
	case <-time.After(5 * time.Second):
		t.Fatal(why)
	}
}

var drainProtocols = []struct {
	name  string
	tls   bool
	proto int
}{{"http1", false, 1}, {"http2", true, 2}}

// A connection a client already has stays on the slot it was made to, whatever the edge holds; a released slot's
// drain closes it, so the client's next request opens a new connection, which goes to the next slot (#36386).
func TestDrainMovesKeptConnectionsToTheNextSlot(t *testing.T) {
	for _, tc := range drainProtocols {
		t.Run(tc.name, func(t *testing.T) {
			var released Slot
			old := newDrainServer(t, &released, "old", tc.tls, nil)
			next := newDrainServer(t, nil, "next", tc.tls, nil)
			var route atomic.Value
			route.Store(old.Listener.Addr().String())
			client := edgeClient(old.Server, &route)
			if body, proto, err := drainGet(client, old.URL+"/first"); err != nil || body != "old" || proto != tc.proto {
				t.Fatalf("first answer %q over HTTP/%d (%v), want old over HTTP/%d", body, proto, err, tc.proto)
			}
			route.Store(next.Listener.Addr().String()) // the edge holds new connections for the next slot
			started := time.Now()
			released.Drain()
			if waited := time.Since(started); waited > 500*time.Millisecond {
				t.Fatalf("Drain waited %s with no request under way", waited)
			}
			waitClosed(t, old, "the drain left the client's connection open")
			if body, _, err := drainGet(client, old.URL+"/after"); err != nil || body != "next" {
				t.Fatalf("the request after the drain was answered by %q (%v), want next", body, err)
			}
		})
	}
}

// A request under way when the slot is released is answered before Drain returns, so it still has the manager, and
// its connection closes after the answer instead of carrying the client's next request.
func TestDrainWaitsForRequestsUnderWay(t *testing.T) {
	for _, tc := range drainProtocols {
		t.Run(tc.name, func(t *testing.T) {
			entered, finish := make(chan struct{}), make(chan struct{})
			var released Slot
			old := newDrainServer(t, &released, "old", tc.tls, func(_ http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/slow" {
					close(entered)
					<-finish
				}
			})
			var route atomic.Value
			route.Store(old.Listener.Addr().String())
			client := edgeClient(old.Server, &route)
			slow := make(chan error, 1)
			go func() {
				body, _, err := drainGet(client, old.URL+"/slow")
				if err == nil && body != "old" {
					err = fmt.Errorf("answered %q, want old", body)
				}
				slow <- err
			}()
			<-entered
			drained := make(chan struct{})
			go func() {
				released.Drain()
				close(drained)
			}()
			select {
			case <-drained:
				t.Fatal("Drain returned while a request was under way")
			case <-time.After(100 * time.Millisecond):
			}
			close(finish)
			if err := <-slow; err != nil {
				t.Fatalf("the request under way: %v", err)
			}
			select {
			case <-drained:
			case <-time.After(5 * time.Second):
				t.Fatal("Drain did not return once the request was answered")
			}
			waitClosed(t, old, "the answered connection stayed open for the client's next request")
		})
	}
}

// sendRaw writes an HTTP/1.1 request on a connection of its own and leaves it unanswered.
func sendRaw(t *testing.T, srv *httptest.Server, path string) {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := io.WriteString(conn, "GET "+path+" HTTP/1.1\r\nHost: slot\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
}

// Drain waits at most within for a request that does not end, and not at all for a hijacked connection (a websocket,
// which the stop closes itself).
func TestDrainIsBounded(t *testing.T) {
	stuck, hijacked, active := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(stuck) // before the servers' Cleanup, which waits for their handlers
	var socketSlot Slot
	sockets := newDrainServer(t, &socketSlot, "socket", false, func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		close(hijacked)
		<-stuck
		_ = conn.Close()
	})
	sendRaw(t, sockets.Server, "/socket")
	<-hijacked
	started := time.Now()
	socketSlot.Drain()
	if waited := time.Since(started); waited > 500*time.Millisecond {
		t.Fatalf("Drain waited %s for a hijacked connection", waited)
	}

	var busySlot Slot
	busy := newDrainServer(t, &busySlot, "busy", false, func(http.ResponseWriter, *http.Request) {
		close(active)
		<-stuck
	})
	sendRaw(t, busy.Server, "/stuck")
	<-active
	started = time.Now()
	busySlot.drain.within = 200 * time.Millisecond
	busySlot.Drain()
	if waited := time.Since(started); waited < 200*time.Millisecond || waited > 3*time.Second {
		t.Fatalf("Drain waited %s for a request that does not end, want its 200ms bound", waited)
	}
}

// AfterDrain holds a server's Serve that returned for the drain until the stop; with no drain it returns at once.
// A slot that recorded no server, a second Drain and a nil slot do nothing.
func TestAfterDrain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var nothing Slot
	nothing.Drain()
	nothing.AfterDrain(ctx) // no server: returns at once
	var none *Slot
	none.Serve(&http.Server{})
	none.Drain()
	none.AfterDrain(ctx)

	var released Slot
	newDrainServer(t, &released, "old", false, nil)
	released.AfterDrain(ctx) // not drained: returns at once
	released.Drain()
	released.Drain()
	returned := make(chan struct{})
	go func() {
		released.AfterDrain(ctx)
		close(returned)
	}()
	select {
	case <-returned:
		t.Fatal("AfterDrain returned before the stop")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("AfterDrain did not return once the stop began")
	}
}

func awaitReturns(ctx context.Context, s *Slot) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		s.AwaitManager(ctx)
		close(done)
	}()
	return done
}

func requireWaiting(t *testing.T, done <-chan struct{}, why string) {
	t.Helper()
	select {
	case <-done:
		t.Fatal(why)
	case <-time.After(50 * time.Millisecond):
	}
}

func requireReturned(t *testing.T, done <-chan struct{}, why string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal(why)
	}
}

// Nothing waits on a slot that starts no built-in manager, nor without a slot (the hub listens itself).
func TestAwaitManagerExpectsNothingByDefault(t *testing.T) {
	var zero Slot
	requireReturned(t, awaitReturns(context.Background(), &zero), "a slot that expects no manager held a request")
	var external Slot
	external.ExpectManager(false)
	requireReturned(t, awaitReturns(context.Background(), &external), "a slot whose manager runs elsewhere held a request")
	var none *Slot
	none.ExpectManager(true)
	none.ManagerArrived()
	requireReturned(t, awaitReturns(context.Background(), none), "a hub without a slot held a request")
}

// A slot routes clients as soon as it is Ready, before its built-in manager (which dials through the edge) can be on
// the bus: their requests wait for its first connection, and none waits after it, even if ExpectManager comes again
// (#36386).
func TestAwaitManagerHoldsRequestsUntilTheManagerConnects(t *testing.T) {
	var s Slot
	s.ExpectManager(true)
	first, second := awaitReturns(context.Background(), &s), awaitReturns(context.Background(), &s)
	requireWaiting(t, first, "a request went on before the manager connected")
	s.ManagerArrived()
	requireReturned(t, first, "a request still waited after the manager connected")
	requireReturned(t, second, "a second request still waited after the manager connected")
	s.ExpectManager(true)
	requireReturned(t, awaitReturns(context.Background(), &s), "a request waited for a manager that already connected")
}

// A request whose client left stops waiting alone; the others go on waiting.
func TestAwaitManagerEndsWithItsRequest(t *testing.T) {
	var s Slot
	s.ExpectManager(true)
	ctx, cancel := context.WithCancel(context.Background())
	left, stays := awaitReturns(ctx, &s), awaitReturns(context.Background(), &s)
	cancel()
	requireReturned(t, left, "a request whose client left kept waiting")
	requireWaiting(t, stays, "the other request stopped waiting with it")
	s.ManagerArrived()
	requireReturned(t, stays, "the other request still waited after the manager connected")
}

// A manager that does not come holds requests only once, for the bound counted from the first wait; then they are
// answered as without the wait.
func TestAwaitManagerGivesUpOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s Slot
		s.arrival.within = 100 * time.Millisecond
		s.ExpectManager(true)
		started := time.Now()
		waited := awaitReturns(context.Background(), &s)
		<-time.After(60 * time.Millisecond) // the bubble's clock: the later request comes 60ms after the first
		later := awaitReturns(context.Background(), &s)
		requireReturned(t, waited, "the first request waited past the bound")
		requireReturned(t, later, "a later request waited past the first one's bound")
		if took := time.Since(started); took < 100*time.Millisecond {
			t.Fatalf("gave up after %s, before the 100ms bound", took)
		}
		start := time.Now()
		s.AwaitManager(context.Background())
		if took := time.Since(start); took > 50*time.Millisecond {
			t.Fatalf("a request after the bound still waited %s", took)
		}
	})
}

// Logger prefixes a slot's lines with its name (two slots share the journal while they hand over); without a slot it
// writes them as they are.
func TestLoggerPrefixesTheSlotName(t *testing.T) {
	if got := (&Slot{Name: "b"}).Logger().Prefix(); got != "[slot b] " {
		t.Fatalf("slot b's prefix = %q", got)
	}
	var none *Slot
	if got := none.Logger().Prefix(); got != "" {
		t.Fatalf("no slot's prefix = %q", got)
	}
}

type shutdownHookListener struct {
	once    sync.Once
	closed  chan struct{}
	onClose func()
}

func newShutdownHookListener(onClose func()) *shutdownHookListener {
	return &shutdownHookListener{closed: make(chan struct{}), onClose: onClose}
}

func (l *shutdownHookListener) Accept() (net.Conn, error) {
	<-l.closed
	return nil, net.ErrClosed
}

func (l *shutdownHookListener) Close() error {
	l.once.Do(func() {
		if l.onClose != nil {
			l.onClose()
		}
		close(l.closed)
	})
	return nil
}

func (l *shutdownHookListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0}
}

type stubConn struct {
	net.Conn
	id int
}

func TestDrainWaitsForConnectionsBecomingActiveDuringShutdown(t *testing.T) {
	t.Run("idle_to_active_during_shutdown", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var s Slot
			s.drain.within = 2 * time.Second
			srv := &http.Server{}
			s.Serve(srv)

			c1 := &stubConn{id: 1}
			ln := newShutdownHookListener(func() {
				// Simulate a keep-alive or newly-accepted connection transitioning to
				// StateActive while srv.Shutdown is closing listeners and idle conns.
				srv.ConnState(c1, http.StateActive)
			})
			serveDone := make(chan struct{})
			go func() {
				_ = srv.Serve(ln)
				close(serveDone)
			}()
			synctest.Wait()

			drained := make(chan struct{})
			go func() {
				s.Drain()
				close(drained)
			}()
			synctest.Wait()

			select {
			case <-drained:
				t.Fatal("Drain returned immediately even though a connection became active during Shutdown")
			default:
			}

			srv.ConnState(c1, http.StateIdle)
			synctest.Wait()

			select {
			case <-drained:
			default:
				t.Fatal("Drain did not return after active connection became idle")
			}
			<-serveDone
		})
	})

	t.Run("second_conn_replaces_first_during_shutdown", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var s Slot
			s.drain.within = 2 * time.Second
			srv := &http.Server{}
			s.Serve(srv)

			c1, c2 := &stubConn{id: 1}, &stubConn{id: 2}
			srv.ConnState(c1, http.StateActive)
			ln := newShutdownHookListener(func() {
				// c1 finishes (momentarily emptying busy) and c2 starts answering before
				// Shutdown finishes.
				srv.ConnState(c1, http.StateIdle)
				srv.ConnState(c2, http.StateActive)
			})
			serveDone := make(chan struct{})
			go func() {
				_ = srv.Serve(ln)
				close(serveDone)
			}()
			synctest.Wait()

			drained := make(chan struct{})
			go func() {
				s.Drain()
				close(drained)
			}()
			synctest.Wait()

			select {
			case <-drained:
				t.Fatal("Drain returned while replacement connection c2 was still active")
			default:
			}

			srv.ConnState(c2, http.StateClosed)
			synctest.Wait()

			select {
			case <-drained:
			default:
				t.Fatal("Drain did not return after c2 closed")
			}
			<-serveDone
		})
	})
}

func TestDrainShutdownBusyTransitionsRapid(t *testing.T) {
	states := []http.ConnState{
		http.StateNew,
		http.StateActive,
		http.StateIdle,
		http.StateHijacked,
		http.StateClosed,
	}
	type transition struct {
		connIdx int
		state   http.ConnState
	}
	rapid.Check(t, func(rt *rapid.T) {
		nConns := rapid.IntRange(1, 5).Draw(rt, "n_conns")
		drawTransitions := func(tag string, maxLen int) []transition {
			n := rapid.IntRange(0, maxLen).Draw(rt, tag+"_n")
			out := make([]transition, n)
			for i := range n {
				out[i] = transition{
					connIdx: rapid.IntRange(0, nConns-1).Draw(rt, fmt.Sprintf("%s_c_%d", tag, i)),
					state:   rapid.SampledFrom(states).Draw(rt, fmt.Sprintf("%s_s_%d", tag, i)),
				}
			}
			return out
		}
		pre := drawTransitions("pre", 6)
		during := drawTransitions("during", 6)
		finishBeforeTimeout := rapid.Bool().Draw(rt, "finish_before_timeout")

		synctest.Test(t, func(t *testing.T) {
			var s Slot
			s.drain.within = 200 * time.Millisecond
			srv := &http.Server{}
			s.Serve(srv)

			conns := make([]*stubConn, nConns)
			for i := range nConns {
				conns[i] = &stubConn{id: i}
			}
			activeModel := make(map[int]bool)
			apply := func(tr transition) {
				srv.ConnState(conns[tr.connIdx], tr.state)
				if tr.state == http.StateActive {
					activeModel[tr.connIdx] = true
				} else {
					delete(activeModel, tr.connIdx)
				}
			}
			for _, tr := range pre {
				apply(tr)
			}

			ln := newShutdownHookListener(func() {
				for _, tr := range during {
					apply(tr)
				}
			})
			serveDone := make(chan struct{})
			go func() {
				_ = srv.Serve(ln)
				close(serveDone)
			}()
			synctest.Wait()

			start := time.Now()
			drained := make(chan struct{})
			go func() {
				s.Drain()
				close(drained)
			}()
			synctest.Wait()

			if len(activeModel) == 0 {
				select {
				case <-drained:
				default:
					t.Fatal("Drain blocked despite zero active connections after Shutdown")
				}
				<-serveDone
				return
			}

			// At least one connection is still active after Shutdown: Drain must block.
			select {
			case <-drained:
				t.Fatalf("Drain returned early with %d active connections remaining", len(activeModel))
			default:
			}

			if finishBeforeTimeout {
				synctest.Sleep(50 * time.Millisecond)
				synctest.Wait()
				select {
				case <-drained:
					t.Fatal("Drain returned before active connections finished or timeout elapsed")
				default:
				}
				for idx := range activeModel {
					srv.ConnState(conns[idx], http.StateClosed)
				}
				synctest.Wait()
				select {
				case <-drained:
				default:
					t.Fatal("Drain did not return once all active connections finished")
				}
			} else {
				synctest.Sleep(200 * time.Millisecond)
				synctest.Wait()
				select {
				case <-drained:
				default:
					t.Fatal("Drain did not respect within timeout")
				}
				if waited := time.Since(start); waited < 200*time.Millisecond {
					t.Fatalf("Drain returned after %v, before within=200ms", waited)
				}
			}
			<-serveDone
		})
	})
}

func TestManagerReadAcrossSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old := &Slot{Name: "a"}
		next := &Slot{Name: "b", Standby: true}
		old.ExpectManager(false)
		next.ExpectManager(false)
		r := httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil)
		var online atomic.Bool
		await := func(s *Slot) bool { return s.AwaitManagerRead(r, assistantwire.AssistantID, online.Load) }
		start := time.Now()
		if !await(old) || !time.Now().Equal(start) {
			t.Fatal("ordinary offline request entered handoff wait")
		}
		for range 2 {
			done := make(chan bool, 1)
			go func() { done <- await(next) }()
			synctest.Wait()
			next.ManagerArrived() // a fleeting connection is gone by the time the reader runs
			synctest.Wait()
			online.Store(true)
			old.ManagerArrived()
			synctest.Wait()
			if len(done) != 0 {
				t.Fatal("a stale signal or the previous slot released a read")
			}
			next.ManagerArrived()
			if !<-done {
				t.Fatal("the new slot did not release the read")
			}
			online.Store(false)
		}
		synctest.Sleep(DefaultChildHandoverHold - time.Second)
		next.ExpectManager(false)
		time.AfterFunc(time.Second/2, next.ManagerReadChanged)
		if await(next) || time.Since(start) != DefaultChildHandoverHold {
			t.Fatal("wake or repeated setup extended the window")
		}
	})
}

func TestManagerReadAfterStartupTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Slot{Standby: true}
		s.ExpectManager(true)
		start := time.Now()
		s.AwaitManager(t.Context())
		r := httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil)
		s.AwaitManagerRead(r, assistantwire.AssistantID, func() bool { return false })
		if time.Since(start) != ManagerWait {
			t.Fatal("read added a second wait after startup timeout")
		}
	})
}
