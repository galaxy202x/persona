package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type trackedTransport struct {
	id      int
	timeout time.Duration

	mu                     sync.Mutex
	active                 int
	closeCalls             int
	closedAfterLastRelease bool
}

func (t *trackedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
}

func (t *trackedTransport) CloseIdleConnections() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closeCalls++
	if t.active == 0 {
		t.closedAfterLastRelease = true
	}
}

func (t *trackedTransport) onAcquire() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.active++
	t.closedAfterLastRelease = false
}

func (t *trackedTransport) onRelease() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.active--
}

func (t *trackedTransport) snapshot() (active, closeCalls int, closedAfterZero bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.active, t.closeCalls, t.closedAfterLastRelease
}

// TestTransportPoolSeededProperty verifies the ref-counted transportPool
// concurrency state machine across fixed random seeds against a shadow model
// and enforces anti-vacuity coverage of every critical transition.
func TestTransportPoolSeededProperty(t *testing.T) {
	origins := []string{
		"https://one.example.com",
		"https://two.example.com",
		"https://three.example.com",
	}
	timeouts := []time.Duration{
		10 * time.Second,
		60 * time.Second,
		300 * time.Second,
	}

	var (
		reuseHits            int
		rotationsWhileIdle   int
		rotationsWhileActive int
		retireKeepMatches    int
		retireNilWhileActive int
		doubleReleases       int
		deferredFinalCloses  int
	)

	const (
		seedCount    = 24
		stepsPerSeed = 250
	)

	for seed := uint64(1); seed <= seedCount; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

		var created []*trackedTransport
		nextID := 0
		pool := &transportPool{
			factory: func(timeout time.Duration) pooledTransport {
				nextID++
				tr := &trackedTransport{id: nextID, timeout: timeout}
				created = append(created, tr)
				return tr
			},
		}

		type lease struct {
			tr      *trackedTransport
			release func()
		}

		modelActive := map[int]int{}
		modelRetired := map[int]bool{}
		var modelCurrent *trackedTransport
		var modelCurrentKey transportKey
		var activeLeases []lease
		var releasedLeases []lease

		checkInvariants := func(step int, op string) {
			t.Helper()
			if pool.current == nil {
				if modelCurrent != nil {
					t.Fatalf("seed=%d step=%d op=%s: pool.current=nil, modelCurrent=%d", seed, step, op, modelCurrent.id)
				}
			} else {
				gotTr := pool.current.transport.(*trackedTransport)
				if modelCurrent == nil || gotTr.id != modelCurrent.id {
					wantID := 0
					if modelCurrent != nil {
						wantID = modelCurrent.id
					}
					t.Fatalf("seed=%d step=%d op=%s: pool.current=%d, want %d", seed, step, op, gotTr.id, wantID)
				}
				if pool.current.active != modelActive[gotTr.id] {
					t.Fatalf("seed=%d step=%d op=%s: pool.current.active=%d, want %d",
						seed, step, op, pool.current.active, modelActive[gotTr.id])
				}
			}

			for _, tr := range created {
				act, closes, closedAfterZero := tr.snapshot()
				if act != modelActive[tr.id] || act < 0 {
					t.Fatalf("seed=%d step=%d op=%s: tr#%d active=%d model=%d",
						seed, step, op, tr.id, act, modelActive[tr.id])
				}
				if !modelRetired[tr.id] {
					if closes != 0 {
						t.Fatalf("seed=%d step=%d op=%s: non-retired tr#%d closed %d time(s)",
							seed, step, op, tr.id, closes)
					}
				} else {
					if closes < 1 || closes > 2 {
						t.Fatalf("seed=%d step=%d op=%s: retired tr#%d closeCalls=%d, want 1 or 2",
							seed, step, op, tr.id, closes)
					}
					if act == 0 && !closedAfterZero {
						t.Fatalf("seed=%d step=%d op=%s: retired idle tr#%d was not closed after final release",
							seed, step, op, tr.id)
					}
				}
			}
		}

		randKey := func() transportKey {
			return transportKey{
				origin:  origins[rng.IntN(len(origins))],
				timeout: timeouts[rng.IntN(len(timeouts))],
			}
		}

		for step := 0; step < stepsPerSeed; step++ {
			pick := rng.IntN(100)
			switch {
			case pick < 45: // acquire
				var key transportKey
				if modelCurrent != nil && rng.IntN(2) == 0 {
					key = modelCurrentKey
				} else {
					key = randKey()
				}
				beforeCount := len(created)
				wasSame := modelCurrent != nil && modelCurrentKey == key
				if modelCurrent != nil && !wasSame {
					if modelActive[modelCurrent.id] == 0 {
						rotationsWhileIdle++
					} else {
						rotationsWhileActive++
					}
					modelRetired[modelCurrent.id] = true
				}
				rt, rel := pool.acquire(key)
				tr := rt.(*trackedTransport)
				if wasSame {
					if len(created) != beforeCount || tr.id != modelCurrent.id {
						t.Fatalf("seed=%d step=%d: expected reuse of tr#%d, got tr#%d (created %d->%d)",
							seed, step, modelCurrent.id, tr.id, beforeCount, len(created))
					}
					reuseHits++
				} else {
					if len(created) != beforeCount+1 {
						t.Fatalf("seed=%d step=%d: expected 1 new transport, created %d->%d",
							seed, step, beforeCount, len(created))
					}
					if tr.timeout != key.timeout {
						t.Fatalf("seed=%d step=%d: transport timeout=%v want %v", seed, step, tr.timeout, key.timeout)
					}
					modelCurrent = tr
					modelCurrentKey = key
				}
				tr.onAcquire()
				modelActive[tr.id]++
				activeLeases = append(activeLeases, lease{tr: tr, release: rel})
				checkInvariants(step, "acquire")

			case pick < 72 && len(activeLeases) > 0: // release
				idx := rng.IntN(len(activeLeases))
				l := activeLeases[idx]
				activeLeases[idx] = activeLeases[len(activeLeases)-1]
				activeLeases = activeLeases[:len(activeLeases)-1]

				_, closesBefore, _ := l.tr.snapshot()
				l.tr.onRelease()
				modelActive[l.tr.id]--
				l.release()
				_, closesAfter, _ := l.tr.snapshot()
				if modelRetired[l.tr.id] && modelActive[l.tr.id] == 0 && closesAfter > closesBefore {
					deferredFinalCloses++
				}
				if len(releasedLeases) < 32 {
					releasedLeases = append(releasedLeases, l)
				}
				checkInvariants(step, "release")

			case pick < 82 && len(releasedLeases) > 0: // double release (must be no-op)
				idx := rng.IntN(len(releasedLeases))
				l := releasedLeases[idx]
				actBefore, closesBefore, _ := l.tr.snapshot()
				l.release()
				actAfter, closesAfter, _ := l.tr.snapshot()
				if actAfter != actBefore || closesAfter != closesBefore {
					t.Fatalf("seed=%d step=%d: double release mutated tr#%d (%d/%d -> %d/%d)",
						seed, step, l.tr.id, actBefore, closesBefore, actAfter, closesAfter)
				}
				doubleReleases++
				checkInvariants(step, "double-release")

			case pick < 92: // retire with keep key
				var keep transportKey
				if modelCurrent != nil && rng.IntN(2) == 0 {
					keep = modelCurrentKey
					retireKeepMatches++
				} else {
					keep = randKey()
				}
				if modelCurrent != nil && modelCurrentKey != keep {
					if modelActive[modelCurrent.id] == 0 {
						rotationsWhileIdle++
					} else {
						rotationsWhileActive++
					}
					modelRetired[modelCurrent.id] = true
					modelCurrent = nil
				}
				pool.retire(&keep)
				checkInvariants(step, "retire-keep")

			default: // retire(nil) shutdown / unready
				if modelCurrent != nil {
					if modelActive[modelCurrent.id] > 0 {
						retireNilWhileActive++
					} else {
						rotationsWhileIdle++
					}
					modelRetired[modelCurrent.id] = true
					modelCurrent = nil
				}
				pool.retire(nil)
				checkInvariants(step, "retire-nil")
			}
		}

		// Drain all remaining leases and retire the pool.
		for _, l := range activeLeases {
			_, closesBefore, _ := l.tr.snapshot()
			l.tr.onRelease()
			modelActive[l.tr.id]--
			l.release()
			_, closesAfter, _ := l.tr.snapshot()
			if modelRetired[l.tr.id] && modelActive[l.tr.id] == 0 && closesAfter > closesBefore {
				deferredFinalCloses++
			}
		}
		activeLeases = nil
		if modelCurrent != nil {
			modelRetired[modelCurrent.id] = true
			modelCurrent = nil
		}
		pool.retire(nil)
		checkInvariants(stepsPerSeed, "final-drain")

		for _, tr := range created {
			act, closes, closedAfterZero := tr.snapshot()
			if act != 0 || closes == 0 || !closedAfterZero {
				t.Fatalf("seed=%d final check: tr#%d leaked (active=%d closes=%d closedAfterZero=%v)",
					seed, tr.id, act, closes, closedAfterZero)
			}
		}
	}

	// Anti-vacuity gates: prove every critical concurrency transition executed.
	if reuseHits == 0 {
		t.Fatal("anti-vacuity failed: reuseHits == 0")
	}
	if rotationsWhileIdle == 0 {
		t.Fatal("anti-vacuity failed: rotationsWhileIdle == 0")
	}
	if rotationsWhileActive == 0 {
		t.Fatal("anti-vacuity failed: rotationsWhileActive == 0")
	}
	if retireKeepMatches == 0 {
		t.Fatal("anti-vacuity failed: retireKeepMatches == 0")
	}
	if retireNilWhileActive == 0 {
		t.Fatal("anti-vacuity failed: retireNilWhileActive == 0")
	}
	if doubleReleases == 0 {
		t.Fatal("anti-vacuity failed: doubleReleases == 0")
	}
	if deferredFinalCloses == 0 {
		t.Fatal("anti-vacuity failed: deferredFinalCloses == 0")
	}
}

