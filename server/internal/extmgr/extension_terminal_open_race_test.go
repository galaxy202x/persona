package extmgr

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type termRPCFixture struct {
	h       *Manager
	hub     *stubTermHost
	extID   string
	mu      sync.Mutex
	active  map[wire.TerminalSessionID]bool
	closes  []wire.TerminalCloseParams
	onOpen  func(params wire.TerminalOpenParams)
	onClose func(params wire.TerminalCloseParams)
}

func newTermRPCFixture(t *testing.T) *termRPCFixture {
	t.Helper()
	root := t.TempDir()
	h := New(Options{Dir: root, Config: &Config{dir: root}})
	h.extensions = newExtensions(root, nil, func(string, ...any) {})
	const extID = "demo-pty"
	manifest := &extension.Manifest{
		ManifestVersion: 1,
		ID:              extID,
		Name:            "Demo PTY",
		Version:         "1.0.0",
		Contributes: map[string]json.RawMessage{
			"terminal_sessions": json.RawMessage(`[{"id":"shell","title":"Shell"}]`),
		},
	}
	if err := h.extensions.reg.AddHubJSON(manifest, nil, true); err != nil {
		t.Fatal(err)
	}
	stubHost := &stubTermHost{}
	h.opts.Hub = stubHost

	sockDir, err := os.MkdirTemp("/tmp", "pty-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	socket := filepath.Join(sockDir, "p.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	fx := &termRPCFixture{
		h:      h,
		hub:    stubHost,
		extID:  extID,
		active: map[wire.TerminalSessionID]bool{},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	served := make(chan struct{})
	go func() {
		defer close(served)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		peer := rpc.New("pty", conn)
		peer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case extension.MInitialize:
				return extension.InitializeResult{Protocol: extension.Protocol, ID: extID, Version: "1.0.0"}, nil
			case wire.MethodTerminalOpen:
				var p wire.TerminalOpenParams
				_ = json.Unmarshal(raw, &p)
				fx.mu.Lock()
				hook := fx.onOpen
				fx.mu.Unlock()
				if hook != nil {
					hook(p)
				}
				fx.mu.Lock()
				fx.active[p.SessionID] = true
				fx.mu.Unlock()
				return wire.TerminalOpenResult{Title: "shell"}, nil
			case wire.MethodTerminalClose:
				var p wire.TerminalCloseParams
				_ = json.Unmarshal(raw, &p)
				fx.mu.Lock()
				fx.closes = append(fx.closes, p)
				delete(fx.active, p.SessionID)
				hook := fx.onClose
				fx.mu.Unlock()
				if hook != nil {
					hook(p)
				}
				return map[string]any{}, nil
			default:
				return map[string]any{}, nil
			}
		}
		_ = peer.Serve(ctx, conn)
	}()
	process := host.Start(ctx, host.Spec{
		ID:        extID,
		RPC:       true,
		RPCSocket: socket,
		Attached:  true,
		Startup:   true,
		Init: func(context.Context) (extension.InitializeParams, error) {
			return extension.InitializeParams{Protocol: extension.Protocol}, nil
		},
	})
	h.extensions.byID[extID] = &hubExtension{id: extID, proc: process}
	waitLong(t, "pty fixture ready", func() bool { return process.Ready() })
	t.Cleanup(func() {
		cancel()
		process.Stop()
		_ = listener.Close()
		select {
		case <-served:
		case <-time.After(5 * time.Second):
			t.Error("terminal RPC fixture did not stop")
		}
	})
	return fx
}

func (fx *termRPCFixture) activeCount() int {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return len(fx.active)
}

func (fx *termRPCFixture) eventsFor(conn string) []extwire.ExtTerminalEvent {
	fx.hub.mu.Lock()
	defer fx.hub.mu.Unlock()
	var out []extwire.ExtTerminalEvent
	for _, tgt := range fx.hub.emitted {
		if tgt.Who.Connection == conn {
			out = append(out, tgt.Event)
		}
	}
	return out
}

