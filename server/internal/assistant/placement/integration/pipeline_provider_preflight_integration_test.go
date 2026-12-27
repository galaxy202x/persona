package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type pipelineScopeDevices struct {
	*intTestDevices
	hubOwn map[string]bool
}

func (d *pipelineScopeDevices) List() []devices.Summary {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]devices.Summary, 0, len(d.machines))
	for _, m := range d.machines {
		out = append(out, devices.Summary{
			ID:        m.ID,
			Name:      m.Name,
			Kind:      m.Kind,
			HubOwn:    d.hubOwn[m.ID],
			Home:      "/home/dev",
			Online:    m.Online,
			Reachable: m.Online,
		})
	}
	return out
}

func (d *pipelineScopeDevices) Summary(id string) (devices.Summary, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.machines[id]
	if !ok {
		return devices.Summary{}, false
	}
	return devices.Summary{
		ID:        m.ID,
		Name:      m.Name,
		Kind:      m.Kind,
		HubOwn:    d.hubOwn[m.ID],
		Home:      "/home/dev",
		Online:    m.Online,
		Reachable: m.Online,
	}, true
}

func (d *pipelineScopeDevices) ConnectedNodeIDs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var ids []string
	for id, m := range d.machines {
		if m != nil && m.Online {
			ids = append(ids, id)
		}
	}
	return ids
}

type pipelinePreflightStore struct {
	*intMemStore
	pmu   sync.Mutex
	pipes map[string]db.TodoRolePipelineRow
}

func (s *pipelinePreflightStore) TodoRolePipeline(_ context.Context, id string) (*db.TodoRolePipelineRow, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	row, ok := s.pipes[id]
	if !ok {
		return nil, db.ErrTodoRolePipelineNotFound
	}
	cp := row
	return &cp, nil
}

