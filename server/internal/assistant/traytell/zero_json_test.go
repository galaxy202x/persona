package traytell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func fullTrayTodoSample(at time.Time) assistantwire.TrayTodo {
	return assistantwire.TrayTodo{
		ID:                   "todo_1",
		Title:                "Ship fix",
		Kind:                 "task",
		ItemType:             "task",
		Audience:             "developer",
		Origin:               "main",
		DirectionID:          "dir_explicit",
		EffectiveDirectionID: "dir_effective",
		PlanID:               "plan_1",
		PartOf:               "todo_parent",
		After:                []string{"todo_dep"},
		CreatedAt:            at,
		UpdatedAt:            at.Add(time.Minute),
		DoneAt:               at.Add(2 * time.Minute),
		DoneBy:               "user",
		CancelledAt:          at.Add(3 * time.Minute),
		ReopenedAt:           at.Add(4 * time.Minute),
		SeenAt:               at.Add(5 * time.Minute),
		RestoredAt:           at.Add(6 * time.Minute),
		SomedayUntil:         at.Add(7 * time.Minute),
		DueAt:                at.Add(8 * time.Minute),
		DueDate:              "2026-12-23",
		StartError:           "offline",
		Quiet:                true,
		PRURL:                "https://example.com/o/r/pull/1",
		PrerequisiteBlockers: []string{"todo_dep"},
		ActiveBlockers: []assistantwire.TodoActiveBlocker{{
			ID:        "blk_1",
			Kind:      assistantwire.TodoActiveBlockerKindManualWait,
			TargetRef: "ci",
			State:     assistantwire.TodoBlockerStateActive,
		}},
		Agents: []assistantwire.TrayAgent{{
			MachineID:   "m1",
			SessionID:   "s1",
			ReleasedAt:  at.Add(9 * time.Minute),
			DismissedAt: at.Add(10 * time.Minute),
			StartError:  "err",
		}},
		Supervision: &assistantwire.TraySupervision{
			Supervisor: "main",
			State:      "parked",
			Parked: &assistantwire.TrayParked{
				Evidence: &assistantwire.TrayParkEvidence{Kind: "card", InteractionID: "ix_1"},
			},
			Reviews:   []assistantwire.TrayReview{{At: at.Add(11 * time.Minute), Verdict: "pass"}},
			Progress:  &assistantwire.TrayProgress{At: at.Add(12 * time.Minute)},
			UpdatedAt: at.Add(13 * time.Minute),
		},
		Ask: &assistantwire.TrayAsk{
			Verdict:     "ask",
			AskedAt:     at.Add(14 * time.Minute),
			Outcome:     "decide",
			ForBriefing: true,
			Questions: []proto.Question{{
				Question:    "Pick one?",
				Header:      "Choice",
				MultiSelect: false,
				Options:     []proto.QuestionOption{{Label: "A", Description: "Option A"}},
			}},
		},
		DecisionReview: &assistantwire.TrayDecisionReview{
			DismissalID: "d_1",
			ReviewAt:    at.Add(15 * time.Minute),
		},
		DecisionLater: &assistantwire.TodoDecisionLater{
			RoundAt:    at.Add(16 * time.Minute),
			LaterUntil: at.Add(17 * time.Minute),
			Receipt:    "r_1",
		},
		Delivery: &assistantwire.TrayDelivery{
			State:   "held",
			Unblock: "user",
			At:      at.Add(18 * time.Minute),
		},
		ResultReport: &assistantwire.TrayResultReport{State: "pending"},
		Wait: &assistantwire.TodoWait{
			Kind:       assistantwire.TodoWaitKindPersonReply,
			WaitingOn:  "reviewer",
			Reason:     "waiting on review",
			Until:      at.Add(19 * time.Minute),
			Since:      at.Add(18 * time.Minute),
			Contact:    &assistantwire.TodoWaitContact{Channel: "chat", Sender: "bot", SentAt: at.Add(18 * time.Minute), Request: "please check"},
			PrBlockers: []assistantwire.TodoWaitPRBlocker{assistantwire.TodoWaitPRBlockerReviewRequired},
			Watch: &assistantwire.TodoWaitWatch{
				ParkAt:    at.Add(20 * time.Minute),
				Machine:   "box",
				Command:   "check",
				IntervalS: 60,
				TimeoutS:  30,
				Trigger:   assistantwire.TodoWaitWatchTriggerExitCode,
				Risk:      assistantwire.TodoWaitWatchRiskLow,
			},
		},
		PrimaryWait: &assistantwire.TodoPrimaryWait{
			TodoWait: assistantwire.TodoWait{
				Kind:   assistantwire.TodoWaitKindPrMerge,
				Reason: "review",
				Until:  at.Add(22 * time.Minute),
			},
			TargetKind: assistantwire.TodoWaitTargetKindPullRequest,
			RepoID:     "repo_1",
			PrNumber:   42,
			BlockerID:  "blk_1",
		},
		Check: &assistantwire.TrayCheck{Verdict: "done"},
		RepoGate: &assistantwire.RepoGate{
			State:        assistantwire.TodoRepoGateStateReady,
			TargetCount:  2,
			ReadyCount:   1,
			BlockingRepo: "repo_1",
			Reason:       "waiting",
		},
		PRStatus: &assistantwire.TrayPR{
			URL:       "https://example.com/o/r/pull/1",
			State:     "open",
			Draft:     true,
			CheckedAt: at.Add(23 * time.Minute),
		},
		OtherPRs: []assistantwire.TrayPR{{
			URL:       "https://example.com/o/r/pull/2",
			State:     "merged",
			Draft:     false,
			CheckedAt: at.Add(24 * time.Minute),
		}},
		Brief:        &assistantwire.TrayBrief{Goal: "Ship it"},
		Responsible:  &assistantwire.TrayResponsible{Kind: "agent", Name: "Worker"},
		ChildSummary: &assistantwire.TrayChildSummary{Working: 2},
		View: &assistantwire.TodoSummary{
			Phase:        assistantwire.TodoPhaseWorking,
			Section:      assistantwire.TodoListSectionWorking,
			Reason:       assistantwire.TodoReasonOwnerDecides,
			Line:         &assistantwire.TodoLine{Key: "working", Args: map[string]string{"k": "v"}},
			Since:        at.Add(24 * time.Minute),
			NextChangeAt: at.Add(25 * time.Minute),
			Rank:         3,
			Seen:         true,
			CanWait:      false,
			Asks: []assistantwire.OwnerAsk{{
				ID:   "ask_1",
				Kind: "decide",
				Home: "todo",
				Text: "Choose",
				Options: []assistantwire.OwnerAskOption{{
					Label: "Yes",
					ExecutionPermission: &assistantwire.TodoExecutionPermission{
						Mode:         "auto",
						Source:       "policy",
						AllowedModes: []string{"auto"},
					},
				}},
			}},
			Steps: &assistantwire.TodoStepCount{Done: 1, Total: 3},
		},
	}
}

