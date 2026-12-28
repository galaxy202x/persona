package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Distinguish the request from the independent token sync on first load.
type workspaceRequestKey struct{}
type workspaceRequests struct{ service http.Handler }

func (h workspaceRequests) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.service.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), workspaceRequestKey{}, true)))
}

type historyHub struct {
	inboxHub
	reads atomic.Int32
}

func (h *historyHub) DeviceCall(ctx context.Context, call w.DeviceCall) (json.RawMessage, error) {
	if call.Method == w.DeviceSessionsList && ctx.Value(workspaceRequestKey{}) == true {
		h.reads.Add(1)
	}
	return h.inboxHub.DeviceCall(ctx, call)
}

type workspaceReadStore struct {
	*repositorystore.Store
	builds atomic.Int32
}

func (s *workspaceReadStore) ListTodoStateChanges(ctx context.Context, ids []string, known map[string]string) (map[string]db.TodoStateRow, map[string]string, error) {
	s.builds.Add(1)
	return s.Store.ListTodoStateChanges(ctx, ids, known)
}

func TestTaskWorkspaceHistoryPostgres(t *testing.T) {
	const module = "task-workspace"
	if !slices.ContainsFunc(kernel.Builtin(), func(m modapi.Module) bool { return m.Info().ID == module }) {
		t.Skip("Task Workspace is not compiled into this build")
	}
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(database.TruncateForTest(ctx))
	store := &workspaceReadStore{Store: repositorystore.New(database)}
	const release = "dir_release"
	const directionLabel = "Release Readiness"
	must(store.PutSetting(ctx, "assistant", map[string]any{"tasks_kernel": true, "todos_v2": false, "leaders": []string{release}}))
	must(store.PutSetting(ctx, "modules", assistant.ModuleSwitch{Enabled: []string{module}}))
	must(store.PutSetting(ctx, "assistant.directions", map[string]map[string]string{release: {"name": directionLabel}}))
	const web, api, docs = "repo_web", "repo_api", "repo_docs"
	catalog := repository.Catalog{Revision: 1}
	for id, path := range map[string]string{web: "web-ui", api: "api-tools", docs: "docs-site"} {
		identity, err := repository.Parse("https://github.com/example/"+path, "")
		must(err)
		catalog.Repositories = append(catalog.Repositories, repository.CatalogEntry{ID: id, Identity: identity})
	}
	must(store.PutSetting(ctx, repository.CatalogKey, catalog))

	const root, parentTitle = "todo_history_parent", "Coordinate rollout"
	const alpha, beta, gamma, fallback = "todo_history_alpha", "todo_history_beta", "todo_history_gamma", "todo_history_fallback"
	const cancelled, misc = "todo_history_cancelled", "todo_history_misc"
	completed := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	latest := completed.Add(3 * time.Hour)
	fallbackTime := completed.Add(2 * time.Hour)
	for _, seed := range []struct {
		row   db.TodoRow
		repos []repository.TaskInput
	}{
		{row: db.TodoRow{ID: root, Title: parentTitle, DirectionID: release, UpdatedAt: completed}},
		{row: db.TodoRow{ID: alpha, Title: "Build manifest", PartOf: root, UpdatedAt: latest, DoneAt: &completed}, repos: []repository.TaskInput{{RepoID: web}}},
		{row: db.TodoRow{ID: beta, Title: "Publish package", PartOf: root, UpdatedAt: latest, DoneAt: &completed}, repos: []repository.TaskInput{{RepoID: web}, {RepoID: api}}},
		{row: db.TodoRow{ID: gamma, Title: "Sign artifacts", PartOf: root, UpdatedAt: completed, DoneAt: &completed}},
		{row: db.TodoRow{ID: fallback, Title: "Archive notes", PartOf: root, CreatedAt: fallbackTime, DoneAt: &fallbackTime}, repos: []repository.TaskInput{{RepoID: docs}}},
		{row: db.TodoRow{ID: cancelled, Title: "Retire old build", PartOf: root, UpdatedAt: latest, DoneAt: &completed, DoneBy: db.DoneByCancelled}},
		{row: db.TodoRow{ID: misc, Title: "Tidy loose ends", UpdatedAt: completed, DoneAt: &completed}},
		{row: db.TodoRow{ID: "todo_history_personal", Title: "Buy milk", DirectionID: release, UpdatedAt: completed, DoneAt: &completed, ItemType: db.ItemTypePersonal}},
	} {
		row := seed.row
		if row.ItemType == "" {
			row.ItemType = db.ItemTypeTask
		}
		if row.CreatedAt.IsZero() {
			row.CreatedAt = completed.Add(-time.Hour)
		}
		if len(seed.repos) == 0 {
			must(store.CreateTodo(ctx, row))
		} else {
			must(store.CreateTodoWithRepositories(ctx, row, repository.CreateBindings{
				CatalogRevision: &catalog.Revision, Repositories: seed.repos,
			}))
		}
	}
	// A child created by a manager before explicit direction ownership inherits from its parent.
	var inherited int
	must(database.QueryRow(ctx, `WITH legacy AS (UPDATE todos SET direction_stored = false WHERE part_of = $1 RETURNING id)
		SELECT count(*) FROM legacy`, root).Scan(&inherited))
	if inherited != 5 {
		t.Fatalf("seeded %d inherited children, want 5", inherited)
	}
	_, err = database.LinkTodoAgent(ctx, root, "server", "run", "Agent", "/project", "claude", "", completed)
	must(err)
	hub := new(historyHub)
	svc := workspaceRequests{newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return store },
		ModulesOff: assistant.ReadModuleSwitch(ctx, store, t.Logf), Logf: t.Logf})}
	const prefix = modapi.TaskWorkspacePath
	read := func(t *testing.T, query string) modapi.WorkspaceHistoryPage {
		t.Helper()
		return request[modapi.WorkspaceHistoryPage](t, svc, http.MethodGet, prefix+"/history?"+query, "full", nil, 200)
	}
	readBoard := func(query string) modapi.WorkspaceBoard {
		t.Helper()
		return request[modapi.WorkspaceBoard](t, svc, http.MethodGet, prefix+"/board?include_open_children=true&direction="+release+query, "full", nil, 200)
	}
	doneIDs := []modapi.WorkspaceTaskID{alpha, beta, fallback, gamma}
	read(t, "limit=1")
	read(t, "status=cancelled")
	if hub.reads.Load() != 0 || store.builds.Load() != 1 {
		t.Fatalf("two history queries made %d live reads and %d projections", hub.reads.Load(), store.builds.Load())
	}
	board := readBoard("")
	readBoard("")
	if hub.reads.Load() == 0 || store.builds.Load() != 2 {
		t.Fatalf("board reads made %d live reads and %d total projections", hub.reads.Load(), store.builds.Load())
	}
	if len(board.DirectionGroups) != 1 || board.DirectionGroups[0].DirectionID != release || board.DirectionGroups[0].Counts.Done != len(doneIDs) {
		t.Fatalf("board direction groups = %+v", board.DirectionGroups)
	}
	for _, group := range board.StatusGroups {
		if group.Key == w.TodoBoardSectionKeyDone && (group.TotalCount != len(doneIDs) || len(group.Entries) != 0) {
			t.Fatalf("board should count the folded children without entries: %+v", group)
		}
		for _, entry := range group.Entries {
			if entry.TodoID == root && (!slices.Contains(entry.FoldedChildIds, wireids.TodoID(alpha)) || entry.FoldedCount != len(doneIDs)+1) {
				t.Fatalf("board parent lacks folded history: %+v", entry)
			}
		}
	}

	direction := "direction=" + release
	for _, tc := range []struct {
		name, query string
		want        []modapi.WorkspaceTaskID
	}{
		{"all folded children", "status=done&" + direction, doneIDs},
		{"all directions by default", "", []modapi.WorkspaceTaskID{alpha, beta, fallback, gamma, misc}},
		{"uncategorized", "direction=__uncategorized__", []modapi.WorkspaceTaskID{misc}},
		{"cancelled child", "status=cancelled&" + direction, []modapi.WorkspaceTaskID{cancelled}},
		{"single repository", "repository=repo_api", []modapi.WorkspaceTaskID{beta}},
		{"repository union", direction + "&repository=repo_web,repo_api&repository=repo_docs&repository=repo_web", []modapi.WorkspaceTaskID{alpha, beta, fallback}},
		{"no matching repository", "repository=repo_missing", nil},
		{"title search", direction + "&q=+mAnIfEst+", []modapi.WorkspaceTaskID{alpha}},
		{"parent search outside repository filter", direction + "&repository=repo_api&q=ROLLout", []modapi.WorkspaceTaskID{beta}},
		{"direction search", "q=rEaDiNeSS", doneIDs},
		{"repository label search", direction + "&q=API-TOOLS", []modapi.WorkspaceTaskID{beta}},
		{"no matches", "direction=dir_missing", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := read(t, tc.query)
			var got []modapi.WorkspaceTaskID
			for _, item := range page.Items {
				got = append(got, item.ID)
			}
			if page.Items == nil || !slices.Equal(got, tc.want) || page.TotalCount != len(tc.want) || page.NextCursor != "" {
				t.Fatalf("history = %+v, want %v", page, tc.want)
			}
		})
	}
	repoBoard := readBoard("&repository=repo_web,repo_api&repository=repo_docs")
	if total := read(t, direction+"&repository=repo_web,repo_api&repository=repo_docs").TotalCount; total != repoBoard.DirectionGroups[0].Counts.Done {
		t.Fatalf("repository history count = %d, board = %+v", total, repoBoard.DirectionGroups)
	}
	var cursor string
	for i, id := range doneIDs {
		params := direction + "&limit=1"
		if cursor != "" {
			params += "&cursor=" + url.QueryEscape(cursor)
		}
		page := read(t, params)
		if len(page.Items) != 1 || page.Items[0].ID != id || page.TotalCount != len(doneIDs) || (page.NextCursor != "") != (i+1 < len(doneIDs)) {
			t.Fatalf("page %d = %+v, want task %s", i+1, page, id)
		}
		item := page.Items[0]
		if item.Phase != modapi.WorkspaceHistoryDone || item.DirectionID != release || item.DirectionLabel != directionLabel || item.PartOf != root || item.ParentTitle != parentTitle {
			t.Errorf("history item lost phase or context: %+v", item)
		}
		if id == fallback && !item.UpdatedAt.Equal(fallbackTime) {
			t.Errorf("fallback timestamp = %s, want %s", item.UpdatedAt, fallbackTime)
		}
		cursor = page.NextCursor
	}
	stopped := read(t, "status=cancelled&"+direction).Items
	if len(stopped) != 1 || stopped[0].Phase != modapi.WorkspaceHistoryCancelled || stopped[0].PartOf != root || stopped[0].ParentTitle != parentTitle {
		t.Fatalf("cancelled history = %+v", stopped)
	}
	request[struct{}](t, svc, http.MethodGet, prefix+"/history?cursor=bad", "full", nil, http.StatusBadRequest)
	request[struct{}](t, svc, http.MethodGet, prefix+"/history", "read", nil, http.StatusForbidden)
	off := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, ModulesOff: []string{module}})
	request[struct{}](t, off, http.MethodGet, prefix+"/history", "full", nil, http.StatusNotFound)
}

