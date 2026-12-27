package records

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestStoryProgressKeepsCurrentScopeAndProvenance(t *testing.T) {
	now := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
	reopened := now.Add(-time.Hour)
	later := now.Add(time.Minute)
	proof := []assistantwire.CriterionArtifact{{Kind: "deploy", HeadOid: "pinned", ObservedState: "included"}}
	rows := []db.TodoCriterion{
		{Criterion: "Deployed and no data lost", State: "met", By: "agent:m/s", At: &now, Artifacts: proof},
		{Criterion: "Old result", State: "met", By: "judge", At: &later, EvidenceAt: &reopened},
		{Criterion: "Removed", State: "met", By: "judge", At: &later},
	}
	scope := []string{rows[0].Criterion, rows[1].Criterion}
	if compact := ListCriteria(rows); compact[0].Verification != "reported" || compact[1].Verification != "verified" {
		t.Fatalf("compact list lost attribution: %+v", compact)
	}
	got := StoryProgress(rows, scope, &reopened)
	if got == nil || got.Criterion != scope[0] || got.Verification != "reported" || !got.At.Equal(now) {
		t.Fatalf("deployment must not verify an agent claim: %+v", got)
	}
	rows[0].By = "judge"
	if got := StoryProgress(rows, scope, &reopened); got == nil || got.Verification != "verified" {
		t.Fatalf("missing judge check: %+v", got)
	}
	proof[0].Stale = true
	if got := StoryProgress(rows, scope, &reopened); got != nil {
		t.Fatalf("stale, superseded or withdrawn evidence leaked: %+v", got)
	}
}
