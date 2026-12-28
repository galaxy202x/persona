package main

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestAppInitFailureFailsClosedAndClosesTransport(t *testing.T) {
	up, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	var (
		mu      sync.Mutex
		created []*trackedTransport
		nextID  int
	)
	a := newApp()
	a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
		mu.Lock()
		defer mu.Unlock()
		nextID++
		tr := &trackedTransport{id: nextID, timeout: timeout}
		created = append(created, tr)
		return tr
	}

	// First initialize with a valid configuration and verify traffic succeeds
	// while using the pooled transport factory directly via a live upstream test
	// separately below.
	cfgJSON, _ := json.Marshal(Config{
		UpstreamBaseURL:        srv.URL,
		AuthMode:               "x-api-key",
		AllowedDevices:         "dev-1",
		UpstreamTimeoutSeconds: 30,
	})
	if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgJSON,
		Secrets: map[string]string{"upstream_api_key": "sk-initial-secret"},
		Hub:     wire.HubInfo{URL: "https://hub.example.com"},
	}}, nil); err != nil {
		t.Fatalf("initial init: %v", err)
	}

	req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
		HeaderRole:   "full",
		HeaderDevice: "dev-1",
	})
	if rec := serveRecorder(a.relay, req); rec.Code != http.StatusOK {
		t.Fatalf("initial request code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Re-initialize with malformed config JSON: must return an error AND fail closed.
	_, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"upstream_timeout_seconds":"not-a-number"}`),
		Secrets: map[string]string{"upstream_api_key": "sk-new-secret"},
		Hub:     wire.HubInfo{URL: "https://hub.example.com"},
	}}, nil)
	if err == nil {
		t.Fatal("malformed config init unexpectedly succeeded")
	}

	snap := a.current()
	if snap == nil || snap.ready {
		t.Fatalf("snapshot remained ready after failed re-init: %+v", snap)
	}
	if snap.apiKey != "" {
		t.Fatalf("failed re-init retained prior sealed API key in active snapshot")
	}

	rec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
		HeaderRole:   "full",
		HeaderDevice: "dev-1",
	}))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("request after failed re-init code=%d want 503 body=%s", rec.Code, rec.Body.String())
	}

	view, err := a.renderStatus(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatalf("renderStatus: %v", err)
	}
	if err := wire.CheckView(view); err != nil {
		t.Fatalf("CheckView after failed re-init: %v", err)
	}
	rawView, _ := json.Marshal(view)
	if strings.Contains(string(rawView), "sk-initial-secret") || strings.Contains(string(rawView), "sk-new-secret") {
		t.Fatalf("status view leaked secret after failed re-init: %s", rawView)
	}
	if len(view.Sections) == 0 || view.Sections[0].Title != "Not ready" {
		t.Fatalf("status view readiness section = %+v, want Not ready", view.Sections)
	}

	mu.Lock()
	if len(created) != 1 {
		mu.Unlock()
		t.Fatalf("created transports = %d, want 1", len(created))
	}
	tr0 := created[0]
	mu.Unlock()
	if act, closes, closedAfterZero := tr0.snapshot(); act != 0 || closes == 0 || !closedAfterZero {
		t.Fatalf("old transport was not retired and closed on failed re-init: active=%d closes=%d closedAfterZero=%v",
			act, closes, closedAfterZero)
	}

	// Nil init must also fail closed without panicking.
	if _, err := a.init(context.Background(), nil, nil); err == nil {
		t.Fatal("nil init unexpectedly succeeded")
	}
	if s := a.current(); s == nil || s.ready || s.apiKey != "" {
		t.Fatalf("snapshot after nil init = %+v, want unready with empty key", s)
	}
	if hits, _, _, _ := up.snapshot(); hits != 0 {
		t.Fatalf("real upstream hits=%d want 0", hits)
	}
}

func TestRelayCredentialAndAuthModeRotationRetiresPool(t *testing.T) {
	var (
		mu      sync.Mutex
		created []*trackedTransport
		nextID  int
	)
	a := newApp()
	a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
		mu.Lock()
		defer mu.Unlock()
		nextID++
		tr := &trackedTransport{id: nextID, timeout: timeout}
		created = append(created, tr)
		return tr
	}

	initApp := func(authMode, key string) {
		t.Helper()
		cfgJSON, _ := json.Marshal(Config{
			UpstreamBaseURL:        "https://api.example.com/v1",
			AuthMode:               authMode,
			UpstreamTimeoutSeconds: 30,
		})
		if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfgJSON,
			Secrets: map[string]string{"upstream_api_key": key},
		}}, nil); err != nil {
			t.Fatalf("init(%s): %v", authMode, err)
		}
	}

	send := func() {
		t.Helper()
		rec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
		if rec.Code != http.StatusOK {
			t.Fatalf("request code=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	initApp("x-api-key", "sk-key-v1")
	send()

	// Rotate API key on the same origin and timeout -> must retire transport #1.
	initApp("x-api-key", "sk-key-v2")
	mu.Lock()
	tr1 := created[0]
	mu.Unlock()
	if _, closes, closedAfterZero := tr1.snapshot(); closes == 0 || !closedAfterZero {
		t.Fatalf("transport #1 not closed on API key rotation: closes=%d closedAfterZero=%v", closes, closedAfterZero)
	}
	send()

	// Switch auth_mode with the same origin, timeout, and key -> must retire transport #2.
	initApp("bearer", "sk-key-v2")
	mu.Lock()
	if len(created) != 2 {
		mu.Unlock()
		t.Fatalf("created transports after key rotation = %d, want 2", len(created))
	}
	tr2 := created[1]
	mu.Unlock()
	if _, closes, closedAfterZero := tr2.snapshot(); closes == 0 || !closedAfterZero {
		t.Fatalf("transport #2 not closed on auth_mode rotation: closes=%d closedAfterZero=%v", closes, closedAfterZero)
	}
	send()

	// Identical re-init must reuse transport #3 without retiring it.
	initApp("bearer", "sk-key-v2")
	send()

	mu.Lock()
	defer mu.Unlock()
	if len(created) != 3 {
		t.Fatalf("created transports = %d, want 3 (reuse on identical config)", len(created))
	}
	if _, closes, _ := created[2].snapshot(); closes != 0 {
		t.Fatalf("identical re-init retired active transport #3: closes=%d", closes)
	}
}

func TestAppInitStaleContextCancelDoesNotRetireNewerGeneration(t *testing.T) {
	cfgJSON, _ := json.Marshal(Config{
		UpstreamBaseURL:        "https://api.example.com/v1",
		AuthMode:               "x-api-key",
		UpstreamTimeoutSeconds: 30,
	})
	init1 := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgJSON,
		Secrets: map[string]string{"upstream_api_key": "sk-gen-1"},
	}}
	init2 := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgJSON,
		Secrets: map[string]string{"upstream_api_key": "sk-gen-2"},
	}}

	// Run tight rounds where gen 1's context is already canceled (scheduling an
	// async AfterFunc callback) immediately followed by gen 2 init and traffic.
	// Gen 1's delayed callback must never retire gen 2's live pooled transport.
	for round := 0; round < 200; round++ {
		var (
			mu      sync.Mutex
			created []*trackedTransport
			nextID  int
		)
		a := newApp()
		a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
			mu.Lock()
			defer mu.Unlock()
			nextID++
			tr := &trackedTransport{id: nextID, timeout: timeout}
			created = append(created, tr)
			return tr
		}

		ctx1, cancel1 := context.WithCancel(context.Background())
		cancel1()
		if _, err := a.init(ctx1, init1, nil); err != nil {
			t.Fatalf("round %d init1: %v", round, err)
		}

		ctx2, cancel2 := context.WithCancel(context.Background())
		if _, err := a.init(ctx2, init2, nil); err != nil {
			cancel2()
			t.Fatalf("round %d init2: %v", round, err)
		}

		rec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
		if rec.Code != http.StatusOK {
			cancel2()
			t.Fatalf("round %d request code=%d", round, rec.Code)
		}
		runtime.Gosched()
		time.Sleep(100 * time.Microsecond)

		mu.Lock()
		n := len(created)
		var tr *trackedTransport
		if n > 0 {
			tr = created[n-1]
		}
		mu.Unlock()
		if n != 1 || tr == nil {
			cancel2()
			t.Fatalf("round %d created=%d want 1", round, n)
		}
		if _, closes, _ := tr.snapshot(); closes != 0 {
			cancel2()
			t.Fatalf("round %d: stale gen-1 context cancellation retired live gen-2 transport (closes=%d)", round, closes)
		}
		cancel2()
	}
}

func TestAppInitLifecycleRapidProperty(t *testing.T) {
	origins := []string{
		"https://alpha.example.com/v1",
		"https://beta.example.com/v1",
	}
	authModes := []string{"x-api-key", "bearer"}
	keys := []string{"sk-rapid-secret-a", "sk-rapid-secret-b"}
	timeouts := []int{15, 45}

	var (
		validInits        int
		failedInits       int
		keyRotations      int
		authModeRotations int
		staleCancels      int
		requestsOK        int
		requests503       int
	)

	rapid.Check(t, func(rt *rapid.T) {
		var (
			mu      sync.Mutex
			created []*trackedTransport
			nextID  int
		)
		a := newApp()
		a.relay.pool.factory = func(timeout time.Duration) pooledTransport {
			mu.Lock()
			defer mu.Unlock()
			nextID++
			tr := &trackedTransport{id: nextID, timeout: timeout}
			created = append(created, tr)
			return tr
		}

		var (
			modelReady   bool
			modelOrigin  string
			modelMode    string
			modelKey     string
			modelTimeout int
			cancels      []context.CancelFunc
			activeCancel context.CancelFunc
		)
		defer func() {
			for _, c := range cancels {
				c()
			}
			a.relay.CloseIdleConnections()
		}()

		steps := rapid.IntRange(8, 25).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // valid init
				origin := origins[rapid.IntRange(0, len(origins)-1).Draw(rt, "origin")]
				mode := authModes[rapid.IntRange(0, len(authModes)-1).Draw(rt, "mode")]
				key := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, "key")]
				timeout := timeouts[rapid.IntRange(0, len(timeouts)-1).Draw(rt, "timeout")]

				sameEndpoint := modelReady && modelOrigin == origin && modelTimeout == timeout
				if sameEndpoint && modelKey != key {
					keyRotations++
				}
				if sameEndpoint && modelMode != mode {
					authModeRotations++
				}

				cfgJSON, _ := json.Marshal(Config{
					UpstreamBaseURL:        origin,
					AuthMode:               mode,
					UpstreamTimeoutSeconds: timeout,
				})
				ctx, cancel := context.WithCancel(context.Background())
				cancels = append(cancels, cancel)
				activeCancel = cancel

				if _, err := a.init(ctx, &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  cfgJSON,
					Secrets: map[string]string{"upstream_api_key": key},
					Hub:     wire.HubInfo{URL: "https://hub.example.com"},
				}}, nil); err != nil {
					rt.Fatalf("valid init failed: %v", err)
				}
				validInits++
				modelReady = true
				modelOrigin = origin
				modelMode = mode
				modelKey = key
				modelTimeout = timeout

			case 1: // failed init (malformed config or nil init)
				var in *ext.Init
				if rapid.Bool().Draw(rt, "malformedNotNil") {
					in = &ext.Init{InitializeParams: wire.InitializeParams{
						Config:  json.RawMessage(`{"upstream_timeout_seconds":"bad"}`),
						Secrets: map[string]string{"upstream_api_key": "sk-never-active"},
					}}
				}
				ctx, cancel := context.WithCancel(context.Background())
				cancels = append(cancels, cancel)
				activeCancel = cancel

				if _, err := a.init(ctx, in, nil); err == nil {
					rt.Fatal("invalid init unexpectedly succeeded")
				}
				failedInits++
				modelReady = false
				modelOrigin = ""
				modelMode = ""
				modelKey = ""
				modelTimeout = 0

				snap := a.current()
				if snap == nil || snap.ready || snap.apiKey != "" {
					rt.Fatalf("failed init did not fail closed: ready=%v hasKey=%v", snap != nil && snap.ready, snap != nil && snap.apiKey != "")
				}

			case 2: // cancel an older generation's context
				if len(cancels) > 1 {
					idx := rapid.IntRange(0, len(cancels)-2).Draw(rt, "staleIdx")
					cancels[idx]()
					staleCancels++
				}

			case 3: // send proxy request
				rec := serveRecorder(a.relay, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
				if modelReady {
					if rec.Code != http.StatusOK {
						rt.Fatalf("ready request got %d want 200 body=%s", rec.Code, rec.Body.String())
					}
					requestsOK++
				} else {
					if rec.Code != http.StatusServiceUnavailable {
						rt.Fatalf("unready request got %d want 503 body=%s", rec.Code, rec.Body.String())
					}
					requests503++
				}

			case 4: // render status UI and check View validity + no secret leak
				view, err := a.renderStatus(context.Background(), &ext.UIRequest{})
				if err != nil {
					rt.Fatalf("renderStatus: %v", err)
				}
				if err := wire.CheckView(view); err != nil {
					rt.Fatalf("CheckView: %v", err)
				}
				raw, _ := json.Marshal(view)
				text := string(raw)
				for _, secret := range []string{"sk-rapid-secret-a", "sk-rapid-secret-b", "sk-never-active"} {
					if strings.Contains(text, secret) {
						rt.Fatalf("status UI leaked secret %q", secret)
					}
				}
			}
		}

		// Final cancel of active context must drain and close every created transport.
		if activeCancel != nil {
			activeCancel()
		}
		a.relay.CloseIdleConnections()
		mu.Lock()
		defer mu.Unlock()
		for _, tr := range created {
			act, closes, closedAfterZero := tr.snapshot()
			if act != 0 || closes == 0 || !closedAfterZero {
				rt.Fatalf("tr#%d leaked at end of rapid trace: active=%d closes=%d closedAfterZero=%v",
					tr.id, act, closes, closedAfterZero)
			}
		}
	})

	if validInits == 0 || failedInits == 0 || keyRotations == 0 || authModeRotations == 0 || staleCancels == 0 || requestsOK == 0 || requests503 == 0 {
		t.Fatalf("anti-vacuity failed: validInits=%d failedInits=%d keyRotations=%d authModeRotations=%d staleCancels=%d requestsOK=%d requests503=%d",
			validInits, failedInits, keyRotations, authModeRotations, staleCancels, requestsOK, requests503)
	}
}
