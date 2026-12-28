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

	"github.com/nwverse/persona/server/internal/claudeplugin"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (h *planTestHarness) callError(t *testing.T, method string, params any) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	return h.peer.Call(ctx, method, params, nil)
}

func TestSegmentEpochAfterRestart(t *testing.T) {
	const id = "a1111111-1111-4111-8111-111111111111"
	for _, tc := range []struct {
		name, param string
		epoch       int64
	}{
		{"retired_at_epoch", "segment_epoch", 10},
		{"min_segment_epoch", "superseded_at_epoch", 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, cwd := readonlyStore(t), t.TempDir()
			stale := func(t *testing.T, h *planTestHarness) {
				t.Helper()
				err := h.callError(t, "assistant.segment.restore", map[string]any{"session_id": id, "segment_epoch": tc.epoch - 1})
				if re, ok := errors.AsType[*rpc.Error](err); !ok || re.Code != "conversation_retired" {
					t.Fatalf("restore below %d: got %v, want conversation_retired", tc.epoch, err)
				}
			}
			if !t.Run("before", func(t *testing.T) {
				h := newStoredPlanNode(t, store, cwd, nil, nil)
				h.call(t, "session.start", map[string]any{"session_id": id, "cwd": cwd, "launcher": "claude"})
				h.herdr.waitResumeArgv(t)
				h.call(t, "assistant.segment.retire", map[string]any{"session_id": id, tc.param: tc.epoch})
				stale(t, h)
			}) {
				t.FailNow()
			}
			h := newStoredPlanNode(t, store, cwd, nil, nil)
			h.restorePane(t, id)
			stale(t, h)
			h.call(t, "assistant.segment.restore", map[string]any{"session_id": id, "segment_epoch": tc.epoch})
		})
	}
}

func TestPlanThenAfterRestart(t *testing.T) {
	const id = "c3333333-3333-4333-8333-333333333333"
	store, cwd := readonlyStore(t), t.TempDir()
	check := func(t *testing.T, start bool) {
		t.Helper()
		asked := make(chan proto.Interaction, 1)
		h := newStoredPlanNode(t, store, cwd, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			if method != "interaction.create" {
				return map[string]any{"ok": true}, nil
			}
			var p struct{ Interaction proto.Interaction }
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			asked <- p.Interaction
			// Leave Mode unset so only the saved choice determines the approval.
			return proto.Resolution{Approve: new(true)}, nil
		}, nil)
		if start {
			h.call(t, "session.start", map[string]any{"session_id": id, "cwd": cwd, "launcher": "claude",
				"permission_mode": proto.ModePlan, "plan_then": proto.ModeDefault})
			h.herdr.waitResumeArgv(t)
		} else {
			h.restorePane(t, id)
		}
		raw, _ := json.Marshal(map[string]any{"hook_event_name": "PermissionRequest", "session_id": id, "cwd": cwd,
			"permission_mode": proto.ModePlan, "tool_name": "ExitPlanMode", "tool_input": map[string]string{"plan": "Step 1"}})
		t.Setenv("PERSONA_HOME", h.sockDir)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		out := nodeclient.Hook(ctx, raw, "")
		var reply struct {
			HookSpecificOutput struct {
				Decision struct {
					Behavior           string
					UpdatedPermissions []struct{ Mode string }
				}
			}
		}
		if err := json.Unmarshal(out, &reply); err != nil {
			t.Fatal(err)
		}
		decision := reply.HookSpecificOutput.Decision
		select {
		case ix := <-asked:
			if ix.SessionID != id || ix.Kind != proto.IxPlan || ix.PlanThen != proto.ModeDefault {
				t.Errorf("plan card for %q: kind=%q plan_then=%q, want default", ix.SessionID, ix.Kind, ix.PlanThen)
			}
		default:
			t.Fatal("no plan card")
		}
		if decision.Behavior != "allow" || len(decision.UpdatedPermissions) != 1 || decision.UpdatedPermissions[0].Mode != proto.ModeDefault {
			t.Fatalf("approved plan: %+v, want allow in default mode", decision)
		}
	}
	if t.Run("before", func(t *testing.T) { check(t, true) }) {
		check(t, false)
	}
}

