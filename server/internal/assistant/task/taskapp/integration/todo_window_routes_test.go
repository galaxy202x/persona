package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

type windowStore struct {
	*repositorystore.Store
	groups, holders atomic.Int32
	failHolders     bool
	sweep           chan (<-chan struct{})
}

func (s *windowStore) TodoGroup(ctx context.Context, id string) ([]string, error) {
	s.groups.Add(1)
	if id == "todo_unavailable" {
		return nil, errors.New("history unavailable")
	}
	return s.Store.TodoGroup(ctx, id)
}

func (s *windowStore) TodoSessionHolders(ctx context.Context, mid, sid string) ([]string, error) {
	s.holders.Add(1)
	if s.failHolders {
		return nil, errors.New("session history unavailable")
	}
	return s.Store.TodoSessionHolders(ctx, mid, sid)
}

func (s *windowStore) VisitColdTodos(ctx context.Context, cutoff time.Time, ids []string, visit func(string, int64, time.Time, time.Time, bool)) error {
	return s.Store.VisitColdTodos(ctx, cutoff, ids, func(id string, rev int64, at, supervised time.Time, leader bool) {
		visit(id, rev, at, supervised, leader)
		select {
		case s.sweep <- ctx.Done():
		default:
		}
	})
}

func newWindowStore(t *testing.T) *windowStore {
	t.Helper()
	st := &windowStore{Store: repositorystore.New(openIsolatedManagerDB(t)), sweep: make(chan (<-chan struct{}), 1)}
	zone := "UTC"
	if time.Now().UTC().Hour() < 10 {
		zone = "Etc/GMT-10"
	}
	mustSeedSetting(t, st.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "main0001", "tasks_kernel": true, "timezone": zone}))
	return st
}

func (s *windowStore) closed(t *testing.T, id string) time.Time {
	t.Helper()
	ctx := t.Context()
	at := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Second)
	mustSeedSetting(t, s.CreateTodo(ctx, db.TodoRow{ID: id, Origin: "main0001", Title: "Historical example", Notes: "Stored notes", ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: at, DoneAt: &at, DoneBy: db.DoneByReview}))
	reviews, err := json.Marshal([]map[string]any{{"at": at, "verdict": "accepted", "note": "Verified sample"}})
	mustSeedSetting(t, err)
	mustSeedSetting(t, s.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: "main0001", DoneWhen: []string{"Check results"}, State: "accepted", Reviews: reviews, UpdatedAt: at}))
	_, err = s.SeeTodo(ctx, id, &at)
	mustSeedSetting(t, err)
	_, err = s.CreateTaskBrief(ctx, db.TaskBriefRow{ID: "brief_" + id, Brief: []byte(`{"goal":"Inspect the sample","started_by":"leader","done_when":["Check results"]}`), CreatedAt: at, UpdatedAt: at})
	mustSeedSetting(t, err)
	_, err = s.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{BriefID: "brief_" + id, TodoID: id, LinkedAt: at})
	mustSeedSetting(t, err)
	return at
}

func windowHTTP(t *testing.T, svc *assistant.Service, role, method, path, body string, want int) string {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(assistant.RoleHeader, role)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("%s %s %s: %d %.200s", role, method, path, w.Code, w.Body)
	}
	return w.Body.String()
}

func TestTodoWindowColdRounds(t *testing.T) {
	st := newWindowStore(t)
	for _, id := range []string{"todo_full", "todo_extension", "todo_hidden"} {
		at := st.closed(t, id)
		if id == "todo_hidden" {
			st.privateLink(t, at, id)
		}
	}
	svc := newStopGateService(t, newStopGateHub(t), st, nil, nil)
	for _, role := range []string{"full", "extension"} {
		before := st.groups.Load()
		body := windowHTTP(t, svc, role, http.MethodGet, "/api/v1/tasks/todo_"+role+"/rounds", "", 200)
		var page assistantwire.TaskRounds
		if json.Unmarshal([]byte(body), &page) != nil || len(page.Rounds) == 0 || !strings.Contains(body, "Verified sample") || st.groups.Load() <= before {
			t.Fatalf("%s did not restore the cold review: %.300s", role, body)
		}
	}
	if body := windowHTTP(t, svc, "extension", http.MethodGet, "/api/v1/tasks/todo_hidden/rounds", "", 404); !strings.Contains(body, assistantwire.CodeTaskNotFound) || strings.Contains(body, "Verified sample") {
		t.Fatal("incorrect scope refusal", body)
	}
	for _, suffix := range []string{"", "/timeline", "/rounds", "/images/sample"} {
		windowHTTP(t, svc, "full", http.MethodGet, "/api/v1/tasks/todo_unavailable"+suffix, "", 503)
	}
}