func TestExtTerminalOpenClosedInFlightSendsCompensatingCloseAndSkipsOpenedEvent(t *testing.T) {
	cases := []struct {
		name      string
		interrupt func(t *testing.T, fx *termRPCFixture, who extwire.UIPrincipal, sid wire.TerminalSessionID, base time.Time)
	}{
		{
			name: "client_disconnect",
			interrupt: func(t *testing.T, fx *termRPCFixture, who extwire.UIPrincipal, _ wire.TerminalSessionID, _ time.Time) {
				fx.h.extTerminalDisconnect(who)
			},
		},
		{
			name: "client_close",
			interrupt: func(t *testing.T, fx *termRPCFixture, who extwire.UIPrincipal, sid wire.TerminalSessionID, _ time.Time) {
				fx.h.extTerminalClose(who, extwire.ExtTerminalClientEnvelope{
					Type:      extwire.ExtTerminalActionClose,
					SessionID: sid,
					Reason:    "user_cancelled",
				})
			},
		},
		{
			name: "extension_drop",
			interrupt: func(t *testing.T, fx *termRPCFixture, _ extwire.UIPrincipal, _ wire.TerminalSessionID, _ time.Time) {
				fx.h.extTerminalDropExtension(fx.extID)
			},
		},
		{
			name: "idle_sweep",
			interrupt: func(t *testing.T, fx *termRPCFixture, _ extwire.UIPrincipal, _ wire.TerminalSessionID, base time.Time) {
				fx.h.extTerminalSweep(base.Add(time.Hour))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newTermRPCFixture(t)
			base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
			fx.h.extTerms.idleTimeout = 30 * time.Minute
			fx.h.extTerms.now = func() time.Time { return base }

			started := make(chan wire.TerminalSessionID, 1)
			release := make(chan struct{})
			fx.mu.Lock()
			fx.onOpen = func(p wire.TerminalOpenParams) {
				started <- p.SessionID
				<-release
			}
			fx.mu.Unlock()

			who := extwire.UIPrincipal{Hub: "hub-1", Principal: "dev-1", Connection: "conn-1", Role: roleFull}
			done := make(chan struct{})
			go func() {
				defer close(done)
				fx.h.extTerminalOpen(context.Background(), who, extwire.ExtTerminalClientEnvelope{
					Type:      extwire.ExtTerminalActionOpen,
					Extension: fx.extID,
					Target:    "shell",
					Cols:      80,
					Rows:      24,
					Confirmed: true,
				})
			}()

			sid := <-started
			tc.interrupt(t, fx, who, sid, base)
			// Wait for the pre-open terminal.close (if sent async) to land before terminal.open registers active[sid].
			eventually(t, 2*time.Second, "early terminal.close before open finishes", func() bool {
				fx.mu.Lock()
				defer fx.mu.Unlock()
				return len(fx.closes) >= 1
			})

			close(release)
			<-done

			if got := fx.activeCount(); got != 0 {
				t.Fatalf("leaked live PTY on extension after %s during terminal.open: active=%d", tc.name, got)
			}
			for _, ev := range fx.eventsFor("conn-1") {
				if ev.Type == extwire.ExtTerminalEventOpened {
					t.Fatalf("spurious ExtTerminalEventOpened emitted to closed/disconnected opener: %+v", ev)
				}
			}
			fx.h.extTerms.mu.Lock()
			rem := len(fx.h.extTerms.sessions)
			fx.h.extTerms.mu.Unlock()
			if rem != 0 {
				t.Fatalf("expected 0 sessions in manager, got %d", rem)
			}
		})
	}
}

func TestExtTerminalOpenSkipsOpenedEventWhenOpenerDisconnectedButOtherSubRemains(t *testing.T) {
	fx := newTermRPCFixture(t)
	started := make(chan wire.TerminalSessionID, 1)
	release := make(chan struct{})
	fx.mu.Lock()
	fx.onOpen = func(p wire.TerminalOpenParams) {
		started <- p.SessionID
		<-release
	}
	fx.mu.Unlock()

	opener := extwire.UIPrincipal{Hub: "hub-1", Principal: "dev-1", Connection: "conn-opener", Role: roleFull}
	peer := extwire.UIPrincipal{Hub: "hub-1", Principal: "dev-2", Connection: "conn-peer", Role: roleFull}

	done := make(chan struct{})
	go func() {
		defer close(done)
		fx.h.extTerminalOpen(context.Background(), opener, extwire.ExtTerminalClientEnvelope{
			Type:      extwire.ExtTerminalActionOpen,
			Extension: fx.extID,
			Target:    "shell",
			Cols:      80,
			Rows:      24,
			Confirmed: true,
		})
	}()

	sid := <-started
	fx.h.extTerminalSubscribe(peer, extwire.ExtTerminalClientEnvelope{
		Type:      extwire.ExtTerminalActionSubscribe,
		SessionID: sid,
		Extension: fx.extID,
	})
	fx.h.extTerminalDisconnect(opener)
	close(release)
	<-done

	if got := fx.activeCount(); got != 1 {
		t.Fatalf("session with surviving subscriber should stay active on extension, got active=%d", got)
	}
	for _, ev := range fx.eventsFor("conn-opener") {
		if ev.Type == extwire.ExtTerminalEventOpened {
			t.Fatalf("disconnected opener received spurious ExtTerminalEventOpened: %+v", ev)
		}
	}
}

