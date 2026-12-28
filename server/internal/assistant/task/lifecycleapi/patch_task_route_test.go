package lifecycleapi_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The /api/v1/tasks PATCH twin shares the legacy handler: a personal checklist item may carry its explicit
// direction, the personal classification and the revision CAS guard. Only personal calendar fields are rejected on
// the Core route.
func TestTaskEditAcceptsPersonalClassificationAndVersion(t *testing.T) {
	for _, pattern := range []string{assistantwire.RouteTaskEdit, "PATCH /api/v1/todos/{id}"} {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/tasks/todo_personal",
			strings.NewReader(`{"expected_version":3,"direction_id":"dir-p","item_type":"personal"}`))
		req.Pattern = pattern
		rec := httptest.NewRecorder()
		edit, _, _, _, _, _, _, _, ok := lifecycleapi.ParsePatchRequest(rec, req, true, false, "", "")
		if !ok || rec.Code != http.StatusOK {
			t.Fatalf("%s: parse ok=%v code=%d body=%s", pattern, ok, rec.Code, rec.Body.String())
		}
		if edit.ExpectedVersion == nil || *edit.ExpectedVersion != 3 {
			t.Fatalf("%s: expected_version not parsed: %+v", pattern, edit.ExpectedVersion)
		}
		if edit.DirectionID == nil || *edit.DirectionID != "dir-p" {
			t.Fatalf("%s: direction_id not parsed: %+v", pattern, edit.DirectionID)
		}
		if edit.ItemType == nil || *edit.ItemType != "personal" {
			t.Fatalf("%s: item_type not parsed: %+v", pattern, edit.ItemType)
		}
	}

	// The Core route still refuses the personal-only calendar fields.
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/tasks/todo_personal",
		strings.NewReader(`{"due_date":"2026-12-28"}`))
	req.Pattern = assistantwire.RouteTaskEdit
	rec := httptest.NewRecorder()
	if _, _, _, _, _, _, _, _, ok := lifecycleapi.ParsePatchRequest(rec, req, true, false, "", ""); ok {
		t.Fatalf("personal calendar field accepted on the task route: %d", rec.Code)
	}
}
