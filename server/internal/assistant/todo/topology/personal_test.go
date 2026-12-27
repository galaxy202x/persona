package topology_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/db"
)

type personalEdits struct {
	db.PersonalTodoStore
	ids []string
}

func (p *personalEdits) EditPersonalTodoTx(_ context.Context, _ pgx.Tx, id string, _ db.TodoEdit, _ time.Time) (*db.TodoRow, error) {
	p.ids = append(p.ids, id)
	return &db.TodoRow{ID: id}, nil
}

func TestPersonalEditUsesTheGivenStore(t *testing.T) {
	store := &personalEdits{}
	row, err := topology.Write{}.Personal(store).Edit(t.Context(), "mine", db.TodoEdit{})
	if err != nil || row.ID != "mine" || len(store.ids) != 1 {
		t.Fatalf("row %+v, %v, edits %v", row, err, store.ids)
	}
}
