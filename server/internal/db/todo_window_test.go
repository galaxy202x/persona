package db

import (
	"slices"
	"testing"
	"time"
)

func TestTodoGraphLocalJIT(t *testing.T) {
	d, ids := stateChangesFixture(t)
	ctx := t.Context()
	const setting = "SELECT current_setting('jit')"
	before, err := d.todoIDs(ctx, setting)
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.queryTodoIDs(ctx, true, setting)
	if err != nil || !slices.Equal(got, []string{"off"}) {
		t.Fatalf("graph jit: %v, %v", got, err)
	}
	after, err := d.todoIDs(ctx, setting)
	if err != nil || !slices.Equal(before, after) {
		t.Fatalf("ordinary read changed from %v to %v: %v", before, after, err)
	}
	resident, err := d.ResidentTodoIDs(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(resident)
	slices.Sort(ids)
	if !slices.Equal(resident, ids) {
		t.Fatalf("resident: %v, want %v", resident, ids)
	}
	group, err := d.TodoGroup(ctx, ids[0])
	if err != nil || !slices.Equal(group, ids[:1]) {
		t.Fatalf("group: %v, %v", group, err)
	}
}