func TestTrayTodosEqualCoversAllFieldsAndZeroAllocs(t *testing.T) {
	at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	base := fullTrayTodoSample(at)
	copyA := []assistantwire.TrayTodo{base}
	copyB := []assistantwire.TrayTodo{fullTrayTodoSample(at)}
	if !trayTodosEqual(copyA, copyB) {
		t.Fatal("identical deep TrayTodo samples reported unequal")
	}

	// Verify PrerequisiteBlockers nil vs non-nil empty slice distinction is preserved.
	nilPrereq := fullTrayTodoSample(at)
	nilPrereq.PrerequisiteBlockers = nil
	emptyPrereq := fullTrayTodoSample(at)
	emptyPrereq.PrerequisiteBlockers = []string{}
	if trayTodosEqual([]assistantwire.TrayTodo{nilPrereq}, []assistantwire.TrayTodo{emptyPrereq}) {
		t.Fatal("nil vs empty PrerequisiteBlockers must not compare equal")
	}

	// Verify every top-level mutation triggers inequality.
	mutations := []struct {
		name   string
		mutate func(*assistantwire.TrayTodo)
	}{
		{"ID", func(x *assistantwire.TrayTodo) { x.ID = "other" }},
		{"Title", func(x *assistantwire.TrayTodo) { x.Title = "other" }},
		{"Kind", func(x *assistantwire.TrayTodo) { x.Kind = "concern" }},
		{"ItemType", func(x *assistantwire.TrayTodo) { x.ItemType = "personal" }},
		{"Audience", func(x *assistantwire.TrayTodo) { x.Audience = "human" }},
		{"Origin", func(x *assistantwire.TrayTodo) { x.Origin = "chat2" }},
		{"DirectionID", func(x *assistantwire.TrayTodo) { x.DirectionID = "dir_other" }},
		{"EffectiveDirectionID", func(x *assistantwire.TrayTodo) { x.EffectiveDirectionID = "dir_eff_other" }},
		{"PlanID", func(x *assistantwire.TrayTodo) { x.PlanID = "plan_2" }},
		{"PartOf", func(x *assistantwire.TrayTodo) { x.PartOf = "p2" }},
		{"After", func(x *assistantwire.TrayTodo) { x.After = []string{"other"} }},
		{"UpdatedAt", func(x *assistantwire.TrayTodo) { x.UpdatedAt = x.UpdatedAt.Add(time.Second) }},
		{"DoneAt", func(x *assistantwire.TrayTodo) { x.DoneAt = time.Time{} }},
		{"Quiet", func(x *assistantwire.TrayTodo) { x.Quiet = false }},
		{"AgentSession", func(x *assistantwire.TrayTodo) { x.Agents[0].SessionID = "s2" }},
		{"SupervisionState", func(x *assistantwire.TrayTodo) { x.Supervision.State = "accepted" }},
		{"SupervisionParkIx", func(x *assistantwire.TrayTodo) { x.Supervision.Parked.Evidence.InteractionID = "ix_2" }},
		{"AskQuestionOption", func(x *assistantwire.TrayTodo) { x.Ask.Questions[0].Options[0].Label = "B" }},
		{"DecisionReview", func(x *assistantwire.TrayTodo) { x.DecisionReview.DismissalID = "d_2" }},
		{"DecisionLater", func(x *assistantwire.TrayTodo) { x.DecisionLater.Receipt = "r_2" }},
		{"DeliveryUnblock", func(x *assistantwire.TrayTodo) { x.Delivery.Unblock = "supervisor" }},
		{"ResultReport", func(x *assistantwire.TrayTodo) { x.ResultReport.State = "delivered" }},
		{"WaitWatch", func(x *assistantwire.TrayTodo) { x.Wait.Watch.Stopped = true }},
		{"PrimaryWait", func(x *assistantwire.TrayTodo) { x.PrimaryWait.PrNumber = 99 }},
		{"Check", func(x *assistantwire.TrayTodo) { x.Check.Verdict = "changes" }},
		{"RepoGateBlocking", func(x *assistantwire.TrayTodo) { x.RepoGate.BlockingRepo = "repo_2" }},
		{"PRStatus", func(x *assistantwire.TrayTodo) { x.PRStatus.Draft = false }},
		{"OtherPRs", func(x *assistantwire.TrayTodo) { x.OtherPRs[0].State = "closed" }},
		{"Brief", func(x *assistantwire.TrayTodo) { x.Brief.Goal = "Other" }},
		{"Responsible", func(x *assistantwire.TrayTodo) { x.Responsible.Name = "Other" }},
		{"ChildSummary", func(x *assistantwire.TrayTodo) { x.ChildSummary.Working = 3 }},
		{"ViewLineArgs", func(x *assistantwire.TrayTodo) { x.View.Line.Args["k"] = "v2" }},
		{"ViewOwnerAsk", func(x *assistantwire.TrayTodo) { x.View.Asks[0].Options[0].Label = "No" }},
		{"ViewExecPerm", func(x *assistantwire.TrayTodo) { x.View.Asks[0].Options[0].ExecutionPermission.Mode = "manual" }},
	}
	for _, tc := range mutations {
		mod := fullTrayTodoSample(at)
		tc.mutate(&mod)
		if trayTodosEqual(copyA, []assistantwire.TrayTodo{mod}) {
			t.Fatalf("mutation %s was not detected by trayTodosEqual", tc.name)
		}
	}

	// Verify structural equality has zero allocations.
	allocs := testing.AllocsPerRun(200, func() {
		if !trayTodosEqual(copyA, copyB) {
			t.Fatal("unexpected inequality")
		}
	})
	if allocs != 0 {
		t.Fatalf("trayTodosEqual allocated %.1f allocs/run, want 0", allocs)
	}
}

