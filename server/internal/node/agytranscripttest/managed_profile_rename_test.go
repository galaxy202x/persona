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

func TestManagedAgyProfileLivePaneRename(t *testing.T) {
	home := newAgyFixtureHome(t, ".gemini/antigravity-cli")
	dir := home.dir
	workDir := filepath.Join(dir, "profiles", "work", ".gemini", "antigravity-cli")
	wrapDir := filepath.Join(dir, "profiles", "wrap", ".gemini", "antigravity-cli")
	otherDir := filepath.Join(dir, "profiles", "other", ".gemini", "antigravity-cli")

	const (
		workRT    = "agy-work"
		wrapRT    = "agy-wrap"
		workPane  = "%agy-rename-work"
		wrapPane  = "%agy-rename-wrap"
		otherPane = "%agy-rename-other"
		workConv  = "11111111-2222-4333-8444-555555555561"
		wrapConv  = "22222222-3333-4444-8555-666666666662"
		otherConv = "33333333-4444-4555-8666-777777777763"
		workSID   = workRT + "-" + workConv
		wrapSID   = "agywrap-" + wrapConv
	)

	for _, p := range []string{
		filepath.Join(workDir, "brain", workConv),
		filepath.Join(wrapDir, "brain", wrapConv),
		filepath.Join(otherDir, "brain", otherConv),
	} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	sock := filepath.Join(dir, "herdr.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	paneAgent := func(paneID, conv string) map[string]any {
		return map[string]any{
			"agent":                   "agy",
			"agent_status":            proto.StatusIdle,
			"pane_id":                 paneID,
			"tab_id":                  "w1:t1",
			"workspace_id":            "w1",
			"cwd":                     dir,
			"terminal_title_stripped": "agy",
			"terminal_title":          "agy",
			"agent_session": map[string]any{
				"kind":   "id",
				"value":  conv,
				"source": "herdr:antigravity_cli",
				"agent":  "agy",
			},
		}
	}
	snapshot := map[string]any{
		"snapshot": map[string]any{
			"workspaces": []any{},
			"tabs":       []any{},
			"panes":      []any{},
			"agents": []any{
				paneAgent(workPane, workConv),
				paneAgent(wrapPane, wrapConv),
				paneAgent(otherPane, otherConv),
			},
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

	at := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	cfg := node.LocalConfig{
		DataDir:     dir,
		AttachPath:  filepath.Join(dir, "attach.sock"),
		HookPath:    filepath.Join(dir, "node.sock"),
		RuntimePath: filepath.Join(dir, "runtime.sock"),
	}
	f := startNodeRPC(t, nodeRPCOptions{
		peerName:    "managed-profile-rename-manager",
		callTimeout: 15 * time.Second,
		serve: func(ctx context.Context, host *node.Node, device net.Conn) error {
			return node.ServeStandalone(ctx, host, cfg, device, device)
		},
	})

	workConn := dialFakeRuntime(t, cfg.RuntimePath, "managed-agy-work",
		map[string]any{
			"runtime":  workRT,
			"agent":    "agy",
			"data_dir": workDir,
			"caps":     map[string]any{"send": true, "rename": true},
		},
		[]any{
			map[string]any{
				"session_id":         workSID,
				"agent":              "agy",
				"source_instance_id": workRT,
				"cwd":                dir,
				"status":             "idle",
				"title":              "Initial work title",
				"updated_at":         at,
			},
		},
		nil,
	)

	wrapConn := dialFakeRuntime(t, cfg.RuntimePath, "custom-prefix-agy-wrap",
		map[string]any{
			"runtime":  wrapRT,
			"agent":    "agy",
			"data_dir": wrapDir,
			"caps":     map[string]any{"send": true, "rename": true},
		},
		[]any{
			map[string]any{
				"session_id":         wrapSID,
				"agent":              "agy",
				"source_instance_id": wrapRT,
				"cwd":                dir,
				"status":             "idle",
				"title":              "Initial wrap title",
				"updated_at":         at,
			},
		},
		nil,
	)

	// Remote runtime advertising rename must never match a local pane.
	dialFakeRuntime(t, cfg.RuntimePath, "remote-agy-rename",
		map[string]any{
			"runtime":  "agy-remote",
			"agent":    "agy",
			"data_dir": otherDir,
			"caps":     map[string]any{"send": true, "rename": true, "remote_agent": true},
		},
		[]any{
			map[string]any{
				"session_id":         "agy-remote-" + otherConv,
				"agent":              "agy",
				"source_instance_id": "agy-remote",
				"cwd":                dir,
				"status":             "idle",
				"updated_at":         at,
			},
		},
		nil,
	)

	listByPane := func() map[string]proto.Session {
		t.Helper()
		var out struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := f.call("sessions.list", struct{}{}, &out); err != nil {
			t.Fatalf("sessions.list: %v", err)
		}
		byPane := make(map[string]proto.Session, len(out.Sessions))
		for _, s := range out.Sessions {
			if s.PaneID != "" {
				byPane[s.PaneID] = s
			}
		}
		return byPane
	}

	byPane := listByPane()
	workRow, ok := byPane[workPane]
	if !ok {
		t.Fatalf("work pane %q missing from sessions.list", workPane)
	}
	if workRow.Capabilities == nil || workRow.Capabilities.Rename == nil || !*workRow.Capabilities.Rename {
		t.Fatalf("work pane Capabilities.Rename = %+v, want true", workRow.Capabilities)
	}
	wrapRow, ok := byPane[wrapPane]
	if !ok {
		t.Fatalf("wrap pane %q missing from sessions.list", wrapPane)
	}
	if wrapRow.Capabilities == nil || wrapRow.Capabilities.Rename == nil || !*wrapRow.Capabilities.Rename {
		t.Fatalf("wrap pane Capabilities.Rename = %+v, want true", wrapRow.Capabilities)
	}
	otherRow, ok := byPane[otherPane]
	if !ok {
		t.Fatalf("other pane %q missing from sessions.list", otherPane)
	}
	if otherRow.Capabilities != nil && otherRow.Capabilities.Rename != nil && *otherRow.Capabilities.Rename {
		t.Fatalf("other pane unexpectedly received Rename capability from remote/unmatched runtime: %+v", otherRow.Capabilities)
	}

	// Rename managed profile pane.
	var renameOut map[string]any
	if err := f.call("session.rename", map[string]any{"session_id": workRow.SessionID, "title": "  Work Title  "}, &renameOut); err != nil {
		t.Fatalf("session.rename(work): %v", err)
	}
	workConn.mu.Lock()
	workCalls := append([]json.RawMessage(nil), workConn.calls["session.rename"]...)
	workConn.mu.Unlock()
	if len(workCalls) != 1 {
		t.Fatalf("work companion session.rename calls = %d, want 1", len(workCalls))
	}
	var workSent struct {
		SessionID string `json:"session_id"`
		Title     string `json:"title"`
	}
	if err := json.Unmarshal(workCalls[0], &workSent); err != nil {
		t.Fatal(err)
	}
	if workSent.SessionID != workSID || workSent.Title != "Work Title" {
		t.Fatalf("work session.rename params = %+v, want session_id=%q title=%q", workSent, workSID, "Work Title")
	}

	// Rename custom-prefix profile pane.
	if err := f.call("session.rename", map[string]any{"session_id": wrapRow.SessionID, "title": "Wrap Title"}, &renameOut); err != nil {
		t.Fatalf("session.rename(wrap): %v", err)
	}
	wrapConn.mu.Lock()
	wrapCalls := append([]json.RawMessage(nil), wrapConn.calls["session.rename"]...)
	wrapConn.mu.Unlock()
	if len(wrapCalls) != 1 {
		t.Fatalf("wrap companion session.rename calls = %d, want 1", len(wrapCalls))
	}
	var wrapSent struct {
		SessionID string `json:"session_id"`
		Title     string `json:"title"`
	}
	if err := json.Unmarshal(wrapCalls[0], &wrapSent); err != nil {
		t.Fatal(err)
	}
	if wrapSent.SessionID != wrapSID || wrapSent.Title != "Wrap Title" {
		t.Fatalf("wrap session.rename params = %+v, want session_id=%q title=%q", wrapSent, wrapSID, "Wrap Title")
	}

	// Unmatched/remote-only pane rename must fail.
	if err := f.call("session.rename", map[string]any{"session_id": otherRow.SessionID, "title": "Should Fail"}, &renameOut); err == nil {
		t.Fatal("session.rename(other) unexpectedly succeeded without a local companion")
	}

	// Immediately after rename, sessions.list reflects the updated manual titles from the managed/custom-prefix companions.
	after := listByPane()
	if r := after[workPane]; r.Title != "Work Title" || !r.TitleManual || r.TitleSource != proto.TitleSourceManual {
		t.Fatalf("renamed work pane = (%q, manual=%v, source=%q), want (Work Title, true, manual)", r.Title, r.TitleManual, r.TitleSource)
	}
	if r := after[wrapPane]; r.Title != "Wrap Title" || !r.TitleManual || r.TitleSource != proto.TitleSourceManual {
		t.Fatalf("renamed wrap pane = (%q, manual=%v, source=%q), want (Wrap Title, true, manual)", r.Title, r.TitleManual, r.TitleSource)
	}
}