type boardReadSpy struct {
	detailReads
	briefs, coldStates, liveStates atomic.Int32
}

func (s *boardReadSpy) TaskBriefsByID(ctx context.Context, ids []string) ([]db.TaskBriefRow, error) {
	s.briefs.Add(int32(len(ids)))
	return s.Store.TaskBriefsByID(ctx, ids)
}

func (s *boardReadSpy) ListTodoStateChanges(ctx context.Context, ids []string, known map[string]string) (map[string]db.TodoStateRow, map[string]string, error) {
	if records.HeaderOnly(ctx) {
		for _, id := range ids {
			if strings.HasPrefix(id, "todo_cold_") {
				s.coldStates.Add(1)
			} else {
				s.liveStates.Add(1)
			}
		}
	}
	return s.Store.ListTodoStateChanges(ctx, ids, known)
}

func TestWorkspaceBoardColdHeadersMatchFullRead(t *testing.T) {
	st := newWindowStore(t)
	ctx := t.Context()
	mustSeedSetting(t, st.PutSetting(ctx, db.ModulesSettingKey, assistant.ModuleSwitch{Enabled: []string{"task-workspace", modapi.PersonalTodosModule}}))
	const cold = 64
	for i := range cold {
		st.closed(t, fmt.Sprintf("todo_cold_%03d", i))
	}
	now := time.Now().UTC()
	// This legacy completion is newer than the versioned cold rows but sorts behind them.
	old := now.Add(-29 * 24 * time.Hour)
	for _, row := range []db.TodoRow{
		{ID: "todo_active", ItemType: db.ItemTypeTask},
		{ID: "todo_recent", ItemType: db.ItemTypeTask, DoneAt: &now},
		{ID: "todo_cold_cancel", ItemType: db.ItemTypeTask, DoneAt: &old, DoneBy: db.DoneByCancelled},
		{ID: "todo_cold_criteria", DoneAt: &old},
		{ID: "todo_open_criteria"},
		{ID: "todo_personal", ItemType: db.ItemTypePersonal},
	} {
		row.Title, row.CreatedAt, row.UpdatedAt = row.ID, old, old
		mustSeedSetting(t, st.CreateTodo(ctx, row))
		if row.ItemType != db.ItemTypeTask {
			id := "brief_" + row.ID
			_, err := st.CreateTaskBrief(ctx, db.TaskBriefRow{ID: id, Brief: []byte(`{"goal":"Verify the sample","done_when":["Reviewed"]}`), CreatedAt: old, UpdatedAt: old})
			mustSeedSetting(t, err)
			_, err = st.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{BriefID: id, TodoID: row.ID, LinkedAt: old})
			mustSeedSetting(t, err)
		}
	}
	// A title edit increments the revision without materializing either axis.
	title := "Updated legacy title"
	edited, err := st.UpdateTodo(ctx, "todo_cold_criteria", &title, nil, nil, old.Add(time.Minute))
	mustSeedSetting(t, err)
	legacy, err := st.ReadTodoState(ctx, edited.ID)
	mustSeedSetting(t, err)
	if edited.StateRevision == 0 || legacy.State.Lifecycle != "" || legacy.State.ExecutionState != "" {
		t.Fatal("expected a revised legacy completion without canonical axes")
	}
	var details atomic.Int32
	store := &boardReadSpy{detailReads: detailReads{st.Store, func(ids []string) { details.Add(int32(len(ids))) }}}
	svc := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store },
		ModulesOff: assistant.ReadModuleSwitch(ctx, st, t.Logf), Logf: t.Logf})
	start := time.Now()
	board := request[modapi.WorkspaceBoard](t, svc, http.MethodGet, modapi.TaskWorkspacePath+"/board", "full", nil, 200)
	elapsed, reads, briefs := time.Since(start), details.Swap(0), store.briefs.Swap(0)
	coldStates, liveStates := store.coldStates.Load(), store.liveStates.Load()
	list := func(query string) (w.TodoBoardRead, string) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/todos"+query, nil)
		req.Header.Set(assistant.RoleHeader, "full")
		reply := httptest.NewRecorder()
		svc.ServeHTTP(reply, req)
		var read w.TodoBoardRead
		if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &read) != nil || read.Board == nil {
			t.Fatalf("invalid list response for %q: %d %.200s", query, reply.Code, reply.Body)
		}
		return read, reply.Header().Get(w.TodoRevisionHeader)
	}
	full, revision := list("")
	t.Logf("board took %v, details=%d, briefs=%d, cold states=%d, live states=%d, full details=%d", elapsed, reads, briefs, coldStates, liveStates, details.Load())
	if reads != 0 || briefs != 0 || coldStates != 0 || liveStates != 4 || details.Load() < cold || elapsed >= 3*time.Second {
		t.Fatalf("unexpected board read cost for %d cold tasks", cold)
	}
	if full.Board == nil || board.Counts.Done != cold+2 || board.Counts.Cancelled != 1 || board.Counts.OpenTotal != 3 {
		t.Fatalf("incorrect board counts: %+v", board.Counts)
	}
	if !reflect.DeepEqual(board.SidebarTree, full.Board.SidebarTree) {
		t.Fatal("header projection changed the sidebar")
	}
	if !reflect.DeepEqual(board.StatusGroups, full.Board.StatusGroups) {
		t.Fatal("header projection changed status groups or their ordering")
	}
	if !reflect.DeepEqual(board.DirectionGroups, full.Board.DirectionGroups) {
		t.Fatal("header projection changed direction groups or their ordering")
	}
	if revision == "" {
		t.Fatal("missing full revision")
	}
	for _, query := range []string{"?closed_limit=1", "?closed_window=30d", "?conversation_id=sample"} {
		store.coldStates.Store(0)
		bounded, tag := list(query)
		if store.coldStates.Load() < cold || !reflect.DeepEqual(bounded.Board, full.Board) {
			t.Errorf("%s lost states or changed the full board (cold reads %d)", query, store.coldStates.Load())
		}
		if (query == "?conversation_id=sample" && tag != "") || (query != "?conversation_id=sample" && tag != revision) {
			t.Errorf("%s unexpected revision %q, full %q", query, tag, revision)
		}
	}
	for id, want := range map[wireids.TodoID]w.TodoBoardItemType{"todo_open_criteria": w.TodoBoardItemTypeTask, "todo_personal": w.TodoBoardItemTypePersonal} {
		if !slices.ContainsFunc(board.SidebarTree, func(node w.TodoBoardSidebarNode) bool { return node.TodoID == id && node.ItemType == want }) {
			t.Fatalf("missing %s with type %s", id, want)
		}
	}
}

