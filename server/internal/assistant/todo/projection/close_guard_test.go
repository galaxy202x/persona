package projection

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCloseGuardProjection(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	closedAt := now.Add(-time.Hour)

	cases := []struct {
		name     string
		facts    Facts
		wantCode string
	}{
		{
			name:     "normal open todo has no close guard",
			facts:    Facts{ID: "todo_open", Title: "Normal task", CreatedAt: now, UpdatedAt: now},
			wantCode: "",
		},
		{
			name: "outside_decision_pending",
			facts: Facts{
				ID:                     "todo_od_1",
				Title:                  "Pending outside decision",
				CreatedAt:              now,
				UpdatedAt:              now,
				OutsideDecisionPending: true,
			},
			wantCode: assistantwire.TodoCloseGuardCodeOutsideDecisionPending,
		},
		{
			name: "investigation_review_required",
			facts: Facts{
				ID:                          "todo_inv_review",
				Title:                       "Unconfirmed findings",
				CreatedAt:                   now,
				UpdatedAt:                   now,
				InvestigationReviewRequired: true,
			},
			wantCode: assistantwire.TodoCloseGuardCodeInvestigationReviewRequired,
		},
		{
			name: "investigation_findings_open",
			facts: Facts{
				ID:                        "todo_inv_open",
				Title:                     "Undisposed findings",
				CreatedAt:                 now,
				UpdatedAt:                 now,
				InvestigationFindingsOpen: true,
			},
			wantCode: assistantwire.TodoCloseGuardCodeInvestigationFindingsOpen,
		},
		{
			name: "investigation_handoff_open",
			facts: Facts{
				ID:                       "todo_inv_handoff",
				Title:                    "Received finding follow-up",
				CreatedAt:                now,
				UpdatedAt:                now,
				InvestigationHandoffOpen: true,
			},
			wantCode: assistantwire.TodoCloseGuardCodeInvestigationHandoffOpen,
		},
		{
			name: "priority follows PATCH guard order",
			facts: Facts{
				ID:                          "todo_multi",
				Title:                       "Multiple guards",
				CreatedAt:                   now,
				UpdatedAt:                   now,
				OutsideDecisionPending:      true,
				InvestigationReviewRequired: true,
				InvestigationFindingsOpen:   true,
				InvestigationHandoffOpen:    true,
			},
			wantCode: assistantwire.TodoCloseGuardCodeOutsideDecisionPending,
		},
		{
			name: "canonical view preserves close guard",
			facts: Facts{
				ID:        "todo_canonical",
				Title:     "Canonical open",
				CreatedAt: now,
				UpdatedAt: now,
				Canonical: &assistantwire.TodoDisplayState{
					Lifecycle:      "open",
					ExecutionState: "idle",
					Section:        "todo",
				},
				InvestigationHandoffOpen: true,
			},
			wantCode: assistantwire.TodoCloseGuardCodeInvestigationHandoffOpen,
		},
		{
			name: "closed todo suppresses close guard",
			facts: Facts{
				ID:                          "todo_closed",
				Title:                       "Already closed",
				CreatedAt:                   now.Add(-2 * time.Hour),
				UpdatedAt:                   closedAt,
				DoneAt:                      &closedAt,
				OutsideDecisionPending:      true,
				InvestigationReviewRequired: true,
				InvestigationFindingsOpen:   true,
				InvestigationHandoffOpen:    true,
			},
			wantCode: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view := View(tc.facts, now)
			if tc.wantCode == "" {
				if view.CloseGuard != nil {
					t.Fatalf("got close_guard %+v, want nil", view.CloseGuard)
				}
				raw, err := json.Marshal(view)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(raw), "close_guard") {
					t.Fatalf("expected close_guard omitted from JSON, got %s", raw)
				}
				return
			}
			if view.CloseGuard == nil || view.CloseGuard.Code != tc.wantCode {
				t.Fatalf("got close_guard %+v, want code %q", view.CloseGuard, tc.wantCode)
			}
		})
	}
}

func TestCloseGuardDoesNotLeakFromStepToParent(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	list := []Facts{
		{ID: "parent", Title: "Parent goal", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		{
			ID:                       "child",
			Title:                    "Blocked follow-up step",
			PartOf:                   "parent",
			CreatedAt:                now.Add(-30 * time.Minute),
			UpdatedAt:                now,
			InvestigationHandoffOpen: true,
			Supervision:              &Supervision{State: reviewNeedsUser, UpdatedAt: now},
		},
	}
	views := Views(list, now)
	if views[0].CloseGuard != nil {
		t.Fatalf("parent inherited child's close_guard: %+v", views[0].CloseGuard)
	}
	if views[1].CloseGuard == nil || views[1].CloseGuard.Code != assistantwire.TodoCloseGuardCodeInvestigationHandoffOpen {
		t.Fatalf("child missing expected close_guard: %+v", views[1].CloseGuard)
	}
}

func TestMarkInvestigationCloseGuard(t *testing.T) {
	for _, tc := range []struct {
		key      string
		wantCode string
	}{
		{"assistant-tasks.investigation_review_required", assistantwire.TodoCloseGuardCodeInvestigationReviewRequired},
		{"assistant-tasks.investigation_review_required_by_supervisor", assistantwire.TodoCloseGuardCodeInvestigationReviewRequired},
		{"assistant-tasks.investigation_findings_open", assistantwire.TodoCloseGuardCodeInvestigationFindingsOpen},
		{"assistant-tasks.investigation_findings_open_by_supervisor", assistantwire.TodoCloseGuardCodeInvestigationFindingsOpen},
		{"assistant-tasks.investigation_handoff_open", assistantwire.TodoCloseGuardCodeInvestigationHandoffOpen},
		{"assistant-tasks.unknown_key", ""},
	} {
		var f Facts
		f.MarkInvestigationCloseGuard(tc.key)
		got := closeGuard(&f)
		if tc.wantCode == "" {
			if got != nil {
				t.Fatalf("key %q: got %+v, want nil", tc.key, got)
			}
			continue
		}
		if got == nil || got.Code != tc.wantCode {
			t.Fatalf("key %q: got %+v, want %q", tc.key, got, tc.wantCode)
		}
	}
}