// TestTransportPoolConcurrentStress exercises concurrent acquire, release,
// double-release, and retire calls under the race detector.
func TestTransportPoolConcurrentStress(t *testing.T) {
	var (
		mu      sync.Mutex
		created []*trackedTransport
		nextID  int
	)
	pool := &transportPool{
		factory: func(timeout time.Duration) pooledTransport {
			mu.Lock()
			defer mu.Unlock()
			nextID++
			tr := &trackedTransport{id: nextID, timeout: timeout}
			created = append(created, tr)
			return tr
		},
	}

	keys := []transportKey{
		{origin: "https://one.example.com", timeout: 10 * time.Second},
		{origin: "https://two.example.com", timeout: 20 * time.Second},
		{origin: "https://one.example.com", timeout: 30 * time.Second},
	}

	const workers = 16
	const iters = 80
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				key := keys[(id+i)%len(keys)]
				rt, rel := pool.acquire(key)
				tr := rt.(*trackedTransport)
				tr.onAcquire()
				if i%7 == 0 {
					k := keys[(id+i+1)%len(keys)]
					pool.retire(&k)
				}
				if i%19 == 0 {
					pool.retire(nil)
				}
				tr.onRelease()
				rel()
				if i%5 == 0 {
					rel() // idempotent double release
				}
			}
		}(w)
	}
	wg.Wait()
	pool.retire(nil)

	mu.Lock()
	defer mu.Unlock()
	if len(created) == 0 {
		t.Fatal("expected at least one transport to be created")
	}
	for _, tr := range created {
		act, closes, closedAfterZero := tr.snapshot()
		if act != 0 || closes == 0 || closes > 2 || !closedAfterZero {
			t.Fatalf("tr#%d final state invalid: active=%d closes=%d closedAfterZero=%v",
				tr.id, act, closes, closedAfterZero)
		}
	}
}