// TestFromProjectionMatchesLegacyJSONRoundTrip verifies field-by-field parity between the legacy
// listedTodo JSON marshal -> assistantwire.TrayTodo JSON unmarshal path and the zero-JSON
// FromProjection + ApplyWireDetails path across every TrayTodo field and nil-vs-empty edge case.
func TestFromProjectionMatchesLegacyJSONRoundTrip(t *testing.T) {
	t.Run("rich_complex_row_all_fields", func(t *testing.T) {
		at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
		doneRecent := at.Add(-30 * time.Minute)
		cancelledAt := at.Add(-25 * time.Minute)
		releasedAt := at.Add(-15 * time.Minute)
		dismissedAt := at.Add(-10 * time.Minute)
		reopenedAt := at.Add(-45 * time.Minute)
		seenAt := at.Add(-20 * time.Minute)
		restoredAt := at.Add(-40 * time.Minute)
		somedayUntil := at.Add(24 * time.Hour)
		dueAt := at.Add(48 * time.Hour)

		// Mirrors listedTodo JSON wire shape with all TrayTodo-relevant fields populated.
		type legacyListedRow struct {
			ID                   string                            `json:"id"`
			Title                string                            `json:"title"`
			Kind                 string                            `json:"kind,omitempty"`
			ItemType             string                            `json:"item_type,omitempty"`
			Audience             string                            `json:"audience,omitempty"`
			Origin               string                            `json:"origin,omitempty"`
			DirectionID          string                            `json:"direction_id,omitempty"`
			EffectiveDirectionID string                            `json:"effective_direction_id,omitempty"`
			PlanID               string                            `json:"plan_id,omitempty"`
			PartOf               string                            `json:"part_of,omitempty"`
			After                []string                          `json:"after,omitempty"`
			PrerequisiteBlockers []string                          `json:"prerequisite_blockers,omitzero"`
			CreatedAt            time.Time                         `json:"created_at"`
			UpdatedAt            time.Time                         `json:"updated_at"`
			DoneAt               *time.Time                        `json:"done_at"`
			DoneBy               string                            `json:"done_by,omitempty"`
			CancelledAt          *time.Time                        `json:"cancelled_at,omitempty"`
			ReopenedAt           *time.Time                        `json:"reopened_at,omitempty"`
			SeenAt               *time.Time                        `json:"seen_at,omitempty"`
			RestoredAt           *time.Time                        `json:"restored_at,omitempty"`
			SomedayUntil         *time.Time                        `json:"someday_until,omitempty"`
			DueAt                *time.Time                        `json:"due_at,omitempty"`
			DueDate              string                            `json:"due_date,omitempty"`
			StartError           string                            `json:"start_error,omitempty"`
			Quiet                bool                              `json:"quiet"`
			Agents               []assistantwire.TrayAgent         `json:"agents"`
			Supervision          *assistantwire.TraySupervision    `json:"supervision,omitempty"`
			Ask                  *assistantwire.TrayAsk            `json:"ask,omitempty"`
			DecisionReview       *assistantwire.TrayDecisionReview `json:"decision_review,omitempty"`
			DecisionLater        *assistantwire.TodoDecisionLater  `json:"decision_later,omitempty"`
			Delivery             *assistantwire.TrayDelivery       `json:"delivery,omitempty"`
			ResultReport         *assistantwire.TrayResultReport   `json:"result_report,omitempty"`
			Wait                 *assistantwire.TodoWait           `json:"wait,omitempty"`
			PrimaryWait          *assistantwire.TodoPrimaryWait    `json:"primary_wait,omitempty"`
			Check                *assistantwire.TrayCheck          `json:"check,omitempty"`
			RepoGate             *assistantwire.RepoGate           `json:"repo_gate,omitempty"`
			PRURL                string                            `json:"pr_url,omitempty"`
			PRStatus             *assistantwire.TrayPR             `json:"pr_status,omitempty"`
			OtherPRs             []assistantwire.TrayPR            `json:"other_prs,omitempty"`
			ActiveBlockers       []assistantwire.TodoActiveBlocker `json:"active_blockers,omitempty"`
			Brief                *assistantwire.TrayBrief          `json:"brief,omitempty"`
			Responsible          *assistantwire.TrayResponsible    `json:"responsible,omitempty"`
			ChildSummary         *assistantwire.TodoChildSummary   `json:"child_summary,omitempty"`
			View                 *assistantwire.TodoSummary        `json:"view,omitempty"`
			Notes                string                            `json:"notes"`
		}

		blk := assistantwire.TodoActiveBlocker{ID: "blk_1", Kind: assistantwire.TodoActiveBlockerKindManualWait, TargetRef: "ci", State: assistantwire.TodoBlockerStateActive}
		wait := &assistantwire.TodoWait{
			Kind:       assistantwire.TodoWaitKindPersonReply,
			WaitingOn:  "reviewer",
			Reason:     "review pending",
			Until:      at.Add(2 * time.Hour),
			Since:      at.Add(-time.Hour),
			Contact:    &assistantwire.TodoWaitContact{Channel: "chat", Sender: "bot", SentAt: at.Add(-time.Hour), Request: "check"},
			PrBlockers: []assistantwire.TodoWaitPRBlocker{assistantwire.TodoWaitPRBlockerReviewRequired},
			Watch: &assistantwire.TodoWaitWatch{
				ParkAt:    at.Add(-10 * time.Minute),
				Machine:   "box",
				Command:   "gh pr checks",
				IntervalS: 60,
				TimeoutS:  30,
				Trigger:   assistantwire.TodoWaitWatchTriggerExitCode,
				Risk:      assistantwire.TodoWaitWatchRiskLow,
			},
		}
		primaryWait := &assistantwire.TodoPrimaryWait{
			TodoWait:   *wait,
			TargetKind: assistantwire.TodoWaitTargetKindPullRequest,
			RepoID:     "repo_1",
			PrNumber:   77,
			BlockerID:  "blk_1",
		}
		view := assistantwire.TodoSummary{
			Phase:        assistantwire.TodoPhaseWorking,
			Section:      assistantwire.TodoListSectionNeedsYou,
			Reason:       assistantwire.TodoReasonOwnerDecides,
			Line:         &assistantwire.TodoLine{Key: "working", Args: map[string]string{"k": "v"}},
			Since:        at.Add(-15 * time.Minute),
			NextChangeAt: at.Add(time.Hour),
			Rank:         1,
			Seen:         true,
			Asks: []assistantwire.OwnerAsk{{
				ID:   "ask_1",
				Kind: "decide",
				Home: "todo",
				Text: "Ship now?",
				Run:  &assistantwire.TodoRunRef{MachineID: "m1", SessionID: "s1"},
				Options: []assistantwire.OwnerAskOption{{
					Label: "Ship",
					ExecutionPermission: &assistantwire.TodoExecutionPermission{
						Mode:         "auto",
						Source:       "policy",
						AllowedModes: []string{"auto"},
					},
				}},
			}},
			Steps: &assistantwire.TodoStepCount{Done: 1, Total: 3},
		}
		decLater := &assistantwire.TodoDecisionLater{RoundAt: at.Add(-5 * time.Minute), LaterUntil: at.Add(3 * time.Hour), Receipt: "rcpt_1"}
		repoGate := &assistantwire.RepoGate{State: assistantwire.TodoRepoGateStateAwaitingReview, TargetCount: 2, ReadyCount: 1, BlockingRepo: "repo_1", Reason: "waiting"}
		childSum := &assistantwire.TodoChildSummary{Total: 3, Open: 2, Working: 2, Done: 1}
		questions := []proto.Question{{Question: "Ship now?", Header: "Release", Options: []proto.QuestionOption{{Label: "Yes"}}}}

		legacy := legacyListedRow{
			ID:                   "todo_rich",
			Title:                "Rich task",
			Kind:                 "task",
			ItemType:             "task",
			Audience:             "developer",
			Origin:               "main",
			DirectionID:          "dir_explicit",
			EffectiveDirectionID: "dir_effective",
			PlanID:               "plan_1",
			PartOf:               "todo_parent",
			After:                []string{"todo_dep"},
			PrerequisiteBlockers: []string{},
			CreatedAt:            at.Add(-2 * time.Hour),
			UpdatedAt:            at,
			DoneAt:               &doneRecent,
			DoneBy:               "review",
			CancelledAt:          &cancelledAt,
			ReopenedAt:           &reopenedAt,
			SeenAt:               &seenAt,
			RestoredAt:           &restoredAt,
			SomedayUntil:         &somedayUntil,
			DueAt:                &dueAt,
			DueDate:              "2026-12-24",
			StartError:           "retryable",
			Quiet:                true,
			Agents: []assistantwire.TrayAgent{{
				MachineID:   "m1",
				SessionID:   "s1",
				ReleasedAt:  releasedAt,
				DismissedAt: dismissedAt,
				StartError:  "agent_err",
			}},
			Supervision: &assistantwire.TraySupervision{
				Supervisor: "main",
				State:      "parked",
				UpdatedAt:  at.Add(-5 * time.Minute),
				Parked:     &assistantwire.TrayParked{Evidence: &assistantwire.TrayParkEvidence{Kind: "external_event", InteractionID: "ix_1"}},
				Reviews:    []assistantwire.TrayReview{{At: at.Add(-12 * time.Minute), Verdict: "changes"}},
				Progress:   &assistantwire.TrayProgress{At: at.Add(-3 * time.Minute)},
			},
			Ask: &assistantwire.TrayAsk{
				Verdict:     "needs_user",
				AskedAt:     at.Add(-8 * time.Minute),
				Outcome:     "decide",
				ForBriefing: true,
				Questions:   questions,
			},
			DecisionReview: &assistantwire.TrayDecisionReview{DismissalID: "d_1", ReviewAt: at.Add(-6 * time.Minute)},
			DecisionLater:  decLater,
			Delivery:       &assistantwire.TrayDelivery{State: "pr", Unblock: "user", At: at.Add(-4 * time.Minute)},
			ResultReport:   &assistantwire.TrayResultReport{State: "pending"},
			Wait:           wait,
			PrimaryWait:    primaryWait,
			Check:          &assistantwire.TrayCheck{Verdict: "done"},
			RepoGate:       repoGate,
			PRURL:          "https://example.com/org/repo/pull/77",
			PRStatus:       &assistantwire.TrayPR{URL: "https://example.com/org/repo/pull/77", State: "open", Draft: true, CheckedAt: at.Add(-2 * time.Minute)},
			OtherPRs:       []assistantwire.TrayPR{{URL: "https://example.com/org/repo/pull/76", State: "merged", Draft: false, CheckedAt: at.Add(-30 * time.Minute)}},
			ActiveBlockers: []assistantwire.TodoActiveBlocker{blk},
			Brief:          &assistantwire.TrayBrief{Goal: "Deliver fix"},
			Responsible:    &assistantwire.TrayResponsible{Kind: "agent", Name: "Worker"},
			ChildSummary:   childSum,
			View:           &view,
			Notes:          "ignored by tray",
		}
		raw, err := json.Marshal([]legacyListedRow{legacy})
		if err != nil {
			t.Fatal(err)
		}
		var want []assistantwire.TrayTodo
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(err)
		}

		facts := []projection.Facts{{
			ID:                   legacy.ID,
			Title:                legacy.Title,
			Kind:                 legacy.Kind,
			Origin:               legacy.Origin,
			DirectionID:          legacy.DirectionID,
			EffectiveDirectionID: legacy.EffectiveDirectionID,
			PlanID:               legacy.PlanID,
			PartOf:               legacy.PartOf,
			After:                legacy.After,
			CreatedAt:            legacy.CreatedAt,
			UpdatedAt:            legacy.UpdatedAt,
			DoneAt:               legacy.DoneAt,
			DoneBy:               legacy.DoneBy,
			CancelledAt:          legacy.CancelledAt,
			ReopenedAt:           legacy.ReopenedAt,
			SeenAt:               legacy.SeenAt,
			RestoredAt:           legacy.RestoredAt,
			SomedayUntil:         legacy.SomedayUntil,
			DueAt:                legacy.DueAt,
			DueDate:              legacy.DueDate,
			StartError:           legacy.StartError,
			Quiet:                legacy.Quiet,
			PRURL:                legacy.PRURL,
			Agents: []projection.Agent{{
				MachineID:   "m1",
				SessionID:   "s1",
				ReleasedAt:  &releasedAt,
				DismissedAt: &dismissedAt,
				StartError:  "agent_err",
			}},
			Supervision: &projection.Supervision{
				Supervisor: "main",
				State:      "parked",
				UpdatedAt:  at.Add(-5 * time.Minute),
				Parked:     &projection.Parked{Evidence: &projection.ParkEvidence{Kind: "external_event", InteractionID: "ix_1"}},
				Reviews:    []projection.Review{{At: at.Add(-12 * time.Minute), Verdict: "changes"}},
				Progress:   &projection.Progress{At: at.Add(-3 * time.Minute)},
			},
			Ask: &projection.Ask{
				Verdict:     "needs_user",
				AskedAt:     at.Add(-8 * time.Minute),
				Outcome:     "decide",
				ForBriefing: true,
			},
			DecisionReview:     &projection.DecisionReview{DismissalID: "d_1", ReviewAt: at.Add(-6 * time.Minute)},
			DecisionLaterUntil: decLater.LaterUntil,
			Delivery:           &projection.Delivery{State: "pr", At: at.Add(-4 * time.Minute)},
			PRStatus:           &projection.PRStatus{URL: "https://example.com/org/repo/pull/77", State: "open", Draft: true, CheckedAt: at.Add(-2 * time.Minute)},
			OtherPRs:           []projection.PRStatus{{URL: "https://example.com/org/repo/pull/76", State: "merged", Draft: false, CheckedAt: at.Add(-30 * time.Minute)}},
			ActiveBlockers:     []assistantwire.TodoActiveBlocker{blk},
		}}

		got := FromProjection(facts, []assistantwire.TodoSummary{view}, []*assistantwire.TodoWait{wait}, []*assistantwire.TodoPrimaryWait{primaryWait}, at, func(_ int, dst *assistantwire.TrayTodo) {
			ApplyWireDetails(dst, legacy.ItemType, legacy.Audience, legacy.PrerequisiteBlockers, legacy.DecisionLater, legacy.RepoGate, legacy.ChildSummary)
			dst.Ask.Questions = CloneQuestions(questions)
			dst.Delivery.Unblock = legacy.Delivery.Unblock
			dst.ResultReport = &assistantwire.TrayResultReport{State: legacy.ResultReport.State}
			dst.Check = &assistantwire.TrayCheck{Verdict: legacy.Check.Verdict}
			dst.Brief = &assistantwire.TrayBrief{Goal: legacy.Brief.Goal}
			dst.Responsible = &assistantwire.TrayResponsible{Kind: legacy.Responsible.Kind, Name: legacy.Responsible.Name}
		})

		if !trayTodosEqual(got, want) {
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(want)
			t.Fatalf("FromProjection diverged from legacy JSON round-trip:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
		}
		// Assert every single TrayTodo struct field is populated and strictly equal to legacy JSON decode.
		ft := reflect.TypeFor[assistantwire.TrayTodo]()
		gv, wv := reflect.ValueOf(got[0]), reflect.ValueOf(want[0])
		for i := range ft.NumField() {
			name := ft.Field(i).Name
			if gv.Field(i).IsZero() {
				t.Errorf("TrayTodo.%s was zero in rich equivalence test; populate it to guard against drift", name)
			}
			if !reflect.DeepEqual(gv.Field(i).Interface(), wv.Field(i).Interface()) {
				a, _ := json.Marshal(gv.Field(i).Interface())
				b, _ := json.Marshal(wv.Field(i).Interface())
				t.Errorf("TrayTodo.%s mismatch: FromProjection=%s legacyJSON=%s", name, a, b)
			}
		}
	})

	t.Run("nil_vs_empty_and_done_phase_edge_cases", func(t *testing.T) {
		at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
		doneRecent := at.Add(-10 * time.Minute)
		blk := assistantwire.TodoActiveBlocker{ID: "blk_done", Kind: assistantwire.TodoActiveBlockerKindManualWait, TargetRef: "ci", State: assistantwire.TodoBlockerStateActive}

		type edgeSupervision struct {
			Supervisor string                     `json:"supervisor,omitempty"`
			Reviews    []assistantwire.TrayReview `json:"reviews"`
		}
		type edgeRow struct {
			ID                   string                            `json:"id"`
			After                []string                          `json:"after,omitempty"`
			PrerequisiteBlockers []string                          `json:"prerequisite_blockers,omitzero"`
			DoneAt               *time.Time                        `json:"done_at"`
			Agents               []assistantwire.TrayAgent         `json:"agents"`
			Supervision          *edgeSupervision                  `json:"supervision,omitempty"`
			OtherPRs             []assistantwire.TrayPR            `json:"other_prs,omitempty"`
			ActiveBlockers       []assistantwire.TodoActiveBlocker `json:"active_blockers,omitempty"`
			Wait                 *assistantwire.TodoWait           `json:"wait,omitempty"`
			View                 *assistantwire.TodoSummary        `json:"view,omitempty"`
		}

		// Legacy JSON round-trip with empty slices/maps on omitempty vs non-omitempty fields.
		// Note: projectTodoReads clears ActiveBlockers on list when Phase == TodoPhaseDone.
		legacyView := &assistantwire.TodoSummary{
			Phase: assistantwire.TodoPhaseDone,
			Line:  &assistantwire.TodoLine{Key: "done", Args: map[string]string{}},
			Asks:  []assistantwire.OwnerAsk{},
		}
		legacyWait := &assistantwire.TodoWait{
			Kind:       assistantwire.TodoWaitKindParked,
			PrBlockers: []assistantwire.TodoWaitPRBlocker{},
		}
		legacy := []edgeRow{
			{
				ID:                   "empty_non_nil",
				After:                []string{},
				PrerequisiteBlockers: []string{},
				DoneAt:               &doneRecent,
				Agents:               []assistantwire.TrayAgent{},
				Supervision:          &edgeSupervision{Supervisor: "main", Reviews: []assistantwire.TrayReview{}},
				OtherPRs:             []assistantwire.TrayPR{},
				ActiveBlockers:       nil, // cleared by projectTodoReads for TodoPhaseDone
				Wait:                 legacyWait,
				View:                 legacyView,
			},
			{
				ID:                   "nil_slices",
				PrerequisiteBlockers: nil,
				Agents:               nil,
				Supervision:          &edgeSupervision{Supervisor: "main", Reviews: nil},
				View:                 &assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking},
			},
		}
		raw, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		var want []assistantwire.TrayTodo
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(err)
		}

		facts := []projection.Facts{
			{
				ID:             "empty_non_nil",
				After:          []string{},
				DoneAt:         &doneRecent,
				Agents:         []projection.Agent{},
				Supervision:    &projection.Supervision{Supervisor: "main", Reviews: []projection.Review{}},
				OtherPRs:       []projection.PRStatus{},
				ActiveBlockers: []assistantwire.TodoActiveBlocker{blk}, // still present in facts; must be cleared by TodoPhaseDone
			},
			{
				ID:          "nil_slices",
				Agents:      nil,
				Supervision: &projection.Supervision{Supervisor: "main", Reviews: nil},
			},
		}
		got := FromProjection(
			facts,
			[]assistantwire.TodoSummary{*legacyView, {Phase: assistantwire.TodoPhaseWorking}},
			[]*assistantwire.TodoWait{legacyWait, nil},
			[]*assistantwire.TodoPrimaryWait{nil, nil},
			at,
			func(i int, dst *assistantwire.TrayTodo) {
				ApplyWireDetails(dst, "", "", legacy[i].PrerequisiteBlockers, nil, nil, nil)
			},
		)

		if len(got) != len(want) {
			t.Fatalf("len(got)=%d want=%d", len(got), len(want))
		}
		ft := reflect.TypeFor[assistantwire.TrayTodo]()
		for idx := range want {
			gv, wv := reflect.ValueOf(got[idx]), reflect.ValueOf(want[idx])
			for i := range ft.NumField() {
				if !reflect.DeepEqual(gv.Field(i).Interface(), wv.Field(i).Interface()) {
					t.Errorf("row[%d] TrayTodo.%s mismatch: FromProjection=%#v legacyJSON=%#v", idx, ft.Field(i).Name, gv.Field(i).Interface(), wv.Field(i).Interface())
				}
			}
		}
	})
}

