package taskapp

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestAutoReviewRefCurrent(t *testing.T) {
	raw := json.RawMessage(`{"id":"rv_a","state":"blocking","round":0}`)
	if !AutoReviewRefCurrent(raw, 1, 1, "rv_a", 0) {
		t.Fatal("matching run and rounds must be current")
	}
	for _, tc := range []struct {
		name                string
		raw                 json.RawMessage
		ledger, task, round int
		id                  string
	}{
		{"review id changed", raw, 1, 1, 0, "rv_b"},
		{"review round changed", raw, 1, 1, 1, "rv_a"},
		{"task round changed", raw, 1, 2, 0, "rv_a"},
		{"ledger round changed", raw, 2, 1, 0, "rv_a"},
		{"malformed json", json.RawMessage(`{`), 1, 1, 0, "rv_a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if AutoReviewRefCurrent(tc.raw, tc.ledger, tc.task, tc.id, tc.round) {
				t.Fatal("changed review reference must not be current")
			}
		})
	}
}

type fakeReviewReads struct {
	row       db.TodoSupervisionRow
	ok        bool
	decisions []db.TodoDecisionRow
}

func (f fakeReviewReads) TodoRowForReview(context.Context, string) (db.TodoRow, bool, error) {
	return db.TodoRow{ID: f.row.TodoID}, true, nil
}

func (f fakeReviewReads) TodoSupervisionForReview(context.Context, string) (db.TodoSupervisionRow, bool, error) {
	return f.row, f.ok, nil
}

func (f fakeReviewReads) TodoDecisionsForReview(context.Context, string) ([]db.TodoDecisionRow, error) {
	return f.decisions, nil
}

func TestAutoReviewAcceptTxCheckRevalidatesDecisionAndReviewRef(t *testing.T) {
	created := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	reviewStart := created.Add(2 * time.Hour)
	decision := db.TodoDecisionRow{ID: "dec_owner", TodoID: "t1", Source: db.DecisionCard, SourceMachine: "box",
		SourceSession: "conv1", Choice: "Approve and close", CreatedAt: reviewStart.Add(time.Minute)}
	row := db.TodoSupervisionRow{TodoID: "t1", Round: 1, AutoReview: json.RawMessage(`{"id":"rv_a","state":"blocking","round":0}`)}
	check := AutoReviewAcceptTxCheck("dec_owner", "t1", created, nil, reviewStart, "rv_a", 0, 1)
	if err := check(t.Context(), fakeReviewReads{row: row, ok: true, decisions: []db.TodoDecisionRow{decision}}); err != nil {
		t.Fatalf("matching decision and review refused: %v", err)
	}
	superseded := decision
	superseded.SupersededBy = "dec_new"
	if err := check(t.Context(), fakeReviewReads{row: row, ok: true, decisions: []db.TodoDecisionRow{superseded}}); err == nil {
		t.Fatal("superseded owner decision must fail the close transaction check")
	}
	changedRound := row
	changedRound.AutoReview = json.RawMessage(`{"id":"rv_a","state":"blocking","round":1}`)
	if err := check(t.Context(), fakeReviewReads{row: changedRound, ok: true, decisions: []db.TodoDecisionRow{decision}}); err == nil {
		t.Fatal("changed review round must fail the close transaction check")
	}
	if err := AutoReviewAcceptTxCheck("", "t1", created, nil, time.Time{}, "rv_a", 0, 1)(t.Context(), fakeReviewReads{row: changedRound, ok: true}); err == nil {
		t.Fatal("changed review ref without owner decision must fail")
	}
}
