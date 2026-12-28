package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// pendingLaunchHub wraps workspaceStartHub to hold a targeted session.start RPC on a channel
// (no fixed sleeps) and simulate the node's workspace_start_in_flight guard if a second
// session.start arrives concurrently for the same workspace.
type pendingLaunchHub struct {
	*workspaceStartHub
	mu          sync.Mutex
	holdNext    bool
	holdAll     bool
	heldCwd     string
	entered     chan string
	release     chan struct{}
	failErr     error
	failHeldErr error
	startCalls  int
	inFlightErr int
}

func newPendingLaunchHub(home, repoRoot string) *pendingLaunchHub {
	ws := newWorkspaceStartHub(home, repoRoot)
	for i := range ws.devices {
		if ws.devices[i].ID == "box" {
			ws.devices[i].ScratchWorkspace = true
		}
	}
	return &pendingLaunchHub{
		workspaceStartHub: ws,
		entered:           make(chan string, 4),
		release:           make(chan struct{}),
	}
}

func (h *pendingLaunchHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == proto.MethodStartStatus {
		return json.Marshal(proto.StartStatus{State: proto.StartStatusUnknown})
	}
	if p.Method == w.DeviceLaunchersCheck || p.Method == "launcher.check" {
		return json.Marshal(proto.LauncherCheck{OK: true})
	}
	if p.Method == nodeproto.MethodWorkspaceScratchPrepare {
		var req nodeproto.ScratchWorkspaceRequest
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &req)
		return json.Marshal(nodeproto.ScratchWorkspaceResult{
			Path:    h.home + "/.persona/scratch/" + string(req.TodoID),
			Created: !req.DryRun,
		})
	}
	if p.Method == w.DeviceSessionStart || p.Method == devicewire.MethodStartBackendSession {
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		cwd, _ := m["cwd"].(string)

		h.mu.Lock()
		h.startCalls++
		if !h.holdAll && h.heldCwd != "" && h.heldCwd == cwd {
			h.inFlightErr++
			h.mu.Unlock()
			return nil, &rpc.Error{
				Code:    proto.CodeWorkspaceStartInFlight,
				Message: "Another task session is already starting in this workspace.",
			}
		}
		if h.failErr != nil {
			err := h.failErr
			h.failErr = nil
			h.mu.Unlock()
			return nil, err
		}
		hold := h.holdNext || h.holdAll
		rel := h.release
		heldErr := h.failHeldErr
		if hold && !h.holdAll {
			h.holdNext = false
			h.heldCwd = cwd
		}
		h.mu.Unlock()

		if hold {
			h.entered <- cwd
			select {
			case <-rel:
			case <-ctx.Done():
				h.mu.Lock()
				if h.heldCwd == cwd {
					h.heldCwd = ""
				}
				h.mu.Unlock()
				return nil, ctx.Err()
			}
			h.mu.Lock()
			if h.heldCwd == cwd {
				h.heldCwd = ""
			}
			if heldErr != nil {
				h.inFlightErr++
			}
			h.mu.Unlock()
			if heldErr != nil {
				return nil, heldErr
			}
		}
	}
	return h.workspaceStartHub.DeviceCall(ctx, p)
}

func (h *pendingLaunchHub) calls() (starts, inFlightRejects int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.startCalls, h.inFlightErr
}

func parseTaskGetReply(t *testing.T, raw string) (phase, workingReason, idleReason, startErr string, hasStartFailure bool, agentCount int) {
	t.Helper()
	var doc struct {
		Task struct {
			Phase        string `json:"phase"`
			StartError   string `json:"start_error"`
			StartFailure any    `json:"start_failure"`
			Working      *struct {
				Reason string `json:"reason"`
			} `json:"working"`
			Idle *struct {
				Reason string `json:"reason"`
			} `json:"idle"`
			Agents []struct {
				SessionID  string     `json:"session_id"`
				ReleasedAt *time.Time `json:"released_at"`
			} `json:"agents"`
		} `json:"task"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("decode task_get: %v\nraw=%s", err, raw)
	}
	if doc.Task.Working != nil {
		workingReason = doc.Task.Working.Reason
	}
	if doc.Task.Idle != nil {
		idleReason = doc.Task.Idle.Reason
	}
	for _, a := range doc.Task.Agents {
		if a.ReleasedAt == nil && a.SessionID != "" {
			agentCount++
		}
	}
	return doc.Task.Phase, workingReason, idleReason, doc.Task.StartError, doc.Task.StartFailure != nil, agentCount
}

func feedHasFailedReceipt(t *testing.T, s *assistant.Service, convID, todoID string) bool {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/assistant/conversations/"+convID+"/feed", nil)
	if code != http.StatusOK {
		t.Fatalf("GET feed = %d: %s", code, body)
	}
	var resp struct {
		Items []struct {
			Kind string `json:"kind"`
			Ref  string `json:"ref"`
			Body struct {
				State string `json:"state"`
			} `json:"body"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode feed: %v", err)
	}
	for _, item := range resp.Items {
		if item.Kind == "receipt" && item.Ref == todoID && item.Body.State == "failed" {
			return true
		}
	}
	return false
}

