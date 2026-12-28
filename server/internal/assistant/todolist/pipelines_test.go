package todolist

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProjectionPipelineUsesViewClockAndActiveLinks(t *testing.T) {
	reset := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	now := reset.Add(-time.Minute)
	pipeline := &assistantwire.RolePipeline{State: assistantwire.RolePipelineRunning, Stages: []assistantwire.RolePipelineStage{{Role: "@dev", Prompt: "Implement"}}}
	agent := projection.Agent{MachineID: "box", SessionID: "run"}
	sessions := map[[2]string]proto.Session{{"box", "run"}: {MachineID: "box", SessionID: "run", State: proto.StateIdle, TurnError: "usage limit", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}}
	for _, tc := range []struct {
		name                string
		released, dismissed *time.Time
		want                assistantwire.RolePipelineEffectiveState
	}{
		{"active", nil, nil, assistantwire.RolePipelineEffectiveStateUsageLimit},
		{"released", &now, nil, assistantwire.RolePipelineEffectiveStateRunning},
		{"dismissed", nil, &now, assistantwire.RolePipelineEffectiveStateRunning},
	} {
		agent.ReleasedAt, agent.DismissedAt = tc.released, tc.dismissed
		got := PipelineSummary(pipeline, rolepipeline.TaskFacts{}, []projection.Agent{agent}, sessions, now)
		if got == nil || got.EffectiveState != tc.want {
			t.Errorf("%s: got %+v, want %s", tc.name, got, tc.want)
		}
	}
}

func TestPipelineVerificationKeyExcludesRealDecisions(t *testing.T) {
	row := projection.Facts{ID: "t1", Ask: &projection.Ask{AskedAt: time.Now().UTC()}}
	verification := PipelineFacts(&row, "", false, rolepipeline.TaskFacts{})
	if verification.VerificationKey == "" || !verification.DecisionOpen {
		t.Fatalf("verification: %+v", verification)
	}
	for _, tc := range []struct {
		outcome, delivery string
		state             assistantwire.ReconcileReviewState
	}{
		{"decide", "", ""}, {"cannot", "", ""}, {"done", "blocked", ""}, {"", "", assistantwire.ReconcileReviewNeedsUser},
	} {
		row.Ask.Outcome, row.Ask.Delivery = tc.outcome, tc.delivery
		if f := PipelineFacts(&row, tc.state, false, verification); f.VerificationKey != "" || !f.DecisionOpen {
			t.Errorf("decision treated as owner verification: %+v", f)
		}
	}
}

// Only the ledger's user_check is the owner's look at accepted work; the task's own end is not one any more.
func TestPipelineFactsUserCheck(t *testing.T) {
	now := time.Now().UTC()
	row := projection.Facts{ID: "t1", Ask: &projection.Ask{AskedAt: now, Outcome: "done"}}
	for _, state := range []assistantwire.ReconcileReviewState{"", assistantwire.ReconcileReviewRework, assistantwire.ReconcileReviewNeedsUser, assistantwire.ReconcileReviewParked, assistantwire.ReconcileReviewUserCheck} {
		f := PipelineFacts(&row, state, false, rolepipeline.TaskFacts{UserCheck: true})
		if want := state == assistantwire.ReconcileReviewUserCheck; f.UserCheck != want || want && (f.DecisionOpen || f.Waiting) {
			t.Errorf("%q: %+v", state, f)
		}
	}
	row.Ask.Outcome = "decide"
	if f := PipelineFacts(&row, assistantwire.ReconcileReviewUserCheck, false, rolepipeline.TaskFacts{}); !f.UserCheck || !f.DecisionOpen {
		t.Errorf("a decision asked during the check: %+v", f)
	}
}

func TestPipelineFactsUseProjectedDecisionAndCurrentStart(t *testing.T) {
	now := time.Now().UTC()
	row := projection.Facts{DoneAt: &now, StartError: "start failed", Ask: &projection.Ask{Outcome: "decide"}}
	owner := rolepipeline.TaskFacts{Lang: "ja", SupervisorSession: "owner"}
	failed := PipelineFacts(&row, assistantwire.ReconcileReviewUserCheck, false, owner)
	if !failed.StartFailed || failed.Done || !failed.StartFailedAt.Equal(now) || !failed.DecisionOpen || failed.SupervisorSession != "owner" {
		t.Fatalf("failed start: %+v", failed)
	}
	row.DoneAt, row.StartError = nil, ""
	reopened := PipelineFacts(&row, assistantwire.ReconcileReviewParked, true, failed)
	if reopened.StartFailed || !reopened.StartFailedAt.IsZero() || reopened.TechnicalDetail != "" || reopened.Done || reopened.DecisionOpen || !reopened.Waiting {
		t.Fatalf("reopened task: %+v", reopened)
	}
	row.DoneAt = &now
	done := PipelineFacts(&row, assistantwire.ReconcileReviewNeedsUser, false, reopened)
	if !done.Done || done.DecisionOpen || done.Waiting {
		t.Fatalf("completed task: %+v", done)
	}
}
