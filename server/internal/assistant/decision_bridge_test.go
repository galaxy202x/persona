package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func boolPtr(v bool) *bool { return &v }

func writeTokenFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "hub.token")
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// ---- Multi-agent reuse, soft binding, and iOS JSON compatibility ----

// Default configuration (todos section omitted / all switches false) keeps reusableTodo's original exclusivity and
// origin checks unchanged.
func TestTodosConfigDefaultOffPreservesReusableTodoRefusals(t *testing.T) {
	e := newThreadEnv(t, nil)
	putTodo(e.s, Todo{
		ID:     "todo_busy",
		Title:  "Busy Todo",
		Origin: "m1",
		Agents: []TodoAgent{{MachineID: "box", SessionID: "agent01"}},
	})
	putTodo(e.s, Todo{
		ID:     "todo_other_conv",
		Title:  "Other Conv Todo",
		Origin: "conv_other",
	})

	if _, err := e.s.toolTaskPlan(context.Background(), "m1", reuseArgs(true, "todo_busy")); err == nil ||
		!strings.Contains(err.Error(), "an agent is already working on it") {
		t.Fatalf("expected active-agent refusal with default config, got %v", err)
	}
	if _, err := e.s.toolTaskPlan(context.Background(), "m1", reuseArgs(true, "todo_other_conv")); err == nil ||
		!strings.Contains(err.Error(), "not opened from this conversation") {
		t.Fatalf("expected origin refusal with default config, got %v", err)
	}
}