func TestSelectLiveIDsClosureAndColdDoneCount(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	oldDone := now.Add(-72 * time.Hour)
	recentDone := now.Add(-12 * time.Hour)
	type row struct {
		id     string
		closed bool
		doneAt *time.Time
		origin string
		agents bool
		partOf string
		after  []string
	}
	rows := []row{
		{id: "open", closed: false, origin: "main", partOf: "old_parent", after: []string{"old_prereq"}},
		{id: "old_parent", closed: true, doneAt: &oldDone, origin: "main"},
		{id: "old_prereq", closed: true, doneAt: &oldDone, origin: "main"},
		{id: "old_child_of_open", closed: true, doneAt: &oldDone, origin: "main", partOf: "open"},
		{id: "recent_closed", closed: true, doneAt: &recentDone, origin: "main"},
		{id: "old_child_of_recent_closed", closed: true, doneAt: &oldDone, origin: "main", partOf: "recent_closed"},
		{id: "manual_old_with_agent", closed: true, doneAt: &oldDone, origin: "", agents: true},
		{id: "failed_start_closed", closed: false, doneAt: &oldDone, origin: "main"},
		{id: "cold_1", closed: true, doneAt: &oldDone, origin: "main"},
		{id: "cold_2", closed: true, doneAt: &oldDone, origin: "chat_2"},
	}
	live, coldDone := SelectLiveIDs(len(rows), now, func(yield func(string, bool, *time.Time, string, bool, string, []string)) {
		for _, r := range rows {
			yield(r.id, r.closed, r.doneAt, r.origin, r.agents, r.partOf, r.after)
		}
	})
	if coldDone != 2 {
		t.Fatalf("coldDone = %d, want 2", coldDone)
	}
	for _, wantLive := range []string{"open", "old_parent", "old_prereq", "old_child_of_open", "recent_closed", "old_child_of_recent_closed", "manual_old_with_agent", "failed_start_closed"} {
		if !live[wantLive] {
			t.Fatalf("expected %s in live set", wantLive)
		}
	}
	for _, wantCold := range []string{"cold_1", "cold_2"} {
		if live[wantCold] {
			t.Fatalf("expected %s excluded from live set", wantCold)
		}
	}
}

