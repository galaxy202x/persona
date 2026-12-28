package egress

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRuntimeBusyRejectDoesNotDrainBody(t *testing.T) {
	p := &Proxy{}
	p.Register("a", Rule{})
	defer p.Close()
	p.runtimeActive = map[string]int{"a": 4}
	p.runtimeTotal = 4
	socket := filepath.Join(shortTempDir(t), "proxy.sock")
	if err := p.ListenRuntimeUnix("a", socket); err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(300 * time.Millisecond))
	_, _ = io.WriteString(c, "POST "+RuntimeFetchPath+" HTTP/1.1\r\nHost: broker\r\nContent-Length: 1000\r\n\r\nx")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal("busy rejection drained incomplete body", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || !resp.Close {
		t.Fatal(resp.StatusCode, resp.Close)
	}
}

func TestRuntimeBlockedResponseReleasesBrokerSlot(t *testing.T) {
	for _, reason := range []string{"deadline", "reconfigure"} {
		t.Run(reason, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, strings.Repeat("x", 4<<20))
			}))
			defer upstream.Close()
			p := newProxy(t, strings.TrimPrefix(upstream.URL, "http://"), nil)
			p.Register("a", Rule{Hosts: []string{"api.example.com"}})
			p.Register("b", Rule{Hosts: []string{"api.example.com"}})
			finished := make(chan struct{}, 1)
			writing := make(chan struct{}, 1)
			unblock := make(chan struct{})
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != RuntimeFetchPath {
					http.NotFound(w, r)
					return
				}
				defer func() { finished <- struct{}{} }()
				ctx, cancel := context.WithTimeout(r.Context(), 500*time.Millisecond)
				defer cancel()
				p.handler("a").ServeHTTP(&writeObserved{ResponseWriter: w, writing: writing, unblock: unblock}, r.WithContext(ctx))
			}))
			defer broker.Close()
			c, err := net.Dial("tcp", strings.TrimPrefix(broker.URL, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err := c.(*net.TCPConn).SetReadBuffer(1024); err != nil {
				t.Fatal(err)
			}
			_ = c.SetWriteDeadline(time.Now().Add(time.Second))
			raw := `{"url":"http://api.example.com/","method":"GET","headers":{},"body":""}`
			if _, err := fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: broker\r\nContent-Length: %d\r\n\r\n%s", RuntimeFetchPath, len(raw), raw); err != nil {
				t.Fatal(err)
			}
			// The raw guest never reads the response. A small receive window and
			// multi-MiB upstream body force forwarding to wait in the socket writer.
			select {
			case <-writing:
			case <-time.After(time.Second):
				t.Fatal("broker never started forwarding")
			}
			if reason == "reconfigure" {
				select {
				case <-finished:
					t.Fatal("response completed before the stalled-writer cancellation fixture")
				default:
				}
				p.SetTargets("a", nil)
			}
			select {
			case <-finished:
			case <-time.After(time.Second):
				t.Fatal("blocked response outlived cancellation and retained broker admission")
			}
			p.mu.Lock()
			total, leases := p.runtimeTotal, len(p.active["a"])
			p.mu.Unlock()
			if total != 0 || leases != 0 {
				t.Fatal("blocked response retained broker resources", total, leases)
			}
			neighbor := httptest.NewRecorder()
			p.handler("b").ServeHTTP(neighbor, httptest.NewRequest("POST", RuntimeFetchPath, strings.NewReader(raw)))
			if neighbor.Code != http.StatusOK {
				t.Fatal("neighbor broker was affected", neighbor.Code)
			}
		})
	}
}

// Keep ResponseController's socket deadlines visible through the observer.
type writeObserved struct {
	http.ResponseWriter
	writing     chan struct{}
	unblock     chan struct{}
	unblockOnce sync.Once
}

func (w *writeObserved) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *writeObserved) Write(b []byte) (int, error) {
	select {
	case w.writing <- struct{}{}:
	default:
	}
	<-w.unblock
	return w.ResponseWriter.Write(b)
}

func (w *writeObserved) SetWriteDeadline(deadline time.Time) error {
	expired := !deadline.IsZero() && !deadline.After(time.Now())
	err := http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
	if expired {
		w.unblockOnce.Do(func() { close(w.unblock) })
	}
	return err
}