func TestRapidExtTerminalOpenLifecycleInvariants(t *testing.T) {
	fx := newTermRPCFixture(t)
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	fx.h.extTerms.idleTimeout = 30 * time.Minute
	fx.h.extTerms.now = func() time.Time { return base }

	rapid.Check(t, func(rt *rapid.T) {
		// Reset manager and fixture state between rapid iterations.
		fx.h.extTerms.mu.Lock()
		fx.h.extTerms.sessions = map[string]*extTerminalSession{}
		fx.h.extTerms.mu.Unlock()
		fx.mu.Lock()
		fx.active = map[wire.TerminalSessionID]bool{}
		fx.closes = nil
		fx.mu.Unlock()
		fx.hub.mu.Lock()
		fx.hub.emitted = nil
		fx.hub.mu.Unlock()

		// 0=normal, 1=disconnect, 2=close, 3=drop, 4=sweep, 5=peer_sub_then_opener_disconnect, 6=ext_closed
		action := rapid.IntRange(0, 6).Draw(rt, "action")

		started := make(chan wire.TerminalSessionID, 1)
		release := make(chan struct{})
		closeSeen := make(chan struct{}, 4)
		fx.mu.Lock()
		fx.onOpen = func(p wire.TerminalOpenParams) {
			started <- p.SessionID
			<-release
		}
		fx.onClose = func(wire.TerminalCloseParams) {
			select {
			case closeSeen <- struct{}{}:
			default:
			}
		}
		fx.mu.Unlock()

		opener := extwire.UIPrincipal{Hub: "hub-1", Principal: "dev-1", Connection: "conn-1", Role: roleFull}
		peer := extwire.UIPrincipal{Hub: "hub-1", Principal: "dev-2", Connection: "conn-2", Role: roleFull}

		done := make(chan struct{})
		go func() {
			defer close(done)
			fx.h.extTerminalOpen(context.Background(), opener, extwire.ExtTerminalClientEnvelope{
				Type:      extwire.ExtTerminalActionOpen,
				Extension: fx.extID,
				Target:    "shell",
				Cols:      80,
				Rows:      24,
				Confirmed: true,
			})
		}()

		sid := <-started
		expectAlive := false
		expectOpenerOpened := false
		switch action {
		case 0:
			expectAlive = true
			expectOpenerOpened = true
		case 1:
			fx.h.extTerminalDisconnect(opener)
		case 2:
			fx.h.extTerminalClose(opener, extwire.ExtTerminalClientEnvelope{
				Type:      extwire.ExtTerminalActionClose,
				SessionID: sid,
				Reason:    "client_closed",
			})
		case 3:
			fx.h.extTerminalDropExtension(fx.extID)
		case 4:
			fx.h.extTerminalSweep(base.Add(time.Hour))
		case 5:
			fx.h.extTerminalSubscribe(peer, extwire.ExtTerminalClientEnvelope{
				Type:      extwire.ExtTerminalActionSubscribe,
				SessionID: sid,
				Extension: fx.extID,
			})
			fx.h.extTerminalDisconnect(opener)
			expectAlive = true
		case 6:
			raw, _ := json.Marshal(wire.TerminalClosedEvent{SessionID: sid, Reason: "exited"})
			fx.h.extTerminalClosed(fx.extID, raw)
		}
		if action == 2 || action == 3 || action == 4 {
			select {
			case <-closeSeen:
			case <-time.After(2 * time.Second):
				rt.Fatalf("action=%d: timed out waiting for early terminal.close", action)
			}
		}

		close(release)
		<-done

		fx.h.extTerms.mu.Lock()
		inMgr := fx.h.extTerms.sessions[string(sid)] != nil
		fx.h.extTerms.mu.Unlock()
		if inMgr != expectAlive {
			rt.Fatalf("action=%d: inManager=%v want %v", action, inMgr, expectAlive)
		}
		if action != 6 {
			wantActive := 0
			if expectAlive {
				wantActive = 1
			}
			if got := fx.activeCount(); got != wantActive {
				rt.Fatalf("action=%d: extension active PTYs=%d want %d", action, got, wantActive)
			}
		}
		var gotOpenerOpened bool
		for _, ev := range fx.eventsFor("conn-1") {
			if ev.Type == extwire.ExtTerminalEventOpened {
				gotOpenerOpened = true
			}
		}
		if gotOpenerOpened != expectOpenerOpened {
			rt.Fatalf("action=%d: opener received Opened=%v want %v", action, gotOpenerOpened, expectOpenerOpened)
		}
	})
}