// A topology write reports a failed history read as such. Only a task that is really gone is not found.
func TestTodoWindowTopologyReadFailure(t *testing.T) {
	st := newWindowStore(t)
	now := time.Now().UTC()
	mustSeedSetting(t, st.CreateTodo(t.Context(), db.TodoRow{ID: "todo_open", Origin: "main0001", Title: "Current example", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}))
	svc := newStopGateService(t, newStopGateHub(t), st, nil, nil)
	for _, call := range [][2]string{
		{"todo_open/split", `{"children":[{"title":"Verify","after":["ID"]}]}`},
		{"todo_open/merge", `{"source_id":"ID"}`},
		{"reorganize", `{"ids":["ID"],"part_of":""}`},
		{"reorganize", `{"ids":["todo_open"],"part_of":"ID"}`},
	} {
		send := func(id string, want int) string {
			return windowHTTP(t, svc, "full", http.MethodPost, "/api/v1/todos/"+call[0], strings.ReplaceAll(call[1], "ID", id), want)
		}
		if body := send("todo_unavailable", 500); !strings.Contains(body, "history unavailable") {
			t.Fatalf("%s hid the failed read: %s", call[0], body)
		}
		missing := 404
		if strings.Contains(call[1], `"after"`) || strings.Contains(call[1], `"part_of":"ID"`) {
			missing = 400
		}
		send("todo_missing", missing)
	}
}

func (s *windowStore) privateLink(t *testing.T, at time.Time, id string) {
	t.Helper()
	var got string
	mustSeedSetting(t, s.QueryRow(t.Context(), `INSERT INTO todo_agents(todo_id,machine_id,session_id,linked_at,released_at,cwd) VALUES ($1,'box','worker',$2,$2,$3) RETURNING todo_id`, id, at, identity.HealthDir("/example/home")).Scan(&got))
}

func TestTodoWindowPrivateSessionTake(t *testing.T) {
	for _, mode := range []string{"released", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			st := newWindowStore(t)
			st.failHolders = mode == "unavailable"
			at := st.closed(t, "todo_hidden")
			st.privateLink(t, at, "todo_hidden")
			mustSeedSetting(t, st.CreateTodo(t.Context(), db.TodoRow{ID: "todo_target", Origin: "main0001", Title: "Public task", ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: at}))
			hub := newStopGateHub(t)
			hub.setSessions("box", proto.Session{SessionID: "worker", MachineID: "box", Cwd: "/code/app", Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude"})
			svc := newStopGateService(t, hub, st, nil, nil)
			body := windowHTTP(t, svc, "extension", http.MethodPut, "/api/v1/todos/todo_target/agents/box/worker", "{}", 404)
			if !strings.Contains(body, "agent not found") || st.holders.Load() == 0 || !st.failHolders && st.groups.Load() == 0 {
				t.Fatalf("missing holder check: %s", body)
			}
			var n int
			mustSeedSetting(t, st.QueryRow(t.Context(), `SELECT count(*) FROM todo_agents WHERE todo_id='todo_target'`).Scan(&n))
			if n != 0 {
				t.Fatal("session transferred")
			}
		})
	}
}