func (s *pipelinePreflightStore) TodoRolePipelines(_ context.Context, ids []string) ([]*db.TodoRolePipelineRow, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	out := make([]*db.TodoRolePipelineRow, 0, len(ids))
	for _, id := range ids {
		if row, ok := s.pipes[id]; ok {
			cp := row
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (s *pipelinePreflightStore) PutTodoRolePipeline(_ context.Context, id string, pipeline json.RawMessage, expected int64, at time.Time) (*db.TodoRolePipelineRow, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	if s.pipes == nil {
		s.pipes = map[string]db.TodoRolePipelineRow{}
	}
	cur := s.pipes[id]
	if cur.Revision != expected {
		return nil, db.ErrTodoRolePipelineConflict
	}
	cur = db.TodoRolePipelineRow{TodoID: id, Pipeline: append(json.RawMessage(nil), pipeline...), Revision: expected + 1, UpdatedAt: at}
	s.pipes[id] = cur
	cp := cur
	return &cp, nil
}

func (s *pipelinePreflightStore) DeleteTodoRolePipeline(_ context.Context, id string) error {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	delete(s.pipes, id)
	return nil
}

// newPipelinePreflightService sets up:
// - remote-node (Kind: "link", HubOwn: false, higher headroom so auto-placement prefers it whenever eligible)
// - hubTarget (either "hub-box" with Kind: "local" or "hub-link" with Kind: "link" and HubOwn: true, #36529)
// - managed providers: "remote-gw" (https://gw.example.com) and "loopback-gw" (http://127.0.0.1:18088)
// - collaboration roles:
//   - @codeinsight, @dev, @review -> remote-gw (compatible on remote-node AND hub)
//   - @dev_local, @audit          -> loopback-gw (only reachable on hub-box / HubOwn hub-link)
func newPipelinePreflightService(t *testing.T, includeHub, hubOwnLink bool) (*assistant.Service, *intTestHub, *pipelinePreflightStore, string) {
	t.Helper()
	ctx := context.Background()
	st := &pipelinePreflightStore{
		intMemStore: &intMemStore{
			MemStore:       &platformtest.MemStore{},
			plans:          map[string]db.TaskPlanRow{},
			planUpdated:    make(chan db.TaskPlanRow, 32),
			placementAdded: make(chan struct{}, 32),
		},
		pipes: map[string]db.TodoRolePipelineRow{},
	}

	hubID := "hub-box"
	hubKind := "local"
	hubOwn := map[string]bool{}
	if hubOwnLink {
		hubID = "hub-link"
		hubKind = "link"
		hubOwn[hubID] = true
	}

	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"main":                "main-sess",
		"machine_id":          hubID,
		"collaboration_roles": true,
		"prompt_direct":       false,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.admission", map[string]any{"enabled": true}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
		Revision: 1,
		Profiles: []assistantwire.ModelProfile{{
			ID:   "pipe",
			Name: "Pipe",
			Tiers: map[string]assistantwire.ModelTier{
				"codeinsight": {Launcher: "remote-gw", DisplayName: "Code Insight", Readonly: true},
				"dev":         {Launcher: "remote-gw", DisplayName: "Developer"},
				"dev_local":   {Launcher: "loopback-gw", DisplayName: "Local Developer"},
				"review":      {Launcher: "remote-gw", DisplayName: "Reviewer", Readonly: true},
				"audit":       {Launcher: "loopback-gw", DisplayName: "Local Auditor", Readonly: true},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "pipe"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "remote-gw", Agent: "claude", BaseURL: "https://gw.example.com", Model: "m-remote"}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "loopback-gw", Agent: "claude", BaseURL: "http://127.0.0.1:18088", Model: "m-loopback"}},
	}); err != nil {
		t.Fatal(err)
	}

	hub := &intTestHub{
		devices: []assistant.Device{
			{ID: "remote-node", Name: "Remote Node", Kind: "link", Home: "/home/dev", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		},
		sessions: map[string][]proto.Session{
			"remote-node": {},
		},
		launchers: map[string][]proto.Launcher{
			"remote-node": {
				{Name: "claude", Agent: "claude", Source: "zshrc"},
				{Name: "remote-gw", Agent: "claude", Source: "persona"},
			},
		},
		starts: make(chan string, 16),
	}
	devs := &pipelineScopeDevices{
		intTestDevices: &intTestDevices{
			hub: hub,
			machines: map[string]*proto.Machine{
				"remote-node": {ID: "remote-node", Name: "Remote Node", Kind: "link", OS: "linux", Arch: "amd64", Online: true, System: &proto.System{OS: "linux", Arch: "amd64", Cores: 32, Memory: 128 * testGiB}},
			},
			samples: map[string]*proto.MetricSample{
				// remote-node is idle with much more RAM/disk so placement would pick it if allowed.
				"remote-node": makeSample(0.1, 128, 8, 0, proto.DiskSpace{Mount: "/", Free: 900 * testGiB, Total: 1000 * testGiB}),
			},
		},
		hubOwn: hubOwn,
	}
	if includeHub {
		hub.devices = append([]assistant.Device{
			{ID: hubID, Name: "Hub Host", Kind: hubKind, Home: "/home/dev", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		}, hub.devices...)
		hub.sessions[hubID] = []proto.Session{
			{SessionID: "main-sess", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
			{SessionID: "busy-1", Status: proto.StatusWorking, Cwd: "/work/other"},
		}
		hub.launchers[hubID] = []proto.Launcher{
			{Name: "claude", Agent: "claude", Source: "zshrc"},
			{Name: "remote-gw", Agent: "claude", Source: "persona"},
			{Name: "loopback-gw", Agent: "claude", Source: "persona"},
		}
		devs.machines[hubID] = &proto.Machine{ID: hubID, Name: "Hub Host", Kind: hubKind, OS: "linux", Arch: "amd64", Online: true, System: &proto.System{OS: "linux", Arch: "amd64", Cores: 8, Memory: 32 * testGiB}}
		devs.samples[hubID] = makeSample(2.0, 32, 20, 1, proto.DiskSpace{Mount: "/", Free: 80 * testGiB, Total: 500 * testGiB})
	} else {
		hub.sessions["remote-node"] = []proto.Session{
			{SessionID: "main-sess", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		}
	}

	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	return svc, hub, st, hubID
}

func TestAutoPlacementFiltersRemoteNodeWhenLaterPipelineStageIsLoopbackOnly(t *testing.T) {
	for _, tc := range []struct {
		name       string
		hubOwnLink bool
		wantTarget string
	}{
		{"local hub chosen over higher-headroom remote node", false, "hub-box"},
		{"co-located HubOwn link node (#36529) chosen over remote node", true, "hub-link"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, hub, st, hubID := newPipelinePreflightService(t, true, tc.hubOwnLink)
			ctx := context.Background()

			// Auto-placed multi-stage pipeline: Stage 0 (@codeinsight) uses remote-gw (compatible on remote-node),
			// while Stage 1 (@dev_local) uses loopback-gw (loopback-only).
			args, _ := json.Marshal(map[string]any{
				"tasks": []map[string]any{{
					"title":     "Fix multi-stage bug",
					"prompt":    "Investigate and fix the regression.",
					"cwd":       "/work/repo",
					"role":      "worker",
					"goal":      "Fix multi-stage bug with tests",
					"done_when": []string{"tests pass"},
					"role_pipeline": map[string]any{
						"enabled": true,
						"stages": []map[string]any{
							{"role": "@codeinsight", "prompt": "Investigate read-only."},
							{"role": "@dev_local", "prompt": "Implement and commit."},
							{"role": "@review", "prompt": "Verify the commit."},
						},
					},
				}},
			})
			res := svc.Tool(ctx, assistant.ToolCall{
				MachineID: hubID,
				SessionID: "main-sess",
				Name:      "task_plan",
				Arguments: args,
			})
			if res.IsError {
				t.Fatalf("task_plan failed: %+v", res)
			}

			planID := onlyOpenPlanID(t, st)
			startReq := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", bytes.NewReader([]byte(`{}`)))
			startReq.Header.Set(assistant.RoleHeader, "full")
			startRec := httptest.NewRecorder()
			svc.ServeHTTP(startRec, startReq)
			if startRec.Code != http.StatusOK {
				t.Fatalf("plan start = %d %s", startRec.Code, startRec.Body.String())
			}

			select {
			case startedOn := <-hub.starts:
				if startedOn != tc.wantTarget {
					t.Fatalf("pipeline started on %q, want %q (remote-node lacks loopback-gw for stage 2)", startedOn, tc.wantTarget)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for auto-placed pipeline start")
			}
		})
	}
}

func TestExplicitRemoteMachinePreflightRejectsLaterStageAndParallelRolesLoopback(t *testing.T) {
	svc, hub, st, hubID := newPipelinePreflightService(t, true, true)
	ctx := context.Background()

	t.Run("task_plan explicit remote machine fails fast on Stage 2 loopback", func(t *testing.T) {
		args, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title":     "Explicit remote stage 2 loopback",
				"prompt":    "Investigate then implement.",
				"machine":   "remote-node",
				"cwd":       "/work/repo",
				"role":      "worker",
				"goal":      "Verify stage 2 preflight",
				"done_when": []string{"tests pass"},
				"role_pipeline": map[string]any{
					"enabled": true,
					"stages": []map[string]any{
						{"role": "@codeinsight", "prompt": "Investigate read-only."},
						{"role": "@dev_local", "prompt": "Implement the fix."},
					},
				},
			}},
		})
		res := svc.Tool(ctx, assistant.ToolCall{
			MachineID: hubID,
			SessionID: "main-sess",
			Name:      "task_plan",
			Arguments: args,
		})
		if !res.IsError {
			t.Fatalf("expected task_plan refusal on remote-node, got success: %+v", res)
		}
		text := toolText(res)
		if !strings.Contains(text, "pipeline stage 2 (@dev_local)") || !strings.Contains(text, "http://127.0.0.1:18088") {
			t.Fatalf("refusal = %q, want stage 2 (@dev_local) and loopback URL", text)
		}
	})

	t.Run("task_plan explicit remote machine fails fast on ParallelRoles loopback seat", func(t *testing.T) {
		args, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title":     "Explicit remote parallel loopback",
				"prompt":    "Implement then parallel verify.",
				"machine":   "remote-node",
				"cwd":       "/work/repo",
				"role":      "worker",
				"goal":      "Verify parallel role preflight",
				"done_when": []string{"tests pass"},
				"role_pipeline": map[string]any{
					"enabled": true,
					"stages": []map[string]any{
						{"role": "@codeinsight", "prompt": "Investigate read-only."},
						{"role": "@dev", "prompt": "Implement on remote-gw."},
						{"kind": "verify", "parallel_roles": []string{"@review", "@audit"}, "prompt": "Verify commit in parallel."},
					},
				},
			}},
		})
		res := svc.Tool(ctx, assistant.ToolCall{
			MachineID: hubID,
			SessionID: "main-sess",
			Name:      "task_plan",
			Arguments: args,
		})
		if !res.IsError {
			t.Fatalf("expected task_plan refusal for ParallelRoles @audit on remote-node, got success: %+v", res)
		}
		text := toolText(res)
		if !strings.Contains(text, "pipeline stage 3 (@audit)") || !strings.Contains(text, "http://127.0.0.1:18088") {
			t.Fatalf("parallel refusal = %q, want stage 3 (@audit) and loopback URL", text)
		}
	})

	t.Run("task_plan explicit co-located HubOwn link machine (#36529) succeeds", func(t *testing.T) {
		args, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title":     "Explicit HubOwn parallel loopback",
				"prompt":    "Implement then parallel verify.",
				"machine":   hubID,
				"cwd":       "/work/repo",
				"role":      "worker",
				"goal":      "Verify HubOwn co-located node passes",
				"done_when": []string{"tests pass"},
				"role_pipeline": map[string]any{
					"enabled": true,
					"stages": []map[string]any{
						{"role": "@codeinsight", "prompt": "Investigate read-only."},
						{"role": "@dev_local", "prompt": "Implement with loopback-gw."},
						{"kind": "verify", "parallel_roles": []string{"@review", "@audit"}, "prompt": "Verify commit in parallel."},
					},
				},
			}},
		})
		res := svc.Tool(ctx, assistant.ToolCall{
			MachineID: hubID,
			SessionID: "main-sess",
			Name:      "task_plan",
			Arguments: args,
		})
		if res.IsError {
			t.Fatalf("expected HubOwn node %q to pass preflight, got: %s", hubID, toolText(res))
		}
	})

	t.Run("plan preview and start reject editing an open pipeline onto remote-node", func(t *testing.T) {
		planID := onlyOpenPlanID(t, st)
		editBody := `{"tasks":[{"machine":"remote-node"}]}`
		prevReq := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", bytes.NewReader([]byte(editBody)))
		prevReq.Header.Set(assistant.RoleHeader, "full")
		prevRec := httptest.NewRecorder()
		svc.ServeHTTP(prevRec, prevReq)
		if prevRec.Code != http.StatusBadRequest || !strings.Contains(prevRec.Body.String(), "pipeline stage 2 (@dev_local)") || !strings.Contains(prevRec.Body.String(), "http://127.0.0.1:18088") {
			t.Fatalf("permission-preview on remote-node = %d %s, want 400 naming stage 2 (@dev_local) and loopback URL", prevRec.Code, prevRec.Body.String())
		}

		startReq := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", bytes.NewReader([]byte(editBody)))
		startReq.Header.Set(assistant.RoleHeader, "full")
		startRec := httptest.NewRecorder()
		svc.ServeHTTP(startRec, startReq)
		if startRec.Code != http.StatusBadRequest || !strings.Contains(startRec.Body.String(), "pipeline stage 2 (@dev_local)") || !strings.Contains(startRec.Body.String(), "http://127.0.0.1:18088") {
			t.Fatalf("plan start edited to remote-node = %d %s, want 400 naming stage 2 (@dev_local) and loopback URL", startRec.Code, startRec.Body.String())
		}
		if len(hub.starts) != 0 {
			t.Fatalf("rejected start unexpectedly launched an agent")
		}
	})
}

