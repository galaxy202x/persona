package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type rolePermEnv struct {
	svc *assistant.Service
	hub *roleBoundaryHub
	st  *roleBoundaryStore
}

func newRolePermEnv(t *testing.T, globalTier string, roles map[string]assistantwire.ModelTier, sessions []proto.Session) *rolePermEnv {
	t.Helper()
	ctx := context.Background()
	hub := &roleBoundaryHub{boundaryCapable: true, startCh: make(chan struct{}, 16)}
	if len(sessions) == 0 {
		sessions = []proto.Session{{
			SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
			Cwd: "/home/server/.persona/assistant", PermissionMode: globalTier,
		}}
	}
	hub.setSessions(sessions)
	mem := &platformtest.MemStore{}
	on, off := true, false
	if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off,
		PermissionTier: globalTier, DefaultPermissionMode: globalTier,
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
		Revision: 1, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: roles}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "test"}); err != nil {
		t.Fatal(err)
	}
	st := newRoleBoundaryStore(mem)
	svc := assistant.New(assistant.Options{
		Hub: hub, Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return st },
		Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant",
	})
	return &rolePermEnv{svc: svc, hub: hub, st: st}
}

func (e *rolePermEnv) planAndStart(t *testing.T, conv string, task map[string]any) {
	t.Helper()
	ctx := context.Background()
	args, _ := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
	res := e.svc.Tool(ctx, assistant.ToolCall{
		Name: "task_plan", MachineID: "server", SessionID: conv, Arguments: args,
	})
	if res.IsError {
		t.Fatalf("task_plan failed: %s", toolResultText(res))
	}
	planID := rpPlanIDRe.FindString(toolResultText(res))
	if planID == "" {
		t.Fatalf("missing plan id in output: %s", toolResultText(res))
	}
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
	startReq.Header.Set(assistantwire.ManagerHeader, "assistant")
	startReq.Header.Set(assistantwire.RoleHeader, "full")
	sw := httptest.NewRecorder()
	e.svc.ServeHTTP(sw, startReq)
}

func (e *rolePermEnv) reportStageDone(t *testing.T, sessionID string, body map[string]any) {
	t.Helper()
	rawArgs, _ := json.Marshal(body)
	mcpReq, _ := json.Marshal(map[string]any{
		"session_id": sessionID, "name": "report_to_supervisor",
		"args": json.RawMessage(rawArgs), "assistant": false,
	})
	rawOut, handled, err := e.svc.NodeRequest(context.Background(), "box", "mcp.call", mcpReq)
	if err != nil || !handled {
		t.Fatalf("report_to_supervisor failed: handled=%t err=%v", handled, err)
	}
	if repRes, ok := rawOut.(proto.ToolResult); !ok || repRes.IsError {
		t.Fatalf("report_to_supervisor error: %#v", rawOut)
	}
}

