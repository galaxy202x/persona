package taskapp

import (
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// The checklist projection keeps the provenance and revision markers the legacy /todos row exposed.
func TestPersonalTodoProjectCarriesReadFields(t *testing.T) {
	row := db.TodoRow{
		ID: "todo_personal", StateRevision: 4, DirectionID: "dir-p", OwnerRequested: true,
		InboxItem: "inbox_1", SplitFrom: "todo_abcd1234ef56", MergedInto: "todo_1234abcd5678",
	}
	class := ClassifyTodo(row, false, false)
	if !class.HasPersonal() {
		t.Fatal("the legacy personal row must classify as personal")
	}
	item, err := class.Project(modapi.PersonalTodo{ID: modapi.PersonalTodoID(row.ID), Title: "Milk"}, db.PersonalTodoFields{})
	if err != nil {
		t.Fatal(err)
	}
	if item.StateRevision != 4 || string(item.DirectionID) != "dir-p" || !item.OwnerRequested ||
		item.InboxItem != "inbox_1" || string(item.SplitFrom) != "todo_abcd1234ef56" ||
		string(item.MergedInto) != "todo_1234abcd5678" {
		t.Fatalf("projected item dropped provenance: %+v", item)
	}
}