// Enabling allow_multi_agent_reuse and soft_binding permits concurrent sessions on the same todo (including across
// conversations) while keeping the serialized Todo JSON 100% compatible with existing iOS clients.
func TestTodosConfigMultiAgentReuseAndSoftBindingIOSCompatible(t *testing.T) {
	now := time.Now().UTC().Add(-time.Minute)
	seedTodo := Todo{
		ID:        "todo_shared",
		Title:     "Shared Goal",
		Notes:     "initial notes",
		Origin:    "other_conv",
		CreatedAt: now,
		UpdatedAt: now,
		Spaces:    []TodoSpace{},
		Agents:    []TodoAgent{{MachineID: "box", SessionID: "agent_existing", LinkedAt: now, Title: "Worker 1", Source: "manual"}},
	}

	// Capture baseline GET /api/v1/todos JSON keys with all todos switches off (default).
	base := newThreadEnv(t, nil)
	putTodo(base.s, seedTodo)
	baseResp := base.must("GET", "/api/v1/todos", "")
	var basePayload struct {
		Todos []json.RawMessage `json:"todos"`
	}
	if err := json.Unmarshal(baseResp.Body.Bytes(), &basePayload); err != nil || len(basePayload.Todos) != 1 {
		t.Fatalf("decode baseline GET /api/v1/todos: %v (len=%d)", err, len(basePayload.Todos))
	}
	var baseFields map[string]json.RawMessage
	if err := json.Unmarshal(basePayload.Todos[0], &baseFields); err != nil {
		t.Fatalf("decode baseline todo fields: %v", err)
	}

	e := newThreadEnv(t, nil)
	e.f.hello.Todos = &assistantwire.TodosConfig{
		SoftBinding:          boolPtr(true),
		AllowMultiAgentReuse: boolPtr(true),
	}
	putTodo(e.s, seedTodo)

	// Launch two concurrent tasks on the same already-active todo from another conversation.
	res, err := e.s.toolTaskPlan(context.Background(), "m1", reuseArgs(true, "todo_shared", "todo_shared"))
	if err != nil {
		t.Fatalf("toolTaskPlan with multi-agent reuse failed: %v", err)
	}
	if strings.Count(res, "todo todo_shared on box") != 2 {
		t.Fatalf("unexpected toolTaskPlan result: %q", res)
	}
	waitFor(t, "both new agents linked to todo_shared", func() bool {
		return len(todoNow(e.s, "todo_shared").Agents) == 3
	})
	if todoCount(e.s) != 1 {
		t.Fatalf("expected 1 todo, got %d", todoCount(e.s))
	}

	// Verify GET /api/v1/todos returns standard iOS-compatible Todo JSON without introducing unknown keys.
	w := e.must("GET", "/api/v1/todos", "")
	var payload struct {
		Todos []json.RawMessage `json:"todos"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode GET /api/v1/todos: %v", err)
	}
	if len(payload.Todos) != 1 {
		t.Fatalf("expected 1 todo in JSON response, got %d", len(payload.Todos))
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload.Todos[0], &fields); err != nil {
		t.Fatalf("decode todo fields: %v", err)
	}
	for k := range fields {
		if _, ok := baseFields[k]; !ok {
			// Supervision, brief, and stage metadata are standard Todo fields populated when a plan starts on a todo.
			switch k {
			case "supervision", "brief", "stage", "stage_kind", "due_at", "due_date", "phase", "wait_state", "lineage", "plan_id", "audience", "state_revision":
			default:
				t.Fatalf("unexpected JSON key %q not in baseline iOS Todo schema", k)
			}
		}
	}
	for _, req := range []string{"id", "title", "notes", "done_at", "created_at", "updated_at", "spaces", "agents", "quiet"} {
		if _, ok := fields[req]; !ok {
			t.Fatalf("missing required iOS Todo JSON key %q", req)
		}
	}
	var decoded Todo
	if err := json.Unmarshal(payload.Todos[0], &decoded); err != nil {
		t.Fatalf("unmarshal Todo: %v", err)
	}
	if decoded.ID != "todo_shared" || len(decoded.Agents) != 3 {
		t.Fatalf("decoded todo mismatch: %+v", decoded)
	}
}

// When soft_binding is enabled, automatic linking does not hijack free external Orca /lead sessions or sessions
// declaring free/unbound mode, while Persona-started and explicitly spawned sessions still link normally. Explicit
// linkTodoSpace is a user action and is covered separately below. When soft_binding is off (default), existing space
// auto-linking behavior is unchanged.
func TestSoftBindingProtectsFreeExternalSessions(t *testing.T) {
	t.Run("soft_binding on protects free orca and lead sessions", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		e.f.hello.Todos = &assistantwire.TodosConfig{SoftBinding: boolPtr(true)}
		td := e.create("Project Work")
		e.f.setSessions("macbook")
		e.must("PUT", "/api/v1/todos/"+td.ID+"/spaces/macbook/repo", "")

		e.sessions("macbook",
			proto.Session{SessionID: "s_orca_free", Title: "Free Orca", SpaceName: "repo", Host: host.Orca, Status: proto.StatusWorking},
			proto.Session{SessionID: "s_lead_free", Title: "/lead coordination", SpaceName: "repo", Status: proto.StatusWorking},
			proto.Session{SessionID: "s_origin_free", Title: "Standalone", SpaceName: "repo", Origin: "free", StartedByPersona: true, Status: proto.StatusWorking},
			proto.Session{SessionID: "s_persona", Title: "Managed Worker", SpaceName: "repo", Host: host.Orca, StartedByPersona: true, Status: proto.StatusWorking},
		)

		// Only the Persona-started session should have been linked by the background session list.
		if got := e.todoOf("macbook", "s_persona"); got != td.ID {
			t.Fatalf("Persona-started session not linked: %q", got)
		}
		for _, sid := range []string{"s_orca_free", "s_lead_free", "s_origin_free"} {
			if got := e.todoOf("macbook", sid); got != "" {
				t.Fatalf("free external session %s was hijacked into %q by autoLinkTodos", sid, got)
			}
		}

		// Subsequent sessions.changed should continue protecting free external sessions while linking spawned / normal ones.
		e.sessions("macbook",
			proto.Session{SessionID: "s_orca_free", Title: "Free Orca", SpaceName: "repo", Host: host.Orca, Status: proto.StatusWorking},
			proto.Session{SessionID: "s_orca_pane", Title: "Orca Pane", SpaceName: "repo", PaneID: "orca:t1:l1", Status: proto.StatusWorking},
			proto.Session{SessionID: "s_lead_slot", Title: "Desk", SlotName: "/lead", SpaceName: "repo", Status: proto.StatusWorking},
			proto.Session{SessionID: "s_spawn_none", Title: "OptOut", SpaceName: "repo", SpawnFrom: "unbound", Status: proto.StatusWorking},
			proto.Session{SessionID: "s_orca_spawned", Title: "Child", SpaceName: "repo", Host: host.Orca, SpawnFrom: td.ID + "@macbook/s_persona", Status: proto.StatusWorking},
			proto.Session{SessionID: "s_herdr_normal", Title: "Herdr Worker", SpaceName: "repo", Host: host.Herdr, Status: proto.StatusWorking},
			proto.Session{SessionID: "s_leaderboard", Title: "/leaderboard", SpaceName: "repo", Status: proto.StatusWorking},
		)
		for _, sid := range []string{"s_orca_free", "s_orca_pane", "s_lead_slot", "s_spawn_none"} {
			if got := e.todoOf("macbook", sid); got != "" {
				t.Fatalf("free external session %s was hijacked into %q on autoLinkTodos", sid, got)
			}
		}
		if got := e.todoOf("macbook", "s_orca_spawned"); got != td.ID {
			t.Fatalf("explicitly spawned Orca child not linked: %q", got)
		}
		if got := e.todoOf("macbook", "s_herdr_normal"); got != td.ID {
			t.Fatalf("normal herdr session in linked space not linked: %q", got)
		}
		if got := e.todoOf("macbook", "s_leaderboard"); got != td.ID {
			t.Fatalf("/leaderboard was misclassified as /lead and skipped: %q", got)
		}
	})

	t.Run("default off preserves original auto-link behavior", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		td := e.create("Project Work")
		e.must("PUT", "/api/v1/todos/"+td.ID+"/spaces/macbook/repo", "")
		e.sessions("macbook",
			proto.Session{SessionID: "s_orca_free", Title: "Free Orca", SpaceName: "repo", Host: host.Orca, Status: proto.StatusWorking},
		)
		if got := e.todoOf("macbook", "s_orca_free"); got != td.ID {
			t.Fatalf("with soft_binding off, expected legacy auto-link to %q, got %q", td.ID, got)
		}
	})
}

func TestSoftBindingLeadMarkerUsesWordBoundaries(t *testing.T) {
	tests := []struct {
		name string
		s    proto.Session
		want bool
	}{
		{"slash lead title", proto.Session{Title: "/lead"}, true},
		{"slash lead followed by words", proto.Session{Title: "/lead coordination"}, true},
		{"standalone slash lead among words", proto.Session{SlotName: "coordination /lead"}, true},
		{"bracket lead prefix", proto.Session{Title: "[Lead] decide today"}, true},
		{"lowercase bracket lead prefix", proto.Session{AgentName: "[lead]"}, true},
		{"leaderboard title", proto.Session{Title: "/leaderboard"}, false},
		{"leads title", proto.Session{Title: "/leads"}, false},
		{"leadership title", proto.Session{Title: "/leadership review"}, false},
		{"bracket leadership is not lead prefix", proto.Session{Title: "[Leadership] review"}, false},
		{"ordinary title", proto.Session{Title: "Project work"}, false},
		{"explicit free origin", proto.Session{Title: "Project work", Origin: "free"}, true},
		{"explicit unbound spawn", proto.Session{Title: "Project work", SpawnFrom: "unbound"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isFreeExternalSession(tt.s); got != tt.want {
				t.Fatalf("isFreeExternalSession(%+v) = %v, want %v", tt.s, got, tt.want)
			}
		})
	}
}

func TestSoftBindingExplicitSpaceLinkAttachesFreeSessions(t *testing.T) {
	e := newTodoEnv(t, nil)
	e.f.hello.Todos = &assistantwire.TodosConfig{SoftBinding: boolPtr(true)}
	td := e.create("Explicit Workspace")
	sessions := []proto.Session{
		{SessionID: "s_orca", Title: "Free Orca", SpaceName: "repo", Host: host.Orca, Status: proto.StatusWorking},
		{SessionID: "s_lead", Title: "/lead coordination", SpaceName: "repo", Status: proto.StatusWorking},
		{SessionID: "s_bracket", Title: "[Lead] coordination", SpaceName: "repo", Status: proto.StatusWorking},
		{SessionID: "s_free", Title: "Standalone", SpaceName: "repo", Origin: "free", StartedByPersona: true, Status: proto.StatusWorking},
	}
	e.f.setSessions("macbook", sessions...)

	n, err := e.s.linkTodoSpace(context.Background(), td.ID, "macbook", "repo")
	if err != nil {
		t.Fatalf("linkTodoSpace: %v", err)
	}
	if n != len(sessions) {
		t.Fatalf("linkTodoSpace linked %d sessions, want %d", n, len(sessions))
	}
	for _, c := range sessions {
		if got := e.todoOf("macbook", c.SessionID); got != td.ID {
			t.Errorf("explicit linkTodoSpace skipped free session %s: todo = %q, want %q", c.SessionID, got, td.ID)
		}
	}
}

// ---- Decision bridge tests ----

// memDecisionStore is a minimal in-memory todoStore for testing todo decision routes without Postgres.
type memDecisionStore struct {
	Store
	todoStore
	mu        sync.Mutex
	todos     map[string]db.TodoRow
	decisions map[string][]db.TodoDecisionRow
}

func newMemDecisionStore(todos ...db.TodoRow) *memDecisionStore {
	m := &memDecisionStore{
		Store:     &memStore{},
		todos:     map[string]db.TodoRow{},
		decisions: map[string][]db.TodoDecisionRow{},
	}
	for _, t := range todos {
		m.todos[t.ID] = t
	}
	return m
}

func (m *memDecisionStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]db.TodoRow, 0, len(m.todos))
	for _, t := range m.todos {
		out = append(out, t)
	}
	return out, nil
}
func (m *memDecisionStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}
func (m *memDecisionStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return nil, nil
}
func (m *memDecisionStore) CreateTodo(_ context.Context, t db.TodoRow) error {
	m.mu.Lock()
	m.todos[t.ID] = t
	m.mu.Unlock()
	return nil
}
func (m *memDecisionStore) LinkTodoAgentWithSource(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
	return nil, nil
}
func (m *memDecisionStore) LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
	return nil, nil
}
func (m *memDecisionStore) AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error) {
	return true, nil, nil
}
func (m *memDecisionStore) UnlinkTodoAgent(context.Context, string, string, string) error { return nil }
func (m *memDecisionStore) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return nil
}
func (m *memDecisionStore) ListTodoDecisions(_ context.Context, todoID string, _ bool) ([]db.TodoDecisionRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]db.TodoDecisionRow(nil), m.decisions[todoID]...), nil
}
func (m *memDecisionStore) InsertTodoDecision(_ context.Context, r db.TodoDecisionRow) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.todos[r.TodoID]; !ok {
		return false, db.ErrTodoNotFound
	}
	for _, existing := range m.decisions[r.TodoID] {
		if existing.ID == r.ID || (r.SourceMessage != "" && existing.SourceMessage == r.SourceMessage && existing.Question == r.Question) {
			return false, nil
		}
	}
	m.decisions[r.TodoID] = append(m.decisions[r.TodoID], r)
	return true, nil
}
func (m *memDecisionStore) SetTodoDecisionSupersedes(_ context.Context, todoID, id, supersedesID string, _ time.Time) (*db.TodoDecisionRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.decisions[todoID]
	for i := range list {
		if list[i].ID == id {
			list[i].SupersedesID = supersedesID
			cp := list[i]
			return &cp, nil
		}
	}
	return nil, db.ErrDecisionNotFound
}
func (m *memDecisionStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}
func (m *memDecisionStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}

type capturedBridgeReq struct {
	Method  string
	Token   string
	Payload decisionBridgePayload
	RawBody string
}

// The shared insert hook covers direct writers and post-transaction receipt writers, with no event on a skipped write.
func TestDecisionBridgeInsertedDecisions(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		enabled, syncDecisions *bool
		want                   int
	}{
		{name: "default off"},
		{name: "bridge disabled", enabled: boolPtr(false), syncDecisions: boolPtr(true)},
		{name: "decision sync disabled", enabled: boolPtr(true), syncDecisions: boolPtr(false)},
		{name: "enabled", enabled: boolPtr(true), syncDecisions: boolPtr(true), want: 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var got []decisionBridgePayload
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload decisionBridgePayload
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				mu.Lock()
				got = append(got, payload)
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()
			now := decisionNow()
			st := newMemDecisionStore(db.TodoRow{ID: "td_direct", Title: "Direct decisions", CreatedAt: now, UpdatedAt: now})
			e := newTodoEnv(t, st)
			e.s.dbridge.setClient(srv.Client())
			e.f.hello.Todos = &assistantwire.TodosConfig{DecisionBridge: &assistantwire.DecisionBridgeConfig{
				Enabled: tc.enabled, SyncTodoDecisions: tc.syncDecisions,
				Endpoint: srv.URL, TokenFile: writeTokenFile(t, "fixture-bridge-auth", 0o600), TimeoutMS: 2000,
			}}
			defer e.s.dbridge.wait()
			ctx := context.Background()
			if err := e.s.ensureTodosLoaded(ctx); err != nil {
				t.Fatal(err)
			}
			wantRows := map[string]db.TodoDecisionRow{}
			for _, source := range []string{db.DecisionManual, db.DecisionAgent, db.DecisionCard, db.DecisionOutcome} {
				row := db.TodoDecisionRow{ID: "dec_insert_" + source, TodoID: "td_direct", Question: "Proceed?",
					Choice: "Proceed", Source: source, CreatedAt: now}
				if inserted, err := e.s.insertDecision(ctx, st, row); err != nil || !inserted {
					t.Fatalf("insert %s: inserted=%v err=%v", source, inserted, err)
				}
				wantRows[row.ID] = row
				if inserted, err := e.s.insertDecision(ctx, st, row); err != nil || inserted {
					t.Fatalf("repeat %s: inserted=%v err=%v", source, inserted, err)
				}
				// Receipt writers persist transactionally, then call the hook only for a first write.
				row.ID = "dec_receipt_" + source
				if inserted, err := st.InsertTodoDecision(ctx, row); err != nil || !inserted {
					t.Fatalf("receipt %s: inserted=%v err=%v", source, inserted, err)
				}
				e.s.decisionInserted(ctx, row)
				wantRows[row.ID] = row
			}
			if inserted, err := e.s.insertDecision(ctx, st, db.TodoDecisionRow{ID: "dec_failed", TodoID: "missing"}); inserted || !errors.Is(err, db.ErrTodoNotFound) {
				t.Fatalf("failed insert: inserted=%v err=%v", inserted, err)
			}
			e.s.dbridge.wait()
			mu.Lock()
			defer mu.Unlock()
			if len(got) != tc.want {
				t.Fatalf("callbacks=%d, want %d", len(got), tc.want)
			}
			seen := map[string]bool{}
			for _, payload := range got {
				if payload.Event != bridgeEventTodoDecisionCreated || payload.Decision == nil {
					t.Fatalf("unexpected decision event: %+v", payload)
				}
				row, ok := wantRows[payload.Decision.ID]
				if !ok || seen[row.ID] {
					t.Fatalf("unexpected or repeated decision %q", payload.Decision.ID)
				}
				seen[row.ID] = true
				if payload.TodoID != row.TodoID || payload.TodoTitle != "Direct decisions" ||
					payload.Decision.Source != row.Source || payload.Decision.Choice != row.Choice {
					t.Fatalf("incorrect persisted decision: %+v", payload)
				}
			}
		})
	}
}

func TestDecisionBridgeInteractionResolvedAndTodoDecisions(t *testing.T) {
	var mu sync.Mutex
	var got []capturedBridgeReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var body []byte
		var p decisionBridgePayload
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&p); err == nil {
			body, _ = json.Marshal(p)
		}
		mu.Lock()
		got = append(got, capturedBridgeReq{
			Method:  r.Method,
			Token:   r.Header.Get("X-Lead-Token"),
			Payload: p,
			RawBody: string(body),
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	const secretToken = "test-lead-token-xyz-987654"
	tokenPath := writeTokenFile(t, secretToken+"\n", 0o600)

	now := time.Now().UTC()
	st := newMemDecisionStore(db.TodoRow{ID: "td_1", Title: "Ship Phase 1", CreatedAt: now, UpdatedAt: now})
	e := newTodoEnv(t, st)
	e.s.dbridge.setClient(srv.Client())
	e.f.hello.Todos = &assistantwire.TodosConfig{
		DecisionBridge: &assistantwire.DecisionBridgeConfig{
			Enabled:           boolPtr(true),
			Endpoint:          srv.URL + "/api/cockpit/decision/approve",
			TokenFile:         tokenPath,
			TimeoutMS:         2000,
			SyncApprovals:     boolPtr(true),
			SyncTodoDecisions: boolPtr(true),
		},
	}

	// Ensure todos are loaded and link a session so TodoID/TodoTitle are populated on InteractionResolved.
	if err := e.s.linkTodoAgent(context.Background(), "td_1", "box", "sess_1", "Worker", "/repo", "claude"); err != nil {
		t.Fatal(err)
	}

	// 1. Permission approval card (cardDecisions skips permissions, decision_bridge MUST NOT skip them).
	e.s.InteractionResolved(context.Background(), InteractionResolved{
		Status: "resolved",
		Interaction: proto.Interaction{
			ID:        "ix_perm_1",
			MachineID: "box",
			SessionID: "sess_1",
			Kind:      proto.IxPermission,
			ToolName:  "Bash",
			Summary:   "Run deploy check",
			Secret:    true,
		},
		Resolution: proto.Resolution{
			Allow:  boolPtr(true),
			Values: map[string]string{"password": "must-not-leak-secret"},
		},
	})

	// 2. Failed interaction must be ignored by decision_bridge.
	e.s.InteractionResolved(context.Background(), InteractionResolved{
		Status:      "failed",
		Interaction: proto.Interaction{ID: "ix_failed", MachineID: "box", SessionID: "sess_1", Kind: proto.IxPermission},
		Resolution:  proto.Resolution{Allow: boolPtr(true)},
	})

	// 3. POST /api/v1/todos/{id}/decisions -> todo_decision_created.
	w1 := e.must("POST", "/api/v1/todos/td_1/decisions", `{"question":"Deploy strategy?","choice":"Canary first","reason":"Lower blast radius"}`)
	var created1 struct {
		Decision db.TodoDecisionRow `json:"decision"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &created1); err != nil {
		t.Fatal(err)
	}
	w2 := e.must("POST", "/api/v1/todos/td_1/decisions", `{"question":"Deploy strategy?","choice":"Blue-green"}`)
	var created2 struct {
		Decision db.TodoDecisionRow `json:"decision"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &created2); err != nil {
		t.Fatal(err)
	}

	// 4. PATCH /api/v1/todos/{id}/decisions/{did} -> todo_decision_updated.
	e.must("PATCH", "/api/v1/todos/td_1/decisions/"+created2.Decision.ID, `{"supersedes_id":"`+created1.Decision.ID+`"}`)

	e.s.dbridge.wait()

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 4 {
		t.Fatalf("expected 4 bridge callbacks (1 approval + 2 created + 1 updated), got %d: %+v", len(got), got)
	}
	events := map[string]int{}
	for _, req := range got {
		if req.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", req.Method)
		}
		if req.Token != secretToken {
			t.Errorf("X-Lead-Token = %q, want %q", req.Token, secretToken)
		}
		if strings.Contains(req.RawBody, "must-not-leak-secret") {
			t.Errorf("secret resolution value leaked into bridge payload: %s", req.RawBody)
		}
		events[req.Payload.Event]++
		if req.Payload.Event == bridgeEventInteractionResolved {
			if req.Payload.Interaction == nil || req.Payload.Interaction.ID != "ix_perm_1" {
				t.Errorf("unexpected interaction payload: %+v", req.Payload)
			}
			if req.Payload.Approved == nil || !*req.Payload.Approved {
				t.Errorf("expected Approved=true, got %+v", req.Payload.Approved)
			}
			if req.Payload.TodoID != "td_1" || req.Payload.TodoTitle != "Ship Phase 1" {
				t.Errorf("expected todo metadata td_1/Ship Phase 1, got %q/%q", req.Payload.TodoID, req.Payload.TodoTitle)
			}
		}
		if req.Payload.Event == bridgeEventTodoDecisionUpdated {
			if req.Payload.Decision == nil || req.Payload.Decision.SupersedesID != created1.Decision.ID {
				t.Errorf("unexpected updated decision payload: %+v", req.Payload.Decision)
			}
		}
	}
	if events[bridgeEventInteractionResolved] != 1 || events[bridgeEventTodoDecisionCreated] != 2 || events[bridgeEventTodoDecisionUpdated] != 1 {
		t.Fatalf("unexpected event counts: %+v", events)
	}
}

// Downstream 500 errors and timeouts are non-blocking, logged safely without leaking the token, and never break
// Persona's main InteractionResolved or Todo decision HTTP flows.
func TestDecisionBridgeDownstreamFailureAndTimeoutDoNotBreakMainFlow(t *testing.T) {
	const secretToken = "super-secret-lead-token-do-not-log"
	tokenPath := writeTokenFile(t, secretToken, 0o600)

	var logMu sync.Mutex
	var logs []string
	captureLog := func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, format)
		logMu.Unlock()
	}

	t.Run("downstream 500 does not fail todo decision HTTP response", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		now := time.Now().UTC()
		st := newMemDecisionStore(db.TodoRow{ID: "td_500", Title: "Resilient Todo", CreatedAt: now, UpdatedAt: now})
		f := newFakeHub().withMachine()
		f.hello.Todos = &assistantwire.TodosConfig{
			DecisionBridge: &assistantwire.DecisionBridgeConfig{
				Enabled:           boolPtr(true),
				Endpoint:          srv.URL,
				TokenFile:         tokenPath,
				TimeoutMS:         1000,
				SyncApprovals:     boolPtr(true),
				SyncTodoDecisions: boolPtr(true),
			},
		}
		s := newServiceOn(t, f, st)
		s.logf = captureLog
		s.dbridge.setClient(srv.Client())
		e := &todoEnv{t: t, s: s, f: f}

		w := e.do("POST", "/api/v1/todos/td_500/decisions", `{"question":"Proceed?","choice":"Yes"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("POST decision status = %d, want 200 (%s)", w.Code, w.Body.String())
		}
		s.dbridge.wait()
	})

	t.Run("downstream timeout is non-blocking and does not fail main flow", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer func() {
			close(release)
			srv.Close()
		}()

		now := time.Now().UTC()
		st := newMemDecisionStore(db.TodoRow{ID: "td_slow", Title: "Slow Downstream", CreatedAt: now, UpdatedAt: now})
		f := newFakeHub().withMachine()
		f.hello.Todos = &assistantwire.TodosConfig{
			DecisionBridge: &assistantwire.DecisionBridgeConfig{
				Enabled:           boolPtr(true),
				Endpoint:          srv.URL,
				TokenFile:         tokenPath,
				TimeoutMS:         80,
				SyncApprovals:     boolPtr(true),
				SyncTodoDecisions: boolPtr(true),
			},
		}
		s := newServiceOn(t, f, st)
		s.logf = captureLog
		s.dbridge.setClient(srv.Client())
		e := &todoEnv{t: t, s: s, f: f}

		start := time.Now()
		s.InteractionResolved(context.Background(), InteractionResolved{
			Status:      "resolved",
			Interaction: proto.Interaction{ID: "ix_slow", MachineID: "box", SessionID: "s1", Kind: proto.IxPlan},
			Resolution:  proto.Resolution{Approve: boolPtr(true)},
		})
		w := e.do("POST", "/api/v1/todos/td_slow/decisions", `{"question":"Ship?","choice":"Yes"}`)
		elapsed := time.Since(start)
		if w.Code != http.StatusOK {
			t.Fatalf("POST decision status = %d, want 200", w.Code)
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("main flow blocked on slow bridge: took %v", elapsed)
		}
		s.dbridge.wait()
	})

	logMu.Lock()
	defer logMu.Unlock()
	for _, line := range logs {
		if strings.Contains(line, secretToken) {
			t.Fatalf("token leaked into logs: %q", line)
		}
	}
}