func TestRuntimeCancelInterruptsPendingUpstreamCONNECT(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	proxy, _ := url.Parse("http://" + ln.Addr().String())
	p := &Proxy{Upstream: func(*url.URL) (*url.URL, error) { return proxy, nil }, Resolve: func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("192.0.2.1")}, nil }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		c, err := p.runtimeDial(ctx, "api.example.com", "443", false)
		if c != nil {
			c.Close()
		}
		done <- err
	}()
	var c net.Conn
	select {
	case c = <-accepted:
	case <-time.After(time.Second):
		t.Fatal("proxy was not dialed")
	}
	defer c.Close()
	// The trusted proxy receives the request but never answers CONNECT.
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	r, err := http.ReadRequest(bufio.NewReader(c))
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Body.Close()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stalled CONNECT succeeded")
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("canceled CONNECT retained its socket")
	}
}

type afterFuncBarrierWriter struct {
	*httptest.ResponseRecorder
	entered     chan struct{}
	enterOnce   sync.Once
	release     chan struct{}
	returned    *atomic.Bool
	afterReturn *atomic.Bool
}

func (w *afterFuncBarrierWriter) SetReadDeadline(d time.Time) error {
	if !d.IsZero() && !d.After(time.Now()) {
		w.enterOnce.Do(func() { close(w.entered) })
		<-w.release
		if w.returned.Load() {
			w.afterReturn.Store(true)
		}
	}
	return nil
}

func (w *afterFuncBarrierWriter) SetWriteDeadline(d time.Time) error {
	if !d.IsZero() && !d.After(time.Now()) && w.returned.Load() {
		w.afterReturn.Store(true)
	}
	return nil
}