func TestFromProjectionPrunesInertColdRowsAndDeepClonesNestedPointers(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	oldDone := now.Add(-100 * time.Hour)
	recentDone := now.Add(-2 * time.Hour)
	blk1 := assistantwire.TodoActiveBlocker{ID: "b1", Kind: assistantwire.TodoActiveBlockerKindManualWait, TargetRef: "r1", State: assistantwire.TodoBlockerStateActive}
	facts := []projection.Facts{
		{ID: "open_1", Title: "Open", Origin: "main", CreatedAt: oldDone, UpdatedAt: now, ActiveBlockers: []assistantwire.TodoActiveBlocker{blk1}},
		{ID: "recent_1", Title: "Recent", Origin: "main", CreatedAt: oldDone, UpdatedAt: recentDone, DoneAt: &recentDone, ActiveBlockers: []assistantwire.TodoActiveBlocker{blk1}},
		{ID: "child_of_recent", Title: "Old child of recent parent", Origin: "main", PartOf: "recent_1", CreatedAt: oldDone, UpdatedAt: oldDone, DoneAt: &oldDone},
		{ID: "cold_1", Title: "Cold", Origin: "main", CreatedAt: oldDone, UpdatedAt: oldDone, DoneAt: &oldDone},
	}
	views := []assistantwire.TodoSummary{
		{
			Phase: assistantwire.TodoPhaseWorking,
			Line:  &assistantwire.TodoLine{Key: "working", Args: map[string]string{"k": "orig"}},
			Steps: &assistantwire.TodoStepCount{Done: 1, Total: 2},
			Asks: []assistantwire.OwnerAsk{{
				ID:   "ask_1",
				Kind: "decide",
				Home: "todo",
				Run:  &assistantwire.TodoRunRef{MachineID: "m1", SessionID: "s1"},
				Options: []assistantwire.OwnerAskOption{{
					Label:               "Yes",
					ExecutionPermission: &assistantwire.TodoExecutionPermission{Mode: "auto", AllowedModes: []string{"auto"}},
				}},
			}},
		},
		{Phase: assistantwire.TodoPhaseDone},
		{Phase: assistantwire.TodoPhaseDone},
		{Phase: assistantwire.TodoPhaseDone},
	}
	waits := []*assistantwire.TodoWait{
		{
			Kind:       assistantwire.TodoWaitKindPersonReply,
			PrBlockers: []assistantwire.TodoWaitPRBlocker{assistantwire.TodoWaitPRBlockerReviewRequired},
			Contact:    &assistantwire.TodoWaitContact{Channel: "chat", Sender: "alice"},
			Watch: &assistantwire.TodoWaitWatch{
				Machine: "box",
				Observation: &assistantwire.TodoWaitWatchObservation{
					Result:  &assistantwire.TodoWaitWatchResult{Summary: "ok"},
					Failure: &assistantwire.TodoWaitWatchFailure{Message: "none"},
				},
			},
		},
		nil,
		nil,
		nil,
	}
	primaryWaits := []*assistantwire.TodoPrimaryWait{
		{
			TodoWait: *waits[0],
			RepoID:   "repo_1",
		},
		nil,
		nil,
		nil,
	}
	got := FromProjection(facts, views, waits, primaryWaits, now, func(i int, dst *assistantwire.TrayTodo) {
		ApplyWireDetails(dst, "task", "developer", []string{}, nil, nil, &assistantwire.TodoChildSummary{Working: i})
	})
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3 (open_1 + recent_1 + child_of_recent; cold_1 pruned)", len(got))
	}
	if got[0].ID != "open_1" || !slices.Equal(got[0].ActiveBlockers, []assistantwire.TodoActiveBlocker{blk1}) || got[0].PrerequisiteBlockers == nil {
		t.Fatalf("open_1 converted unexpectedly: %+v", got[0])
	}
	if got[1].ID != "recent_1" || len(got[1].ActiveBlockers) != 0 {
		t.Fatalf("recent_1 should clear ActiveBlockers when TodoPhaseDone: %+v", got[1])
	}
	if got[2].ID != "child_of_recent" {
		t.Fatalf("child_of_recent should be kept for recently closed parent, got %+v", got[2])
	}

	// Mutating source projection pointers/maps/slices must not affect the cached TrayTodo snapshot.
	views[0].Line.Args["k"] = "mutated"
	views[0].Steps.Done = 99
	views[0].Asks[0].Run.MachineID = "mutated"
	views[0].Asks[0].Options[0].ExecutionPermission.AllowedModes[0] = "mutated"
	waits[0].PrBlockers[0] = assistantwire.TodoWaitPRBlockerConflicts
	waits[0].Contact.Sender = "mutated"
	waits[0].Watch.Observation.Result.Summary = "mutated"
	waits[0].Watch.Observation.Failure.Message = "mutated"
	primaryWaits[0].Contact.Sender = "mutated"

	if got[0].View.Line.Args["k"] != "orig" ||
		got[0].View.Steps.Done != 1 ||
		got[0].View.Asks[0].Run.MachineID != "m1" ||
		got[0].View.Asks[0].Options[0].ExecutionPermission.AllowedModes[0] != "auto" ||
		got[0].Wait.PrBlockers[0] != assistantwire.TodoWaitPRBlockerReviewRequired ||
		got[0].Wait.Contact.Sender != "alice" ||
		got[0].Wait.Watch.Observation.Result.Summary != "ok" ||
		got[0].Wait.Watch.Observation.Failure.Message != "none" ||
		got[0].PrimaryWait.Contact.Sender != "alice" {
		t.Fatalf("FromProjection aliased source pointers/maps/slices: view=%+v wait=%+v primary=%+v", got[0].View, got[0].Wait, got[0].PrimaryWait)
	}
}