func TestDecisionBridgeTokenFileValidation(t *testing.T) {
	// Valid 0600 regular file passes.
	okFile := writeTokenFile(t, "  my-valid-token\n", 0o600)
	tok, err := readBridgeTokenFile(okFile)
	if err != nil || tok != "my-valid-token" {
		t.Fatalf("readBridgeTokenFile valid = %q, %v", tok, err)
	}

	// Overly permissive 0644 file is rejected.
	wideFile := writeTokenFile(t, "secret-value", 0o644)
	if _, err := readBridgeTokenFile(wideFile); err == nil || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("expected permission error without leaking token, got %v", err)
	}

	// Symlink is rejected.
	linkPath := filepath.Join(t.TempDir(), "link.token")
	if err := os.Symlink(okFile, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := readBridgeTokenFile(linkPath); err == nil {
		t.Fatal("expected symlink token_file to be rejected")
	}

	// Directory is rejected.
	if _, err := readBridgeTokenFile(t.TempDir()); err == nil {
		t.Fatal("expected directory token_file to be rejected")
	}

	// Empty file is rejected.
	emptyFile := writeTokenFile(t, "   \n", 0o600)
	if _, err := readBridgeTokenFile(emptyFile); err == nil {
		t.Fatal("expected empty token_file to be rejected")
	}

	// Invalid token_file prevents sending an unauthenticated HTTP request.
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	e := newTodoEnv(t, nil)
	e.s.dbridge.setClient(srv.Client())
	e.f.hello.Todos = &assistantwire.TodosConfig{
		DecisionBridge: &assistantwire.DecisionBridgeConfig{
			Enabled:       boolPtr(true),
			Endpoint:      srv.URL,
			TokenFile:     wideFile,
			SyncApprovals: boolPtr(true),
		},
	}
	e.s.InteractionResolved(context.Background(), InteractionResolved{
		Status:      "resolved",
		Interaction: proto.Interaction{ID: "ix_1", MachineID: "box", SessionID: "s1", Kind: proto.IxPermission},
		Resolution:  proto.Resolution{Allow: boolPtr(true)},
	})
	e.s.dbridge.wait()
	if called {
		t.Fatal("bridge sent request despite invalid token_file")
	}
}

