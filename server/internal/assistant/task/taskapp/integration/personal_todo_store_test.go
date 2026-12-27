package integration_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// A created personal to-do has a details row, an imported reminder has none, and both go through every write of the
// module: what the store holds afterwards is what the reply said.
func TestPersonalTodoWritesReachTheStore(t *testing.T) {
	if !slices.ContainsFunc(kernel.Builtin(), func(module modapi.Module) bool { return module.Info().ID == modapi.PersonalTodosModule }) {
		t.Skip("personal-todos is excluded from this build")
	}
	ctx := t.Context()
	database, store := openTerminalTestDB(t)
	mustSeedSetting(t, store.PutSetting(ctx, db.ModulesSettingKey, db.ModuleSwitch{Enabled: []string{modapi.PersonalTodosModule}}))
	service := newService(assistant.Options{
		Hub: inboxHub{}, Store: func() assistant.Store { return store },
		ModulesOff: assistant.ReadModuleSwitch(ctx, store, t.Logf),
	})
	call := func(method, path string, body any, status int, out any) {
		t.Helper()
		code, raw := resumeHTTPJSON(t, service, method, modapi.PersonalTodosPath+path, body)
		if code != status {
			t.Fatalf("%s %s: %d %s", method, path, code, raw)
		}
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				t.Fatal(err)
			}
		}
	}
	type reply struct {
		Item modapi.PersonalTodo `json:"item"`
	}
	stored := func(id string) *db.TodoRow {
		t.Helper()
		row, err := database.GetTodo(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}

	var created reply
	call(http.MethodPost, "/items", map[string]any{"title": "Buy milk"}, http.StatusCreated, &created)
	reminder := func(title string) map[string]any {
		return map[string]any{"items": []map[string]any{{"external_id": "reminder-1", "title": title}}}
	}
	var counts modapi.ReminderImportResult
	call(http.MethodPost, "/import/reminders", reminder("Call home"), http.StatusOK, &counts)
	link, found, err := database.GetTodoImport(ctx, db.TodoImportSourceReminders, "reminder-1")
	if err != nil || !found || counts.Created != 1 {
		t.Fatalf("import %+v, link %+v %v, %v", counts, link, found, err)
	}
	ids := []string{string(created.Item.ID), link.TodoID}
	details, err := database.PersonalTodoDetails(ctx, ids)
	if _, member := details[ids[0]]; err != nil || len(details) != 1 || !member {
		t.Fatalf("details rows %+v, %v, want one, of the created to-do", details, err)
	}
	if row := stored(link.TodoID); row.Title != "Call home" || row.ItemType != "" || row.ReviewAt == nil {
		t.Fatalf("imported row %+v", row)
	}
	call(http.MethodPost, "/import/reminders", reminder("Call Grandma"), http.StatusOK, &counts)
	if row := stored(link.TodoID); counts.Updated != 1 || row.Title != "Call Grandma" {
		t.Fatalf("second import %+v, row %+v", counts, row)
	}

	until := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	for _, id := range ids {
		item := "/items/" + id
		call(http.MethodPatch, item, map[string]any{"done": true}, http.StatusOK, nil)
		if stored(id).DoneAt == nil {
			t.Fatalf("%s was not completed", id)
		}
		call(http.MethodPatch, item, map[string]any{"done": false, "notes": "Again"}, http.StatusOK, nil)
		if row := stored(id); row.DoneAt != nil || row.ReopenedAt == nil || row.Notes != "Again" {
			t.Fatalf("reopened row %+v", row)
		}
		call(http.MethodPut, item+"/someday", map[string]any{"until": until}, http.StatusOK, nil)
		if row := stored(id); row.SomedayUntil == nil || !row.SomedayUntil.Equal(until) {
			t.Fatalf("someday until %v, want %v", row.SomedayUntil, until)
		}
		call(http.MethodDelete, item+"/someday", nil, http.StatusOK, nil)
		call(http.MethodPut, item+"/restored", nil, http.StatusOK, nil)
		if row := stored(id); row.SomedayUntil != nil || row.RestoredAt == nil {
			t.Fatalf("restored row %+v", row)
		}
		call(http.MethodDelete, item, nil, http.StatusNoContent, nil)
		if row, err := database.GetTodo(ctx, id); err == nil {
			t.Fatalf("deleted row is still there: %+v", row)
		}
	}
}
