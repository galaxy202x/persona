//go:build !windows

package planstarttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func readonlyStore(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	url, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return store
}

// Pass state.put and state.load through the manager's record type and PostgreSQL store.
func newStoredPlanNode(t *testing.T, store *db.DB, cwd string, onReq func(context.Context, string, json.RawMessage) (any, error), record func(string, json.RawMessage)) *planTestHarness {
	t.Helper()
	save := func(event string, raw json.RawMessage) {
		if record != nil {
			record(event, raw)
		}
		if event != "state.put" {
			return
		}
		var put struct {
			ID    string         `json:"session_id"`
			State db.NodeSession `json:"state"`
		}
		if err := json.Unmarshal(raw, &put); err != nil {
			t.Error(err)
		} else if err := store.PutNodeSession(context.Background(), "test-box", put.ID, put.State); err != nil {
			t.Error(err)
		}
	}
	load := func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "state.load" {
			rows, err := store.NodeSessions(ctx, "test-box")
			return map[string]any{"sessions": rows}, err
		}
		if onReq != nil {
			return onReq(ctx, method, raw)
		}
		return map[string]any{"ok": true}, nil
	}
	return newPlanTestHarnessWithEvents(t, "2.1.332", cwd, load, save)
}

// The two standalone nodes share only the manager's PostgreSQL store and the working directory.
// The manager also has to read back a stop written by session.close before the node can resume.
func reloadReadonlyClaude(t *testing.T, id string, record func(string, json.RawMessage)) *planTestHarness {
	t.Helper()
	store := readonlyStore(t)
	cwd := t.TempDir()
	if !t.Run("start", func(t *testing.T) {
		h := newStoredPlanNode(t, store, cwd, nil, record)
		h.call(t, "session.start", map[string]any{"session_id": id, "cwd": cwd, "launcher": "claude",
			"permission_mode": proto.ModePlan, "enforce_readonly": true})
		h.herdr.waitResumeArgv(t)
	}) {
		t.FailNow()
	}
	if rows, err := store.NodeSessions(t.Context(), "test-box"); err != nil || rows[id].Launcher != "claude" {
		t.Fatalf("missing Claude state.put: %v", err)
	}
	h := newStoredPlanNode(t, store, cwd, nil, record)
	h.restorePane(t, id)
	return h
}

func (h *planTestHarness) restorePane(t *testing.T, id string) {
	t.Helper()
	h.herdr.mu.Lock()
	h.herdr.started, h.herdr.sessionID = true, id
	h.herdr.mu.Unlock()
	h.call(t, "sessions.list", map[string]any{})
}

func TestReadonlyClaudeAfterRestart(t *testing.T) {
	const id = "13131313-1313-4131-8131-131313131313"
	t.Run("full_access", func(t *testing.T) {
		h := reloadReadonlyClaude(t, id, nil)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		err := h.peer.Call(ctx, "session.modes", map[string]any{"session_id": id, "permission_mode": proto.ModeBypass}, nil)
		if rejected, ok := errors.AsType[*rpc.Error](err); !ok || rejected.Code != proto.CodeModesUnsupported || !strings.Contains(string(rejected.Data), "session_modes_unavailable") {
			t.Fatalf("full access: %v, want a read-only refusal", err)
		}
	})
	checkWrite := func(t *testing.T, h *planTestHarness, sid string) {
		t.Helper()
		if !strings.Contains(h.herdr.lastTypedCommand(), nodeclient.DispatchReadonlyEnv+"=1") {
			t.Error("the new process lost the read-only flag")
		}
		cwd := h.herdr.cwd
		if dec, _ := callPreToolUseHook(t, h.sockDir, sid, cwd, "Write", map[string]any{"file_path": filepath.Join(cwd, "x")}, false); dec != "deny" {
			t.Fatalf("Write without a process hint: %q, want deny", dec)
		}
	}
	t.Run("clear", func(t *testing.T) {
		h := reloadReadonlyClaude(t, id, nil)
		fresh, _ := h.call(t, "session.clear", map[string]any{"session_id": id})["session_id"].(string)
		if fresh == "" || fresh == id {
			t.Fatalf("expected a new session, got %q", fresh)
		}
		checkWrite(t, h, fresh)
	})
	t.Run("close_and_resume", func(t *testing.T) {
		h := reloadReadonlyClaude(t, id, nil)
		dir := filepath.Join(h.home, ".claude", "projects", "-ro-resume")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		line, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u1", "timestamp": time.Now().UTC(), "cwd": h.herdr.cwd,
			"message": map[string]any{"role": "user", "content": "hi"}})
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		h.call(t, "session.close", map[string]any{"session_id": id})
		// The terminal fixture reuses its only pane for the next start.
		h.herdr.mu.Lock()
		closed := h.herdr.closed
		h.herdr.closed, h.herdr.started = false, false
		h.herdr.mu.Unlock()
		if !closed {
			t.Fatal("the old pane was not closed")
		}
		h.call(t, "sessions.list", map[string]any{})
		h.call(t, "session.start", map[string]any{"resume_session_id": id, "launcher": "claude", "cwd": h.herdr.cwd})
		if !strings.Contains(h.herdr.lastTypedCommand(), "--resume "+id) {
			t.Fatal("Claude did not resume the closed session")
		}
		checkWrite(t, h, id)
	})
}

// A runtime can keep its ID but change its advertised family. A generic read-only
// capability alone cannot replace the OS sandbox required by the saved binding.
func TestReadonlyRuntimeAfterRestart(t *testing.T) {
	store := readonlyStore(t)
	const id = "agy-bound"
	var row db.NodeSession
	if err := json.Unmarshal([]byte(`{"launcher":"agy","dispatch_readonly":true,"enforce_readonly_runtime":"agy","enforce_readonly_os_sandbox":true}`), &row); err != nil {
		t.Fatal(err)
	}
	if err := store.PutNodeSession(t.Context(), "test-box", id, row); err != nil {
		t.Fatal(err)
	}
	rows, err := store.NodeSessions(t.Context(), "test-box")
	if err != nil {
		t.Fatal(err)
	}
	state, err := json.Marshal(rows[id])
	if err != nil {
		t.Fatal(err)
	}
	h := newVisitorNodeHarness(t, "", map[string]json.RawMessage{id: state})
	rt := connectRORuntime(t, h, "agy", "reviewbot", "agy", roCaps(true, true, true, true, false))
	rt.notifySession(id, proto.StatusIdle, nil)
	waitROSessionOwnedBy(t, h, id, rt.id)
	raw, err := roSend(t, h, id, "after-restart")
	assertROUnsupported(t, err, raw)
	if got := rt.callCount("session.send"); got != 0 {
		t.Fatalf("runtime without the original sandbox received %d sends", got)
	}
}