func TestPlanMapCachesUnchangedRowsAndHandlesErrors(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	st := &planStore{rows: map[string]db.TaskPlanRow{
		"p1": {ID: "p1", Conversation: "c1", State: "started", Tasks: json.RawMessage(`[{"todo_id":"t1"}]`), CreatedAt: at, UpdatedAt: at},
		"p2": {ID: "p2", Conversation: "c2", State: "open", Tasks: json.RawMessage(`[{"todo_id":"t2","error":"offline"}]`), CreatedAt: at, UpdatedAt: at},
	}}
	var tl Teller
	ids := []string{"p1", "p2", "missing"}
	m1 := PlanMap(context.Background(), &tl, ids, st.load)
	if len(m1) != 2 || m1["p1"].State != "started" || len(m1["p1"].Tasks) != 1 || m1["p2"].Tasks[0].Error != "offline" {
		t.Fatalf("first PlanMap = %+v", m1)
	}
	// Second read with identical DB rows reuses cached plan entries.
	m2 := PlanMap(context.Background(), &tl, ids, st.load)
	if !reflect.DeepEqual(m1, m2) {
		t.Fatalf("second PlanMap mismatch: %+v vs %+v", m2, m1)
	}
	// Mutating a row invalidates only that entry.
	row := st.rows["p1"]
	row.State = "dismissed"
	st.rows["p1"] = row
	m3 := PlanMap(context.Background(), &tl, ids, st.load)
	if m3["p1"].State != "dismissed" || m3["p2"].State != "open" {
		t.Fatalf("updated PlanMap = %+v", m3)
	}
	// Store failure returns nil cleanly.
	st.fail = errors.New("db down")
	if mErr := PlanMap(context.Background(), &tl, ids, st.load); mErr != nil {
		t.Fatalf("failed PlanMap = %+v, want nil", mErr)
	}
}