// TestRelayReusesPooledConnectionsAndClosesRetiredIdle proves the production
// transport pool reuses a single upstream keep-alive TCP connection across
// sequential requests instead of leaking a new Transport per request, and
// closes idle connections when CloseIdleConnections is invoked.
func TestRelayReusesPooledConnectionsAndClosesRetiredIdle(t *testing.T) {
	var newConns atomic.Int64
	connClosed := make(chan struct{}, 16)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			newConns.Add(1)
		case http.StateClosed:
			select {
			case connClosed <- struct{}{}:
			default:
			}
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)

	snap := buildSnapshot(Config{UpstreamBaseURL: srv.URL, UpstreamTimeoutSeconds: 30}, "sk-pool-test")
	if !snap.ready {
		t.Fatalf("snapshot not ready: %s", snap.reason)
	}
	rl := newRelay(func() *snapshot { return snap }, &counters{}, "")
	rl.pool.factory = func(timeout time.Duration) pooledTransport {
		tr := newUpstreamTransport(timeout)
		tr.Proxy = nil // avoid ambient proxy intercepting 127.0.0.1
		return tr
	}
	t.Cleanup(rl.CloseIdleConnections)

	const requestCount = 12
	for i := 0; i < requestCount; i++ {
		rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d status=%d body=%s", i, rec.Code, rec.Body.String())
		}
	}

	if got := newConns.Load(); got != 1 {
		t.Fatalf("upstream TCP connections opened = %d across %d requests, want 1 (pooled keep-alive reuse)",
			got, requestCount)
	}

	rl.CloseIdleConnections()
	select {
	case <-connClosed:
	case <-time.After(3 * time.Second):
		t.Fatal("pooled idle upstream connection was not closed after CloseIdleConnections")
	}
}

