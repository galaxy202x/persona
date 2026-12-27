package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type readonlyPreflightTestHub struct {
	*intTestHub
	startMu  sync.Mutex
	started  []map[string]any
	startErr func(map[string]any) error
}

func (h *readonlyPreflightTestHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceSessionStart {
		var params map[string]any
		_ = json.Unmarshal(call.Params, &params)
		h.startMu.Lock()
		h.started = append(h.started, params)
		errFn := h.startErr
		h.startMu.Unlock()
		if errFn != nil {
			if err := errFn(params); err != nil {
				return nil, err
			}
		}
	}
	return h.intTestHub.DeviceCall(ctx, call)
}

func (h *readonlyPreflightTestHub) startCount() int {
	h.startMu.Lock()
	defer h.startMu.Unlock()
	return len(h.started)
}

func (h *readonlyPreflightTestHub) lastStartParams() map[string]any {
	h.startMu.Lock()
	defer h.startMu.Unlock()
	if len(h.started) == 0 {
		return nil
	}
	return h.started[len(h.started)-1]
}

func newReadonlyPreflightService(t *testing.T, launchers []proto.Launcher, startErr func(map[string]any) error) (*assistant.Service, *readonlyPreflightTestHub, *intMemStore) {
	t.Helper()
	ctx := context.Background()
	st := &intMemStore{
		MemStore:       &platformtest.MemStore{},
		plans:          map[string]db.TaskPlanRow{},
		planUpdated:    make(chan db.TaskPlanRow, 32),
		placementAdded: make(chan struct{}, 32),
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"main":                "main-sess",
		"machine_id":          "box",
		"collaboration_roles": false,
		"prompt_direct":       false,
	}); err != nil {
		t.Fatal(err)
	}
	baseHub := &intTestHub{
		devices: []assistant.Device{
			{ID: "box", Name: "Box", Kind: "local", Home: "/home/dev", Online: true, Reachable: true, ClaudeVersion: "2.1.300"},
		},
		sessions: map[string][]proto.Session{
			"box": {{SessionID: "main-sess", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"}},
		},
		launchers: map[string][]proto.Launcher{"box": launchers},
		starts:    make(chan string, 16),
	}
	hub := &readonlyPreflightTestHub{intTestHub: baseHub, startErr: startErr}
	devs := &intTestDevices{
		hub: baseHub,
		machines: map[string]*proto.Machine{
			"box": {ID: "box", Name: "Box", Kind: "local", OS: "linux", Arch: "amd64", Online: true, System: &proto.System{OS: "linux", Arch: "amd64", Cores: 8, Memory: 32 * testGiB}},
		},
		samples: map[string]*proto.MetricSample{
			"box": makeSample(0.5, 32, 8, 0, proto.DiskSpace{Mount: "/", Free: 200 * testGiB, Total: 500 * testGiB}),
		},
	}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	return svc, hub, st
}

func TestReadonlyPreflightTaskPlanAndRetryAlternatives(t *testing.T) {
	ctx := context.Background()

	t.Run("incompatible agy refused at task_plan while compatible launcher on same node succeeds", func(t *testing.T) {
		svc, hub, _ := newReadonlyPreflightService(t, []proto.Launcher{
			{Name: "agy", Agent: "agy", Source: proto.HostAgy, EnforceReadonly: false},
			{Name: "claude", Agent: "claude", Source: "zshrc", ReadonlyUnsupported: true},
			{Name: "codex", Agent: "codex", Source: "zshrc"},
		}, nil)

		// Incompatible agy fails preflight with concrete remediation and zero session.start calls.
		badArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Inspect repo", "prompt": "Read files only.", "machine": "box", "cwd": "/work/repo",
				"launcher": "agy", "readonly": true, "role": "worker", "goal": "Inspect repo", "user_requested": true, "why": "box",
			}},
		})
		res := svc.Tool(ctx, assistant.ToolCall{MachineID: "box", SessionID: "main-sess", Name: "task_plan", Arguments: badArgs})
		if !res.IsError || !strings.Contains(toolText(res), "codex") {
			t.Fatalf("expected task_plan refusal naming codex, got isError=%v text=%q", res.IsError, toolText(res))
		}
		if hub.startCount() != 0 {
			t.Fatalf("refused task_plan created a doomed start: %d", hub.startCount())
		}

		// Compatible codex on the same node succeeds with enforce_readonly.
		okArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Inspect repo", "prompt": "Read files only.", "machine": "box", "cwd": "/work/repo",
				"launcher": "codex", "readonly": true, "role": "worker", "goal": "Inspect repo", "user_requested": true, "why": "box",
			}},
		})
		if res := svc.Tool(ctx, assistant.ToolCall{MachineID: "box", SessionID: "main-sess", Name: "task_plan", Arguments: okArgs}); res.IsError {
			t.Fatalf("compatible codex task_plan failed: %s", toolText(res))
		}
		select {
		case <-hub.starts:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for codex read-only start")
		}
		if got := hub.lastStartParams(); got["launcher"] != "codex" || got["enforce_readonly"] != true {
			t.Fatalf("codex start params = %v, want launcher=codex enforce_readonly=true", got)
		}
	})

	t.Run("compatible agy companion succeeds without host and refuses explicit herdr with remediation", func(t *testing.T) {
		svc, hub, _ := newReadonlyPreflightService(t, []proto.Launcher{
			{Name: "agy", Agent: "agy", Source: proto.HostAgy, EnforceReadonly: true},
			{Name: "codex", Agent: "codex", Source: "zshrc"},
		}, nil)

		herdrArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Inspect repo", "prompt": "Read files only.", "machine": "box", "cwd": "/work/repo",
				"launcher": "agy", "host": proto.EngineHerdr, "readonly": true, "role": "worker", "goal": "Inspect repo", "user_requested": true, "why": "box",
			}},
		})
		res := svc.Tool(ctx, assistant.ToolCall{MachineID: "box", SessionID: "main-sess", Name: "task_plan", Arguments: herdrArgs})
		if !res.IsError || !strings.Contains(toolText(res), "herdr") || !strings.Contains(toolText(res), "host to agy") {
			t.Fatalf("expected concrete host remediation, got isError=%v text=%q", res.IsError, toolText(res))
		}
		if hub.startCount() != 0 {
			t.Fatalf("refused herdr task created a doomed start: %d", hub.startCount())
		}

		compArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Inspect repo", "prompt": "Read files only.", "machine": "box", "cwd": "/work/repo",
				"launcher": "agy", "readonly": true, "role": "worker", "goal": "Inspect repo", "user_requested": true, "why": "box",
			}},
		})
		if res := svc.Tool(ctx, assistant.ToolCall{MachineID: "box", SessionID: "main-sess", Name: "task_plan", Arguments: compArgs}); res.IsError {
			t.Fatalf("compatible agy companion task_plan failed: %s", toolText(res))
		}
		select {
		case <-hub.starts:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for agy companion read-only start")
		}
		if got := hub.lastStartParams(); got["launcher"] != "agy" || got["host"] != proto.HostAgy || got["enforce_readonly"] != true {
			t.Fatalf("agy companion start params = %v, want launcher=agy host=agy enforce_readonly=true", got)
		}
	})

	t.Run("retry alternatives preserve explicit claude ReadonlyUnsupported and keep legacy fallback when omitted", func(t *testing.T) {
		missingErr := func(params map[string]any) error {
			if params["launcher"] == "work" {
				return &rpc.Error{Code: proto.CodeLauncherMissing, Message: "missing work", Data: json.RawMessage(`{"delivered":"none","launcher":"work"}`)}
			}
			return nil
		}
		for _, tc := range []struct {
			name      string
			launchers []proto.Launcher
			want      []string
			forbid    []string
		}{
			{
				name: "explicit claude ReadonlyUnsupported is not erased by synthetic claude fallback",
				launchers: []proto.Launcher{
					{Name: "work", Agent: "codex", Source: "zshrc"},
					{Name: "claude", Agent: "claude", Source: "zshrc", ReadonlyUnsupported: true},
					{Name: "agy", Agent: "agy", Source: proto.HostAgy, EnforceReadonly: false},
					{Name: "codex", Agent: "codex", Source: "zshrc"},
				},
				want:   []string{"codex"},
				forbid: []string{"claude", "agy"},
			},
			{
				name: "legacy synthetic claude fallback applies when claude is omitted from launchers.list",
				launchers: []proto.Launcher{
					{Name: "work", Agent: "codex", Source: "zshrc"},
					{Name: "agy", Agent: "agy", Source: proto.HostAgy, EnforceReadonly: false},
					{Name: "codex", Agent: "codex", Source: "zshrc"},
				},
				want:   []string{"claude"},
				forbid: []string{"agy"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc, _, st := newReadonlyPreflightService(t, tc.launchers, missingErr)
				if err := st.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{
					{ManagedLauncher: proto.ManagedLauncher{Name: "work", Kind: "launcher", Agent: "codex", BaseURL: "https://gw.example.com", Model: "m1"}},
				}); err != nil {
					t.Fatal(err)
				}
				args, _ := json.Marshal(map[string]any{
					"tasks": []map[string]any{{
						"title": "Inspect repo", "prompt": "Read files only.", "machine": "box", "cwd": "/work/repo",
						"launcher": "work", "readonly": true, "role": "worker", "goal": "Inspect repo", "user_requested": true, "why": "box",
					}},
				})
				if res := svc.Tool(ctx, assistant.ToolCall{MachineID: "box", SessionID: "main-sess", Name: "task_plan", Arguments: args}); res.IsError {
					t.Fatalf("task_plan(work): %s", toolText(res))
				}
				var retryWith []string
				deadline := time.After(3 * time.Second)
				for {
					select {
					case row := <-st.planUpdated:
						var tasks []struct {
							ErrorCode string   `json:"error_code"`
							RetryWith []string `json:"retry_with"`
						}
						if json.Unmarshal(row.Tasks, &tasks) == nil && len(tasks) == 1 && tasks[0].ErrorCode == proto.CodeLauncherMissing {
							retryWith = tasks[0].RetryWith
						}
					case <-deadline:
						t.Fatalf("timed out waiting for failed start retry_with")
					}
					if len(retryWith) > 0 {
						break
					}
				}
				for _, w := range tc.want {
					if !slices.Contains(retryWith, w) {
						t.Fatalf("retry_with = %v, want %q", retryWith, w)
					}
				}
				for _, f := range tc.forbid {
					if slices.Contains(retryWith, f) {
						t.Fatalf("retry_with = %v, must exclude %q", retryWith, f)
					}
				}
			})
		}
		if models.LauncherReadonlyCompatible(assistantwire.ConfiguredLauncher{
			Launcher: proto.Launcher{Name: "claude", Agent: "claude", Source: "zshrc", ReadonlyUnsupported: true}, AgentType: "claude",
		}) {
			t.Fatal("LauncherReadonlyCompatible must reject explicit claude ReadonlyUnsupported=true")
		}
	})
}
