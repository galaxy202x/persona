//go:build !windows

package runtimerelay_test

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestLaunchersListMarksPartialWhenShellDiscoveryFailsWithRuntime(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("SHELL", "bash")
	t.Setenv("PATH", home)
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "herdr.sock"))

	cfg := node.LocalConfig{
		DataDir:     filepath.Join(home, ".persona"),
		AttachPath:  filepath.Join(home, "attach.sock"),
		HookPath:    filepath.Join(home, "hook.sock"),
		RuntimePath: filepath.Join(home, "runtime.sock"),
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		t.Fatalf("open resident transport: %v", err)
	}
	defer transport.Close()

	registry := &agentexec.Registry{}
	if err := agentexec.RegisterBuiltins(registry); err != nil {
		t.Fatalf("register builtins: %v", err)
	}
	rh := node.NewRuntimeHost("test-partial", cfg.DataDir, cfg.RuntimePath)
	rh.SetDriverRegistry(registry)

	hubConn, nodeConn := net.Pipe()
	extra := make(chan net.Conn, 1)
	extra <- nodeConn
	doneAttach := make(chan struct{})
	go func() {
		defer close(doneAttach)
		_ = node.AttachWithTransport(ctx, func() (*node.Node, error) {
			n, err := node.New("test-partial")
			if err == nil {
				n.SetDriverRegistry(registry)
			}
			return n, err
		}, extra, rh, transport)
	}()

	changed := make(chan struct{}, 8)
	hub := rpc.New("hub", hubConn)
	hub.OnEvent = func(event string, _ json.RawMessage) {
		if event == "launchers.changed" {
			select {
			case changed <- struct{}{}:
			default:
			}
		}
	}
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		return map[string]any{}, nil
	}
	doneHub := make(chan struct{})
	go func() {
		defer close(doneHub)
		_ = hub.Serve(ctx, hubConn)
	}()
	defer func() {
		cancel()
		_ = hubConn.Close()
		_ = nodeConn.Close()
		transport.Close()
		select {
		case <-doneAttach:
		case <-time.After(5 * time.Second):
		}
		select {
		case <-doneHub:
		case <-time.After(5 * time.Second):
		}
	}()

	callCtx, callCancel := context.WithTimeout(ctx, 10*time.Second)
	var bindReply map[string]any
	if err := hub.Call(callCtx, "launchers.list", map[string]any{"cache_only": true}, &bindReply); err != nil {
		callCancel()
		t.Fatalf("bind node with launchers.list: %v", err)
	}
	callCancel()

	runtimeConn := dialRuntimeSocket(t, cfg.RuntimePath)
	defer runtimeConn.Close()
	runtimePeer := rpc.New("partial-runtime", runtimeConn)
	runtimePeer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	}
	go func() { _ = runtimePeer.Serve(ctx, runtimeConn) }()

	hello := map[string]any{
		"runtime":  "acme",
		"agent":    "acme",
		"name":     "Acme Runtime",
		"launcher": "acme-local",
		"launchers": []map[string]any{
			{"name": "acme-local", "agent": "acme", "display_name": "Acme Local"},
		},
		"caps": map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
	}
	callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
	var helloReply map[string]any
	if err := runtimePeer.Call(callCtx, "runtime.hello", hello, &helloReply); err != nil {
		callCancel()
		t.Fatalf("runtime.hello: %v", err)
	}
	callCancel()
	drainChanges(changed)

	for _, cacheOnly := range []bool{false, true} {
		// Forced refresh must still fail when shell discovery fails.
		callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
		var ignored json.RawMessage
		err := hub.Call(callCtx, "launchers.list", map[string]any{"refresh": true, "cache_only": cacheOnly}, &ignored)
		callCancel()
		if err == nil {
			t.Fatalf("cache_only=%v: refresh=true succeeded despite missing login shell", cacheOnly)
		}

		// Ordinary and cold cache-only reads keep the connected runtime overlay and mark partial=true.
		callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
		var raw json.RawMessage
		err = hub.Call(callCtx, "launchers.list", map[string]any{"cache_only": cacheOnly}, &raw)
		callCancel()
		if err != nil {
			t.Fatalf("cache_only=%v: launchers.list returned error with runtime overlay: %v", cacheOnly, err)
		}
		var reply struct {
			Launchers []proto.Launcher `json:"launchers"`
			Partial   bool             `json:"partial"`
		}
		if err := json.Unmarshal(raw, &reply); err != nil {
			t.Fatalf("decode launchers.list reply: %v (%s)", err, raw)
		}
		if findLauncher(reply.Launchers, "acme-local") == nil {
			t.Fatalf("cache_only=%v: missing connected runtime launcher in %s", cacheOnly, raw)
		}
		if !reply.Partial {
			t.Fatalf("cache_only=%v: partial = false, want true when shell discovery did not complete (%s)", cacheOnly, raw)
		}
	}
}