func TestWorkspaceBoardResidentStateOverridesOldCompletion(t *testing.T) {
	st := newWindowStore(t)
	ctx := t.Context()
	mustSeedSetting(t, st.PutSetting(ctx, db.ModulesSettingKey, assistant.ModuleSwitch{Enabled: []string{"task-workspace"}}))
	old := time.Now().UTC().Add(-40 * 24 * time.Hour).Truncate(time.Microsecond)
	for _, seed := range []struct{ id, doneBy, lifecycle, reason string }{
		{"todo_resident_cancel", "", "cancelled", ""},
		{"todo_resident_done", db.DoneByCancelled, "closed", "user_done"},
		{"todo_resident_open", "", "open", ""},
	} {
		mustSeedSetting(t, st.CreateTodo(ctx, db.TodoRow{ID: seed.id, Title: seed.id, ItemType: db.ItemTypeTask,
			CreatedAt: old, UpdatedAt: old, DoneAt: &old, DoneBy: seed.doneBy}))
		prior, err := st.ReadTodoState(ctx, seed.id)
		mustSeedSetting(t, err)
		state := db.TodoStateRecord{Lifecycle: seed.lifecycle, CloseReason: seed.reason, ExecutionState: "idle"}
		mustSeedSetting(t, st.WriteTodoState(ctx, prior, state, db.TodoStateProjection{Todo: prior.Legacy}))
	}
	store := &boardReadSpy{detailReads: detailReads{st.Store, func([]string) { t.Error("unexpected detail read") }}}
	svc := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store },
		ModulesOff: assistant.ReadModuleSwitch(ctx, st, t.Logf), Logf: t.Logf})
	board := request[modapi.WorkspaceBoard](t, svc, http.MethodGet, modapi.TaskWorkspacePath+"/board", "full", nil, 200)
	if store.liveStates.Load() != 3 || board.Counts.Cancelled != 1 || board.Counts.Done != 1 || board.Counts.OpenTotal != 1 {
		t.Fatalf("resident state reads %d, counts %+v", store.liveStates.Load(), board.Counts)
	}
	for status, id := range map[string]modapi.WorkspaceTaskID{"done": "todo_resident_done", "cancelled": "todo_resident_cancel"} {
		page := request[modapi.WorkspaceHistoryPage](t, svc, http.MethodGet, modapi.TaskWorkspacePath+"/history?status="+status, "full", nil, 200)
		if len(page.Items) != 1 || page.Items[0].ID != id || string(page.Items[0].Phase) != status {
			t.Errorf("unexpected %s history: %+v", status, page)
		}
	}
}