func TestCachedRowsBoundsAndReleasesBuilder(t *testing.T) {
	var calls atomic.Int64
	owner := &struct{}{}
	read := CachedRows(owner, 42, func() []assistantwire.TrayTodo {
		calls.Add(1)
		return []assistantwire.TrayTodo{{ID: "t1", Title: "one"}}
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got := read()
			if len(got) != 1 || got[0].ID != "t1" {
				t.Errorf("unexpected rows %+v", got)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("builder called %d times, want 1", calls.Load())
	}
	// Oversized snapshot bypasses global owner cache so live heap stays bounded.
	oversizedOwner := new(int)
	big := make([]assistantwire.TrayTodo, maxCachedRows+1)
	bigRead := CachedRows(oversizedOwner, 1, func() []assistantwire.TrayTodo { return big })
	if got := bigRead(); len(got) != len(big) {
		t.Fatalf("oversized read len = %d, want %d", len(got), len(big))
	}
	rowsCache.Lock()
	_, cached := rowsCache.owners[oversizedOwner]
	rowsCache.Unlock()
	if cached {
		t.Fatal("oversized row snapshot should not be retained in rowsCache")
	}
}

func TestCountsTrackerConcurrentAcceptAndRecount(t *testing.T) {
	var tr CountsTracker
	if !tr.Kept().IsNone() {
		t.Fatal("zero CountsTracker should have no kept counts")
	}
	c1 := assistantwire.TodoCounts{NeedsYou: 2}
	if !tr.Accept(2, c1, func() []assistantwire.TrayTodo { return []assistantwire.TrayTodo{} }) {
		t.Fatal("Accept(gen=2) should advance")
	}
	// Older generation is rejected.
	if !tr.Stale(1) || tr.Accept(1, assistantwire.TodoCounts{NeedsYou: 99}, nil) {
		t.Fatal("Accept(gen=1) should be rejected as stale")
	}
	var gotNeedsYou int
	var hasKept bool
	tr.Kept().Match(func(c assistantwire.TodoCounts) {
		gotNeedsYou, hasKept = c.NeedsYou, true
	}, func() {})
	if !hasKept || gotNeedsYou != 2 {
		t.Fatalf("Kept = %d (%v), want NeedsYou=2", gotNeedsYou, hasKept)
	}
	// MarkFailing logs once until next Accept resets it.
	if !tr.MarkFailing() || tr.MarkFailing() {
		t.Fatal("MarkFailing should return true only on the first consecutive failure")
	}
	if !tr.Accept(3, assistantwire.TodoCounts{NeedsYou: 3}, nil) || !tr.MarkFailing() {
		t.Fatal("Accept should reset failing state")
	}

	// Concurrent snapshot/accept/recount stress under -race.
	var gen atomic.Uint64
	gen.Store(3)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for step := range 50 {
				g := gen.Add(1)
				tr.Accept(g, assistantwire.TodoCounts{NeedsYou: i + step}, func() []assistantwire.TrayTodo { return nil })
				_, _ = tr.Snapshot()
				_ = tr.Kept()
			}
		})
	}
	wg.Wait()
}