// Regression for #44915:
//  1. While the first session.start is still in flight, task_get and task list views must report
//     phase="working", working.reason="starting" (never phase="idle", idle.reason="queued").
//  2. A duplicate task_plan using continues=A (and todo_id=A) or reuse todo_id=A while A's launch
//     is still in flight must be refused cleanly without hitting the node's workspace_start_in_flight
//     guard, without creating a "Didn't start" receipt, and without corrupting A's state.
//  3. Once the original session.start returns, A attaches the live session cleanly with no stale
//     start_failed state or retry affordance.
func TestInFlightSessionStartProjectsStartingAndBlocksDuplicateContinues(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const homeDir = "/home/me"
	const repoRoot = homeDir + "/code/app"

	hub := newPendingLaunchHub(homeDir, repoRoot)
	hub.mu.Lock()
	hub.holdNext = true
	hub.mu.Unlock()
	released := false
	releaseStart := func() {
		if !released {
			released = true
			close(hub.release)
		}
	}
	s := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	defer s.Close()
	defer releaseStart()

	// 1. Dispatch initial task in a fresh scratch workspace on box.
	planOut, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":      "Slow Windows launch",
			"goal":       "Verify slow start handling",
			"role":       "worker",
			"machine":    "box",
			"workspace":  "scratch",
			"prompt":     "Run checks in scratch workspace",
			"done_when":  []string{"Checks completed"},
			"permission": "default",
		}},
	})
	if err != nil {
		t.Fatalf("initial task_plan: %v", err)
	}
	var startedCwd string
	select {
	case startedCwd = <-hub.entered:
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for initial session.start; planOut=%s", planOut)
	}

	todoID, _, _, _, found := findTodoByTitle(t, s, "Slow Windows launch")
	if !found || todoID == "" {
		t.Fatalf("expected created todo while start is in flight")
	}

	// 2. While session.start is in flight, task_get AND GET /api/v1/todos MUST project working/starting (not idle/queued).
	getRaw, err := runToolJSON(t, s, "conv1", "task_get", map[string]any{"id": todoID})
	if err != nil {
		t.Fatalf("task_get while in-flight: %v", err)
	}
	phase, workReason, idleReason, startErr, hasFail, agentCount := parseTaskGetReply(t, getRaw)
	if phase != "working" || workReason != "starting" || idleReason != "" {
		t.Fatalf("task_get during in-flight session.start = phase:%q working.reason:%q idle.reason:%q, want phase:working working.reason:starting\nraw=%s",
			phase, workReason, idleReason, getRaw)
	}
	if startErr != "" || hasFail || agentCount != 0 {
		t.Fatalf("unexpected failure/agent during in-flight start: startErr=%q hasFail=%v agents=%d", startErr, hasFail, agentCount)
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/tasks", nil); code != http.StatusOK {
		t.Fatalf("GET /api/v1/tasks while in-flight = %d: %s", code, body)
	} else if !strings.Contains(string(body), `"phase":"working"`) || !strings.Contains(string(body), `"reason":"starting"`) {
		t.Fatalf("GET /api/v1/tasks during in-flight start did not project working/starting: %s", body)
	}

	// 3. Supervisor attempts a duplicate continuation (continues=A, todo_id=A) on the same workspace.
	if dupOut, dupErr := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":         "Slow Windows launch",
			"goal":          "Retry unattended task",
			"role":          "worker",
			"machine":       "box",
			"cwd":           startedCwd,
			"workspace":     map[string]any{"existing": startedCwd, "queue": false},
			"continues":     todoID,
			"todo_id":       todoID,
			"continues_why": "Task appeared idle while start was still pending",
			"prompt":        "Continue running checks",
			"done_when":     []string{"Checks completed"},
			"permission":    "default",
		}},
	}); dupErr == nil {
		t.Fatalf("duplicate continues task_plan while session.start is in flight succeeded unexpectedly: %s", dupOut)
	} else if !strings.Contains(dupErr.Error(), "starting again") {
		t.Fatalf("duplicate continues task_plan failed with unexpected reason: %v", dupErr)
	}

	// 4. Plain reuse_todo (todo_id=A without continues) must also be refused while in flight.
	if dupOut, dupErr := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":      "Slow Windows launch",
			"goal":       "Reuse pending launch",
			"role":       "worker",
			"machine":    "box",
			"cwd":        startedCwd,
			"todo_id":    todoID,
			"prompt":     "Run checks again",
			"done_when":  []string{"Checks completed"},
			"permission": "default",
		}},
	}); dupErr == nil {
		t.Fatalf("duplicate todo_id task_plan while session.start is in flight succeeded unexpectedly: %s", dupOut)
	} else if !strings.Contains(dupErr.Error(), "starting again") {
		t.Fatalf("duplicate todo_id task_plan failed with unexpected reason: %v", dupErr)
	}

	// 5. Starting a pre-saved waiting plan targeting the same to-do while the initial start is in flight
	// must be refused at claimTodoTakeover without touching the original plan or calling session.start.
	waitingTasks, err := json.Marshal([]map[string]any{{
		"title":         "Pre-saved duplicate continuation",
		"goal":          "Duplicate saved plan",
		"role":          "worker",
		"machine":       "box",
		"cwd":           startedCwd,
		"continues":     todoID,
		"reuse_todo":    todoID,
		"continues_why": "Saved before start",
		"prompt":        "Continue checks",
		"done_when":     []string{"Checks completed"},
		"permission":    "default",
	}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: "plan_waiting_dup", Conversation: "conv1", Tasks: waitingTasks, State: "open", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/task-plans/plan_waiting_dup/start", map[string]any{}); code != http.StatusOK {
		t.Fatalf("POST waiting dup start = %d: %s", code, body)
	} else if !strings.Contains(string(body), "starting again") {
		t.Fatalf("waiting dup plan did not refuse with starting again: %s", body)
	}

	starts, inFlightRejects := hub.calls()
	if starts != 1 || inFlightRejects != 0 {
		t.Fatalf("node session.start calls = %d (workspace_start_in_flight rejects = %d), want 1 call and 0 rejects",
			starts, inFlightRejects)
	}
	if feedHasFailedReceipt(t, s, "conv1", todoID) {
		t.Fatalf("unexpected failed receipt posted while original start is still in flight")
	}

	// 5. Release the original session.start and verify clean attachment and state.
	releaseStart()
	waitWorkspaceCond(t, "original session linked", func() bool {
		_, _, _, agents, ok := findTodoByTitle(t, s, "Slow Windows launch")
		return ok && len(agents) == 1
	})

	row, err := database.GetTodo(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	if row.DoneAt != nil || row.StartError != "" {
		t.Fatalf("persisted todo corrupted after original start succeeded: DoneAt=%v StartError=%q", row.DoneAt, row.StartError)
	}
	st, err := database.ReadTodoState(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	if st.State.Lifecycle != "open" || st.State.ExecutionState != "running" {
		t.Fatalf("persisted todo state = %+v, want lifecycle=open execution_state=running", st.State)
	}
	getAfter, err := runToolJSON(t, s, "conv1", "task_get", map[string]any{"id": todoID})
	if err != nil {
		t.Fatalf("task_get after attach: %v", err)
	}
	phase, _, _, startErr, hasFail, agentCount = parseTaskGetReply(t, getAfter)
	if phase != "working" || startErr != "" || hasFail || agentCount != 1 {
		t.Fatalf("task_get after attach = phase:%q startErr:%q hasFail:%v agents:%d\nraw=%s",
			phase, startErr, hasFail, agentCount, getAfter)
	}
	if feedHasFailedReceipt(t, s, "conv1", todoID) {
		t.Fatalf("unexpected failed receipt after original start succeeded")
	}
}

// Regression for #44915 late-attachment settlement:
// Even if a to-do was marked start_failed while its original session.start was still pending on the node
// (e.g., from a rejected duplicate attempt or premature timeout), when the original session.start succeeds
// and links its live session, the to-do must recover from start_failed to running, clear DoneAt and StartError,
// and drop any misleading Retry affordance.
func TestLateOriginalSessionAttachmentClearsStaleStartFailed(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const homeDir = "/home/me"
	const repoRoot = homeDir + "/code/app"

	hub := newPendingLaunchHub(homeDir, repoRoot)
	hub.mu.Lock()
	hub.holdNext = true
	hub.mu.Unlock()
	released := false
	releaseStart := func() {
		if !released {
			released = true
			close(hub.release)
		}
	}
	s := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	defer s.Close()
	defer releaseStart()

	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":      "Late attach recovery",
			"goal":       "Recover from stale start_failed",
			"role":       "worker",
			"machine":    "box",
			"workspace":  "scratch",
			"prompt":     "Run checks",
			"done_when":  []string{"Checks completed"},
			"permission": "default",
		}},
	}); err != nil {
		t.Fatalf("task_plan: %v", err)
	}
	select {
	case <-hub.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for session.start")
	}

	todoID, _, _, _, found := findTodoByTitle(t, s, "Late attach recovery")
	if !found || todoID == "" {
		t.Fatal("todo not created")
	}

	// Simulate an external/duplicate failure having written start_failed on the to-do while the original
	// session.start RPC is still pending on the node.
	if _, err := database.FailTodo(ctx, todoID, "Another task session is already starting in this workspace.", time.Now().UTC()); err != nil {
		t.Fatalf("FailTodo: %v", err)
	}

	// Release the original session.start so it returns success and links the session.
	releaseStart()
	waitWorkspaceCond(t, "original session linked in service memory and DB", func() bool {
		_, startErr, doneAt, agents, ok := findTodoByTitle(t, s, "Late attach recovery")
		return ok && doneAt == nil && startErr == "" && len(agents) == 1
	})

	row, err := database.GetTodo(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	if row.DoneAt != nil || row.StartError != "" {
		t.Fatalf("stale start_failed remained after original session attached: DoneAt=%v StartError=%q", row.DoneAt, row.StartError)
	}

	st, err := database.ReadTodoState(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	if st.State.Lifecycle != "open" || st.State.ExecutionState != "running" {
		t.Fatalf("persisted state after late attach = %+v, want lifecycle=open execution_state=running", st.State)
	}

	getRaw, err := runToolJSON(t, s, "conv1", "task_get", map[string]any{"id": todoID})
	if err != nil {
		t.Fatalf("task_get after late attach: %v", err)
	}
	phase, _, _, startErr, hasFail, agentCount := parseTaskGetReply(t, getRaw)
	if phase != "working" || startErr != "" || hasFail || agentCount != 1 {
		t.Fatalf("task_get after late attach = phase:%q startErr:%q hasFail:%v agents:%d\nraw=%s",
			phase, startErr, hasFail, agentCount, getRaw)
	}
}

// Control test for #44915:
//  1. A genuine start failure still records start_failed and allows manual Retry to succeed.
//  2. Completing a task by hand while its session.start is in flight still keeps the task closed
//     and attaches the late agent so the close loop can retire it (#1396/#2954).
func TestGenuineStartFailureRetryAndUserDonePreserved(t *testing.T) {
	const homeDir = "/home/me"
	const repoRoot = homeDir + "/code/app"

	t.Run("genuine_start_failure_still_retries", func(t *testing.T) {
		_, store := openTerminalTestDB(t)
		ctx := t.Context()
		if err := store.PutSetting(ctx, "assistant", map[string]any{
			"machine_id": "server",
			"main":       "conv1",
		}); err != nil {
			t.Fatal(err)
		}
		hub := newPendingLaunchHub(homeDir, repoRoot)
		hub.mu.Lock()
		hub.failErr = &rpc.Error{Code: "launcher_failed", Message: "codex exited during startup"}
		hub.mu.Unlock()

		s := newService(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return store },
			Modules: []modapi.Module{},
			Logf:    safeTestLogf(t),
		})
		defer s.Close()

		if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
			"tasks": []map[string]any{{
				"title":      "Genuine failure task",
				"goal":       "Verify retry still works",
				"role":       "worker",
				"machine":    "box",
				"workspace":  "scratch",
				"prompt":     "Run build",
				"done_when":  []string{"Build passes"},
				"permission": "default",
			}},
		}); err != nil {
			t.Fatalf("task_plan: %v", err)
		}
		var todoID string
		waitWorkspaceCond(t, "genuine failure recorded", func() bool {
			id, startErr, doneAt, _, ok := findTodoByTitle(t, s, "Genuine failure task")
			if ok && doneAt != nil && strings.Contains(startErr, "codex exited") {
				todoID = id
				return true
			}
			return false
		})

		code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/retry", map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("POST retry = %d: %s", code, body)
		}
		waitWorkspaceCond(t, "retry attached live session", func() bool {
			_, startErr, doneAt, agents, ok := findTodoByTitle(t, s, "Genuine failure task")
			return ok && doneAt == nil && startErr == "" && len(agents) == 1
		})
	})

	t.Run("user_completed_while_starting_stays_closed", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		ctx := t.Context()
		if err := store.PutSetting(ctx, "assistant", map[string]any{
			"machine_id": "server",
			"main":       "conv1",
		}); err != nil {
			t.Fatal(err)
		}
		hub := newPendingLaunchHub(homeDir, repoRoot)
		hub.mu.Lock()
		hub.holdNext = true
		hub.mu.Unlock()
		released := false
		releaseStart := func() {
			if !released {
				released = true
				close(hub.release)
			}
		}
		t.Cleanup(releaseStart)

		s := newService(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return store },
			Modules: []modapi.Module{},
			Logf:    safeTestLogf(t),
		})
		defer s.Close()

		if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
			"tasks": []map[string]any{{
				"title":      "User done during start",
				"goal":       "Verify manual Done stays closed",
				"role":       "worker",
				"machine":    "box",
				"workspace":  "scratch",
				"prompt":     "Run check",
				"done_when":  []string{"Check done"},
				"permission": "default",
			}},
		}); err != nil {
			t.Fatalf("task_plan: %v", err)
		}
		select {
		case <-hub.entered:
		case <-time.After(15 * time.Second):
			t.Fatal("timed out waiting for session.start")
		}
		todoID, _, _, _, found := findTodoByTitle(t, s, "User done during start")
		if !found {
			t.Fatal("todo not found")
		}
		// User manually marks the task done while its start is still in flight.
		code, body := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": true})
		if code != http.StatusOK {
			t.Fatalf("PATCH done=true = %d: %s", code, body)
		}

		releaseStart()
		waitWorkspaceCond(t, "late agent attached to closed todo", func() bool {
			agents, err := database.ListAllTodoAgents(ctx)
			if err != nil {
				return false
			}
			for _, a := range agents {
				if a.TodoID == todoID && a.ReleasedAt == nil {
					return true
				}
			}
			return false
		})

		row, err := database.GetTodo(ctx, todoID)
		if err != nil {
			t.Fatal(err)
		}
		if row.DoneAt == nil || row.StartError != "" {
			t.Fatalf("user-completed todo reopened or corrupted: DoneAt=%v StartError=%q", row.DoneAt, row.StartError)
		}
		st, err := database.ReadTodoState(ctx, todoID)
		if err != nil {
			t.Fatal(err)
		}
		if st.State.Lifecycle != "closed" {
			t.Fatalf("user-completed todo lifecycle = %q, want closed", st.State.Lifecycle)
		}
	})
}