func TestAssistantRestrictionsAfterRestart(t *testing.T) {
	const id = "d4444444-4444-4444-8444-444444444444"
	for _, field := range []string{"is_main", "task_execution"} {
		t.Run(field, func(t *testing.T) {
			store, cwd := readonlyStore(t), t.TempDir()
			outside := filepath.Join(t.TempDir(), "outside.go")
			newNode := func(t *testing.T) *planTestHarness {
				t.Helper()
				h := newStoredPlanNode(t, store, cwd, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
					if method == "assistant.lark" {
						return proto.AssistantLark{WriteBoundary: proto.AssistantWriteBoundary{
							Mode: proto.AssistantWriteEnforce, WritableRoots: []string{cwd},
						}}, nil
					}
					return map[string]any{"ok": true}, nil
				}, nil)
				script := fakeStreamingClaudeScript(t.TempDir())
				if err := os.WriteFile(filepath.Join(h.home, ".local", "bin", "claude"), []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
				return h
			}
			reload := func(t *testing.T) *planTestHarness {
				t.Helper()
				h := newNode(t)
				// Keep the assistant transcript across restarts. A live terminal pane
				// would route session.send to the terminal instead of assistantSend.
				if field == "task_execution" {
					writeRestartTranscript(t, h, sessionexec.AssistantProjectName(h.home), id, cwd)
				}
				h.call(t, "sessions.list", map[string]any{})
				return h
			}
			check := func(t *testing.T, h *planTestHarness, restricted bool) {
				t.Helper()
				if field == "is_main" {
					decision, reason := callPreToolUseHook(t, h.sockDir, id, cwd, "Edit", map[string]any{"file_path": outside}, false)
					if (decision == "deny") != restricted {
						t.Fatalf("outside edit: decision=%q reason=%q, want denied=%v", decision, reason, restricted)
					}
					return
				}
				err := h.callError(t, "session.send", map[string]any{"session_id": id, "cwd": cwd,
					"text": "Continue", "client_msg_id": "model-retry:" + id + ":1:1"})
				if restricted && (err == nil || !strings.Contains(err.Error(), "assistant recovery superseded")) || !restricted && err != nil {
					t.Fatalf("model retry: got %v, want cancelled=%v", err, restricted)
				}
			}
			if !t.Run("before", func(t *testing.T) {
				h := newNode(t)
				h.call(t, "assistant.send", map[string]any{"new_session_id": id, "launcher": "claude", "cwd": cwd, "text": "hello", field: true})
				check(t, h, true)
			}) {
				t.FailNow()
			}
			if !t.Run("after", func(t *testing.T) {
				h := reload(t)
				check(t, h, true)
				h.call(t, "assistant.send", map[string]any{"session_id": id, "launcher": "claude", "cwd": cwd, "text": "ordinary input", field: false})
			}) {
				t.FailNow()
			}
			t.Run("cleared", func(t *testing.T) {
				h := reload(t)
				check(t, h, false)
			})
		})
	}
}