func TestTodoWindowReopenHTTP(t *testing.T) {
	st := newWindowStore(t)
	st.closed(t, "todo_reopen")
	st.closed(t, "todo_other")
	const pr = "https://github.com/example/project/pull/7"
	// Clearing a check on reopen reads the promoted report book and writes
	// that stage back. A restored task row alone cannot clear this marker.
	mustSeedSetting(t, st.PutSetting(t.Context(), db.TodoStagesKey, map[string]any{
		"todo_reopen": map[string]any{"stage": "review", "pr": pr, "check": map[string]string{"verdict": "done"}},
		"todo_other":  map[string]string{"stage": "plan"},
	}))
	svc := newStopGateService(t, newStopGateHub(t), st, nil, nil)
	counts := func(open, closed int) {
		t.Helper()
		body := windowHTTP(t, svc, "full", http.MethodGet, "/api/v1/tasks?include=owner_rows", "", 200)
		var list assistantwire.TaskList
		if json.Unmarshal([]byte(body), &list) != nil || list.Counts.Open != open || list.Counts.Closed != closed {
			t.Fatalf("global counts %+v", list.Counts)
		}
	}
	counts(0, 2)
	before := st.groups.Load()
	windowHTTP(t, svc, "full", http.MethodPatch, "/api/v1/todos/todo_reopen", `{"done":false}`, 200)
	if st.groups.Load() <= before {
		t.Fatal("PATCH did not restore a cold group")
	}
	counts(1, 1)
	body := windowHTTP(t, svc, "full", http.MethodGet, "/api/v1/todos/todo_reopen", "", 200)
	var detail struct{ Todo assistant.Todo }
	mustSeedSetting(t, json.Unmarshal([]byte(body), &detail))
	row := detail.Todo
	if row.DoneAt != nil || row.ReopenedAt == nil || row.Brief == nil || row.Brief.ID != "brief_todo_reopen" || len(row.Lineage) != 1 || row.Lineage[0].TodoID != row.ID || !row.Lineage[0].Current || row.PRURL != pr || row.Stage != "review" {
		t.Fatalf("incomplete reopened task: %.900s", body)
	}
	saved, err := st.GetTodo(t.Context(), "todo_reopen")
	if err != nil || saved == nil || saved.DoneAt != nil || saved.ReopenedAt == nil || saved.Notes != "Stored notes" {
		t.Fatal("reopen was not durable", err)
	}
	var stages map[string]map[string]any
	mustSeedSetting(t, st.TodoStagesByID(t.Context(), []string{"todo_reopen", "todo_other"}, &stages))
	if stages["todo_reopen"]["check"] != nil || stages["todo_reopen"]["pr"] != pr || stages["todo_other"]["stage"] != "plan" {
		t.Fatal("lost stages", stages)
	}
}

// Hold the response until the scheduled sweep has considered this exact task.
type heldWindowResponse struct {
	*httptest.ResponseRecorder
	entered, release chan struct{}
	once             sync.Once
}

func (w *heldWindowResponse) Write(b []byte) (int, error) {
	w.once.Do(func() { close(w.entered); <-w.release })
	return w.ResponseRecorder.Write(b)
}

func TestTodoWindowPinnedCoreReads(t *testing.T) {
	for _, suffix := range []string{"", "/timeline"} {
		t.Run("detail"+suffix, func(t *testing.T) {
			st := newWindowStore(t)
			st.closed(t, "todo_pinned")
			svc := newStopGateService(t, newStopGateHub(t), st, &testTaskTimings{CloseEvery: 20 * time.Millisecond}, nil)
			path := "/api/v1/tasks/todo_pinned" + suffix
			w := &heldWindowResponse{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(w.release) })
			defer release()
			done := make(chan struct{})
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.Header.Set(assistant.RoleHeader, "full")
			go func() { defer close(done); svc.ServeHTTP(w, r) }()
			waitChan(t, "response", 8*time.Second, w.entered)
			before := st.groups.Load()
			stop, stopped, _ := startBusHubRun(t, svc, helloHub(t))
			defer stop()
			select {
			case end := <-st.sweep:
				waitChan(t, "scheduled sweep", 8*time.Second, end)
			case <-time.After(8 * time.Second):
				t.Fatal("no sweep candidate")
			}
			windowHTTP(t, svc, "full", http.MethodGet, path, "", 200)
			if before == 0 || st.groups.Load() != before {
				t.Fatal("sweep evicted a pinned task")
			}
			release()
			waitChan(t, "response complete", 8*time.Second, done)
			if w.Code != 200 || !strings.Contains(w.Body.String(), "todo_pinned") {
				t.Fatalf("incorrect response %d %.200s", w.Code, w.Body)
			}
			stop()
			waitChan(t, "manager stop", 8*time.Second, stopped)
		})
	}
}