func TestRoundNewListNoJSONRoundTripAllocationRegression(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	makeRows := func(round int) ([]assistantwire.TrayTodo, map[string]assistantwire.TrayPlan) {
		rows, plans := benchList(5000, round)
		// Pin row 0 as the sole active running task in its own conversation so title changes always emit an event.
		rows[0].Origin = "conv-probe"
		rows[0].PlanID = ""
		rows[0].Supervision = nil
		rows[0].Check = nil
		rows[0].CreatedAt = now
		rows[0].UpdatedAt = now
		return rows, plans
	}
	rows, plans := makeRows(0)
	sessions := []*proto.Session{{
		MachineID: "box",
		SessionID: "s000000",
		State:     "working",
		Status:    "working",
		UpdatedAt: now,
	}}
	in := assistantwire.TrayInput{Main: "chat_0", Now: now}
	var tl Teller
	gen := uint64(1)
	load := func([]string) map[string]assistantwire.TrayPlan { return plans }
	tl.Round(gen, func() []assistantwire.TrayTodo { return rows }, load, in, sessions, time.UTC)

	// Unchanged generation bump with 5000 rows should keep allocations low (no full JSON marshal/unmarshal).
	allocs := testing.AllocsPerRun(10, func() {
		gen++
		tl.Round(gen, func() []assistantwire.TrayTodo { return rows }, load, in, sessions, time.UTC)
	})
	if allocs > 5000 {
		t.Fatalf("unchanged 5000-row generation bump allocated %.0f allocs/run (expected << 5000 without JSON round-trip)", allocs)
	}
	// Verify wire events remain identical when a live row transitions Running -> Finished -> Running.
	rowsDone, _ := makeRows(0)
	rowsDone[0].DoneAt = now
	gen++
	ev1 := tl.Round(gen, func() []assistantwire.TrayTodo { return rowsDone }, load, in, sessions, time.UTC)
	var probeEv1 *assistantwire.ConversationTrayEvent
	for i := range ev1 {
		if ev1[i].Conversation == "conv-probe" {
			probeEv1 = &ev1[i]
		}
	}
	if probeEv1 == nil || probeEv1.Tray.Entries.Finished == nil || probeEv1.Tray.Entries.Finished.N != 1 {
		t.Fatalf("expected conv-probe tray event when row finished, got %+v", ev1)
	}
	gen++
	ev2 := tl.Round(gen, func() []assistantwire.TrayTodo { return rows }, load, in, sessions, time.UTC)
	var probeEv2 *assistantwire.ConversationTrayEvent
	for i := range ev2 {
		if ev2[i].Conversation == "conv-probe" {
			probeEv2 = &ev2[i]
		}
	}
	if probeEv2 == nil || probeEv2.Tray.Entries.Running == nil || probeEv2.Tray.Entries.Running.N != 1 {
		t.Fatalf("expected conv-probe tray event when row reopened, got %+v", ev2)
	}
	if fmt.Sprintf("%d", probeEv2.Tray.Rev) != fmt.Sprintf("%d", probeEv1.Tray.Rev+1) {
		t.Fatalf("rev did not increment across finish and reopen: %d -> %d", probeEv1.Tray.Rev, probeEv2.Tray.Rev)
	}
}

func TestCanonicalClosedRetainsDeliveredOpenSomedayPastLiveWindow(t *testing.T) {
	cases := []struct {
		lifecycle    string
		legacyClosed bool
		wantClosed   bool
	}{
		{"closed", false, true},
		{"cancelled", false, true},
		{"delivered", true, false},
		{"open", true, false},
		{"someday", true, false},
		{"", true, true},
		{"", false, false},
	}
	for _, tc := range cases {
		if got := CanonicalClosed(tc.lifecycle, tc.legacyClosed); got != tc.wantClosed {
			t.Fatalf("CanonicalClosed(%q, %v) = %v, want %v", tc.lifecycle, tc.legacyClosed, got, tc.wantClosed)
		}
	}

	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	oldDone := now.Add(-10 * 24 * time.Hour)

	nonClosed := NonClosedCanonicalLifecycles(map[string]db.TodoStateRow{
		"old_delivered": {State: db.TodoStateRecord{Lifecycle: "delivered"}},
		"old_open":      {State: db.TodoStateRecord{Lifecycle: "open"}},
		"old_someday":   {State: db.TodoStateRecord{Lifecycle: "someday"}},
		"old_closed":    {State: db.TodoStateRecord{Lifecycle: "closed"}},
		"old_cancelled": {State: db.TodoStateRecord{Lifecycle: "cancelled"}},
	})
	live, coldDone := SelectLiveIDs(6, now, func(yield func(string, bool, *time.Time, string, bool, string, []string)) {
		yield("old_delivered", CanonicalClosed(nonClosed["old_delivered"], true), &oldDone, "main", false, "", nil)
		yield("old_open", CanonicalClosed(nonClosed["old_open"], true), &oldDone, "main", false, "", nil)
		yield("old_someday", CanonicalClosed(nonClosed["old_someday"], true), &oldDone, "main", false, "", nil)
		yield("old_closed", CanonicalClosed(nonClosed["old_closed"], true), &oldDone, "main", false, "", nil)
		yield("old_cancelled", CanonicalClosed(nonClosed["old_cancelled"], true), &oldDone, "main", false, "", nil)
		yield("old_legacy_closed", CanonicalClosed(nonClosed["old_legacy_closed"], true), &oldDone, "main", false, "", nil)
	})
	if coldDone != 3 {
		t.Fatalf("coldDone = %d, want 3 (closed + cancelled + legacy_closed)", coldDone)
	}
	for _, wantLive := range []string{"old_delivered", "old_open", "old_someday"} {
		if !live[wantLive] {
			t.Fatalf("expected %s to stay live beyond LiveWindow", wantLive)
		}
	}
	for _, wantCold := range []string{"old_closed", "old_cancelled", "old_legacy_closed"} {
		if live[wantCold] {
			t.Fatalf("expected %s to be pruned as coldDone", wantCold)
		}
	}

	// FromProjection must apply the same Canonical.Lifecycle rule when pruning facts.
	facts := []projection.Facts{
		{ID: "old_delivered", Title: "Delivered >48h", Origin: "main", DoneAt: &oldDone, Canonical: &assistantwire.TodoDisplayState{Lifecycle: "delivered"}},
		{ID: "old_closed", Title: "Closed >48h", Origin: "main", DoneAt: &oldDone, Canonical: &assistantwire.TodoDisplayState{Lifecycle: "closed"}},
	}
	rows := FromProjection(facts, []assistantwire.TodoSummary{{Phase: assistantwire.TodoPhaseDone}, {Phase: assistantwire.TodoPhaseDone}}, nil, nil, now, nil)
	if len(rows) != 1 || rows[0].ID != "old_delivered" {
		t.Fatalf("FromProjection rows = %+v, want only old_delivered", rows)
	}
}