func writeRestartTranscript(t *testing.T, h *planTestHarness, project, id, cwd string) string {
	t.Helper()
	dir := filepath.Join(h.home, ".claude", "projects", project)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".jsonl")
	line, _ := json.Marshal(map[string]any{"type": "user", "sessionId": id, "cwd": cwd, "uuid": "u1", "timestamp": time.Now().UTC(), "message": map[string]string{"role": "user", "content": "hello"}})
	if err := os.WriteFile(path, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A desktop retry can select plan mode after the transcript was created. Stop
// each import at the link opener and retry the same unstamped input without
// repeating the requested mode. Only the node's saved snapshot can supply it.
func TestDesktopImportPlanAfterRestart(t *testing.T) {
	const id = "e5555555-5555-4555-8555-555555555555"
	store, cwd := readonlyStore(t), t.TempDir()
	if err := store.PutNodeSession(t.Context(), "test-box", id, db.NodeSession{Launcher: "claude-desktop", Cwd: cwd}); err != nil {
		t.Fatal(err)
	}
	opened := make(chan string, 1)
	t.Cleanup(desktop.OverrideOpenLinkForTest(func(_ context.Context, link string) error {
		opened <- link
		return errors.New("desktop app is offline")
	}))
	resume := func(t *testing.T, h *planTestHarness, request string) {
		t.Helper()
		path := writeRestartTranscript(t, h, "-project", id, cwd)
		params := map[string]any{"resume_session_id": id, "launcher": "claude-desktop", "cwd": cwd}
		if request != "" {
			params["permission_mode"], params["plan_then"] = request, proto.ModeDefault
		}
		err := h.callError(t, "session.start", params)
		if re, ok := errors.AsType[*rpc.Error](err); !ok || re.Code != "desktop_start_incomplete" {
			t.Fatalf("interrupted desktop import: %v", err)
		}
		select {
		case link := <-opened:
			if link != "claude://resume?session="+id {
				t.Fatalf("opened %q", link)
			}
		default:
			t.Fatal("the transcript never reached the desktop app")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var user struct{ PermissionMode string }
		if err := json.Unmarshal(data, &user); err != nil || user.PermissionMode != proto.ModePlan {
			t.Fatalf("desktop import mode=%q, want %q (error %v)", user.PermissionMode, proto.ModePlan, err)
		}
	}
	if !t.Run("before", func(t *testing.T) {
		h := newStoredPlanNode(t, store, cwd, nil, nil)
		status, _ := json.Marshal(proto.ClaudePlugin{Version: "test", Bundled: "test",
			ConfigDirs: []proto.ClaudePluginDir{{Path: filepath.Join(h.home, ".claude"), State: proto.ClaudePluginInstalled}}})
		if err := os.WriteFile(filepath.Join(h.dir, claudeplugin.StatusFile), status, 0o600); err != nil {
			t.Fatal(err)
		}
		resume(t, h, proto.ModePlan)
		resume(t, h, "")
	}) {
		t.FailNow()
	}
	checkStored := func(t *testing.T, cleared bool) {
		t.Helper()
		rows, err := store.NodeSessions(t.Context(), "test-box")
		if err != nil || rows[id].SegmentRetired != cleared {
			t.Fatalf("missing session snapshot (cleared=%v): %v", cleared, err)
		}
		raw, _ := json.Marshal(rows[id])
		var got map[string]json.RawMessage
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		then, plan := `"default"`, "true"
		if cleared {
			then, plan = `""`, "false"
		}
		if string(got["plan_then"]) != then {
			t.Errorf("plan_then=%s, want %s", got["plan_then"], then)
		}
		if string(got["desktop_import_plan"]) != plan {
			t.Errorf("desktop_import_plan=%s, want %s", got["desktop_import_plan"], plan)
		}
	}
	if !t.Run("after", func(t *testing.T) {
		h := newStoredPlanNode(t, store, cwd, nil, nil)
		resume(t, h, "")
		checkStored(t, false)
		// Continuing the same transcript in an ordinary terminal replaces both
		// the desktop import marker and the post-plan choice in the node snapshot.
		h.call(t, "session.start", map[string]any{"resume_session_id": id, "launcher": "claude",
			"cwd": cwd, "permission_mode": "acceptEdits"})
		h.herdr.waitResumeArgv(t)
	}) {
		t.FailNow()
	}
	t.Run("cleared", func(t *testing.T) {
		// Ask a fresh node to publish its loaded record without changing either plan field.
		h := newStoredPlanNode(t, store, cwd, nil, nil)
		h.restorePane(t, id)
		h.call(t, "assistant.segment.retire", map[string]any{"session_id": id, "segment_epoch": 1})
		checkStored(t, true)
	})
}
