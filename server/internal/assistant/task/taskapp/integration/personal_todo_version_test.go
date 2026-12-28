package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

const versionedItems = modapi.PersonalTodosPath + "/items"

// MemStore provides settings only. Both HTTP APIs use the Service's in-memory
// to-do writer, including its live revision check under the shared write lock.
func versionedTodo(t *testing.T, title string) (*assistant.Service, assistant.Todo) {
	t.Helper()
	if !slices.ContainsFunc(kernel.Builtin(), func(module modapi.Module) bool { return module.Info().ID == modapi.PersonalTodosModule }) {
		t.Skip("personal-todos is excluded from this build")
	}
	store := &platformtest.MemStore{}
	mustSeedSetting(t, store.PutSetting(t.Context(), db.ModulesSettingKey, db.ModuleSwitch{Enabled: []string{modapi.PersonalTodosModule}}))
	service := newService(assistant.Options{
		Hub: inboxHub{}, Store: func() assistant.Store { return store },
		ModulesOff: assistant.ReadModuleSwitch(t.Context(), store, t.Logf),
	})
	var created struct{ Todo assistant.Todo }
	versionCall(t, service, "POST", "/api/v1/todos", map[string]string{"title": title}, 200, &created)
	if created.Todo.ID == "" || created.Todo.Title != title || created.Todo.StateRevision != 0 {
		t.Fatalf("unexpected new to-do: %+v", created.Todo)
	}
	return service, created.Todo
}

func versionCall(t *testing.T, s *assistant.Service, method, path string, body any, status int, out any) {
	t.Helper()
	code, raw := resumeHTTPJSON(t, s, method, path, body)
	if code != status {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, code, status, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatal(err)
		}
	}
}