// TestRelayRotationPreservesInFlightStreamAndClosesOldIdle proves that
// re-initializing the app to a new upstream retires the previous transport
// without interrupting an active SSE stream and closes the old connection
// once that stream completes.
func TestRelayRotationPreservesInFlightStreamAndClosesOldIdle(t *testing.T) {
	releaseSecond := make(chan struct{})
	firstSent := make(chan struct{})
	oldConnClosed := make(chan struct{}, 4)

	upstreamA := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl := w.(http.Flusher)
		fmt.Fprint(w, "event: first\ndata: one\n\n")
		fl.Flush()
		close(firstSent)
		<-releaseSecond
		fmt.Fprint(w, "event: second\ndata: two\n\n")
		fl.Flush()
	}))
	upstreamA.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case oldConnClosed <- struct{}{}:
			default:
			}
		}
	}
	upstreamA.Start()
	t.Cleanup(upstreamA.Close)

	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"upstream":"B"}`))
	}))
	t.Cleanup(upstreamB.Close)

	a := newApp()
	a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
		tr := newUpstreamTransport(timeout)
		tr.Proxy = nil
		return tr
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	initWith := func(rawURL string) {
		cfgJSON, _ := json.Marshal(Config{UpstreamBaseURL: rawURL, UpstreamTimeoutSeconds: 30})
		_, err := a.init(ctx, &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfgJSON,
			Secrets: map[string]string{"upstream_api_key": "sk-rotate"},
		}}, nil)
		if err != nil {
			t.Fatalf("init(%s): %v", rawURL, err)
		}
	}

	initWith(upstreamA.URL)
	proxySrv := httptest.NewServer(a.httpHandler())
	t.Cleanup(proxySrv.Close)

	// Start an SSE stream on upstream A.
	reqA, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/v1/messages", strings.NewReader(anthropicBody))
	reqA.Header.Set(HeaderRole, "full")
	client := &http.Client{Transport: &http.Transport{}}
	t.Cleanup(client.CloseIdleConnections)

	respA, err := client.Do(reqA)
	if err != nil {
		t.Fatalf("stream A start: %v", err)
	}
	defer respA.Body.Close()

	select {
	case <-firstSent:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream A did not flush first chunk")
	}

	// Rotate configuration to upstream B while stream A is still active.
	initWith(upstreamB.URL)

	// New request routes to upstream B while stream A stays alive.
	reqB, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/v1/messages", strings.NewReader(anthropicBody))
	reqB.Header.Set(HeaderRole, "full")
	respB, err := client.Do(reqB)
	if err != nil {
		t.Fatalf("request B: %v", err)
	}
	bodyB, _ := io.ReadAll(respB.Body)
	_ = respB.Body.Close()
	if respB.StatusCode != http.StatusOK || !strings.Contains(string(bodyB), `"upstream":"B"`) {
		t.Fatalf("request B status=%d body=%s", respB.StatusCode, bodyB)
	}

	// Release second chunk on stream A and verify stream A completed intact.
	close(releaseSecond)
	bodyA, err := io.ReadAll(respA.Body)
	if err != nil {
		t.Fatalf("stream A read: %v", err)
	}
	if !strings.Contains(string(bodyA), "first") || !strings.Contains(string(bodyA), "second") {
		t.Fatalf("stream A interrupted during rotation: %q", bodyA)
	}

	// Once stream A finishes, the retired transport for A must close its idle socket.
	select {
	case <-oldConnClosed:
	case <-time.After(3 * time.Second):
		t.Fatal("retired upstream A idle connection was not closed after stream drained")
	}
}

// TestAppInitContextCancelClosesIdleConnections verifies that canceling the
// lifecycle context passed to app.init closes pooled idle upstream connections.
func TestAppInitContextCancelClosesIdleConnections(t *testing.T) {
	connClosed := make(chan struct{}, 4)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case connClosed <- struct{}{}:
			default:
			}
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)

	a := newApp()
	a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
		tr := newUpstreamTransport(timeout)
		tr.Proxy = nil
		return tr
	}
	ctx, cancel := context.WithCancel(context.Background())
	cfgJSON, _ := json.Marshal(Config{UpstreamBaseURL: srv.URL, UpstreamTimeoutSeconds: 30})
	if _, err := a.init(ctx, &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgJSON,
		Secrets: map[string]string{"upstream_api_key": "sk-shutdown"},
	}}, nil); err != nil {
		t.Fatalf("init: %v", err)
	}

	rec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}

	cancel()
	select {
	case <-connClosed:
	case <-time.After(3 * time.Second):
		t.Fatal("idle upstream connection was not closed when init context canceled")
	}
}

// TestRelayMidStreamAbortReleasesTransportLease verifies that a mid-stream
// copy failure (which unwinds ReverseProxy via panic(http.ErrAbortHandler))
// still releases the transportPool lease so retiring the transport completes
// cleanly without leaking active counts.
func TestRelayMidStreamAbortReleasesTransportLease(t *testing.T) {
	tr := &trackedTransport{id: 1, timeout: 30 * time.Second}
	abortBody := io.NopCloser(errReader{err: io.ErrUnexpectedEOF})
	var baseRoundTripper pooledTransport = &abortingTrackedTransport{
		trackedTransport: tr,
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       abortBody,
		},
	}

	snap := buildSnapshot(Config{UpstreamBaseURL: "https://upstream.example.com", UpstreamTimeoutSeconds: 30}, "sk-abort")
	rl := newRelay(func() *snapshot { return snap }, &counters{}, "")
	rl.pool.factory = func(time.Duration) pooledTransport {
		return baseRoundTripper
	}

	// ServeHTTP with a real http.Server context value triggers ReverseProxy's
	// http.ErrAbortHandler panic on mid-stream body read error.
	req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())
	req = req.WithContext(context.WithValue(req.Context(), http.ServerContextKey, &http.Server{}))

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		rl.ServeHTTP(httptest.NewRecorder(), req)
	}()
	if recovered != http.ErrAbortHandler {
		t.Fatalf("recovered=%v want http.ErrAbortHandler", recovered)
	}

	rl.CloseIdleConnections()
	if rl.pool.current != nil {
		t.Fatal("pool.current should be nil after CloseIdleConnections")
	}
	act, closes, closedAfterZero := tr.snapshot()
	if act != 0 || closes != 1 || !closedAfterZero {
		t.Fatalf("transport state after mid-stream abort + close: active=%d closes=%d closedAfterZero=%v",
			act, closes, closedAfterZero)
	}
}

type abortingTrackedTransport struct {
	*trackedTransport
	resp *http.Response
}

func (a *abortingTrackedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	a.resp.Request = req
	return a.resp, nil
}