func TestRolePipelineWritableStageInheritsGlobalFullAccess(t *testing.T) {
	roles := map[string]assistantwire.ModelTier{
		"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
		"dev":         {Launcher: "claude", DisplayName: "Developer"},
		"review":      {Launcher: "claude", DisplayName: "Reviewer", Readonly: true},
	}
	env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)

	env.planAndStart(t, "conv1", map[string]any{
		"title": "Full access pipeline", "readonly": false, "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none",
		"why": "box has the repo", "user_requested": true,
		"prompt": "Investigate, implement, and review.", "done_when": []string{"Fixed and reviewed"},
		"role_pipeline": map[string]any{
			"enabled": true,
			"stages": []map[string]any{
				{"role": "@codeinsight", "prompt": "Investigate the bug.", "readonly": true},
				{"role": "@dev", "prompt": "Implement the fix."},
				{"role": "@review", "prompt": "Review the fix.", "readonly": true},
			},
		},
	})

	// Stage 0 (readonly) must stay enforce_readonly even under global Full access.
	env.hub.waitStarts(t, 1)
	waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
	s0 := env.hub.startAt(0)
	if s0["enforce_readonly"] != true {
		t.Fatalf("stage 0 readonly params = %+v, want enforce_readonly=true", s0)
	}

	// Handoff Stage 0 (readonly) -> Stage 1 (writable @dev) must inherit global Full access (bypassPermissions),
	// not downgrade to workspace/acceptEdits.
	env.reportStageDone(t, "rp-sess-1", map[string]any{
		"kind": "done", "text": "Root cause found.", "artifact_ref": "findings.md", "findings": []string{},
	})
	env.hub.waitStarts(t, 2)
	waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
	s1 := env.hub.startAt(1)
	if s1["permission_mode"] != proto.ModeBypass || s1["readonly"] == true || s1["enforce_readonly"] == true {
		t.Fatalf("stage 1 writable params = %+v, want permission_mode=bypassPermissions without readonly", s1)
	}

	// Handoff Stage 1 (writable) -> Stage 2 (readonly @review) must stay strictly enforce_readonly.
	head := strings.Repeat("b", 40)
	env.reportStageDone(t, "rp-sess-2", map[string]any{
		"kind": "done", "text": "Fix implemented.", "head": head, "findings": []string{},
	})
	env.hub.waitStarts(t, 3)
	waitLinkedSession(t, env.svc, env.hub, "rp-sess-3")
	s2 := env.hub.startAt(2)
	if s2["enforce_readonly"] != true || s2["permission_mode"] != proto.ModePlan {
		t.Fatalf("stage 2 readonly params = %+v, want enforce_readonly=true permission_mode=plan", s2)
	}
}