func TestDecisionBridgeEndpointValidation(t *testing.T) {
	valid := []string{
		"https://bridge.example.test/api/decision",
		"https://127.0.0.1:8790/api/decision",
		"http://127.0.0.1:8790/api/decision",
		"http://localhost:8790/api/decision",
		"http://[::1]:8790/api/decision",
	}
	for _, endpoint := range valid {
		if !decisionBridgeEndpointAllowed(endpoint) {
			t.Errorf("expected endpoint to be allowed: %s", endpoint)
		}
	}
	invalid := []string{
		"http://bridge.example.test/api/decision",
		"http://127.0.0.1.example.test/api/decision",
		"http://192.0.2.10:8790/api/decision",
		"http://[2001:db8::1]:8790/api/decision",
		"ftp://127.0.0.1/api/decision",
		"://not-a-url",
	}
	for _, endpoint := range invalid {
		if decisionBridgeEndpointAllowed(endpoint) {
			t.Errorf("expected endpoint to be rejected: %s", endpoint)
		}
	}
}

type bridgeRoundTripFunc func(*http.Request) (*http.Response, error)

func (f bridgeRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDecisionBridgeRejectsNonLoopbackHTTPBeforeSending(t *testing.T) {
	for _, endpoint := range []string{
		"http://bridge.example.test/api/decision",
		"http://127.0.0.1.example.test/api/decision",
	} {
		called := false
		s := &Service{logf: func(string, ...any) {}}
		s.dbridge.setClient(&http.Client{Transport: bridgeRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			called = true
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
		})})
		s.postDecisionBridge(&assistantwire.DecisionBridgeConfig{TimeoutMS: 1000}, endpoint, "test", []byte(`{}`))
		if called {
			t.Fatalf("bridge sent token-bearing request to forbidden plaintext endpoint %s", endpoint)
		}
	}
}

func TestDecisionBridgeDoesNotFollowRedirects(t *testing.T) {
	const secretToken = "redirect-test-lead-token"
	tokenPath := writeTokenFile(t, secretToken, 0o600)

	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var mu sync.Mutex
			var firstTokens []string
			targetRequests := 0
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				targetRequests++
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
			}))
			defer target.Close()

			redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				firstTokens = append(firstTokens, r.Header.Get(decisionBridgeTokenHeader))
				mu.Unlock()
				http.Redirect(w, r, target.URL+"/collect", status)
			}))
			defer redirect.Close()

			s := &Service{logf: func(string, ...any) {}}
			s.postDecisionBridge(&assistantwire.DecisionBridgeConfig{TokenFile: tokenPath, TimeoutMS: 1000},
				redirect.URL+"/start", "test", []byte(`{}`))

			mu.Lock()
			tokens := append([]string(nil), firstTokens...)
			hits := targetRequests
			mu.Unlock()
			if hits != 0 {
				t.Fatalf("redirect target received %d requests; CheckRedirect must stop following %d", hits, status)
			}
			if len(tokens) != 1 || tokens[0] != secretToken {
				t.Fatalf("original request tokens = %v, want exactly the configured token", tokens)
			}
		})
	}
}