func legacyVersionedTodo(t *testing.T, s *assistant.Service, id string) assistant.Todo {
	t.Helper()
	var list struct{ Todos []assistant.Todo }
	versionCall(t, s, "GET", "/api/v1/todos", nil, 200, &list)
	for _, item := range list.Todos {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("to-do %q missing from legacy list", id)
	return assistant.Todo{}
}

type versionedItem struct {
	Revision *int64 `json:"state_revision"`
	Title    string `json:"title"`
	Notes    string `json:"notes"`
}

func TestB11PersonalTodoVersionedPatch(t *testing.T) {
	s, item := versionedTodo(t, "Original title")
	path := versionedItems + "/" + item.ID
	check := func(got versionedItem, version int64, title, notes string) {
		t.Helper()
		if got.Revision == nil || *got.Revision != version || got.Title != title || got.Notes != notes {
			t.Fatalf("item %+v, want revision %d, title %q and notes %q", got, version, title, notes)
		}
	}
	detail := func(method string, body any) versionedItem {
		t.Helper()
		var out struct{ Item versionedItem }
		versionCall(t, s, method, path, body, 200, &out)
		return out.Item
	}
	check(detail("GET", nil), 0, item.Title, "")
	var list struct{ Items []versionedItem }
	versionCall(t, s, "GET", versionedItems, nil, 200, &list)
	if len(list.Items) != 1 {
		t.Fatalf("got %d items", len(list.Items))
	}
	check(list.Items[0], 0, item.Title, "")
	check(detail("PATCH", map[string]any{"title": "New title", "expected_version": 0}), 1, "New title", "")
	// A client from before conditional PATCH still writes without a version.
	check(detail("PATCH", map[string]string{"notes": "Other device"}), 2, "New title", "Other device")
	versionCall(t, s, "PATCH", path, map[string]any{"title": "Stale title", "expected_version": 1}, 409, nil)
	check(detail("GET", nil), 2, "New title", "Other device")
}

// Read the advertised revision just like a client that also supports older managers.
func guardedEdit(t *testing.T, s *assistant.Service, path string, body map[string]any) map[string]any {
	t.Helper()
	var out struct{ Item versionedItem }
	versionCall(t, s, "GET", path, nil, 200, &out)
	if out.Item.Revision != nil {
		body["expected_version"] = *out.Item.Revision
	}
	return body
}

// Read twice before either client submits. Both requests review the same row,
// but only the first writer may consume that revision under the ledger lock.
func TestB11PersonalTodoConcurrentEdit(t *testing.T) {
	s, item := versionedTodo(t, "Title")
	path := versionedItems + "/" + item.ID
	notes := []string{"First device", "Second device"}
	patches := make([]map[string]any, len(notes))
	for i, text := range notes {
		patches[i] = guardedEdit(t, s, path, map[string]any{"notes": text})
	}
	start := make(chan struct{})
	status := make([]int, len(notes))
	var writers sync.WaitGroup
	for i, edit := range patches {
		writers.Go(func() {
			<-start
			status[i], _ = resumeHTTPJSON(t, s, http.MethodPatch, path, edit)
		})
	}
	close(start)
	writers.Wait()

	winner := slices.Index(status, http.StatusOK)
	if winner < 0 || status[1-winner] != http.StatusConflict {
		t.Fatalf("same revision: got %v, want one accepted edit and one conflict", status)
	}
	if got := legacyVersionedTodo(t, s, item.ID); got.Notes != notes[winner] || got.StateRevision != item.StateRevision+1 {
		t.Fatalf("winner's edit not preserved: %+v", got)
	}
}

func TestB12PersonalTodoUndoRequiresMatchingVersion(t *testing.T) {
	s, item := versionedTodo(t, "Move date")
	path := versionedItems + "/" + item.ID
	versionCall(t, s, "PATCH", path, map[string]string{"due_date": "2030-02-01"}, 200, nil)
	before := legacyVersionedTodo(t, s, item.ID)
	undo := guardedEdit(t, s, path, map[string]any{"due_date": nil})
	versionCall(t, s, "PATCH", path, map[string]string{"due_date": "2030-02-02"}, 200, nil)
	versionCall(t, s, "PATCH", path, undo, 409, nil)
	after := legacyVersionedTodo(t, s, item.ID)
	if after.DueDate != "2030-02-02" || after.StateRevision != before.StateRevision+1 {
		t.Fatalf("stale undo changed the new date: %+v", after)
	}
	versionCall(t, s, "PATCH", path, guardedEdit(t, s, path, undo), 200, nil)
	if got := legacyVersionedTodo(t, s, item.ID); got.DueDate != "" || got.StateRevision != after.StateRevision+1 {
		t.Fatalf("current undo failed: %+v", got)
	}
}

func TestB11PersonalTodoRejectsInvalidGuard(t *testing.T) {
	s, item := versionedTodo(t, "No changes")
	path := versionedItems + "/" + item.ID
	for _, raw := range []string{"-0", " -0 ", "-1", "null", "0.5", `"0"`, "true", "9223372036854775808"} {
		versionCall(t, s, "PATCH", path, json.RawMessage(fmt.Sprintf(`{"title":"Changed","expected_version":%s}`, raw)), 400, nil)
	}
	if got := legacyVersionedTodo(t, s, item.ID); got.Title != item.Title || got.StateRevision != item.StateRevision {
		t.Fatalf("invalid edit changed the item: %+v", got)
	}
}

type snapshotPersonalStore struct {
	*platformtest.MemStore
	db.PersonalTodoStore
	mu          sync.Mutex
	details     map[string]db.PersonalTodoFields
	afterUnlock func()
}

func (s *snapshotPersonalStore) TodoCategoryAssignments(context.Context, []string) (map[string]assistantwire.TodoCategoryAssignment, error) {
	s.mu.Lock()
	fn := s.afterUnlock
	s.afterUnlock = nil
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
	return nil, nil
}

func (s *snapshotPersonalStore) SetTodoCategory(context.Context, string, assistantwire.TodoCategoryAssignment) (bool, error) {
	return false, nil
}

func (s *snapshotPersonalStore) StageTodoCategoryAI(context.Context, string, string) (bool, error) {
	return false, nil
}

func (s *snapshotPersonalStore) FinishTodoCategoryAI(context.Context, string, string, assistantwire.TodoCategoryID, int64) (bool, error) {
	return false, nil
}

func (s *snapshotPersonalStore) PersonalTodoDetails(_ context.Context, ids []string) (map[string]db.PersonalTodoFields, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]db.PersonalTodoFields, len(ids))
	for _, id := range ids {
		if f, ok := s.details[id]; ok {
			out[id] = f
		}
	}
	return out, nil
}

func (s *snapshotPersonalStore) PersonalTodoTaskIDs(context.Context, []string) (map[string][]string, error) {
	return nil, nil
}