func TestRolePipelineWritableStageRespectsExplicitRestrictionsAndLowerTiers(t *testing.T) {
	t.Run("explicit workspace capability on plan stays acceptEdits under global full access", func(t *testing.T) {
		roles := map[string]assistantwire.ModelTier{
			"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
			"dev":         {Launcher: "claude", DisplayName: "Developer"},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		env.planAndStart(t, "conv1", map[string]any{
			"title": "Workspace narrowed pipeline", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none", "capability": "workspace",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Narrowed edit.", "done_when": []string{"Updated"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Read first.", "readonly": true},
					{"role": "@dev", "prompt": "Edit with workspace cap."},
				},
			},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		env.reportStageDone(t, "rp-sess-1", map[string]any{
			"kind": "done", "text": "Read done.", "artifact_ref": "notes.md", "findings": []string{},
		})
		env.hub.waitStarts(t, 2)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("explicit workspace pipeline stage 1 permission_mode = %v, want acceptEdits (params=%+v)", s1["permission_mode"], s1)
		}
	})

	t.Run("explicit role PermissionMode is not escalated by global full access", func(t *testing.T) {
		roles := map[string]assistantwire.ModelTier{
			"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
			"dev":         {Launcher: "claude", DisplayName: "Developer", PermissionMode: string(proto.DriverPermissionModeAcceptEdits)},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		env.planAndStart(t, "conv1", map[string]any{
			"title": "Role-capped pipeline", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Respect role mode.", "done_when": []string{"Updated"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Read first.", "readonly": true},
					{"role": "@dev", "prompt": "Edit with role cap."},
				},
			},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		env.reportStageDone(t, "rp-sess-1", map[string]any{
			"kind": "done", "text": "Read done.", "artifact_ref": "notes.md", "findings": []string{},
		})
		env.hub.waitStarts(t, 2)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("role-capped stage 1 permission_mode = %v, want acceptEdits (params=%+v)", s1["permission_mode"], s1)
		}
	})

	t.Run("non-full global tier never escalates writable stage to bypassPermissions", func(t *testing.T) {
		roles := map[string]assistantwire.ModelTier{
			"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
			"dev":         {Launcher: "claude", DisplayName: "Developer"},
		}
		env := newRolePermEnv(t, dispatchcap.TierAcceptEdits, roles, nil)
		env.planAndStart(t, "conv1", map[string]any{
			"title": "AcceptEdits tier pipeline", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Keep tier.", "done_when": []string{"Updated"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Read first.", "readonly": true},
					{"role": "@dev", "prompt": "Edit under acceptEdits tier."},
				},
			},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		env.reportStageDone(t, "rp-sess-1", map[string]any{
			"kind": "done", "text": "Read done.", "artifact_ref": "notes.md", "findings": []string{},
		})
		env.hub.waitStarts(t, 2)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] == proto.ModeBypass {
			t.Fatalf("non-full global tier escalated stage 1 to bypassPermissions: %+v", s1)
		}
		if s1["permission_mode"] != string(proto.DriverPermissionModeAcceptEdits) {
			t.Fatalf("acceptEdits tier stage 1 permission_mode = %v, want acceptEdits (params=%+v)", s1["permission_mode"], s1)
		}
	})

	t.Run("rework after review preserves inherited full access without downgrading to acceptEdits", func(t *testing.T) {
		roles := map[string]assistantwire.ModelTier{
			"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
			"dev":         {Launcher: "claude", DisplayName: "Developer"},
			"review":      {Launcher: "claude", DisplayName: "Reviewer", Readonly: true},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, nil)
		env.planAndStart(t, "conv1", map[string]any{
			"title": "Rework full access pipeline", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Investigate, fix, review, rework.", "done_when": []string{"All checks pass"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Investigate.", "readonly": true},
					{"role": "@dev", "prompt": "Implement."},
					{"role": "@review", "prompt": "Review.", "readonly": true},
				},
			},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		env.reportStageDone(t, "rp-sess-1", map[string]any{
			"kind": "done", "text": "Found root cause.", "artifact_ref": "findings.md", "findings": []string{},
		})
		env.hub.waitStarts(t, 2)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
		head := strings.Repeat("c", 40)
		env.reportStageDone(t, "rp-sess-2", map[string]any{
			"kind": "done", "text": "Implemented.", "head": head, "findings": []string{},
		})
		env.hub.waitStarts(t, 3)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-3")
		// Reviewer requests changes -> rework back to Stage 1 (@dev).
		env.reportStageDone(t, "rp-sess-3", map[string]any{
			"kind": "done", "text": "Needs cleanup.", "head": head, "verdict": assistantwire.RoleVerdictChanges,
			"findings": []map[string]any{{"id": "f1", "summary": "Fix edge case", "next": "Handle nil input", "source": "review"}},
		})
		env.hub.waitStarts(t, 4)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-4")
		sRework := env.hub.startAt(3)
		if sRework["permission_mode"] != proto.ModeBypass || sRework["enforce_readonly"] == true {
			t.Fatalf("rework writer params = %+v, want permission_mode=bypassPermissions", sRework)
		}
	})

	t.Run("guest/meeting conversation never escalates writable stage under global full access", func(t *testing.T) {
		roles := map[string]assistantwire.ModelTier{
			"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
			"dev":         {Launcher: "claude", DisplayName: "Developer"},
		}
		sessions := []proto.Session{
			{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess},
			{SessionID: "guest-conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant", Origin: assistant.OriginMeeting, PermissionMode: dispatchcap.TierFullAccess},
		}
		env := newRolePermEnv(t, dispatchcap.TierFullAccess, roles, sessions)
		env.planAndStart(t, "guest-conv", map[string]any{
			"title": "Guest pipeline", "readonly": false, "role": "worker",
			"machine": "box", "cwd": "/code/app", "workspace": "none",
			"why": "box has the repo", "user_requested": true,
			"prompt": "Guest request.", "done_when": []string{"Done"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Investigate.", "readonly": true},
					{"role": "@dev", "prompt": "Implement."},
				},
			},
		})
		env.hub.waitStarts(t, 1)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-1")
		env.reportStageDone(t, "rp-sess-1", map[string]any{
			"kind": "done", "text": "Read done.", "artifact_ref": "notes.md", "findings": []string{},
		})
		env.hub.waitStarts(t, 2)
		waitLinkedSession(t, env.svc, env.hub, "rp-sess-2")
		s1 := env.hub.startAt(1)
		if s1["permission_mode"] == proto.ModeBypass {
			t.Fatalf("guest/meeting conversation escalated stage 1 to bypassPermissions: %+v", s1)
		}
	})
}

