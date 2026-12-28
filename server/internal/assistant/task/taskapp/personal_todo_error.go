package taskapp

import (
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// PersonalTodoError maps shared ledger errors into the personal-todos module contract.
func PersonalTodoError(err, outsideDecisionPending error) error {
	switch {
	case errors.Is(err, db.ErrInvalidExpectedVersion):
		return fmt.Errorf("%w: %w", modapi.ErrPersonalTodoInvalid, err)
	case errors.Is(err, db.ErrTodoNotFound):
		return modapi.ErrPersonalTodoNotFound
	case errors.Is(err, db.ErrTodoVersionConflict), errors.Is(err, db.ErrTodoStateConflict),
		errors.Is(err, topology.ErrChanged), errors.Is(err, db.ErrTodoCompleted),
		outsideDecisionPending != nil && errors.Is(err, outsideDecisionPending), errors.Is(err, db.ErrCatchupInProgress):
		return fmt.Errorf("%w: %w", modapi.ErrPersonalTodoConflict, err)
	default:
		return err
	}
}
