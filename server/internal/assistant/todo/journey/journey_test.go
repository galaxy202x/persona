package journey

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

var (
	t0 = time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	t1 = t0.Add(time.Minute)
	t2 = t0.Add(2 * time.Minute)
	t3 = t0.Add(3 * time.Minute)
)

func TestBuildSynthesizesTypedOrderedEvents(t *testing.T) {
	recovered, resolved, released := t2, t2, t3
	in := Input{
		Now: t0.Add(time.Hour),
		Todo: Todo{
			ID: "todo-1", Title: "Ship journey", CreatedAt: t0, UpdatedAt: t3, ReopenedAt: t1,
			LifecycleState: "active", LastReviewedAt: t2, ReviewCount: 3, ReviewAt: t3, ExpiresAt: t0.Add(2 * time.Hour), ReviewIntervalSec: 900,
			Agents:      []Agent{{MachineID: "m1", SessionID: "s1", LinkedAt: t1, ReleasedAt: released}},
			Supervision: &Supervision{State: "accepted", UpdatedAt: t3, Reviews: []Review{{At: t3, Verdict: "accepted", UserCheck: true, Note: "ready"}}},
			PRStatus:    &PRStatus{URL: "https://github.com/o/r/pull/1", Title: "Journey", State: "merged", CheckedAt: t3},
		},
		Queue:     []QueueItem{{PlanID: "p1", PlanUpdatedAt: t1, TodoID: "todo-1", Queue: &Queue{Key: "todo_blockers", Reason: "waiting", QueuedAt: t1}}},
		Blockers:  []Blocker{{ID: "b1", Kind: "todo_done", TargetRef: "todo-0", State: "satisfied", Attempts: 2, CreatedAt: t1, ResolvedAt: resolved}},
		Recovery:  &Recovery{MachineID: "m1", SessionID: "s1", RecoveryAttempts: 1, LastRecoveredAt: recovered, UpdatedAt: t2},
		Decisions: []Decision{{ID: "d1", Question: "Scope?", Choice: "server", Source: "manual", CreatedAt: t2}},
	}
	got := Build(in)
	if got.Count != len(got.Events) || got.Count != 13 {
		t.Fatalf("Count = %d, events = %d; want 13", got.Count, len(got.Events))
	}
	for i, event := range got.Events {
		if event.ID == "" || event.Code == "" || event.At.IsZero() {
			t.Fatalf("event %d incomplete: %+v", i, event)
		}
		if i > 0 && (event.At.Before(got.Events[i-1].At) || event.At.Equal(got.Events[i-1].At) && event.ID < got.Events[i-1].ID) {
			t.Fatalf("events out of at/id order at %d", i)
		}
	}
	byCode := map[assistantwire.TodoJourneyEventCode]assistantwire.TodoJourneyEvent{}
	for _, event := range got.Events {
		byCode[event.Code] = event
	}
	if event := byCode[assistantwire.TodoJourneyEventQueuedBlocker]; event.Params.QueueReason != "waiting" || event.Params.QueueKey != "todo_blockers" {
		t.Fatalf("queue params = %+v", event.Params)
	}
	if event := byCode[assistantwire.TodoJourneyEventDecisionRecorded]; event.Params.Question != "Scope?" || event.Params.Choice != "server" {
		t.Fatalf("decision params = %+v", event.Params)
	}
	if event := byCode[assistantwire.TodoJourneyEventLifecycleObserved]; event.Params.ReviewCount != 3 || event.Params.ReviewIntervalSec != 900 {
		t.Fatalf("lifecycle params = %+v", event.Params)
	}
	if event := byCode[assistantwire.TodoJourneyEventRunFinished]; event.Params.MachineID != "m1" || event.DeepLink != "/s/m1/s1" {
		t.Fatalf("run link = %+v", event)
	}
	if got.Lifecycle.State != "active" || got.Lifecycle.ReviewCount != 3 || !got.Lifecycle.LastReviewedAt.Equal(t2) || got.Lifecycle.ReviewIntervalSec != 900 {
		t.Fatalf("lifecycle = %+v", got.Lifecycle)
	}
	if got.Progress.Runs != (assistantwire.TodoJourneyRunCounts{Total: 1, Succeeded: 1}) || got.Progress.Reviews != 1 || got.Progress.Decisions != 1 {
		t.Fatalf("progress = %+v", got.Progress)
	}
	if got.NextAction.Action != assistantwire.TodoJourneyActionVerifyWork || got.NextAction.Target != assistantwire.TodoJourneyTargetVerification {
		t.Fatalf("next_action = %+v", got.NextAction)
	}
	if len(got.HistoryLimits) != 6 || !slices.Contains(got.HistoryLimits, assistantwire.TodoJourneyHistoryFieldEdits) ||
		!slices.Contains(got.HistoryLimits, assistantwire.TodoJourneyHistoryRunOutcomes) || !slices.Contains(got.HistoryLimits, assistantwire.TodoJourneyHistoryRunActivity) {
		t.Fatalf("history limits = %+v", got.HistoryLimits)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"summary"`) || strings.Contains(string(raw), "Supervisor accepted") {
		t.Fatalf("journey leaked legacy human summary: %s", raw)
	}
}

func TestBuildTracePreservesLegacySummaryWithoutEnrichment(t *testing.T) {
	released := t2
	in := Input{Todo: Todo{ID: "t", Title: "Legacy", CreatedAt: t0, LastReviewedAt: t1,
		Agents: []Agent{{MachineID: "m", SessionID: "s", LinkedAt: t1, ReleasedAt: released}}}}
	got := BuildTrace(in)
	if len(got) != 1 || got[0].Kind != "created" || got[0].Summary != "To-do created" {
		t.Fatalf("legacy trace = %+v", got)
	}
}

func TestLifecycleObservationRequiresObservedTime(t *testing.T) {
	got := Build(Input{Todo: Todo{ID: "t", CreatedAt: t0, LifecycleState: "expired", ExpiresAt: t1}})
	for _, event := range got.Events {
		if event.Code == assistantwire.TodoJourneyEventLifecycleObserved {
			t.Fatal("observation without last_reviewed_at fabricated an event")
		}
	}
	if got.Lifecycle.State != "expired" || !got.Lifecycle.ExpiresAt.Equal(t1) {
		t.Fatalf("current lifecycle fields lost: %+v", got.Lifecycle)
	}
}

func TestNextActionPrecedence(t *testing.T) {
	now := t0.Add(2 * time.Hour)
	accepted := &Supervision{State: "user_check", UpdatedAt: t1, Reviews: []Review{{At: t1, Verdict: "accepted", UserCheck: true}}}
	needsUser := &Supervision{State: "needs_user", UpdatedAt: t1, Reviews: []Review{{At: t1, Verdict: "needs_user"}}}
	activeAgent := []Agent{{MachineID: "m", SessionID: "s", LinkedAt: t1, ObservedActive: true}}
	activeBlocker := []Blocker{{ID: "b", State: "active", CreatedAt: t1}}
	tests := []struct {
		name, reason string
		action       assistantwire.TodoJourneyAction
		mutate       func(*Input)
		age          int64
	}{
		{name: "recipient before everything", action: assistantwire.TodoJourneyActionRecipientInvalid, reason: "lifecycle_recipient_invalid", age: 5400, mutate: func(in *Input) {
			in.Todo.LifecycleState, in.Todo.LastReviewedAt, in.Todo.Supervision, in.Todo.Agents, in.Blockers = "recipient_invalid", now.Add(-90*time.Minute), accepted, activeAgent, activeBlocker
		}},
		{name: "expired before verification", action: assistantwire.TodoJourneyActionExpired, reason: "lifecycle_expired", age: 3600, mutate: func(in *Input) {
			in.Todo.LifecycleState, in.Todo.ExpiresAt, in.Todo.Supervision, in.Blockers = "expired", now.Add(-time.Hour), accepted, activeBlocker
		}},
		{name: "past expiry before lifecycle sweep", action: assistantwire.TodoJourneyActionExpired, reason: "lifecycle_expired", age: 60, mutate: func(in *Input) {
			in.Todo.ExpiresAt = now.Add(-time.Minute)
		}},
		{name: "verify before decision blocker and run", action: assistantwire.TodoJourneyActionVerifyWork, reason: "accepted_user_check", age: 7140, mutate: func(in *Input) {
			in.Todo.Supervision, in.Todo.Agents, in.Blockers = accepted, activeAgent, activeBlocker
		}},
		{name: "decision before blocker", action: assistantwire.TodoJourneyActionAnswerDecision, reason: "owner_decision_pending", mutate: func(in *Input) {
			in.Todo.Supervision, in.Blockers = needsUser, activeBlocker
		}},
		{name: "independent ask without supervision", action: assistantwire.TodoJourneyActionAnswerDecision, reason: "owner_decision_pending", age: 7140, mutate: func(in *Input) {
			in.AskWaiting, in.AskAskedAt = true, t1
		}},
		{name: "blocker before recheck and run", action: assistantwire.TodoJourneyActionUnblock, reason: "active_blocker", mutate: func(in *Input) {
			in.Todo.LifecycleState, in.Todo.Agents, in.Blockers = "needs_recheck", activeAgent, activeBlocker
		}},
		{name: "recheck before run", action: assistantwire.TodoJourneyActionRecheckStale, reason: "lifecycle_needs_recheck", mutate: func(in *Input) {
			in.Todo.LifecycleState, in.Todo.LastReviewedAt, in.Todo.Agents = "needs_recheck", t1, activeAgent
		}},
		{name: "review recheck is not answerable", action: assistantwire.TodoJourneyActionRecheckStale, reason: "lifecycle_needs_recheck", mutate: func(in *Input) {
			in.Todo.Supervision = &Supervision{State: "needs_user", Reviews: []Review{{At: t1, Verdict: "needs_user", RecheckAt: t2}}}
		}},
		{name: "running before queue", action: assistantwire.TodoJourneyActionMonitorRunning, reason: "agent_running", mutate: func(in *Input) {
			in.Todo.Agents, in.Queue = activeAgent, []QueueItem{{TodoID: "t"}}
		}},
		{name: "queued open idle", action: assistantwire.TodoJourneyActionStartOrPlan, reason: "execution_queued", mutate: func(in *Input) {
			in.Queue = []QueueItem{{TodoID: "t"}}
		}},
		{name: "failed open idle", action: assistantwire.TodoJourneyActionStartOrPlan, reason: "start_failed", mutate: func(in *Input) {
			in.Todo.StartError = "launch failed"
		}},
		{name: "closed suppresses stale lifecycle", action: assistantwire.TodoJourneyActionClosed, reason: "completed", mutate: func(in *Input) {
			in.Todo.LifecycleState, in.Todo.DoneAt = "expired", t2
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := Input{Now: now, Todo: Todo{ID: "t", CreatedAt: t0, UpdatedAt: t1}}
			test.mutate(&in)
			got := Build(in).NextAction
			if got.Action != test.action || string(got.Reason) != test.reason {
				t.Fatalf("next action = %+v; want %s/%s", got, test.action, test.reason)
			}
			if test.age > 0 && got.AgeSeconds != test.age {
				t.Fatalf("age = %d, want %d", got.AgeSeconds, test.age)
			}
		})
	}
}

func TestGraphCapPrivacyAndDeterminism(t *testing.T) {
	in := Input{Todo: Todo{ID: "current", Title: "Current", CreatedAt: t0, Origin: "conv", Agents: []Agent{{MachineID: "m", SessionID: "s", LinkedAt: t0}},
		PRStatus: &PRStatus{URL: "https://example.com/pr/1", Title: "PR"}}}
	for i := 0; i < 30; i++ {
		in.Neighbors = append(in.Neighbors, Todo{ID: assistantwire.TodoJourneyID(fmt.Sprintf("child-%02d", i)), Title: fmt.Sprintf("Child %02d", i), PartOf: "current"})
	}
	projected := Build(in)
	got := projected.Graph
	if projected.Story.RelationsKnown || !projected.Story.RelationsTruncated || !slices.Contains(projected.Story.HistoryLimits, assistantwire.TodoJourneyHistoryTopologyTruncated) {
		t.Fatalf("truncated Story topology looks complete: %+v", projected.Story)
	}
	if len(got.Nodes) != graphNodeCap || !got.Truncated {
		t.Fatalf("graph nodes = %d, truncated = %v", len(got.Nodes), got.Truncated)
	}
	visible := map[assistantwire.TodoJourneyNodeID]bool{}
	for _, node := range got.Nodes {
		visible[node.ID] = true
	}
	for _, edge := range got.Edges {
		if !visible[edge.From] || !visible[edge.To] {
			t.Fatalf("edge crosses node cap: %+v", edge)
		}
	}
	again := Build(in).Graph
	if !reflect.DeepEqual(got, again) {
		t.Fatal("graph is not deterministic")
	}

	// The adapter prunes hidden neighbors before Build; a pruned input cannot leak labels or edges into the graph.
	visibleOnly := Input{Todo: Todo{ID: "public", Title: "Public"}, Neighbors: []Todo{{ID: "shown", Title: "Shown", PartOf: "public"}}}
	raw, err := json.Marshal(Build(visibleOnly).Graph)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Private") || strings.Contains(string(raw), "hidden") {
		t.Fatalf("pruned graph leaked a neighbor: %s", raw)
	}
}

func TestGraphEdgesPointFromCauseToConsequence(t *testing.T) {
	in := Input{Todo: Todo{ID: "current", Title: "Current", Origin: "origin", PartOf: "parent", After: []assistantwire.TodoJourneyID{"dependency"},
		SplitFrom: "splitSource", MergedInto: "mergeTarget"}, Neighbors: []Todo{
		{ID: "parent"}, {ID: "dependency"}, {ID: "splitSource"}, {ID: "mergeTarget"},
		{ID: "child", PartOf: "current"}, {ID: "dependent", After: []assistantwire.TodoJourneyID{"current"}},
		{ID: "splitChild", SplitFrom: "current"}, {ID: "mergeSource", MergedInto: "current"},
	}}
	got := Build(in).Graph
	want := []struct {
		relation assistantwire.TodoJourneyRelation
		from, to string
	}{
		{assistantwire.TodoJourneyRelationPartOf, "todo:parent", "todo:current"},
		{assistantwire.TodoJourneyRelationPartOf, "todo:current", "todo:child"},
		{assistantwire.TodoJourneyRelationAfter, "todo:dependency", "todo:current"},
		{assistantwire.TodoJourneyRelationAfter, "todo:current", "todo:dependent"},
		{assistantwire.TodoJourneyRelationSplitFrom, "todo:splitSource", "todo:current"},
		{assistantwire.TodoJourneyRelationSplitFrom, "todo:current", "todo:splitChild"},
		{assistantwire.TodoJourneyRelationMergedInto, "todo:current", "todo:mergeTarget"},
		{assistantwire.TodoJourneyRelationMergedInto, "todo:mergeSource", "todo:current"},
		{assistantwire.TodoJourneyRelationOrigin, "conversation:origin", "todo:current"},
	}
	if len(got.Edges) != len(want) {
		t.Fatalf("edges = %+v; want %d", got.Edges, len(want))
	}
	for _, expected := range want {
		if !slices.ContainsFunc(got.Edges, func(edge assistantwire.TodoJourneyEdge) bool {
			return edge.Relation == expected.relation && edge.From == assistantwire.TodoJourneyNodeID(expected.from) && edge.To == assistantwire.TodoJourneyNodeID(expected.to)
		}) {
			t.Errorf("missing directed edge %+v in %+v", expected, got.Edges)
		}
	}
	empty := Build(Input{Todo: Todo{ID: "solo"}}).Graph
	if empty.Nodes == nil || empty.Edges == nil {
		t.Fatalf("empty graph must use stable arrays: %+v", empty)
	}
}

func TestRunCountsConservative(t *testing.T) {
	released, dismissed := t1, t1
	got := runCounts([]Agent{
		{MachineID: "active", ObservedActive: true},
		{MachineID: "failed", StartError: "no launcher"},
		{MachineID: "released", ReleasedAt: released},
		{MachineID: "dismissed", DismissedAt: dismissed},
	})
	want := assistantwire.TodoJourneyRunCounts{Total: 4, Active: 1, Unreleased: 1, Succeeded: 1, Failed: 1}
	if got != want {
		t.Fatalf("run counts = %+v, want %+v", got, want)
	}
}

func TestParkedOldLinkReviewsRecordedWait(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	linked, parkedAt, wake := now.Add(-20*24*time.Hour), now.Add(-26*time.Hour), now.Add(2*time.Hour)
	got := Build(Input{Now: now, Todo: Todo{
		ID: "todo_synthetic_park", Title: "Synthetic parked work", CreatedAt: linked, UpdatedAt: parkedAt,
		Agents: []Agent{{MachineID: "machine-a", SessionID: "session-old", LinkedAt: linked}},
		Supervision: &Supervision{State: "parked", UpdatedAt: parkedAt,
			Parked:  &Parked{Reason: "Waiting for an upstream result", WaitingOn: "external_event", Until: wake},
			Reviews: []Review{{At: parkedAt, Verdict: "parked", Reason: "Waiting for an upstream result", Until: wake}}},
	}})
	if got.Progress.Runs != (assistantwire.TodoJourneyRunCounts{Total: 1, Unreleased: 1}) {
		t.Fatalf("old link became active work: %+v", got.Progress.Runs)
	}
	action := got.NextAction
	if action.Action != assistantwire.TodoJourneyActionReviewWait || action.Reason != assistantwire.TodoJourneyReasonParked ||
		action.Target != assistantwire.TodoJourneyTargetWait || action.AgeSeconds != int64(26*time.Hour/time.Second) {
		t.Fatalf("parked next action = %+v", action)
	}
	if action.Wait == nil || action.Wait.Reason != "Waiting for an upstream result" || !action.Wait.WakeAt.Equal(wake) || !action.Wait.Until.Equal(wake) {
		t.Fatalf("recorded wait details = %+v", action.Wait)
	}
	if !slices.Contains(got.HistoryLimits, assistantwire.TodoJourneyHistoryRunOutcomes) ||
		!slices.Contains(got.HistoryLimits, assistantwire.TodoJourneyHistoryRunActivity) {
		t.Fatalf("run provenance missing: %+v", got.HistoryLimits)
	}
}

func TestWaitingActionAndObservedRunPrecedence(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	linked, wake := now.Add(-20*24*time.Hour), now.Add(time.Hour)
	in := Input{Now: now, Todo: Todo{
		ID: "todo_synthetic_wait", CreatedAt: linked, UpdatedAt: linked.Add(time.Hour), Phase: assistantwire.TaskPhaseWaiting,
		WaitState: &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Reason: "Waiting for a provider response",
			Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetURL, Ref: "https://example.test/result", Summary: "Provider result"}, Until: wake},
		Agents: []Agent{{MachineID: "machine-a", SessionID: "session-old", LinkedAt: linked}},
	}}
	got := Build(in)
	if got.Progress.Runs.Active != 0 || got.Progress.Runs.Unreleased != 1 || got.NextAction.Action != assistantwire.TodoJourneyActionReviewWait ||
		got.NextAction.Reason != assistantwire.TodoJourneyReasonWaiting || got.NextAction.Wait == nil || got.NextAction.Wait.Target != "Provider result" ||
		!got.NextAction.Wait.WakeAt.Equal(wake) {
		t.Fatalf("waiting projection = runs %+v action %+v", got.Progress.Runs, got.NextAction)
	}

	withoutStateInput := in
	withoutStateInput.Todo.WaitState = nil
	withoutStateInput.Todo.WaitingKind = assistantwire.TodoJourneyWaitingExternal
	withoutStateInput.Todo.WaitingOn = "  Provider result  "
	withoutState := Build(withoutStateInput)
	if withoutState.NextAction.Action != assistantwire.TodoJourneyActionReviewWait || withoutState.NextAction.Wait == nil ||
		withoutState.NextAction.Wait.Target != "Provider result" {
		t.Fatalf("waiting_on fallback was lost: %+v", withoutState.NextAction)
	}

	in.Todo.Agents[0].ObservedActive = true
	running := Build(in)
	if running.Progress.Runs.Active != 1 || running.NextAction.Action != assistantwire.TodoJourneyActionMonitorRunning ||
		running.NextAction.Reason != assistantwire.TodoJourneyReasonRunning || running.NextAction.Target != assistantwire.TodoJourneyTargetAgents {
		t.Fatalf("actual active run lost = runs %+v action %+v", running.Progress.Runs, running.NextAction)
	}
}

func TestBuildStoryTaskFixtures(t *testing.T) {
	base := Input{Now: t3.Add(time.Hour), Todo: Todo{ID: "story-task", Title: "Story task", CreatedAt: t0, UpdatedAt: t1}}

	failed := base
	failed.Todo.DoneAt, failed.Todo.StartError = t1, "launcher unavailable"

	reopened := base
	reopened.Todo.Origin, reopened.Todo.PlanID, reopened.Todo.PartOf = "origin-conversation", "plan-1", "parent"
	reopened.Todo.ReopenedAt = t2
	reopened.Todo.Brief = &assistantwire.TodoJourneyBrief{ID: "brief-1", Goal: "Ship the owner story", StartedBy: "owner",
		Request:  &assistantwire.TodoJourneyBriefRequest{Text: "Tell me what changed", At: t0, Conversation: "origin-conversation", MessageID: "message-1"},
		Criteria: []string{"Ship safely"}, Result: &assistantwire.TodoJourneyBriefResult{At: t1, Verdict: "accepted",
			Criteria: []assistantwire.TodoJourneyBriefCriterion{{Criterion: "Ship safely", State: "met"}}}}
	reopened.Neighbors = []Todo{{ID: "parent", Title: "Parent"}}

	merged := base
	merged.Todo.Stage, merged.Todo.StageDone = "deploy", true
	merged.Todo.PRStatus = &PRStatus{URL: "https://example.test/pr/1", Title: "Merge change", State: "merged", CheckedAt: t2}

	reported := base
	reported.Todo.Supervision = &Supervision{DoneWhen: []string{"Service is live"}, Criteria: []assistantwire.TodoJourneyCriterion{{
		Criterion: "Service is live", State: "met", By: "agent:machine/session", At: t3, Evidence: "The Agent says it is live",
	}}, Progress: &assistantwire.TodoJourneyProgressReport{At: t3, Text: "Deployed and fully verified", Evidence: []string{"https://example.test/report"}}}

	blocked := base
	blocked.Blockers = []Blocker{{ID: "blocker-1", Kind: "external", TargetRef: "https://example.test/upstream", State: "active", CreatedAt: t3}}
	blocked.Decisions = []Decision{
		{ID: "decision-1", Question: "Approach?", Choice: "Agent answer", Source: "agent", CreatedAt: t1, SupersededBy: "decision-2"},
		{ID: "decision-2", Question: "Approach?", Choice: "Owner answer", Source: "manual", CreatedAt: t2, SupersedesID: "decision-1"},
	}

	decision := base
	decision.AskWaiting, decision.AskAskedAt, decision.PendingDecisionKnown = true, t2, true
	decision.PendingDecision = PendingDecision(assistantwire.TodoDecisionAsk{Outcome: "decide", AskedAt: t2, Headline: "Choose the next step",
		Question: "Continue or stop?", WhyOwner: "This changes the authorized scope", Recommend: "Continue",
		Options: []assistantwire.TodoDecisionOption{{Label: "Continue", LeadsTo: "The next step runs"}, {Label: "Stop", LeadsTo: "Work stops"}}})

	tests := []struct {
		name         string
		input        Input
		status       assistantwire.TodoJourneyNodeStatus
		action       assistantwire.TodoJourneyAction
		latest       assistantwire.TodoJourneyEventCode
		verification assistantwire.TodoStoryVerification
		check        func(*testing.T, Input, *assistantwire.TodoStory)
	}{
		{name: "failed", input: failed, status: "failed", action: assistantwire.TodoJourneyActionStartOrPlan,
			latest: assistantwire.TodoJourneyEventStartError, verification: assistantwire.TodoStoryVerificationRecorded},
		{name: "reopened", input: reopened, status: "open", action: assistantwire.TodoJourneyActionStartOrPlan,
			latest: assistantwire.TodoJourneyEventReopened, verification: assistantwire.TodoStoryVerificationRecorded,
			check: func(t *testing.T, _ Input, story *assistantwire.TodoStory) {
				if !story.Goal.Known || story.Goal.Text != "Ship the owner story" || !story.Origin.Known || story.Origin.Request == nil {
					t.Fatalf("brief goal/origin = %+v / %+v", story.Goal, story.Origin)
				}
				if !story.CriteriaKnown || len(story.Criteria) != 1 || story.Criteria[0].State != "unknown" || story.Criteria[0].Verification != assistantwire.TodoStoryVerificationUnknown {
					t.Fatalf("reopened criterion reused the old result: %+v", story.Criteria)
				}
				if !story.RelationsKnown || story.RelationsTruncated {
					t.Fatalf("complete Story topology is marked truncated: %+v", story)
				}
				for _, relation := range []assistantwire.TodoJourneyRelation{assistantwire.TodoJourneyRelationPlanOrigin, assistantwire.TodoJourneyRelationPartOf} {
					if !slices.ContainsFunc(story.Relations, func(candidate assistantwire.TodoStoryRelation) bool { return candidate.Relation == relation }) {
						t.Errorf("typed relation %s missing from %+v", relation, story.Relations)
					}
				}
			}},
		{name: "merged but undeployed", input: merged, status: "open", action: assistantwire.TodoJourneyActionStartOrPlan,
			latest: assistantwire.TodoJourneyEventPRMerged, verification: assistantwire.TodoStoryVerificationObserved,
			check: func(t *testing.T, in Input, story *assistantwire.TodoStory) {
				if story.Current.DeliveryState != assistantwire.TodoStoryDeliveryUnknown || story.Current.Status == "deployed" {
					t.Fatalf("merged PR became deployment: %+v", story.Current)
				}
				withDelivery := in
				withDelivery.Todo.Delivery = &assistantwire.TodoJourneyDelivery{State: "merged", At: t3}
				held := Build(withDelivery).Story
				if held.Current.DeliveryState != "merged" || held.Current.Status == "deployed" {
					t.Fatalf("recorded merge hold became deployment: %+v", held.Current)
				}
				changed := in
				changed.Todo.Stage, changed.Todo.StageDone = "done", true
				other := Build(changed).Story
				if other.SourceRevision != story.SourceRevision || other.Current.Status != story.Current.Status || other.Current.DeliveryState != story.Current.DeliveryState {
					t.Fatalf("stage wording controlled Story status or revision: %+v / %+v", story, other)
				}
			}},
		{name: "reported only", input: reported, status: "open", action: assistantwire.TodoJourneyActionStartOrPlan,
			latest: assistantwire.TodoJourneyEventAgentProgress, verification: assistantwire.TodoStoryVerificationReported,
			check: func(t *testing.T, _ Input, story *assistantwire.TodoStory) {
				if story.Current.DeliveryState != assistantwire.TodoStoryDeliveryUnknown || story.LatestChange.Text != "Deployed and fully verified" {
					t.Fatalf("Agent report changed delivery facts: %+v / %+v", story.Current, story.LatestChange)
				}
				if len(story.Criteria) != 1 || story.Criteria[0].State != "met" || story.Criteria[0].Verification != assistantwire.TodoStoryVerificationReported {
					t.Fatalf("Agent criterion became verified: %+v", story.Criteria)
				}
			}},
		{name: "blocked", input: blocked, status: "open", action: assistantwire.TodoJourneyActionUnblock,
			latest: assistantwire.TodoJourneyEventBlockerAdded, verification: assistantwire.TodoStoryVerificationRecorded,
			check: func(t *testing.T, _ Input, story *assistantwire.TodoStory) {
				if !story.BlockersKnown || !story.PriorDecisionsKnown {
					t.Fatalf("successful fixture reads became unknown: %+v", story)
				}
				if len(story.Blockers) != 1 || story.Blockers[0].ID != "blocker-1" {
					t.Fatalf("active blockers = %+v", story.Blockers)
				}
				if len(story.PriorDecisions) != 2 || story.PriorDecisions[0].InEffect || !story.PriorDecisions[1].InEffect ||
					story.PriorDecisions[0].Verification != assistantwire.TodoStoryVerificationReported || story.PriorDecisions[1].Verification != assistantwire.TodoStoryVerificationRecorded {
					t.Fatalf("prior decisions = %+v", story.PriorDecisions)
				}
			}},
		{name: "decision pending", input: decision, status: "open", action: assistantwire.TodoJourneyActionAnswerDecision,
			latest: assistantwire.TodoJourneyEventDecisionAsked, verification: assistantwire.TodoStoryVerificationRecorded,
			check: func(t *testing.T, _ Input, story *assistantwire.TodoStory) {
				pending := story.PendingDecision
				if pending == nil || !story.PendingDecisionKnown || pending.AskID != assistantwire.TodoAskID("todo:decision@"+t2.Format(time.RFC3339Nano)) ||
					pending.Ask.Recommend != "Continue" || len(pending.Ask.Options) != 2 || pending.Ask.Options[0].LeadsTo == "" {
					t.Fatalf("pending decision = %+v", pending)
				}
			}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			projected := Build(test.input)
			story := projected.Story
			if story == nil {
				t.Fatal("Story is missing")
			}
			if story.Task.ID != test.input.Todo.ID || story.Current.Status != test.status || story.NextAction.Action != test.action {
				t.Fatalf("Story current/next = %+v / %+v", story.Current, story.NextAction)
			}
			if test.latest == "" {
				if story.LatestChange != nil {
					t.Fatalf("latest change = %+v, want unknown", story.LatestChange)
				}
			} else if story.LatestChange == nil || story.LatestChange.Code != test.latest || story.LatestChange.Verification != test.verification {
				t.Fatalf("latest change = %+v, want %s/%s", story.LatestChange, test.latest, test.verification)
			}
			assertStoryEvidence(t, story)
			if test.check != nil {
				test.check(t, test.input, story)
			}
		})
	}
}

func TestBuildStoryUnknownHistoryAndRevisionRoundTrip(t *testing.T) {
	in := Input{Now: t1, Todo: Todo{ID: "old-task", Title: "Old task", CreatedAt: t0}}
	first := Build(in).Story
	if first == nil || first.Goal.Known || first.Origin.Known || first.CriteriaKnown || first.LatestChange != nil || first.PendingDecision != nil ||
		first.BlockersKnown || first.PendingDecisionKnown || first.PriorDecisionsKnown {
		t.Fatalf("missing history was filled in: %+v", first)
	}
	if first.Current.DeliveryState != assistantwire.TodoStoryDeliveryUnknown || first.Criteria == nil || first.Blockers == nil || first.PriorDecisions == nil || first.Relations == nil {
		t.Fatalf("unknown/empty Story fields are not explicit: %+v", first)
	}
	if len(first.HistoryLimits) == 0 || !slices.Contains(first.HistoryLimits, assistantwire.TodoJourneyHistoryFieldEdits) ||
		!slices.Contains(first.HistoryLimits, assistantwire.TodoJourneyHistoryBlockersUnavailable) || !slices.Contains(first.HistoryLimits, assistantwire.TodoJourneyHistoryDecisionsUnavailable) ||
		!slices.Contains(first.HistoryLimits, assistantwire.TodoJourneyHistoryPendingUnavailable) {
		t.Fatalf("history limitations missing: %+v", first.HistoryLimits)
	}
	laterInput := in
	laterInput.Now = t2
	later := Build(laterInput).Story
	if first.SourceRevision == "" || later.SourceRevision != first.SourceRevision || !later.AsOf.Equal(t2) || later.NextAction.AgeSeconds == first.NextAction.AgeSeconds {
		t.Fatalf("read clock changed source revision or did not advance freshness: %+v / %+v", first, later)
	}
	raw, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	var consumed assistantwire.TodoStory
	if err := json.Unmarshal(raw, &consumed); err != nil {
		t.Fatal(err)
	}
	// A plain-text consumer reads the server-computed values directly; it does not recompute status from history.
	line := consumed.Task.Title + " | " + string(consumed.Current.Status) + " | " + string(consumed.NextAction.Action)
	if line != "Old task | open | start_or_plan" || consumed.SourceRevision != first.SourceRevision {
		t.Fatalf("round-trip consumer = %q, revision %s", line, consumed.SourceRevision)
	}
	assertStoryEvidence(t, &consumed)
}

func TestBuildStoryBriefResultOwnershipAcrossContinuations(t *testing.T) {
	brief := &assistantwire.TodoJourneyBrief{ID: "shared-brief", Criteria: []string{"Complete the work"},
		Result: &assistantwire.TodoJourneyBriefResult{Todo: "original", At: t2, By: "judge", Verdict: "accepted",
			Criteria: []assistantwire.TodoJourneyBriefCriterion{{Criterion: "Complete the work", State: "met"}}}}
	original := Build(Input{Todo: Todo{ID: "original", Title: "Original", CreatedAt: t0, Brief: brief}}).Story
	continued := Build(Input{Todo: Todo{ID: "continued", Title: "Continued", CreatedAt: t0, Brief: brief}}).Story
	if len(original.Criteria) != 1 || original.Criteria[0].State != "met" || original.Criteria[0].Verification != assistantwire.TodoStoryVerificationVerified ||
		original.LatestChange == nil || original.LatestChange.Code != assistantwire.TodoJourneyEventBriefResultRecorded {
		t.Fatalf("owning task lost its brief result: %+v", original)
	}
	if len(continued.Criteria) != 1 || continued.Criteria[0].State != "unknown" || continued.Criteria[0].Verification != assistantwire.TodoStoryVerificationUnknown || continued.LatestChange != nil {
		t.Fatalf("continuation inherited the original task's result: %+v", continued)
	}
}

func TestBuildStoryRetainsDroppedCriteria(t *testing.T) {
	in := Input{Todo: Todo{ID: "scope-task", Brief: &assistantwire.TodoJourneyBrief{ID: "scope-brief", Criteria: []string{"Current"},
		Log: []assistantwire.TodoJourneyBriefEvent{{Kind: "scope", At: t1, Change: "Narrow scope", Dropped: []string{"Old"}}},
		Result: &assistantwire.TodoJourneyBriefResult{Todo: "scope-task", At: t2, By: "supervisor:main", Criteria: []assistantwire.TodoJourneyBriefCriterion{
			{Criterion: "Result only", State: "dropped", Change: "Later scope change", ChangedAt: t2},
		}}}}}
	story := Build(in).Story
	if !story.CriteriaKnown || len(story.Criteria) != 3 {
		t.Fatalf("criteria = %+v, want current plus two dropped", story.Criteria)
	}
	for _, want := range []struct {
		text, change string
		at           time.Time
	}{{"Old", "Narrow scope", t1}, {"Result only", "Later scope change", t2}} {
		if !slices.ContainsFunc(story.Criteria, func(criterion assistantwire.TodoStoryCriterion) bool {
			return criterion.Criterion == want.text && criterion.State == "dropped" && criterion.Change == want.change && criterion.ChangedAt.Equal(want.at) && len(criterion.Evidence) > 0
		}) {
			t.Errorf("dropped criterion %q missing or incomplete: %+v", want.text, story.Criteria)
		}
	}
}

func TestBuildStoryReopenFiltersSupervisionAndDelivery(t *testing.T) {
	story := Build(Input{Todo: Todo{ID: "reopened-evidence", CreatedAt: t0, ReopenedAt: t2,
		Delivery: &assistantwire.TodoJourneyDelivery{State: "live", At: t1},
		Supervision: &Supervision{DoneWhen: []string{"Old", "New"}, Criteria: []assistantwire.TodoJourneyCriterion{
			{Criterion: "Old", State: "met", By: "supervisor:main", At: t1},
			{Criterion: "New", State: "met", By: "judge", At: t3},
		}}}}).Story
	if story.Current.DeliveryState != assistantwire.TodoStoryDeliveryUnknown {
		t.Fatalf("pre-reopen delivery survived: %+v", story.Current)
	}
	if len(story.Criteria) != 2 || story.Criteria[0].State != "unknown" || story.Criteria[0].Verification != assistantwire.TodoStoryVerificationUnknown ||
		story.Criteria[1].State != "met" || story.Criteria[1].Verification != assistantwire.TodoStoryVerificationVerified {
		t.Fatalf("reopened criteria = %+v", story.Criteria)
	}
}

func TestBuildStoryPendingIdentityFormsAndClosedGating(t *testing.T) {
	zone := time.FixedZone("plus-eight", 8*60*60)
	askedAt := time.Date(2026, 12, 6, 9, 30, 0, 0, zone)
	pending := PendingDecision(map[string]any{
		"outcome": "decide", "asked_at": askedAt, "question": "Which work?",
		"questions":       []map[string]any{{"question": "Which work?"}, {"question": "Which clients?", "multi_select": true}},
		"visual_evidence": map[string]any{"links": []map[string]string{{"url": "https://example.test/evidence"}}},
	})
	if pending == nil || pending.AskID != assistantwire.TodoAskID("todo:decision@"+askedAt.Format(time.RFC3339Nano)) || pending.AskedAt.Format(time.RFC3339Nano) != askedAt.Format(time.RFC3339Nano) ||
		len(pending.Questions) != 2 || !pending.Questions[1].MultiSelect || pending.VisualEvidence == nil || len(pending.VisualEvidence.Links) != 1 {
		t.Fatalf("full pending form = %+v", pending)
	}
	in := Input{Todo: Todo{ID: "open-decision", CreatedAt: t0}, PendingDecision: pending, PendingDecisionKnown: true, AskWaiting: true, AskAskedAt: askedAt}
	if story := Build(in).Story; story.PendingDecision == nil || story.LatestChange == nil || story.LatestChange.Code != assistantwire.TodoJourneyEventDecisionAsked ||
		story.NextAction.Action != assistantwire.TodoJourneyActionAnswerDecision || !slices.ContainsFunc(story.NextAction.Evidence, func(evidence assistantwire.TodoStoryEvidence) bool {
		return evidence.Kind == assistantwire.TodoStoryEvidenceAsk && evidence.Ref == string(story.PendingDecision.AskID)
	}) {
		t.Fatalf("open pending decision or canonical next-action evidence missing: %+v", story)
	}
	in.Todo.DoneAt = t3
	closed := Build(in).Story
	if closed.PendingDecision != nil || closed.NextAction.Action != assistantwire.TodoJourneyActionClosed || closed.LatestChange != nil && closed.LatestChange.Code == assistantwire.TodoJourneyEventDecisionAsked {
		t.Fatalf("closed task leaked pending decision: %+v", closed)
	}
}

func TestBuildStoryVerificationAllowlistAndOutcome(t *testing.T) {
	for _, test := range []struct {
		by          string
		briefResult bool
		want        assistantwire.TodoStoryVerification
	}{
		{"supervisor:main", false, assistantwire.TodoStoryVerificationVerified},
		{"judge", false, assistantwire.TodoStoryVerificationVerified},
		{"owner", false, assistantwire.TodoStoryVerificationVerified},
		{"", true, assistantwire.TodoStoryVerificationVerified},
		{"agent:machine/session", false, assistantwire.TodoStoryVerificationReported},
		{"agent", false, assistantwire.TodoStoryVerificationReported},
		{"Agent:machine/session", false, assistantwire.TodoStoryVerificationReported},
		{"reported", false, assistantwire.TodoStoryVerificationReported},
		{"unrecognized", false, assistantwire.TodoStoryVerificationReported},
		{"", false, assistantwire.TodoStoryVerificationUnknown},
	} {
		if got := storyCriterionVerification("met", test.by, test.briefResult); got != test.want {
			t.Errorf("author %q, brief=%v = %s, want %s", test.by, test.briefResult, got, test.want)
		}
	}
	story := Build(Input{Todo: Todo{ID: "decision-authors", CreatedAt: t0}, Decisions: []Decision{
		{ID: "legacy", Choice: "Keep", CreatedAt: t1},
		{ID: "outcome", Choice: "Reported outcome", Source: "outcome", CreatedAt: t2},
	}}).Story
	if story.PriorDecisions[0].Source != "manual" || story.PriorDecisions[0].Verification != assistantwire.TodoStoryVerificationRecorded ||
		story.PriorDecisions[1].Verification != assistantwire.TodoStoryVerificationReported || story.LatestChange == nil || story.LatestChange.Verification != assistantwire.TodoStoryVerificationReported {
		t.Fatalf("decision authorship = %+v, latest = %+v", story.PriorDecisions, story.LatestChange)
	}
	legacy := Build(Input{Todo: Todo{ID: "legacy-source", CreatedAt: t0}, Decisions: []Decision{{ID: "legacy", Choice: "Keep", CreatedAt: t1}}}).Story
	if legacy.LatestChange == nil || legacy.LatestChange.Verification != legacy.PriorDecisions[0].Verification {
		t.Fatalf("empty decision source disagrees with its Journey event: %+v", legacy)
	}
	reportedResult := Build(Input{Todo: Todo{ID: "report-task", CreatedAt: t0, Brief: &assistantwire.TodoJourneyBrief{ID: "report-brief",
		Result: &assistantwire.TodoJourneyBriefResult{Todo: "report-task", At: t2, By: "agent", Verdict: "accepted"}}}}).Story
	if reportedResult.LatestChange == nil || reportedResult.LatestChange.Verification != assistantwire.TodoStoryVerificationReported {
		t.Fatalf("Agent-authored brief result became verified: %+v", reportedResult.LatestChange)
	}
}

func TestBuildStoryRevisionNormalizesPresentationAndEvidenceOrder(t *testing.T) {
	zone := time.FixedZone("minus-seven", -7*60*60)
	askedAt := t2.In(zone)
	deadline := askedAt.Add(time.Hour)
	makeInput := func(otherZone *time.Location, translated bool) Input {
		ask := assistantwire.TodoDecisionAsk{Outcome: "decide", AskedAt: askedAt.In(otherZone), Deadline: deadline.In(otherZone),
			Question: "Choose the scope", Detail: "Recorded detail", Headline: "Choose", Recommend: "Continue",
			Verdict: "Owner decision", Background: "Recorded background", FollowUpPreview: "Recorded follow-up",
			Options: []assistantwire.TodoDecisionOption{{Label: "Continue", LeadsTo: "Recorded notice\nWork continues", FindingDropNotice: "Recorded notice"}}}
		if translated {
			ask.Question = "Translated question"
			ask.Verdict, ask.Background, ask.FollowUpPreview = "Translated decision", "Different presentation", "Different follow-up"
			ask.Options[0].FindingDropNotice = "Translated notice"
			ask.Options[0].LeadsTo = "Translated notice\nWork continues"
		}
		return Input{Now: t3.Add(time.Hour), Todo: Todo{ID: "stable-story", Title: "Stable", CreatedAt: t0.In(otherZone), UpdatedAt: t1.In(otherZone),
			Agents: []Agent{
				{MachineID: "z-machine", SessionID: "z-session", LinkedAt: t1, ObservedActive: true},
				{MachineID: "a-machine", SessionID: "a-session", LinkedAt: t1, ObservedActive: true},
				{MachineID: "failed", SessionID: "failed", LinkedAt: t1, ObservedActive: true, StartError: "not running"},
			}, Supervision: &Supervision{Progress: &assistantwire.TodoJourneyProgressReport{At: t3, Text: "Agent report",
				Evidence: []string{"", "https://example.test/b", "https://example.test/a", "https://example.test/b"}}}},
			PendingDecision: PendingDecision(ask), PendingDecisionKnown: true}
	}
	first := Build(makeInput(zone, false)).Story
	second := Build(makeInput(time.FixedZone("utc-plus-one", 60*60), true)).Story
	if first.SourceRevision != second.SourceRevision {
		t.Fatalf("locale/offset/order changed revision: %s / %s", first.SourceRevision, second.SourceRevision)
	}
	if first.PendingDecision.AskID == second.PendingDecision.AskID {
		t.Fatal("normalizing the revision erased the canonical offset-preserving ask IDs")
	}
	refs := make([]string, 0, len(first.NextAction.Evidence))
	for _, evidence := range first.NextAction.Evidence {
		refs = append(refs, evidence.Ref)
	}
	wantRefs := []string{"todo:stable-story", "session:a-machine/a-session", "session:z-machine/z-session"}
	if !slices.Equal(refs, wantRefs) {
		t.Fatalf("active-run evidence = %v, want sorted nonfailed %v", refs, wantRefs)
	}
	if first.LatestChange == nil || len(first.LatestChange.Evidence) != 3 {
		t.Fatalf("Agent artifacts were not blank-filtered and deduplicated: %+v", first.LatestChange)
	}
	decisionInput := func(zone *time.Location, translated bool) Input {
		in := makeInput(zone, translated)
		in.Todo.Agents, in.Todo.Supervision = nil, nil
		in.AskWaiting, in.AskAskedAt = true, in.PendingDecision.AskedAt
		return in
	}
	firstDecision := Build(decisionInput(zone, false)).Story
	secondDecision := Build(decisionInput(time.FixedZone("utc-plus-one", 60*60), true)).Story
	if firstDecision.LatestChange == nil || firstDecision.LatestChange.Code != assistantwire.TodoJourneyEventDecisionAsked ||
		secondDecision.LatestChange == nil || secondDecision.LatestChange.Code != assistantwire.TodoJourneyEventDecisionAsked {
		t.Fatalf("decision_asked was not latest: %+v / %+v", firstDecision.LatestChange, secondDecision.LatestChange)
	}
	if firstDecision.SourceRevision != secondDecision.SourceRevision {
		t.Fatalf("translated decision_asked question changed revision: %s / %s", firstDecision.SourceRevision, secondDecision.SourceRevision)
	}
}

func TestBuildStoryBlockerOrderMatchesNextAction(t *testing.T) {
	in := Input{Now: t3, Todo: Todo{ID: "ordered-blockers", CreatedAt: t0}, Blockers: []Blocker{
		{ID: "z-first-by-id", State: "active", CreatedAt: t2},
		{ID: "a-earliest", State: "active", CreatedAt: t1},
	}}
	story := Build(in).Story
	if story.NextAction.Action != assistantwire.TodoJourneyActionUnblock || story.NextAction.Ref != "a-earliest" || story.Blockers[0].ID != assistantwire.TodoJourneyID(story.NextAction.Ref) {
		t.Fatalf("blocker order diverged from next action: %+v / %+v", story.NextAction, story.Blockers)
	}
}

func TestBuildStoryEmptyBriefIDUsesTaskEvidence(t *testing.T) {
	story := Build(Input{Todo: Todo{ID: "legacy-brief", Brief: &assistantwire.TodoJourneyBrief{
		Goal: "Legacy goal", Request: &assistantwire.TodoJourneyBriefRequest{Text: "Original request"}, Criteria: []string{"Legacy criterion"},
		Log: []assistantwire.TodoJourneyBriefEvent{{Kind: "scope", At: t1, Dropped: []string{"Legacy criterion"}}},
	}}}).Story
	if !story.Goal.Known || !story.Origin.Known || len(story.Origin.Evidence) == 0 || len(story.Criteria) == 0 {
		t.Fatalf("legacy brief became unknown: %+v", story)
	}
	evidence := append(slices.Clone(story.Goal.Evidence), story.Origin.Evidence...)
	for _, criterion := range story.Criteria {
		evidence = append(evidence, criterion.Evidence...)
	}
	for _, ref := range evidence {
		if ref.Ref == "" || ref.Ref == "brief:" || strings.HasPrefix(ref.Ref, "brief:/") {
			t.Fatalf("empty brief identity leaked into evidence: %+v", evidence)
		}
	}
}

func assertStoryEvidence(t *testing.T, story *assistantwire.TodoStory) {
	t.Helper()
	if len(story.Task.Evidence) == 0 || len(story.Current.Evidence) == 0 || len(story.NextAction.Evidence) == 0 {
		t.Fatalf("task/current/action evidence missing: %+v", story)
	}
	if story.Goal.Known && len(story.Goal.Evidence) == 0 || story.Origin.Known && len(story.Origin.Evidence) == 0 {
		t.Fatalf("goal/origin evidence missing: %+v / %+v", story.Goal, story.Origin)
	}
	if story.LatestChange != nil && len(story.LatestChange.Evidence) == 0 {
		t.Fatalf("latest change evidence missing: %+v", story.LatestChange)
	}
	if story.PendingDecision != nil && len(story.PendingDecision.Evidence) == 0 {
		t.Fatalf("pending decision evidence missing: %+v", story.PendingDecision)
	}
	for _, criteria := range story.Criteria {
		if len(criteria.Evidence) == 0 {
			t.Errorf("criterion evidence missing: %+v", criteria)
		}
	}
	for _, blocker := range story.Blockers {
		if len(blocker.Evidence) == 0 {
			t.Errorf("blocker evidence missing: %+v", blocker)
		}
	}
	for _, decision := range story.PriorDecisions {
		if len(decision.Evidence) == 0 {
			t.Errorf("decision evidence missing: %+v", decision)
		}
	}
	for _, relation := range story.Relations {
		if len(relation.Evidence) == 0 {
			t.Errorf("relation evidence missing: %+v", relation)
		}
	}
}

func TestBuildStoryCannotConclusionPendingDecision(t *testing.T) {
	cannot := PendingDecision(assistantwire.TodoDecisionAsk{Outcome: "cannot", AskedAt: t2, Verdict: "Could not deliver",
		Summary: "The upstream service is unavailable"})
	if cannot == nil || cannot.AskID != assistantwire.TodoAskID("todo:decision@"+t2.Format(time.RFC3339Nano)) {
		t.Fatalf("cannot conclusion ask was dropped: %+v", cannot)
	}
	in := Input{Now: t3, Todo: Todo{ID: "cannot-task", Title: "Cannot task", CreatedAt: t0, UpdatedAt: t2},
		PendingDecision: cannot, PendingDecisionKnown: true, AskWaiting: true, AskAskedAt: t2}
	story := Build(in).Story
	if story == nil || !story.PendingDecisionKnown || story.PendingDecision == nil || story.PendingDecision.Ask.Outcome != "cannot" {
		t.Fatalf("open cannot conclusion lost its pending decision: %+v", story)
	}
	if story.NextAction.Action != assistantwire.TodoJourneyActionAnswerDecision ||
		story.LatestChange == nil || story.LatestChange.Code != assistantwire.TodoJourneyEventDecisionAsked ||
		story.LatestChange.Verification != assistantwire.TodoStoryVerificationRecorded {
		t.Fatalf("cannot conclusion next action or latest change = %+v / %+v", story.NextAction, story.LatestChange)
	}
	assertStoryEvidence(t, story)
	closed := in
	closed.Todo.DoneAt = t3
	closedStory := Build(closed).Story
	if closedStory.PendingDecision != nil || closedStory.NextAction.Action != assistantwire.TodoJourneyActionClosed {
		t.Fatalf("closed task exposed a cannot conclusion: %+v", closedStory)
	}
}