func TestRuntimeFetchSynchronizesAfterFuncAndClosesCanceledConnection(t *testing.T) {
	t.Run("incomplete_body_with_valid_json_stays_bounded_by_read_deadline", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
		}))
		defer upstream.Close()
		p := newProxy(t, strings.TrimPrefix(upstream.URL, "http://"), nil)
		p.Register("a", Rule{Hosts: []string{"api.example.com"}})

		connDone := make(chan struct{}, 1)
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 100*time.Millisecond)
			defer cancel()
			p.handler("a").ServeHTTP(w, r.WithContext(ctx))
		}))
		prevState := srv.Config.ConnState
		srv.Config.ConnState = func(conn net.Conn, s http.ConnState) {
			if prevState != nil {
				prevState(conn, s)
			}
			if s == http.StateClosed {
				select {
				case connDone <- struct{}{}:
				default:
				}
			}
		}
		srv.Start()
		defer srv.Close()

		c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		// Valid complete JSON object, but declared Content-Length leaves trailing bytes unsent.
		// Preserving the bounded read deadline ensures net/http's finishRequest drain terminates
		// instead of hanging indefinitely.
		raw := `{"url":"http://api.example.com/","method":"GET","headers":{},"body":""}`
		reqStr := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: broker\r\nContent-Length: %d\r\n\r\n%s", RuntimeFetchPath, len(raw)+500, raw)
		if _, err := io.WriteString(c, reqStr); err != nil {
			t.Fatal(err)
		}
		// Drain anything the server writes while waiting for the bounded body drain to close the conn.
		go func() { _, _ = io.Copy(io.Discard, c) }()
		select {
		case <-connDone:
		case <-time.After(time.Second):
			t.Fatal("finishRequest body drain hung past request deadline")
		}
		p.mu.Lock()
		total := p.runtimeTotal
		p.mu.Unlock()
		if total != 0 {
			t.Fatalf("incomplete body left broker slot active: %d", total)
		}
	})
	t.Run("waits_for_afterfunc_before_ServeHTTP_returns", func(t *testing.T) {
		inUpstream := make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(inUpstream)
			<-r.Context().Done()
		}))
		defer upstream.Close()
		p := newProxy(t, strings.TrimPrefix(upstream.URL, "http://"), nil)
		p.Register("a", Rule{Hosts: []string{"api.example.com"}})

		var returned, afterReturn atomic.Bool
		bw := &afterFuncBarrierWriter{
			ResponseRecorder: httptest.NewRecorder(),
			entered:          make(chan struct{}),
			release:          make(chan struct{}),
			returned:         &returned,
			afterReturn:      &afterReturn,
		}
		raw := `{"url":"http://api.example.com/","method":"GET","headers":{},"body":""}`
		req := httptest.NewRequest(http.MethodPost, RuntimeFetchPath, strings.NewReader(raw))

		done := make(chan struct{})
		go func() {
			defer close(done)
			p.handler("a").ServeHTTP(bw, req)
			returned.Store(true)
		}()

		select {
		case <-inUpstream:
		case <-time.After(2 * time.Second):
			t.Fatal("upstream never reached")
		}
		// Cancel in-flight request via SetTargets; AfterFunc blocks on bw.release.
		p.SetTargets("a", nil)

		select {
		case <-bw.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("AfterFunc did not run on cancellation")
		}
		// Give ServeHTTP a brief chance to return prematurely if unsynchronized.
		timer := time.NewTimer(30 * time.Millisecond)
		select {
		case <-done:
			timer.Stop()
			close(bw.release)
			t.Fatal("ServeHTTP returned while AfterFunc was still mutating the ResponseWriter")
		case <-timer.C:
		}
		close(bw.release)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("ServeHTTP did not return after AfterFunc completed")
		}
		if afterReturn.Load() {
			t.Fatal("AfterFunc mutated deadlines after ServeHTTP returned")
		}
	})

	t.Run("forward_sets_connection_close_on_canceled_roundtrip", func(t *testing.T) {
		inUpstream := make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(inUpstream)
			<-r.Context().Done()
		}))
		defer upstream.Close()
		p := newProxy(t, strings.TrimPrefix(upstream.URL, "http://"), nil)
		p.Register("a", Rule{Hosts: []string{"api.example.com"}})

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://api.example.com/", nil)
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.handler("a").ServeHTTP(rec, req)
		}()
		select {
		case <-inUpstream:
		case <-time.After(2 * time.Second):
			t.Fatal("upstream never reached")
		}
		p.SetTargets("a", nil)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("forward did not return after SetTargets cancellation")
		}
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("canceled forward status = %d, want 502", rec.Code)
		}
		if got := rec.Header().Get("Connection"); !strings.EqualFold(got, "close") {
			t.Fatalf("canceled forward Connection header = %q, want close", got)
		}
	})

	t.Run("live_runtime_unix_socket_aborts_canceled_connection_without_reuse", func(t *testing.T) {
		inUpstream := make(chan struct{})
		var hit atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hit.Add(1) == 1 {
				close(inUpstream)
				<-r.Context().Done()
				return
			}
			_, _ = io.WriteString(w, "fresh-ok")
		}))
		defer upstream.Close()
		p := newProxy(t, strings.TrimPrefix(upstream.URL, "http://"), nil)
		p.Register("a", Rule{Hosts: []string{"api.example.com"}})

		socket := filepath.Join(shortTempDir(t), "runtime-abort.sock")
		if err := p.ListenRuntimeUnix("a", socket); err != nil {
			t.Fatal(err)
		}
		c, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		raw := `{"url":"http://api.example.com/","method":"GET","headers":{},"body":""}`
		reqStr := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: broker\r\nContent-Length: %d\r\n\r\n%s", RuntimeFetchPath, len(raw), raw)
		if _, err := io.WriteString(c, reqStr); err != nil {
			t.Fatal(err)
		}
		select {
		case <-inUpstream:
		case <-time.After(2 * time.Second):
			t.Fatal("upstream never reached")
		}
		p.SetTargets("a", nil)

		// The canceled connection must be aborted (closed) by http.Server rather than kept alive.
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if !resp.Close {
				t.Fatalf("canceled runtimeFetch returned keep-alive response (status=%d, Close=%v)", resp.StatusCode, resp.Close)
			}
		}

		// A fresh connection must work cleanly and no broker slot may be leaked.
		c2, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer c2.Close()
		_ = c2.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.WriteString(c2, reqStr); err != nil {
			t.Fatal(err)
		}
		resp2, err := http.ReadResponse(bufio.NewReader(c2), nil)
		if err != nil {
			t.Fatalf("fresh connection failed: %v", err)
		}
		defer resp2.Body.Close()
		if resp2.StatusCode != http.StatusOK {
			t.Fatalf("fresh connection status = %d, want 200", resp2.StatusCode)
		}
	})
}