// Regression for PR #45363 P1 review (discussion_r5069149835):
// When a queued/replayed launch with persisted start_attempt, queue, and todo_run recovers a to-do
// from start_failed -> running on late session.start completion, the started plan's persisted todo_run
// must be rebound atomically to the new run_epoch so sameStartSettlement accepts the recovered launch
// and clears start_attempt, queue, and stale error fields cleanly.
func TestLateOriginalReconnectLaunchRebindsPlanEpochAndClearsAttemptAndQueue(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const homeDir = "/home/me"
	const repoRoot = homeDir + "/code/app"

	hub := newPendingLaunchHub(homeDir, repoRoot)
	for i := range hub.devices {
		if hub.devices[i].ID == "box" {
			hub.devices[i].StartIdempotency = true
		}
	}
	// First session.start hits offline -> parks machine_reconnect queue with persisted start_attempt + todo_run.
	// Second session.start (replayed on NodeConnected) blocks deterministically on hub.entered / hub.release.
	hub.mu.Lock()
	hub.failErr = &rpc.Error{Code: devicewire.CodeMachineOffline, Message: "machine offline"}
	hub.holdNext = true
	hub.mu.Unlock()
	released := false
	releaseStart := func() {
		if !released {
			released = true
			close(hub.release)
		}
	}

	s := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	defer s.Close()
	defer releaseStart()

	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":      "Queued reconnect recovery",
			"goal":       "Verify atomic plan todo_run rebind on start_failed recovery",
			"role":       "worker",
			"machine":    "box",
			"cwd":        repoRoot,
			"workspace":  map[string]any{"existing": repoRoot, "queue": false},
			"prompt":     "Run checks after reconnect",
			"done_when":  []string{"Checks completed"},
			"permission": "default",
		}},
	}); err != nil {
		t.Fatalf("task_plan: %v", err)
	}

	type storedTask struct {
		TodoID       string          `json:"todo_id"`
		StartOpID    string          `json:"start_op_id"`
		Error        string          `json:"error"`
		Run          *db.TodoRun     `json:"todo_run"`
		StartAttempt json.RawMessage `json:"start_attempt"`
		Queue        *struct {
			Key     string `json:"key"`
			Claimed bool   `json:"claimed"`
		} `json:"queue"`
	}
	loadStartedPlanTask := func(todoID string) (planID string, task storedTask, hasQueue bool, ok bool) {
		var tasksRaw json.RawMessage
		err := database.QueryRow(ctx, `SELECT id, tasks, COALESCE(has_queue, false) FROM task_plans
			WHERE conversation = 'conv1' AND state = 'started'
			  AND tasks @> jsonb_build_array(jsonb_build_object('todo_id', $1::text))
			ORDER BY created_at DESC LIMIT 1`, todoID).Scan(&planID, &tasksRaw, &hasQueue)
		if err != nil {
			return "", storedTask{}, false, false
		}
		var tasks []storedTask
		if err := json.Unmarshal(tasksRaw, &tasks); err != nil || len(tasks) == 0 {
			return "", storedTask{}, false, false
		}
		return planID, tasks[0], hasQueue, true
	}

	var todoID, planID string
	var beforeRun db.TodoRun
	waitWorkspaceCond(t, "reconnect queue and start_attempt persisted on plan", func() bool {
		id, _, _, _, found := findTodoByTitle(t, s, "Queued reconnect recovery")
		if !found || id == "" {
			return false
		}
		pid, pt, hasQueue, ok := loadStartedPlanTask(id)
		if !ok || pt.Run == nil || len(pt.StartAttempt) == 0 || pt.Queue == nil || pt.Queue.Key != "machine_reconnect" || pt.Queue.Claimed || !hasQueue {
			return false
		}
		todoID, planID, beforeRun = id, pid, *pt.Run
		return true
	})

	// Trigger reconnect replay: dispatchReconnectStart claims queue and blocks inside session.start.
	s.NodeConnected(ctx, "box")
	select {
	case <-hub.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for replayed session.start after NodeConnected")
	}

	// Verify queue is claimed while session.start is in flight, then mark the todo start_failed.
	if _, pt, _, ok := loadStartedPlanTask(todoID); !ok || pt.Queue == nil || !pt.Queue.Claimed {
		t.Fatalf("expected claimed reconnect queue while in-flight, got ok=%v task=%+v", ok, pt)
	}
	if _, err := database.FailTodo(ctx, todoID, "Another task session is already starting in this workspace.", time.Now().UTC(), &beforeRun); err != nil {
		t.Fatalf("FailTodo while reconnect launch in flight: %v", err)
	}

	// Release the in-flight session.start: recovery must link the session, advance run_epoch, rebind
	// the persisted plan's todo_run atomically, and let patchSettlementTask clear start_attempt + queue.
	releaseStart()
	waitWorkspaceCond(t, "recovered session linked and plan start_attempt/queue cleared", func() bool {
		_, startErr, doneAt, agents, ok := findTodoByTitle(t, s, "Queued reconnect recovery")
		if !ok || doneAt != nil || startErr != "" || len(agents) != 1 {
			return false
		}
		_, pt, hasQueue, pok := loadStartedPlanTask(todoID)
		return pok && pt.Queue == nil && !hasQueue && len(pt.StartAttempt) == 0 && pt.StartOpID == ""
	})

	dbRun, err := database.ReadTodoRun(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	wantRun := db.TodoRun{ReopenEpoch: beforeRun.ReopenEpoch, RunEpoch: beforeRun.RunEpoch + 1}
	if dbRun != wantRun {
		t.Fatalf("DB todo run after recovery = %+v, want %+v", dbRun, wantRun)
	}
	gotPlanID, pt, hasQueue, ok := loadStartedPlanTask(todoID)
	if !ok || gotPlanID != planID {
		t.Fatalf("started plan %s missing after recovery: ok=%v got=%q", planID, ok, gotPlanID)
	}
	if pt.Run == nil || *pt.Run != wantRun {
		t.Fatalf("persisted plan todo_run after recovery = %+v, want %+v", pt.Run, wantRun)
	}
	if pt.Queue != nil || hasQueue || len(pt.StartAttempt) != 0 || pt.StartOpID != "" || pt.Error != "" {
		t.Fatalf("stale settlement state left in plan after recovery: task=%+v hasQueue=%v", pt, hasQueue)
	}
}