func TestAssignPendingPlacementRejectsRemoteNodeForLoopbackPipelineStage(t *testing.T) {
	svc, hub, st, hubID := newPipelinePreflightService(t, true, false)
	ctx := context.Background()

	// Refresh an active external placement lease so the auto-placed task waits in pending_placement.
	pollReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/placement/pending", nil)
	pollReq.Header.Set(assistant.RoleHeader, "extension")
	pollReq.Header.Set(assistant.ExtensionHeader, "ext.scheduler")
	pollRec := httptest.NewRecorder()
	svc.ServeHTTP(pollRec, pollReq)
	if pollRec.Code != http.StatusOK {
		t.Fatalf("poll pending = %d %s", pollRec.Code, pollRec.Body.String())
	}

	args, _ := json.Marshal(map[string]any{
		"tasks": []map[string]any{{
			"title":     "External scheduler pipeline placement",
			"prompt":    "Investigate then implement.",
			"cwd":       "/work/repo",
			"role":      "worker",
			"goal":      "Test assignPendingPlacement multi-stage gate",
			"done_when": []string{"tests pass"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Investigate read-only."},
					{"role": "@dev_local", "prompt": "Implement with loopback-gw."},
				},
			},
		}},
	})
	if res := svc.Tool(ctx, assistant.ToolCall{MachineID: hubID, SessionID: "main-sess", Name: "task_plan", Arguments: args}); res.IsError {
		t.Fatalf("task_plan: %s", toolText(res))
	}
	planID := onlyOpenPlanID(t, st)
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", bytes.NewReader([]byte(`{}`)))
	startReq.Header.Set(assistant.RoleHeader, "full")
	startRec := httptest.NewRecorder()
	svc.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("plan start = %d %s", startRec.Code, startRec.Body.String())
	}

	// Poll pending placement to read todo_id and version.
	pollRec = httptest.NewRecorder()
	svc.ServeHTTP(pollRec, pollReq)
	var pending struct {
		Tasks []assistantwire.PlacementPendingTask `json:"tasks"`
	}
	if err := json.Unmarshal(pollRec.Body.Bytes(), &pending); err != nil || len(pending.Tasks) != 1 {
		t.Fatalf("pending = %d %s (%v)", pollRec.Code, pollRec.Body.String(), err)
	}
	todoID := string(pending.Tasks[0].TodoID)
	ver := pending.Tasks[0].Version

	// Attempting to assign to remote-node must be rejected (422 launcher_unavailable) naming stage 2 (@dev_local) and loopback URL.
	badAssignBody, _ := json.Marshal(map[string]any{"machine": "remote-node", "version": ver, "reason": "test"})
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", bytes.NewReader(badAssignBody))
	badReq.Header.Set(assistant.RoleHeader, "extension")
	badReq.Header.Set(assistant.ExtensionHeader, "ext.scheduler")
	badRec := httptest.NewRecorder()
	svc.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnprocessableEntity || !strings.Contains(badRec.Body.String(), "pipeline stage 2 (@dev_local)") || !strings.Contains(badRec.Body.String(), "http://127.0.0.1:18088") {
		t.Fatalf("assign remote-node = %d %s, want 422 naming stage 2 (@dev_local) and loopback URL", badRec.Code, badRec.Body.String())
	}

	// Assigning to hub-box must succeed.
	goodAssignBody, _ := json.Marshal(map[string]any{"machine": hubID, "version": ver, "reason": "hub has loopback-gw"})
	goodReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", bytes.NewReader(goodAssignBody))
	goodReq.Header.Set(assistant.RoleHeader, "extension")
	goodReq.Header.Set(assistant.ExtensionHeader, "ext.scheduler")
	goodRec := httptest.NewRecorder()
	svc.ServeHTTP(goodRec, goodReq)
	if goodRec.Code != http.StatusOK {
		t.Fatalf("assign %s = %d %s, want 200", hubID, goodRec.Code, goodRec.Body.String())
	}
	select {
	case startedOn := <-hub.starts:
		if startedOn != hubID {
			t.Fatalf("started on %q, want %q", startedOn, hubID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for hub-box start")
	}
}

func TestAutoPlacementNoCompatibleMachineRecordsClearStageReason(t *testing.T) {
	svc, hub, st, _ := newPipelinePreflightService(t, false, false)
	ctx := context.Background()

	args, _ := json.Marshal(map[string]any{
		"tasks": []map[string]any{{
			"title":     "No compatible host for loopback stage",
			"prompt":    "Investigate then implement.",
			"cwd":       "/work/repo",
			"role":      "worker",
			"goal":      "Verify no-match diagnostic names stage and loopback URL",
			"done_when": []string{"tests pass"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"role": "@codeinsight", "prompt": "Investigate read-only."},
					{"role": "@dev_local", "prompt": "Implement with loopback-gw."},
				},
			},
		}},
	})
	if res := svc.Tool(ctx, assistant.ToolCall{MachineID: "remote-node", SessionID: "main-sess", Name: "task_plan", Arguments: args}); res.IsError {
		t.Fatalf("task_plan: %s", toolText(res))
	}
	planID := onlyOpenPlanID(t, st)
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", bytes.NewReader([]byte(`{}`)))
	startReq.Header.Set(assistant.RoleHeader, "full")
	startRec := httptest.NewRecorder()
	svc.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("plan start = %d %s", startRec.Code, startRec.Body.String())
	}

	// Wait for immediate fallback sweep to run and requeue with the recorded diagnosis.
	deadline := time.Now().Add(3 * time.Second)
	var lastReason string
	for time.Now().Before(deadline) {
		row, err := st.TaskPlan(ctx, planID)
		if err == nil {
			var tasks []struct {
				Queue *struct {
					Reason string `json:"reason"`
				} `json:"queue"`
			}
			if json.Unmarshal(row.Tasks, &tasks) == nil && len(tasks) == 1 && tasks[0].Queue != nil &&
				strings.Contains(tasks[0].Queue.Reason, "pipeline stage 2 (@dev_local)") {
				lastReason = tasks[0].Queue.Reason
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(lastReason, "pipeline stage 2 (@dev_local)") || !strings.Contains(lastReason, "http://127.0.0.1:18088") {
		t.Fatalf("pending_placement no-match reason = %q, want pipeline stage 2 (@dev_local) and loopback URL", lastReason)
	}
	if len(hub.starts) != 0 {
		t.Fatalf("expected no start on incompatible remote-node")
	}
}

func onlyOpenPlanID(t *testing.T, st *pipelinePreflightStore) string {
	t.Helper()
	st.mu.Lock()
	defer st.mu.Unlock()
	var latest db.TaskPlanRow
	for _, p := range st.plans {
		if p.State == "open" && (latest.ID == "" || p.CreatedAt.After(latest.CreatedAt)) {
			latest = p
		}
	}
	if latest.ID == "" {
		t.Fatalf("no open plan found in store (%d total)", len(st.plans))
	}
	return latest.ID
}

func toolText(res proto.ToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}