// A writer that commits after editTodoIn releases the ledger lock and before
// Edit's post-commit projection reads PersonalTodoDetails must not leak its
// newer state_revision OR pt_items checklist into the first writer's PATCH response.
func TestB11PersonalTodoEditReturnsOwnCommittedRevision(t *testing.T) {
	if !slices.ContainsFunc(kernel.Builtin(), func(module modapi.Module) bool { return module.Info().ID == modapi.PersonalTodosModule }) {
		t.Skip("personal-todos is excluded from this build")
	}
	store := &snapshotPersonalStore{
		MemStore: &platformtest.MemStore{},
		details:  map[string]db.PersonalTodoFields{},
	}
	mustSeedSetting(t, store.PutSetting(t.Context(), db.ModulesSettingKey, db.ModuleSwitch{Enabled: []string{modapi.PersonalTodosModule}}))
	mustSeedSetting(t, store.PutSetting(t.Context(), db.TodoCategorySettingsKey, assistantwire.TodoCategorySettings{
		Enabled: true, Categories: []assistantwire.TodoCategory{{ID: "cat1", Name: "Work"}},
	}))
	s := newService(assistant.Options{
		Hub: inboxHub{}, Store: func() assistant.Store { return store },
		ModulesOff: assistant.ReadModuleSwitch(t.Context(), store, t.Logf),
	})
	var created struct{ Todo assistant.Todo }
	versionCall(t, s, "POST", "/api/v1/todos", map[string]string{"title": "Original"}, 200, &created)
	path := versionedItems + "/" + created.Todo.ID
	store.details[created.Todo.ID] = db.PersonalTodoFields{Checklist: json.RawMessage(`[{"id":"s1","title":"A step","done":false}]`)}

	type itemWithChecklist struct {
		Revision  *int64                    `json:"state_revision"`
		Title     string                    `json:"title"`
		Notes     string                    `json:"notes"`
		Checklist []modapi.PersonalTodoStep `json:"checklist"`
	}
	checkChecklist := func(label string, got []modapi.PersonalTodoStep, wantID, wantTitle string, wantDone bool) {
		t.Helper()
		if len(got) != 1 || string(got[0].ID) != wantID || got[0].Title != wantTitle || got[0].Done != wantDone {
			t.Fatalf("%s checklist = %+v, want [{%s %q %t}]", label, got, wantID, wantTitle, wantDone)
		}
	}

	var secondStatus int
	var second struct{ Item itemWithChecklist }
	store.mu.Lock()
	store.afterUnlock = func() {
		// Triggered from categoryAfterTodoWrite right after unlock() and strictly before Edit's PersonalTodoDetails read.
		// Writer B edits notes only (not title) so categoryAfterTodoWrite does not recurse.
		store.mu.Lock()
		store.details[created.Todo.ID] = db.PersonalTodoFields{Checklist: json.RawMessage(`[{"id":"s2","title":"B step","done":true}]`)}
		store.mu.Unlock()
		var raw []byte
		secondStatus, raw = resumeHTTPJSON(t, s, http.MethodPatch, path, map[string]any{"notes": "Second writer"})
		if secondStatus == http.StatusOK {
			if err := json.Unmarshal(raw, &second); err != nil {
				t.Errorf("unmarshal second reply: %v", err)
			}
		}
	}
	store.mu.Unlock()

	var first struct{ Item itemWithChecklist }
	versionCall(t, s, "PATCH", path, map[string]any{"title": "First title", "notes": "First writer", "expected_version": 0}, 200, &first)
	if secondStatus != http.StatusOK {
		t.Fatalf("second PATCH did not run after unlock: status=%d", secondStatus)
	}
	if first.Item.Revision == nil || *first.Item.Revision != 1 || first.Item.Title != "First title" || first.Item.Notes != "First writer" {
		t.Fatalf("first PATCH returned %+v, want revision 1, First title and First writer", first.Item)
	}
	checkChecklist("first PATCH", first.Item.Checklist, "s1", "A step", false)
	if second.Item.Revision == nil || *second.Item.Revision != 2 || second.Item.Title != "First title" || second.Item.Notes != "Second writer" {
		t.Fatalf("second PATCH returned %+v, want revision 2, First title and Second writer", second.Item)
	}
	checkChecklist("second PATCH", second.Item.Checklist, "s2", "B step", true)
	var latest struct{ Item itemWithChecklist }
	versionCall(t, s, "GET", path, nil, 200, &latest)
	if latest.Item.Revision == nil || *latest.Item.Revision != 2 || latest.Item.Title != "First title" || latest.Item.Notes != "Second writer" {
		t.Fatalf("final GET = %+v, want revision 2, First title and Second writer", latest.Item)
	}
	checkChecklist("final GET", latest.Item.Checklist, "s2", "B step", true)
}
