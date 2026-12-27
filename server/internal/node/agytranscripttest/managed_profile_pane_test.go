//go:build !windows

package agytranscripttest_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestManagedAgyProfileIdleCompactPaneMergeAndOrcaSubagent(t *testing.T) {
	home := newAgyFixtureHome(t, ".gemini/antigravity-cli")
	dir := home.dir
	profileDir := filepath.Join(dir, "profiles", "work", ".gemini", "antigravity-cli")

	const (
		rtID        = "agy-work"
		paneID      = "%agy-managed-pane"
		paneConv    = "11111111-2222-4333-8444-555555555571"
		paneCompSID = rtID + "-" + paneConv
		compactConv = "22222222-3333-4444-8555-666666666672"
		compactSID  = rtID + "-" + compactConv
		subConv     = "33333333-4444-4555-8666-777777777773"
		subSID      = rtID + "-" + subConv
		remCompSID  = "agy-remote-44444444-5555-4666-8777-888888888874"
		remSubSID   = "agy-remote-55555555-6666-4777-8888-999999999975"
	)

	// Create the pane conversation brain dir under the managed profile data dir only (not default agyDir).
	if err := os.MkdirAll(filepath.Join(profileDir, "brain", paneConv), 0o700); err != nil {
		t.Fatal(err)
	}

	// Serve a minimal herdr snapshot reporting a live agy pane running paneConv.
	sock := filepath.Join(dir, "herdr.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := map[string]any{
		"snapshot": map[string]any{
			"workspaces": []any{},
			"tabs":       []any{},
			"panes":      []any{},
			"agents": []any{map[string]any{
				"agent":                   "agy",
				"agent_status":            proto.StatusWorking,
				"pane_id":                 paneID,
				"tab_id":                  "w1:t1",
				"workspace_id":            "w1",
				"cwd":                     dir,
				"terminal_title_stripped": "agy",
				"terminal_title":          "agy",
				"agent_session": map[string]any{
					"kind":   "id",
					"value":  paneConv,
					"source": "herdr:antigravity_cli",
					"agent":  "agy",
				},
			}},
		},
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					ID     any    `json:"id"`
					Method string `json:"method"`
				}
				if json.Unmarshal(line, &req) != nil {
					return
				}
				var result any = map[string]any{}
				if req.Method == "session.snapshot" {
					result = snapshot
				}
				b, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
				_, _ = conn.Write(append(b, '\n'))
			}(c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})

	at := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ts := func(sec int) string { return at.Add(time.Duration(sec) * time.Second).Format(time.RFC3339) }

	cfg := node.LocalConfig{
		DataDir:     dir,
		AttachPath:  filepath.Join(dir, "attach.sock"),
		HookPath:    filepath.Join(dir, "node.sock"),
		RuntimePath: filepath.Join(dir, "runtime.sock"),
	}
	f := startNodeRPC(t, nodeRPCOptions{
		peerName:    "managed-profile-pane-manager",
		callTimeout: 15 * time.Second,
		onRequest: func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "state.load" {
				return map[string]any{
					"sessions": map[string]any{
						compactSID: map[string]any{
							"launcher": rtID,
							"cwd":      dir,
						},
						remCompSID: map[string]any{
							"launcher":     "agy-remote",
							"cwd":          dir,
							"remote_agent": true,
						},
					},
				}, nil
			}
			return struct{}{}, nil
		},
		serve: func(ctx context.Context, host *node.Node, device net.Conn) error {
			return node.ServeStandalone(ctx, host, cfg, device, device)
		},
	})

	dialFakeRuntime(t, cfg.RuntimePath, "managed-agy-work",
		map[string]any{
			"runtime":  rtID,
			"agent":    "agy",
			"data_dir": profileDir,
			"caps":     map[string]any{"send": true},
		},
		[]any{
			map[string]any{
				"session_id":         paneCompSID,
				"agent":              "agy",
				"source_instance_id": rtID,
				"cwd":                dir,
				"status":             "working",
				"model":              "gemini-managed",
				"last_text":          "Managed preview line",
				"plan": map[string]any{
					"done":    1,
					"total":   3,
					"current": "Verify managed pane",
					"at":      ts(1),
				},
				"agy_pane_background": []map[string]any{
					{"id": paneConv + "/bg-1", "kind": "shell", "command": "make watch"},
				},
				"updated_at": ts(2),
			},
			map[string]any{
				"session_id":         compactSID,
				"agent":              "agy",
				"source_instance_id": rtID,
				"cwd":                dir,
				"status":             "idle",
				"context_tokens":     90000,
				"context_window":     100000,
				"capabilities": map[string]any{
					"send":                 true,
					"idle_compact_if_full": true,
				},
				"updated_at": ts(3),
			},
			map[string]any{
				"session_id":         subSID,
				"agent":              "agy",
				"source_instance_id": rtID,
				"cwd":                dir,
				"status":             "working",
				"is_subagent":        true,
				"updated_at":         ts(4),
			},
		},
		nil,
	)

	dialFakeRuntime(t, cfg.RuntimePath, "remote-agy",
		map[string]any{
			"runtime": "agy-remote",
			"agent":   "agy",
			"caps":    map[string]any{"send": true, "remote_agent": true},
		},
		[]any{
			map[string]any{
				"session_id":         remCompSID,
				"agent":              "agy",
				"source_instance_id": "agy-remote",
				"cwd":                dir,
				"status":             "idle",
				"context_tokens":     90000,
				"context_window":     100000,
				"capabilities": map[string]any{
					"send":                 true,
					"idle_compact_if_full": true,
				},
				"updated_at": ts(3),
			},
			map[string]any{
				"session_id":         remSubSID,
				"agent":              "agy",
				"source_instance_id": "agy-remote",
				"cwd":                dir,
				"status":             "working",
				"is_subagent":        true,
				"updated_at":         ts(4),
			},
		},
		nil,
	)

	var out struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := f.call("sessions.list", struct{}{}, &out); err != nil {
		t.Fatalf("sessions.list: %v", err)
	}
	rows := make(map[string]proto.Session, len(out.Sessions))
	var pane proto.Session
	var foundPane bool
	for _, s := range out.Sessions {
		rows[s.SessionID] = s
		if s.PaneID == paneID {
			pane = s
			foundPane = true
		}
	}

	// 1. Live herdr pane running a managed profile suppresses the duplicate companion row and merges its companion metadata.
	if _, dup := rows[paneCompSID]; dup {
		t.Fatalf("companion row %q was not suppressed by live managed pane %q", paneCompSID, paneID)
	}
	if !foundPane {
		t.Fatalf("live pane %q missing from sessions.list: %+v", paneID, out.Sessions)
	}
	if pane.Model != "gemini-managed" {
		t.Fatalf("pane.Model = %q, want %q", pane.Model, "gemini-managed")
	}
	if pane.Plan == nil || pane.Plan.Current != "Verify managed pane" || pane.Plan.Done != 1 || pane.Plan.Total != 3 {
		t.Fatalf("pane.Plan = %+v, want managed companion plan", pane.Plan)
	}
	if len(pane.Background) != 1 || pane.Background[0].Command != "make watch" {
		t.Fatalf("pane.Background = %+v, want 1 agy_pane_background task", pane.Background)
	}
	if pane.LastText != "Managed preview line" {
		t.Fatalf("pane.LastText = %q, want %q", pane.LastText, "Managed preview line")
	}

	// 2. Standalone idle session on managed profile keeps IdleCompactIfFull; remote session strips it.
	compact, ok := rows[compactSID]
	if !ok {
		t.Fatalf("managed compact session %q missing from sessions.list", compactSID)
	}
	if compact.Capabilities == nil || !compact.Capabilities.IdleCompactIfFull {
		t.Fatalf("managed compact session IdleCompactIfFull = false, want true: %+v", compact.Capabilities)
	}
	if remCompact, ok := rows[remCompSID]; !ok {
		t.Fatalf("remote compact session %q missing from sessions.list", remCompSID)
	} else if remCompact.Capabilities != nil && remCompact.Capabilities.IdleCompactIfFull {
		t.Fatalf("remote session unexpectedly retained IdleCompactIfFull: %+v", remCompact.Capabilities)
	}

	// 3. Working Orca subagent on managed profile is recognized by orcaDispatchedRow (AgentIntroduced=true, IsSubagent=true);
	// remote subagent is not treated as a local managed Orca worker.
	sub, ok := rows[subSID]
	if !ok {
		t.Fatalf("managed subagent session %q missing from sessions.list", subSID)
	}
	if !sub.AgentIntroduced() || !sub.IsSubagent {
		t.Fatalf("managed Orca subagent = (AgentIntroduced=%v, IsSubagent=%v), want (true, true)", sub.AgentIntroduced(), sub.IsSubagent)
	}
	if remSub, ok := rows[remSubSID]; !ok {
		t.Fatalf("remote subagent session %q missing from sessions.list", remSubSID)
	} else if remSub.AgentIntroduced() {
		t.Fatalf("remote subagent unexpectedly treated as local Orca worker: (AgentIntroduced=%v, IsSubagent=%v)", remSub.AgentIntroduced(), remSub.IsSubagent)
	}
}