type coldPieceReads struct {
	*windowStore
	plans, prerequisites atomic.Int32
}

func (s *coldPieceReads) TaskPlansByID(ctx context.Context, ids []string) ([]db.TaskPlanRow, error) {
	for _, id := range ids {
		if id == "cold_plan" {
			s.plans.Add(1)
		}
	}
	return s.Store.TaskPlansByID(ctx, ids)
}

func (s *coldPieceReads) ListTodoReadinessBlockers(ctx context.Context, ids []string) ([]db.TodoBlockerRow, error) {
	for _, id := range ids {
		if id == "todo_piece" {
			s.prerequisites.Add(1)
		}
	}
	return s.Store.ListTodoReadinessBlockers(ctx, ids)
}

func TestTodoWindowClosedRequestPieceStaysCold(t *testing.T) {
	st := &coldPieceReads{windowStore: newWindowStore(t)}
	ctx := t.Context()
	at := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Second)
	for _, row := range []db.TodoRow{
		{ID: "todo_request", RequireAcceptedAfter: true},
		{ID: "todo_piece", PartOf: "todo_request", PlanID: "cold_plan"},
	} {
		row.Title, row.ItemType, row.CreatedAt, row.UpdatedAt = row.ID, db.ItemTypeTask, at, at
		row.DoneAt, row.DoneBy = &at, db.DoneByCancelled
		mustSeedSetting(t, st.CreateTodo(ctx, row))
	}
	svc := newStopGateService(t, newStopGateHub(t), st, nil, nil)
	for _, path := range []string{"/api/v1/tasks?include=owner_rows", "/api/v1/todos"} {
		body := windowHTTP(t, svc, "full", http.MethodGet, path, "", 200)
		if !strings.Contains(body, "todo_piece") || !strings.Contains(body, "todo_request") {
			t.Fatalf("missing closed request in %s", path)
		}
		if st.groups.Load() != 0 || st.plans.Load() != 0 || st.prerequisites.Load() != 0 {
			t.Fatalf("%s read groups=%d plans=%d prerequisites=%d", path, st.groups.Load(), st.plans.Load(), st.prerequisites.Load())
		}
	}
	windowHTTP(t, svc, "full", http.MethodGet, "/api/v1/tasks/todo_piece/rounds", "", 200)
	if st.groups.Load() == 0 {
		t.Fatal("the list left the request resident")
	}
}

func TestTodoWindowClosedQuestionsStayColdOnList(t *testing.T) {
	st := newWindowStore(t)
	now := time.Now().UTC().Add(-time.Hour)
	var asks []map[string]any
	for _, id := range []string{"todo_ask_first", "todo_ask_second", "todo_ask_third"} {
		st.closed(t, id)
		asks = append(asks, map[string]any{"todo_id": id, "interaction_id": "question_" + id, "machine_id": "server", "session_id": "main0001", "questions": []string{"Review the result?"}, "asked_at": now})
	}
	mustSeedSetting(t, st.PutSetting(t.Context(), "assistant.ask_todos", asks))
	svc := newStopGateService(t, newStopGateHub(t), st, nil, nil)
	body := windowHTTP(t, svc, "full", http.MethodGet, "/api/v1/tasks?filter=active&include=owner_rows&limit=200&cards=waiting", "", 200)
	if n := st.groups.Load(); n != 0 || strings.Contains(body, "Review the result?") {
		t.Fatalf("active list promoted %d task groups or exposed a closed question", n)
	}
	detail := windowHTTP(t, svc, "full", http.MethodGet, "/api/v1/tasks/todo_ask_first/rounds", "", 200)
	if !strings.Contains(detail, "Verified sample") || st.groups.Load() == 0 {
		t.Fatal("explicit history did not load the closed review")
	}
}