// Regression for PR #45363 Blocking review #1:
// When a duplicate launch hits workspace_start_in_flight while the original launch for the same
// to-do is still in flight, runPlanTaskStart must settle the duplicate plan task (record Error,
// clear Queue / start_attempt / start_op_id / dispatch_action_key) without failing the to-do,
// so neither releaseReconnectClaim nor later sweeps/recovery re-dispatch the duplicate.
func TestDuplicateWorkspaceInFlightSettlesDuplicatePlanAndQueue(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const homeDir = "/home/me"
	const repoRoot = homeDir + "/code/app"

	hub := newPendingLaunchHub(homeDir, repoRoot)
	for i := range hub.devices {
		if hub.devices[i].ID == "box" {
			hub.devices[i].StartIdempotency = true
		}
	}
	hub.mu.Lock()
	hub.holdNext = true
	hub.mu.Unlock()
	released := false
	releaseStart := func() {
		if !released {
			released = true
			close(hub.release)
		}
	}

	s := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	defer s.Close()
	defer releaseStart()

	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":      "Original in-flight launch",
			"goal":       "Keep original launch healthy when a duplicate hits workspace_start_in_flight",
			"role":       "worker",
			"machine":    "box",
			"cwd":        repoRoot,
			"workspace":  map[string]any{"existing": repoRoot, "queue": false},
			"prompt":     "Run checks",
			"done_when":  []string{"Checks completed"},
			"permission": "default",
		}},
	}); err != nil {
		t.Fatalf("task_plan: %v", err)
	}
	select {
	case <-hub.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for original session.start")
	}

	todoID, _, _, _, found := findTodoByTitle(t, s, "Original in-flight launch")
	if !found || todoID == "" {
		t.Fatal("original todo not found")
	}
	origRow, err := database.GetTodo(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	origRun, err := database.ReadTodoRun(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}

	// Seed a duplicate started plan for the same to-do with a reconnect queue, start_attempt,
	// start_op_id, and dispatch_action_key. NodeConnected will dispatch it concurrently against
	// the same workspace while the original launch is blocked in session.start.
	const dupPlanID = "plan_dup_ws_inflight"
	now := time.Now().UTC()
	dupTasks, err := json.Marshal([]map[string]any{{
		"title":               "Duplicate queued launch",
		"goal":                "Must settle without touching the to-do",
		"role":                "worker",
		"machine":             "box",
		"cwd":                 repoRoot,
		"workspace":           map[string]any{"existing": repoRoot, "queue": false},
		"prompt":              "Run checks",
		"permission":          "default",
		"todo_id":             todoID,
		"todo_run":            origRun,
		"start_op_id":         "op-dup-inflight",
		"dispatch_action_key": "act-dup-inflight",
		"start_attempt": map[string]any{
			"idempotency_key": proto.NewStartIdempotencyKey(now),
			"machine_id":      "box",
			"launcher":        "claude",
			"since":           now,
		},
		"queue": map[string]any{
			"attempt":           0,
			"key":               "machine_reconnect",
			"queued_at":         origRow.CreatedAt,
			"next_at":           now.Add(10 * time.Minute),
			"reason":            "waiting for computer",
			"reconnect_machine": "box",
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`INSERT INTO task_plans (id, conversation, tasks, state, has_queue, created_at, updated_at)
			 VALUES ($1, 'conv1', $2::jsonb, 'started', true, $3, $3)`,
			dupPlanID, dupTasks, now)
		return err
	}); err != nil {
		t.Fatalf("insert duplicate plan: %v", err)
	}

	type dupStoredTask struct {
		TodoID            string          `json:"todo_id"`
		Error             string          `json:"error"`
		ErrorCode         string          `json:"error_code"`
		StartOpID         string          `json:"start_op_id"`
		DispatchActionKey string          `json:"dispatch_action_key"`
		StartAttempt      json.RawMessage `json:"start_attempt"`
		Queue             json.RawMessage `json:"queue"`
	}
	loadDupPlan := func() (dupStoredTask, bool, bool) {
		var tasksRaw json.RawMessage
		var hasQueue bool
		if err := database.QueryRow(ctx, `SELECT tasks, COALESCE(has_queue, false) FROM task_plans WHERE id = $1`, dupPlanID).Scan(&tasksRaw, &hasQueue); err != nil {
			return dupStoredTask{}, false, false
		}
		var tasks []dupStoredTask
		if err := json.Unmarshal(tasksRaw, &tasks); err != nil || len(tasks) == 0 {
			return dupStoredTask{}, false, false
		}
		return tasks[0], hasQueue, true
	}

	s.NodeConnected(ctx, "box")

	// Wait for the duplicate attempt to hit workspace_start_in_flight and finish its handler.
	waitWorkspaceCond(t, "duplicate launch rejected by workspace_start_in_flight", func() bool {
		_, rejects := hub.calls()
		return rejects >= 1
	})
	// Wait for the duplicate plan task to be settled (error recorded, queue & attempt cleared).
	waitWorkspaceCond(t, "duplicate plan task settled with cleared queue and start_attempt", func() bool {
		pt, hasQueue, ok := loadDupPlan()
		return ok && pt.Error != "" && !hasQueue && len(pt.Queue) == 0 && len(pt.StartAttempt) == 0 && pt.StartOpID == "" && pt.DispatchActionKey == ""
	})

	pt, hasQueue, ok := loadDupPlan()
	if !ok {
		t.Fatal("duplicate plan missing")
	}
	if pt.ErrorCode != proto.CodeWorkspaceStartInFlight {
		t.Fatalf("duplicate plan error_code = %q, want %q", pt.ErrorCode, proto.CodeWorkspaceStartInFlight)
	}
	if hasQueue || len(pt.Queue) != 0 || len(pt.StartAttempt) != 0 || pt.StartOpID != "" || pt.DispatchActionKey != "" {
		t.Fatalf("duplicate plan left unsettled: task=%+v hasQueue=%v", pt, hasQueue)
	}

	// The to-do itself must remain open and active (not marked start_failed).
	midRow, err := database.GetTodo(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	if midRow.DoneAt != nil || midRow.StartError != "" {
		t.Fatalf("duplicate refusal corrupted to-do state: DoneAt=%v StartError=%q", midRow.DoneAt, midRow.StartError)
	}
	getRaw, err := runToolJSON(t, s, "conv1", "task_get", map[string]any{"id": todoID})
	if err != nil {
		t.Fatalf("task_get while original still starting: %v", err)
	}
	phase, workingReason, _, startErr, hasFail, _ := parseTaskGetReply(t, getRaw)
	if phase != "working" || workingReason != "starting" || startErr != "" || hasFail {
		t.Fatalf("task_get after duplicate refusal = phase:%q working:%q startErr:%q hasFail:%v",
			phase, workingReason, startErr, hasFail)
	}

	// Re-notifying NodeConnected must NOT re-claim or re-dispatch the settled duplicate plan.
	startsBefore, rejectsBefore := hub.calls()
	s.NodeConnected(ctx, "box")
	if pt2, hasQueue2, ok2 := loadDupPlan(); !ok2 || hasQueue2 || len(pt2.Queue) != 0 || pt2.Error == "" {
		t.Fatalf("duplicate plan changed after second NodeConnected: ok=%v hasQueue=%v task=%+v", ok2, hasQueue2, pt2)
	}

	// Releasing the original session.start links the live session cleanly, and no extra launch ran.
	releaseStart()
	waitWorkspaceCond(t, "original session linked cleanly", func() bool {
		_, startErr, doneAt, agents, ok := findTodoByTitle(t, s, "Original in-flight launch")
		return ok && doneAt == nil && startErr == "" && len(agents) == 1
	})
	startsAfter, rejectsAfter := hub.calls()
	if startsAfter != startsBefore || rejectsAfter != rejectsBefore {
		t.Fatalf("settled duplicate plan was re-dispatched: starts %d->%d rejects %d->%d",
			startsBefore, startsAfter, rejectsBefore, rejectsAfter)
	}
}

// Regression for Codex P2 review on PR #45363:
// If two concurrent launches for the same to-do BOTH receive workspace_start_in_flight (e.g. a
// third task occupies the workspace), they must not both drop out as duplicates and leave the
// to-do silently open with no live agent and no queue. Strictly one settles as duplicate while the
// last surviving launch falls through and records start_failed on the to-do.
func TestConcurrentWorkspaceInFlightDoubleRejectionRecordsStartFailed(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const homeDir = "/home/me"
	const repoRoot = homeDir + "/code/app"

	hub := newPendingLaunchHub(homeDir, repoRoot)
	for i := range hub.devices {
		if hub.devices[i].ID == "box" {
			hub.devices[i].StartIdempotency = true
		}
	}
	hub.mu.Lock()
	hub.holdAll = true
	hub.failHeldErr = &rpc.Error{
		Code:    proto.CodeWorkspaceStartInFlight,
		Message: "Another task session is already starting in this workspace.",
	}
	hub.mu.Unlock()
	released := false
	releaseBoth := func() {
		if !released {
			released = true
			close(hub.release)
		}
	}

	s := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	defer s.Close()
	defer releaseBoth()

	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":      "Double workspace_start_in_flight",
			"goal":       "Last surviving launch must still record start_failed",
			"role":       "worker",
			"machine":    "box",
			"cwd":        repoRoot,
			"workspace":  map[string]any{"existing": repoRoot, "queue": false},
			"prompt":     "Run checks",
			"done_when":  []string{"Checks completed"},
			"permission": "default",
		}},
	}); err != nil {
		t.Fatalf("task_plan: %v", err)
	}
	select {
	case <-hub.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for first session.start")
	}

	todoID, _, _, _, found := findTodoByTitle(t, s, "Double workspace_start_in_flight")
	if !found || todoID == "" {
		t.Fatal("todo not found")
	}
	origRow, err := database.GetTodo(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	origRun, err := database.ReadTodoRun(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}

	const dupPlanID = "plan_double_reject_ws_inflight"
	now := time.Now().UTC()
	dupTasks, err := json.Marshal([]map[string]any{{
		"title":               "Concurrent reconnect launch",
		"goal":                "Also rejected by workspace_start_in_flight",
		"role":                "worker",
		"machine":             "box",
		"cwd":                 repoRoot,
		"workspace":           map[string]any{"existing": repoRoot, "queue": false},
		"prompt":              "Run checks",
		"permission":          "default",
		"todo_id":             todoID,
		"todo_run":            origRun,
		"start_op_id":         "op-double-reject",
		"dispatch_action_key": "act-double-reject",
		"start_attempt": map[string]any{
			"idempotency_key": proto.NewStartIdempotencyKey(now),
			"machine_id":      "box",
			"launcher":        "claude",
			"since":           now,
		},
		"queue": map[string]any{
			"attempt":           0,
			"key":               "machine_reconnect",
			"queued_at":         origRow.CreatedAt,
			"next_at":           now.Add(10 * time.Minute),
			"reason":            "waiting for computer",
			"reconnect_machine": "box",
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`INSERT INTO task_plans (id, conversation, tasks, state, has_queue, created_at, updated_at)
			 VALUES ($1, 'conv1', $2::jsonb, 'started', true, $3, $3)`,
			dupPlanID, dupTasks, now)
		return err
	}); err != nil {
		t.Fatalf("insert duplicate plan: %v", err)
	}

	s.NodeConnected(ctx, "box")
	select {
	case <-hub.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for second session.start")
	}

	// Release BOTH session.start RPCs simultaneously with workspace_start_in_flight.
	releaseBoth()

	waitWorkspaceCond(t, "last surviving launch recorded start_failed and cleared duplicate queue", func() bool {
		_, startErr, doneAt, agents, ok := findTodoByTitle(t, s, "Double workspace_start_in_flight")
		if !ok || doneAt == nil || startErr == "" || len(agents) != 0 {
			return false
		}
		var dupHasQueue bool
		if err := database.QueryRow(ctx, `SELECT COALESCE(has_queue, false) FROM task_plans WHERE id = $1`, dupPlanID).Scan(&dupHasQueue); err != nil {
			return false
		}
		return !dupHasQueue
	})

	row, err := database.GetTodo(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	if row.DoneAt == nil || row.StartError == "" {
		t.Fatalf("expected start_failed after double rejection, got DoneAt=%v StartError=%q", row.DoneAt, row.StartError)
	}
	st, err := database.ReadTodoState(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	if st.State.ExecutionState != "start_failed" {
		t.Fatalf("execution_state after double rejection = %q, want start_failed", st.State.ExecutionState)
	}
	var dupHasQueue bool
	if err := database.QueryRow(ctx, `SELECT COALESCE(has_queue, false) FROM task_plans WHERE id = $1`, dupPlanID).Scan(&dupHasQueue); err != nil {
		t.Fatal(err)
	}
	if dupHasQueue {
		t.Fatal("duplicate plan kept has_queue=true after double rejection")
	}
}

// Regression for PR #45363 Non-blocking review #1:
// In-memory recovery via applyStartFailureLocked must clear DoneBy alongside DoneReason when
// recovering a start_failed to-do, matching db.TodoRow.ClearStartFailure.
func TestDelayedAutoLinkRecoveryClearsInMemoryDoneByAndDoneReason(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const homeDir = "/home/me"
	const repoRoot = homeDir + "/code/app"

	hub := newPendingLaunchHub(homeDir, repoRoot)
	hub.mu.Lock()
	hub.failErr = &rpc.Error{Code: "launcher_failed", Message: "codex exited during startup"}
	hub.mu.Unlock()

	s1 := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	if _, err := runToolJSON(t, s1, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":      "In-memory DoneBy parity",
			"goal":       "Clear DoneBy and DoneReason in memory on start_failed recovery",
			"role":       "worker",
			"machine":    "box",
			"cwd":        repoRoot,
			"workspace":  map[string]any{"existing": repoRoot, "queue": false},
			"prompt":     "Run checks",
			"done_when":  []string{"Checks completed"},
			"permission": "default",
		}},
	}); err != nil {
		t.Fatalf("task_plan: %v", err)
	}
	var todoID string
	waitWorkspaceCond(t, "start_failed persisted with creation run", func() bool {
		id, startErr, doneAt, _, ok := findTodoByTitle(t, s1, "In-memory DoneBy parity")
		if ok && doneAt != nil && startErr != "" {
			todoID = id
			return true
		}
		return false
	})
	s1.Close()

	// Seed stale done_by / done_reason on the start_failed row in Postgres so a restarted service
	// loads both fields into memory before the late creation-id session recovers the to-do.
	if err := database.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`UPDATE todos SET done_by = $2, done_reason = 'stale_reason' WHERE id = $1`,
			todoID, db.DoneByAuto)
		return err
	}); err != nil {
		t.Fatalf("seed done_by/done_reason: %v", err)
	}

	s2 := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	defer s2.Close()

	type todoListItem struct {
		ID         string     `json:"id"`
		DoneAt     *time.Time `json:"done_at"`
		DoneBy     string     `json:"done_by"`
		DoneReason string     `json:"done_reason"`
		StartError string     `json:"start_error"`
		Agents     []struct {
			SessionID string `json:"session_id"`
		} `json:"agents"`
	}
	findInList := func() (todoListItem, bool) {
		code, body := resumeHTTPJSON(t, s2, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
		}
		var resp struct {
			Todos []todoListItem `json:"todos"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("unmarshal todos: %v", err)
		}
		for _, item := range resp.Todos {
			if item.ID == todoID {
				return item, true
			}
		}
		return todoListItem{}, false
	}

	before, ok := findInList()
	if !ok || before.DoneBy != db.DoneByAuto || before.DoneReason != "stale_reason" || before.DoneAt == nil || before.StartError == "" {
		t.Fatalf("precondition failed: got %+v", before)
	}

	sess := proto.Session{
		SessionID: "sess-late-parity",
		Title:     "In-memory DoneBy parity",
		Cwd:       repoRoot,
		Agent:     "codex",
		Status:    proto.StatusWorking,
	}
	sess.SetCreationID(todoID)
	s2.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "box", Sessions: []proto.Session{sess}})

	waitWorkspaceCond(t, "delayed auto-link recovered to-do in memory", func() bool {
		cur, ok := findInList()
		return ok && cur.DoneAt == nil && cur.StartError == "" && len(cur.Agents) == 1
	})

	after, ok := findInList()
	if !ok {
		t.Fatal("todo missing after delayed recovery")
	}
	if after.DoneBy != "" || after.DoneReason != "" {
		t.Fatalf("in-memory recovery left stale DoneBy/DoneReason: done_by=%q done_reason=%q", after.DoneBy, after.DoneReason)
	}
}
