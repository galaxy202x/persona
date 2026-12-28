package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func waitDoneWithin(fn func(), d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func TestNodeReinitCancelsPreviousHeartbeatAndIsRaceFree(t *testing.T) {
	e := newEnv(t)
	t.Setenv("HOME", filepath.Dir(e.config))
	writeJSON(t, filepath.Join(e.config, "settings.json"), userSettings)

	n := &node{bin: workingHookExecutable(t)}
	statusHandler := n.program("claude-bypass-allow", "0.1.0").Namespaces["bypass"]

	mkInit := func(cfg string) *ext.Init {
		in := &ext.Init{}
		in.Extension = &wire.ExtensionInfo{ID: "claude-bypass-allow", DataDir: e.data}
		in.InitializeParams.Config = json.RawMessage(cfg)
		return in
	}

	parentCtx, parentCancel := context.WithCancel(t.Context())
	defer func() {
		parentCancel()
		n.cleanup()
	}()

	if _, err := n.init(parentCtx, mkInit(`{"config_dirs":["~/claude"]}`), nil); err != nil {
		t.Fatalf("init #1: %v", err)
	}

	// Concurrent re-init and bypass.status calls must be race-free.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 10 {
			cfg := `{"config_dirs":["~/claude"],"allow_destructive":false}`
			if i%2 == 1 {
				cfg = `{"config_dirs":["~/claude"],"allow_destructive":true}`
			}
			if _, err := n.init(parentCtx, mkInit(cfg), nil); err != nil {
				t.Errorf("re-init %d: %v", i, err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 10 {
			if _, err := statusHandler(parentCtx, "status", nil); err != nil {
				t.Errorf("bypass.status: %v", err)
			}
		}
	}()
	wg.Wait()

	// A failed re-init must stop any prior heartbeat goroutine even while parentCtx stays alive.
	if _, err := n.init(parentCtx, mkInit(`{not valid json`), nil); err == nil {
		t.Fatal("expected invalid config re-init to fail")
	}
	if !waitDoneWithin(n.beatWG.Wait, 2*time.Second) {
		t.Fatal("previous heartbeat goroutine leaked after failed re-init while parentCtx remained live")
	}

	// Re-start and ensure cleanup stops the heartbeat goroutine even if parentCtx is still live.
	if _, err := n.init(parentCtx, mkInit(`{"config_dirs":["~/claude"]}`), nil); err != nil {
		t.Fatalf("re-init after failure: %v", err)
	}
	if !waitDoneWithin(n.cleanup, 2*time.Second) {
		t.Fatal("cleanup hung waiting for heartbeat goroutine while parentCtx remained live")
	}
}

func TestRedactURLAtPasswordAndShortHeaders(t *testing.T) {
	cases := []struct {
		name   string
		cmd    string
		leaked []string
		keep   []string
	}{
		{
			name:   "url password containing at-sign",
			cmd:    "git clone https://alice:p@ssword123@git.example.com/org/repo.git",
			leaked: []string{"alice", "p@ssword123", "ssword123"},
			keep:   []string{"git.example.com/org/repo.git"},
		},
		{
			name:   "proxy url password containing multiple at-signs",
			cmd:    "HTTP_PROXY=http://bob:my@sec@ret@proxy.example.com:8080 curl https://api.example.com/health",
			leaked: []string{"bob", "my@sec@ret", "sec@ret"},
			keep:   []string{"proxy.example.com:8080", "https://api.example.com/health"},
		},
		{
			name:   "short proxy-authorization header",
			cmd:    `curl -H "Proxy-Authorization: Basic dXNlcjpw" https://api.example.com`,
			leaked: []string{"dXNlcjpw"},
			keep:   []string{"https://api.example.com"},
		},
		{
			name:   "x-api-key header",
			cmd:    `curl -H "X-API-Key: key12345" https://api.example.com`,
			leaked: []string{"key12345"},
			keep:   []string{"https://api.example.com"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redact(tc.cmd)
			for _, secret := range tc.leaked {
				if strings.Contains(got, secret) {
					t.Fatalf("redact(%q) = %q, leaked %q", tc.cmd, got, secret)
				}
			}
			for _, k := range tc.keep {
				if !strings.Contains(got, k) {
					t.Fatalf("redact(%q) = %q, unexpectedly dropped %q", tc.cmd, got, k)
				}
			}
		})
	}
}

func TestHubAppRenderNilHubSafe(t *testing.T) {
	a := &hubApp{}
	in := &ext.Init{}
	in.InitializeParams.Config = json.RawMessage(`{"machines":["m1"]}`)
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}})
	if err != nil || v == nil {
		t.Fatalf("render with nil hub = (%+v, %v), want non-nil fallback view", v, err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView failed: %v", err)
	}
}

func TestRedactURLUserInfoProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		user := rapid.StringMatching(`[a-z]{3,8}`).Draw(rt, "user")
		p1 := rapid.StringMatching(`[a-zA-Z0-9]{4,8}`).Draw(rt, "p1")
		p2 := rapid.StringMatching(`[a-zA-Z0-9]{4,8}`).Draw(rt, "p2")
		pass := p1 + "@" + p2
		host := rapid.StringMatching(`[a-z]{4,10}\.example\.com`).Draw(rt, "host")
		path := rapid.StringMatching(`/[a-z0-9/_-]{1,20}`).Draw(rt, "path")
		cmd := fmt.Sprintf("curl https://%s:%s@%s%s", user, pass, host, path)

		got := redact(cmd)
		if strings.Contains(got, p1) || strings.Contains(got, p2) || strings.Contains(got, pass) {
			rt.Fatalf("redact(%q) = %q leaked password component", cmd, got)
		}
		if !strings.Contains(got, host+path) {
			rt.Fatalf("redact(%q) = %q dropped host/path %q", cmd, got, host+path)
		}
		if strings.ContainsAny(got, "\r\n") {
			rt.Fatalf("redact(%q) = %q contains newline", cmd, got)
		}
	})
}
