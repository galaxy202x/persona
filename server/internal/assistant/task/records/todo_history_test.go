package records

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type todoDetailStore struct {
	calls      int
	last       []string
	err        error
	duringRead func()
}

func (s *todoDetailStore) TodoDetailsByID(_ context.Context, ids []string) ([]db.TodoDetail, error) {
	s.calls++
	s.last = slices.Clone(ids)
	if s.duringRead != nil {
		s.duringRead()
	}
	var rows []db.TodoDetail
	for _, id := range ids {
		row := db.TodoDetail{ID: id, Notes: "full " + id}
		switch id {
		case "missing":
			continue
		case "invalid":
			row.Ledger = []byte(`{"todo_id":"invalid","done_when":false}`)
		case "review":
			row.Ledger = []byte(`{"todo_id":"review","reviews":{}}`)
		case "ledger":
			row.Ledger = []byte(`{"todo_id":"ledger","done_when":["ready"]}`)
		}
		rows = append(rows, row)
	}
	return rows, s.err
}

func newHistory(s *todoDetailStore) *TodoHistory[db.TodoSupervisionRow] {
	return NewTodoHistory(s, func(r db.TodoSupervisionRow) *db.TodoSupervisionRow {
		if string(r.Reviews) == "{}" {
			return nil
		}
		return &r
	})
}

func TestTodoHistoryBatchPrefilterAndCache(t *testing.T) {
	var mu sync.RWMutex
	store := &todoDetailStore{}
	h := newHistory(store)
	if h.Index("recent", h.cutoff) || NewTodoHistory(struct{}{}, h.decode) != nil {
		t.Fatal("unexpected cold row")
	}
	const many = 300
	for i := range many {
		h.Index(fmt.Sprint(i), time.Time{})
	}
	for _, id := range []string{"missing", "invalid", "review", "ledger"} {
		h.Index(id, time.Time{})
	}
	mu.RLock()
	defer mu.RUnlock()
	get := func(ids map[string]bool, keep func(string) bool) map[string]*todoDetail[db.TodoSupervisionRow] {
		got, err := h.BatchLocked(t.Context(), &mu, ids, keep)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	get(map[string]bool{"recent": true}, nil)
	get(nil, func(string) bool { return false })
	if store.calls != 0 {
		t.Fatal("header-only selection hit storage")
	}
	selected := map[string]bool{"ledger": true, "missing": true, "recent": true}
	first := get(selected, func(id string) bool { return id != "missing" })
	if store.calls != 1 || !slices.Equal(store.last, []string{"ledger"}) || len(first["ledger"].ledger.Criteria) != 1 {
		t.Fatal("wrong prefilter", store.last)
	}
	for i := range 3 {
		got := get(nil, nil)
		var notes string
		var v *db.TodoSupervisionRow
		if len(got) != many+1 || !h.Detail("0", got, &notes, &v) || notes != "full 0" || h.Detail("invalid", got, &notes, &v) || got["ledger"] != first["ledger"] {
			t.Fatal("batch failed", len(got), store.calls)
		}
		// after the first full list, only what cannot be decoded or is gone is asked for again
		slices.Sort(store.last)
		if want := []string{"invalid", "missing", "review"}; store.calls != i+2 || i > 0 && !slices.Equal(store.last, want) {
			t.Fatal("read again", store.calls, store.last)
		}
	}
	store.err = context.DeadlineExceeded
	if _, err := h.BatchLocked(t.Context(), &mu, nil, nil); !errors.Is(err, store.err) {
		t.Fatal("storage error lost", err)
	}
}

func TestTodoHistoryConcurrentPromotion(t *testing.T) {
	for _, failure := range []error{nil, context.DeadlineExceeded} {
		var mu sync.RWMutex
		store := &todoDetailStore{err: failure}
		h := newHistory(store)
		h.Index("a", time.Time{})
		notes := ""
		store.duringRead = func() {
			if !mu.TryLock() {
				t.Fatal("storage call held book lock")
			}
			defer mu.Unlock()
			notes = "new"
			h.Promote("a")
		}
		mu.RLock()
		batch, err := h.BatchLocked(t.Context(), &mu, nil, nil)
		var v *db.TodoSupervisionRow
		if err != nil || !h.Detail("a", batch, &notes, &v) || notes != "new" {
			t.Fatal("stale detail or error won", notes, err)
		}
		mu.RUnlock()
		mu.Lock()
		h.Index("b", time.Time{})
		store.duringRead = nil
		err = h.WarmLocked(t.Context(), &mu, "b", func(n string, _ *db.TodoSupervisionRow, _ bool) bool { notes = n; return true })
		if !errors.Is(err, failure) || h.cold["b"] != (failure != nil) || failure == nil && notes != "full b" {
			t.Fatal("unsafe promotion", err)
		}
		mu.Unlock()
	}
}

func TestTodoHistoryIndependentRowWrite(t *testing.T) {
	store := &todoDetailStore{}
	h := newHistory(store)
	h.Index("ledger", time.Time{})
	var mu sync.RWMutex
	mu.RLock()
	batch, err := h.BatchLocked(t.Context(), &mu, nil, nil)
	mu.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	h.RowWritten("ledger", true)
	notes := "edited"
	var ledger *db.TodoSupervisionRow
	if !h.Detail("ledger", batch, &notes, &ledger) || ledger == nil || notes != "edited" {
		t.Fatal("edit lost on read")
	}
	if err := h.WarmLocked(t.Context(), &mu, "ledger", func(_ string, v *db.TodoSupervisionRow, restore bool) bool { return !restore && v != nil }); err != nil || h.Cold("ledger") || store.calls != 1 {
		t.Fatal("edit lost on promotion", err)
	}
}

func TestTodoHistoryRetainsAndClearsColdHandoffs(t *testing.T) {
	store := &todoDetailStore{}
	h := newHistory(store)
	h.Index("parent", time.Time{})
	rec := &db.TodoSupervisionRow{TodoID: "parent"}
	h.SetHandoff("parent", rec)

	var seen []string
	h.VisitHandoffs(func(parentID string, v *db.TodoSupervisionRow) {
		if v == rec {
			seen = append(seen, parentID)
		}
	})
	if len(seen) != 1 || seen[0] != "parent" {
		t.Fatalf("expected retained cold handoff for parent, got %v", seen)
	}

	h.Promote("parent")
	seen = nil
	h.VisitHandoffs(func(parentID string, _ *db.TodoSupervisionRow) { seen = append(seen, parentID) })
	if len(seen) != 0 {
		t.Fatalf("expected Promote to clear cold handoff, got %v", seen)
	}
}
