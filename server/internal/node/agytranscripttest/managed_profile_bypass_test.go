//go:build !windows

package agytranscripttest_test

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestManagedAgyProfileAssistantBashBypassAutoAllowsWithStaleRowMode(t *testing.T) {
	home := newAgyFixtureHome(t, ".gemini/antigravity-cli")
	dir := home.dir
	profileDir := filepath.Join(dir, "profiles", "work", ".gemini", "antigravity-cli")

	const (
		rtID    = "agy-work"
		conv    = "55555555-6666-4777-8888-999999999901"
		sid     = rtID + "-" + conv
		defConv = "77777777-8888-4999-8aaa-bbbbbbbbbb03"
		defSID  = rtID + "-" + defConv
		remConv = "66666666-7777-4888-8999-aaaaaaaaaa02"
		remSID  = "agy-remote-" + remConv
	)

	var mu sync.Mutex
	var asked []string

	cfg := node.LocalConfig{
		DataDir:     dir,
		AttachPath:  filepath.Join(dir, "attach.sock"),
		HookPath:    filepath.Join(dir, "node.sock"),
		RuntimePath: filepath.Join(dir, "runtime.sock"),
	}
	startNodeRPC(t, nodeRPCOptions{
		peerName:    "managed-bypass-manager",
		callTimeout: 15 * time.Second,
		onRequest: func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case "state.load":
				return map[string]any{
					"sessions": map[string]any{
						sid: map[string]any{
							"launcher":          rtID,
							"cwd":               dir,
							"runtime_assistant": true,
							"is_main":           true,
							"app_mode":          proto.ModeBypass,
						},
						defSID: map[string]any{
							"launcher":          rtID,
							"cwd":               dir,
							"runtime_assistant": true,
							"is_main":           true,
							"app_mode":          proto.ModeDefault,
						},
						remSID: map[string]any{
							"launcher":          "agy-remote",
							"cwd":               dir,
							"runtime_assistant": true,
							"is_main":           true,
							"remote_agent":      true,
							"app_mode":          proto.ModeBypass,
						},
					},
				}, nil
			case "interaction.create", "interaction.ask", "ask":
				mu.Lock()
				asked = append(asked, method)
				mu.Unlock()
				return proto.Resolution{Dismiss: true}, nil
			default:
				return struct{}{}, nil
			}
		},
		serve: func(ctx context.Context, host *node.Node, device net.Conn) error {
			return node.ServeStandalone(ctx, host, cfg, device, device)
		},
	})

	// Managed local Antigravity profile: node state is bypassPermissions, while inventory row lags at default.
	managed := dialFakeRuntime(t, cfg.RuntimePath, "managed-agy-work",
		map[string]any{
			"runtime":  rtID,
			"agent":    "agy",
			"data_dir": profileDir,
			"caps": map[string]any{
				"send":                  true,
				"assistant":             true,
				"assistant_environment": true,
			},
		},
		[]any{
			map[string]any{
				"session_id":         sid,
				"agent":              "agy",
				"source_instance_id": rtID,
				"cwd":                dir,
				"status":             "working",
				"permission_mode":    proto.ModeDefault,
			},
			map[string]any{
				"session_id":         defSID,
				"agent":              "agy",
				"source_instance_id": rtID,
				"cwd":                dir,
				"status":             "working",
				"permission_mode":    proto.ModeDefault,
			},
		},
		nil,
	)

	// Remote Antigravity runtime must NOT inherit local bypass requestMode override.
	remote := dialFakeRuntime(t, cfg.RuntimePath, "remote-agy",
		map[string]any{
			"runtime": "agy-remote",
			"agent":   "agy",
			"caps": map[string]any{
				"send":                  true,
				"assistant":             true,
				"assistant_environment": true,
				"remote_agent":          true,
			},
		},
		[]any{
			map[string]any{
				"session_id":         remSID,
				"agent":              "agy",
				"source_instance_id": "agy-remote",
				"cwd":                dir,
				"status":             "working",
				"permission_mode":    proto.ModeDefault,
			},
		},
		nil,
	)

	askBash := func(fc *fakeRuntimeConn, sessionID, reqMode string) proto.Resolution {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var res proto.Resolution
		err := fc.peer.Call(ctx, "interaction.create", map[string]any{
			"interaction": map[string]any{
				"session_id":      sessionID,
				"kind":            proto.IxPermission,
				"tool_name":       "Bash",
				"tool_input":      map[string]any{"command": "echo hello"},
				"cwd":             dir,
				"permission_mode": reqMode,
			},
		}, &res)
		if err != nil {
			t.Fatalf("interaction.create (%s): %v", sessionID, err)
		}
		return res
	}

	res := askBash(managed, sid, proto.ModeBypass)
	if res.Allow == nil || !*res.Allow || res.Dismiss {
		t.Fatalf("managed agy profile Bash in bypassPermissions was not auto-allowed: %+v", res)
	}
	mu.Lock()
	managedAsked := len(asked)
	mu.Unlock()
	if managedAsked != 0 {
		t.Fatalf("managed agy profile emitted %d unexpected approval cards: %v", managedAsked, asked)
	}

	// Negative check 1: managed agy profile still requires approval when node state is default (not bypassPermissions).
	defRes := askBash(managed, defSID, proto.ModeBypass)
	if defRes.Allow != nil && *defRes.Allow {
		t.Fatalf("managed agy profile in default node mode unexpectedly auto-allowed: %+v", defRes)
	}

	// Negative check 2: remote agy runtime with stale default row does not use requestMode override.
	remRes := askBash(remote, remSID, proto.ModeBypass)
	if remRes.Allow != nil && *remRes.Allow {
		t.Fatalf("remote agy runtime unexpectedly auto-allowed despite stale default row: %+v", remRes)
	}
}
