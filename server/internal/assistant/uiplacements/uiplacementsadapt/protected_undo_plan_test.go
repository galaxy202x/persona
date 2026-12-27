package uiplacementsadapt

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestRecordPlanProtectedUndoActualScopesAndNoOp(t *testing.T) {
	previous, err := json.Marshal(map[string]any{
		"owner": map[string]any{
			"kind": "hub_public", "hub_scope": "hub", "manager_id": "mgr",
		},
		"revision":  "rev-1",
		"baseline":  []any{},
		"overrides": []any{},
		"protected_undo": map[string]any{
			"committed_revision": "rev-1",
			"scopes":             []string{"global"},
			"previous":           map[string]any{"revision": "rev-0"},
		},
		"future_field": "preserve-me",
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("no-op plan does not occupy or clobber undo slot", func(t *testing.T) {
		existing := &storedProtectedUndo{
			CommittedRevision: "rev-1",
			Scopes:            []assistantwire.UIPlacementScope{"global"},
			Previous:          json.RawMessage(`{"revision":"rev-0"}`),
		}
		stored := storedLayout{Revision: "rev-1", ProtectedUndo: existing}
		if err := recordPlanProtectedUndo(&stored, previous, []assistantwire.UIPlacementScope{"web:regular"}, "compact_focus", false, false, "rev-2", nil); err != nil {
			t.Fatal(err)
		}
		if stored.ProtectedUndo != existing {
			t.Fatalf("no-op apply_plan must leave existing protected_undo untouched")
		}

		emptyStored := storedLayout{Revision: "rev-1"}
		if err := recordPlanProtectedUndo(&emptyStored, previous, nil, "compact_focus", false, true, "rev-2", nil); err != nil {
			t.Fatal(err)
		}
		if emptyStored.ProtectedUndo != nil {
			t.Fatalf("empty written scopes must not occupy undo slot")
		}
	})

	t.Run("actual change records single-slot undo with actual written scopes and strips nested marker", func(t *testing.T) {
		stored := storedLayout{Revision: "rev-2"}
		actualScopes := []assistantwire.UIPlacementScope{"web:regular", "global"}
		if err := recordPlanProtectedUndo(&stored, previous, actualScopes, "compact_focus", false, true, "rev-2", nil); err != nil {
			t.Fatal(err)
		}
		if stored.ProtectedUndo == nil {
			t.Fatalf("expected protected_undo marker")
		}
		if stored.ProtectedUndo.PreviousFold != nil {
			t.Fatalf("plan without fold write must not record PreviousFold, got %v", *stored.ProtectedUndo.PreviousFold)
		}
		if stored.ProtectedUndo.CommittedRevision != "rev-2" || stored.ProtectedUndo.PresetID != "compact_focus" {
			t.Fatalf("unexpected marker metadata: %+v", stored.ProtectedUndo)
		}
		if !slices.Equal(stored.ProtectedUndo.Scopes, actualScopes) {
			t.Fatalf("marker scopes = %v, want %v", stored.ProtectedUndo.Scopes, actualScopes)
		}
		var captured map[string]json.RawMessage
		if err := json.Unmarshal(stored.ProtectedUndo.Previous, &captured); err != nil {
			t.Fatal(err)
		}
		if _, nested := captured[protectedUndoKey]; nested {
			t.Fatalf("captured pre-image must strip prior protected_undo to keep undo single-slot")
		}
		if string(captured["future_field"]) != `"preserve-me"` {
			t.Fatalf("captured pre-image lost unknown field: %s", string(captured["future_field"]))
		}
	})

	t.Run("fold-writing plan preserves PreviousFold for atomic undo", func(t *testing.T) {
		prev := false
		stored := storedLayout{Revision: "rev-2"}
		if err := recordPlanProtectedUndo(&stored, previous, []assistantwire.UIPlacementScope{"global"}, "compact_focus", false, true, "rev-2", &prev); err != nil {
			t.Fatal(err)
		}
		if stored.ProtectedUndo == nil || stored.ProtectedUndo.PreviousFold == nil || *stored.ProtectedUndo.PreviousFold {
			t.Fatalf("expected PreviousFold=false on fold-writing plan marker, got %+v", stored.ProtectedUndo)
		}
	})
}
