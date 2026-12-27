package lifecycle

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

var (
	ErrSourceTodoInvalid          = errors.New("invalid source to-do")
	ErrSourceTodoStoreUnavailable = errors.New("source to-do store unavailable")
)

// StoreSourceTodo validates and performs the authenticated-scope source-key insert. A deleted original returns
// db.ErrTodoNotFound so every HTTP or module caller can preserve the same Gone response.
func StoreSourceTodo(ctx context.Context, store SettingsReader, scope string, in assistantwire.SourceTodoRequest) (db.TodoRow, bool, error) {
	if err := ValidateSourceTodo(&in); err != nil {
		return db.TodoRow{}, false, fmt.Errorf("%w: %v", ErrSourceTodoInvalid, err)
	}
	st, ok := store.(db.PersonalTodoStore)
	if !ok {
		return db.TodoRow{}, false, ErrSourceTodoStoreUnavailable
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return db.TodoRow{}, false, err
	}
	row := PlannedTodo("todo_"+hex.EncodeToString(id[:]), in.Title, in.Notes, db.TodoEdit{}, time.Now().UTC())
	row = CreationDefaults(ctx, store, row, false)
	row, created, err := st.CreateSourceTodo(ctx, scope, in.Source, in.SourceKey, row)
	if err == nil && created {
		taskview.Judge(ctx, row.ID, true) // the reply to its creator says which it is
	}
	return row, created, err
}
