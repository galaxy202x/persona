package main

import (
	"context"
	"encoding/json"
	"testing"
)

func TestProjectContextSkipsNonCanonicalProjectIDs(t *testing.T) {
	s := store(t.TempDir())
	command(t, s, "create", "good", `{"title":"Good"}`)
	command(t, s, "bind", "good", `{"project_id":"persona-2-0-发布"}`)
	command(t, s, "publish", "good", `{"project_id":"persona-2-0-发布","binding_revision":1,"brief":"Good brief","share_with_kb":true}`)
	command(t, s, "create", "opaque", `{"title":"Opaque"}`)
	command(t, s, "bind", "opaque", `{"project_id":"team..archive"}`)
	command(t, s, "publish", "opaque", `{"project_id":"team..archive","binding_revision":1,"brief":"Opaque brief","share_with_kb":true}`)
	for _, tc := range []struct{ id, project string }{
		{"bad-space", "bad project"},
		{"bad-traversal", "../park"},
		{"bad-untrimmed", " park "},
	} {
		project := string(encoded(t, tc.project))
		command(t, s, "create", tc.id, `{"title":"Bad"}`)
		command(t, s, "bind", tc.id, `{"project_id":`+project+`}`)
		command(t, s, "publish", tc.id, `{"project_id":`+project+`,"binding_revision":1,"brief":"Bad brief","share_with_kb":true}`)
	}
	a := &app{store: s}
	raw, err := a.projectContext(context.Background(), json.RawMessage(`{"contribution":"`+projectionTool+`"}`))
	check(t, err)
	rows, ok := raw.([]publication)
	if !ok || len(rows) != 2 {
		t.Fatalf("rows = %#v", raw)
	}
	got := map[string]string{}
	for _, row := range rows {
		got[row.Binding.Workspace] = row.Binding.Project
	}
	if got["good"] != "persona-2-0-发布" || got["opaque"] != "team..archive" || len(got) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
}
