package db

import (
	"context"
	"testing"
	"time"
)

// A details row makes a to-do personal to every read that classifies it, so only the caller decides whether there is
// one: a personal to-do gets it even when empty, an imported one does not.
func TestCreatePersonalTodoDetailsAreOptional(t *testing.T) {
	d, ctx := open(t), context.Background()
	at := time.Now().UTC().Truncate(time.Microsecond)
	for id, details := range map[string]*PersonalTodoFieldsEdit{"imported": nil, "created": {}} {
		if err := d.CreatePersonalTodo(ctx, TodoRow{ID: id, Title: id, CreatedAt: at, UpdatedAt: at}, details); err != nil {
			t.Fatal(err)
		}
		if row, err := d.GetTodo(ctx, id); err != nil || row.Title != id || row.ItemType != "" {
			t.Fatalf("%s: %+v, %v", id, row, err)
		}
	}
	got, err := d.PersonalTodoDetails(ctx, []string{"imported", "created"})
	if err != nil {
		t.Fatal(err)
	}
	if _, stored := got["created"]; len(got) != 1 || !stored {
		t.Fatalf("details rows %+v, want one, of the created to-do", got)
	}
}
