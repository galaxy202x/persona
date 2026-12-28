package taskapp

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestPersonalTodoError(t *testing.T) {
	outsidePending := errors.New("outside decision pending")
	other := errors.New("other")
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"invalid_expected_version", db.ErrInvalidExpectedVersion, modapi.ErrPersonalTodoInvalid},
		{"wrapped_invalid_expected_version", fmt.Errorf("wrap: %w", db.ErrInvalidExpectedVersion), modapi.ErrPersonalTodoInvalid},
		{"not_found", db.ErrTodoNotFound, modapi.ErrPersonalTodoNotFound},
		{"version_conflict", db.NewTodoVersionConflict(1, 2), modapi.ErrPersonalTodoConflict},
		{"state_conflict", db.ErrTodoStateConflict, modapi.ErrPersonalTodoConflict},
		{"wrapped_state_conflict", fmt.Errorf("wrap: %w", db.ErrTodoStateConflict), modapi.ErrPersonalTodoConflict},
		{"topology_changed", topology.ErrChanged, modapi.ErrPersonalTodoConflict},
		{"wrapped_topology_changed", fmt.Errorf("wrap: %w", topology.ErrChanged), modapi.ErrPersonalTodoConflict},
		{"completed", db.ErrTodoCompleted, modapi.ErrPersonalTodoConflict},
		{"outside_pending", outsidePending, modapi.ErrPersonalTodoConflict},
		{"catchup_in_progress", db.ErrCatchupInProgress, modapi.ErrPersonalTodoConflict},
		{"passthrough", other, other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PersonalTodoError(tc.err, outsidePending)
			if !errors.Is(got, tc.want) {
				t.Fatalf("PersonalTodoError(%v) = %v, want %v", tc.err, got, tc.want)
			}
			if tc.want != modapi.ErrPersonalTodoNotFound && !errors.Is(got, tc.err) {
				t.Fatalf("PersonalTodoError(%v) = %v, lost original error", tc.err, got)
			}
		})
	}
}