type disableRolesAfterPipelineCreateStore struct {
	*roleBoundaryStore
	once      sync.Once
	triggered bool
	disable   func()
}

func (s *disableRolesAfterPipelineCreateStore) PutTodoRolePipeline(ctx context.Context, id string, pipeline json.RawMessage, expected int64, at time.Time) (*db.TodoRolePipelineRow, error) {
	row, err := s.roleBoundaryStore.PutTodoRolePipeline(ctx, id, pipeline, expected, at)
	if err == nil && s.disable != nil {
		s.once.Do(func() {
			s.triggered = true
			s.disable()
		})
	}
	return row, err
}

// Regression for #42506 P2: when collaboration_roles is turned off after the Stage 0 pipeline document is created
// and before startPlanWithReleaseOptions prepares the preserved Stage 0 launch, admission must not re-read a nil
// pipeline and panic; it reuses the created pipeline document and renders Stage 0 cleanly.
func TestRolePipelineInitialStageDoesNotPanicWhenCollaborationRolesDisabledBeforeStart(t *testing.T) {
	ctx := context.Background()
	roles := map[string]assistantwire.ModelTier{
		"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
		"dev":         {Launcher: "claude", DisplayName: "Developer"},
	}
	hub := &roleBoundaryHub{boundaryCapable: true, startCh: make(chan struct{}, 16)}
	hub.setSessions([]proto.Session{{
		SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
		Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess,
	}})
	mem := &platformtest.MemStore{}
	on, off := true, false
	if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off,
		PermissionTier: dispatchcap.TierFullAccess, DefaultPermissionMode: dispatchcap.TierFullAccess,
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
		Revision: 1, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: roles}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "test"}); err != nil {
		t.Fatal(err)
	}
	baseStore := newRoleBoundaryStore(mem)
	hookStore := &disableRolesAfterPipelineCreateStore{roleBoundaryStore: baseStore}
	svc := assistant.New(assistant.Options{
		Hub: hub, Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return hookStore },
		Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant",
	})
	// Turn off collaboration_roles immediately after PutTodoRolePipeline succeeds (after Stage 0 creation, before L711).
	hookStore.disable = func() {
		if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
			MachineID: "server", Main: "conv1", CollaborationRoles: &off, PromptDirect: &off,
			PermissionTier: dispatchcap.TierFullAccess, DefaultPermissionMode: dispatchcap.TierFullAccess,
		}); err != nil {
			t.Errorf("disable collaboration_roles: %v", err)
		}
		req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/settings", strings.NewReader(`{"collaboration_roles":false}`))
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		req.Header.Set(assistantwire.RoleHeader, "full")
		svc.ServeHTTP(httptest.NewRecorder(), req)
	}

	env := &rolePermEnv{svc: svc, hub: hub, st: baseStore}
	env.planAndStart(t, "conv1", map[string]any{
		"title": "Toggle off mid-start", "readonly": false, "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none",
		"why": "box has the repo", "user_requested": true,
		"prompt": "Investigate then fix.", "done_when": []string{"Fixed"},
		"role_pipeline": map[string]any{
			"enabled": true,
			"stages": []map[string]any{
				{"role": "@codeinsight", "prompt": "Investigate Stage 0 carefully.", "readonly": true},
				{"role": "@dev", "prompt": "Implement the fix."},
			},
		},
	})

	if !hookStore.triggered {
		t.Fatal("expected PutTodoRolePipeline hook to disable collaboration_roles before initial stage launch")
	}
	hub.waitStarts(t, 1)
	s0 := hub.startAt(0)
	if s0["enforce_readonly"] != true {
		t.Fatalf("stage 0 readonly params = %+v, want enforce_readonly=true", s0)
	}
	prompt, _ := s0["prompt"].(string)
	if !strings.Contains(prompt, "Investigate Stage 0 carefully.") {
		t.Fatalf("stage 0 prompt missing rendered stage message: %q", prompt)
	}
}
