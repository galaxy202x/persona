package projection

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestCountUsesTheProjectedCorePhase(t *testing.T) {
	done := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	decision := assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou,
	}
	ready := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseReady}
	waiting := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWaiting}
	gate := &assistantwire.TodoWait{Kind: assistantwire.TodoWaitKindExternalEvent}
	// A failed start its supervisor cancelled before #5322 closed one at the review: the view reads it cancelled (#24264).
	cancelledStart := todoview.Facts{DoneAt: &done, StartError: "Worker did not start", Supervision: &todoview.Supervision{
		Supervisor: "conv", State: "cancelled", Reviews: []todoview.Review{{At: done.Add(time.Minute), Verdict: "cancelled"}}}}
	for _, tc := range []struct {
		name     string
		facts    todoview.Facts
		view     assistantwire.TodoSummary
		wait     *assistantwire.TodoWait
		wantWait assistantwire.TaskWaitKind
		phase    assistantwire.CoreTaskPhase
		counts   assistantwire.TaskListCounts
	}{
		{
			name: "deferred decision",
			view: assistantwire.TodoSummary{
				Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionCanWait, Reason: assistantwire.TodoReasonCanWait,
			},
			phase: assistantwire.CoreTaskPhaseNeedsYou, counts: assistantwire.TaskListCounts{Open: 1, NeedsYou: 1},
		},
		{
			name: "awaits reply",
			view: assistantwire.TodoSummary{
				Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionCanWait, Reason: assistantwire.TodoReasonAwaitsReply,
			},
			phase: assistantwire.CoreTaskPhaseNeedsYou, counts: assistantwire.TaskListCounts{Open: 1, NeedsYou: 1},
		},
		{
			name: "supervisor review", view: decision,
			facts: todoview.Facts{Supervision: &todoview.Supervision{State: "pending_review"}},
			phase: assistantwire.CoreTaskPhaseWorking, counts: assistantwire.TaskListCounts{Open: 1},
		},
		{
			name: "owner verification", view: waiting, wait: gate,
			facts: todoview.Facts{Supervision: &todoview.Supervision{State: "user_check"}},
			phase: assistantwire.CoreTaskPhasePendingReview, counts: assistantwire.TaskListCounts{Open: 1, NeedsYou: 1},
		},
		{
			name: "finished run", view: ready,
			phase: assistantwire.CoreTaskPhaseIdle, counts: assistantwire.TaskListCounts{Open: 1},
		},
		{
			name: "dependency wait", view: waiting, wait: gate, wantWait: assistantwire.TaskWaitKindDependency,
			phase: assistantwire.CoreTaskPhaseWaiting, counts: assistantwire.TaskListCounts{Open: 1},
		},
		{
			name: "unseen delivery", view: decision,
			facts: todoview.Facts{DoneAt: &done},
			phase: assistantwire.CoreTaskPhaseDone, counts: assistantwire.TaskListCounts{Closed: 1},
		},
		{
			name: "closed with an old wait and verification request", view: waiting, wait: gate,
			facts: todoview.Facts{DoneAt: &done, Supervision: &todoview.Supervision{State: "user_check"}},
			phase: assistantwire.CoreTaskPhaseDone, counts: assistantwire.TaskListCounts{Closed: 1},
		},
		{
			name: "cancelled", view: waiting, wait: gate,
			facts: todoview.Facts{DoneAt: &done, CancelledAt: &done},
			phase: assistantwire.CoreTaskPhaseCancelled, counts: assistantwire.TaskListCounts{Closed: 1},
		},
		{
			name: "failed start its supervisor cancelled", view: todoview.View(cancelledStart, done.Add(30*24*time.Hour)),
			facts: cancelledStart,
			phase: assistantwire.CoreTaskPhaseCancelled, counts: assistantwire.TaskListCounts{Closed: 1},
		},
		{
			name: "failed start", view: decision,
			facts: todoview.Facts{DoneAt: &done, StartError: "Worker did not start"},
			phase: assistantwire.CoreTaskPhaseNeedsYou, counts: assistantwire.TaskListCounts{Open: 1, NeedsYou: 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			summary := Summary("assistant", &tc.facts, tc.view, tc.wait, tc.wait != nil)
			var counts assistantwire.TaskListCounts
			Count(&counts, summary.Phase)
			if summary.Phase != tc.phase || counts != tc.counts {
				t.Fatalf("phase = %q, counts = %+v, want %q and %+v", summary.Phase, counts, tc.phase, tc.counts)
			}
			if tc.wantWait == "" && summary.Wait != nil || tc.wantWait != "" && (summary.Wait == nil || summary.Wait.Kind != tc.wantWait) {
				t.Fatalf("wait = %+v, want wait kind %q", summary.Wait, tc.wantWait)
			}
		})
	}
}

// An idle task says why it is idle, so stopped work does not read "not started"; since comes only from stored facts
// (#24266).
func TestIdleSaysWhy(t *testing.T) {
	at := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	todo := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo, Section: assistantwire.TodoListSectionTodo, Reason: assistantwire.TodoReasonRest}
	linked := []todoview.Agent{{MachineID: "box", SessionID: "s1"}}
	for _, tc := range []struct {
		name  string
		facts todoview.Facts
		view  assistantwire.TodoSummary
		want  *assistantwire.CoreTaskIdle
	}{
		{name: "nothing yet", view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonNotStarted}},
		{name: "failed start past its 48 hours", facts: todoview.Facts{DoneAt: &at, StartError: "no such directory"}, view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonStartFailed, Since: at}},
		{name: "queued", facts: todoview.Facts{StartQueuedAt: at},
			view: assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo, Reason: assistantwire.TodoReasonQueued},
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonQueued, Since: at}},
		{name: "computer away, no stored time", facts: todoview.Facts{Agents: linked, OrphanReason: "offline"}, view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonComputerOffline}},
		{name: "Agents gone", facts: todoview.Facts{Agents: linked, OrphanReason: "closed", OrphanSince: at}, view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonStopped, Since: at}},
		{name: "finished turn nobody closed", facts: todoview.Facts{Agents: linked},
			view: assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseReady, Reason: assistantwire.TodoReasonFinishedUnseen, Since: at},
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonFinished, Since: at}},
		{name: "worked and stopped", facts: todoview.Facts{Agents: linked, Sessions: []proto.Session{{MachineID: "box", SessionID: "s1", UpdatedAt: at}}}, view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonStopped, Since: at}},
		{name: "put off to Someday", facts: todoview.Facts{Agents: linked},
			view: assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseSomeday}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Summary("assistant", &tc.facts, tc.view, nil, false)
			if got.Phase != assistantwire.CoreTaskPhaseIdle || !reflect.DeepEqual(got.Idle, tc.want) {
				t.Fatalf("phase %s idle %+v, want idle %+v", got.Phase, got.Idle, tc.want)
			}
		})
	}
	working := Summary("assistant", &todoview.Facts{Agents: linked}, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking}, nil, false)
	if working.Idle != nil {
		t.Fatalf("working task says why it is idle: %+v", working.Idle)
	}
}

// A working task says why it works and a needs_you task what it asks, so the Tasks page can tell a starting Agent from
// a running one and a plan to approve from a question (#38669); a running Agent's moment stays off the row.
func TestWorkingAndNeedsSayWhy(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	linked := []todoview.Agent{{MachineID: "box", SessionID: "s1"}}
	working := func(reason assistantwire.TodoReason) assistantwire.TodoSummary {
		return assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking, Reason: reason, Since: at}
	}
	reported := &todoview.Supervision{State: "pending_review", PendingSince: &at}
	for _, tc := range []struct {
		name    string
		facts   todoview.Facts
		view    assistantwire.TodoSummary
		working *assistantwire.CoreTaskWorking
		needs   *assistantwire.CoreTaskNeeds
	}{
		{name: "starting", facts: todoview.Facts{Agents: linked}, view: working(assistantwire.TodoReasonStarting),
			working: &assistantwire.CoreTaskWorking{Reason: assistantwire.CoreTaskWorkingReasonStarting, Since: at.UTC()}},
		{name: "background", facts: todoview.Facts{Agents: linked}, view: working(assistantwire.TodoReasonBackground),
			working: &assistantwire.CoreTaskWorking{Reason: assistantwire.CoreTaskWorkingReasonBackground, Since: at.UTC()}},
		{name: "running, no moment", facts: todoview.Facts{Agents: linked}, view: working(assistantwire.TodoReasonAgentRunning),
			working: &assistantwire.CoreTaskWorking{Reason: assistantwire.CoreTaskWorkingReasonRunning}},
		{name: "Persona works on it", view: working(assistantwire.TodoReasonPersonaWorking),
			working: &assistantwire.CoreTaskWorking{Reason: assistantwire.CoreTaskWorkingReasonRunning}},
		{name: "report under review", facts: todoview.Facts{Agents: linked, Supervision: reported}, view: working(assistantwire.TodoReasonPersonaWorking),
			working: &assistantwire.CoreTaskWorking{Reason: assistantwire.CoreTaskWorkingReasonReviewing, Since: at.UTC()}},
		{name: "reviewed task sent more work", facts: todoview.Facts{Agents: linked, Supervision: reported}, view: working(assistantwire.TodoReasonAgentRunning),
			working: &assistantwire.CoreTaskWorking{Reason: assistantwire.CoreTaskWorkingReasonRunning}},
		{name: "a plan to approve", facts: todoview.Facts{Agents: linked},
			view: assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Reason: assistantwire.TodoReasonAgentAsks, Since: at,
				Asks: []assistantwire.OwnerAsk{{ID: "a1", Kind: assistantwire.OwnerAskKindPlan}, {ID: "a2", Kind: assistantwire.OwnerAskKindQuestion}}},
			needs: &assistantwire.CoreTaskNeeds{Kind: assistantwire.CoreTaskNeedsKindPlan, Since: at.UTC()}},
		{name: "needs you, no ask listed", facts: todoview.Facts{Agents: linked},
			view: assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Reason: assistantwire.TodoReasonAgentAsks}},
		{name: "an ask kind the Core contract does not know", facts: todoview.Facts{Agents: linked},
			view: assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou, Reason: assistantwire.TodoReasonAgentAsks,
				Asks: []assistantwire.OwnerAsk{{ID: "a1", Kind: "newer_kind"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Summary("assistant", &tc.facts, tc.view, nil, false)
			if !reflect.DeepEqual(got.Working, tc.working) || !reflect.DeepEqual(got.Needs, tc.needs) || got.Idle != nil || got.Wait != nil {
				t.Fatalf("phase %s working %+v needs %+v idle %+v wait %+v, want working %+v needs %+v",
					got.Phase, got.Working, got.Needs, got.Idle, got.Wait, tc.working, tc.needs)
			}
		})
	}
	idle := Summary("assistant", &todoview.Facts{}, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo, Reason: assistantwire.TodoReasonRest}, nil, false)
	if idle.Working != nil || idle.Needs != nil {
		t.Fatalf("idle task says it works or asks: working %+v needs %+v", idle.Working, idle.Needs)
	}
}

// Every ask kind the To-dos view lists is one the Core contract can name, so a new kind is added to both schemas.
func TestEveryOwnerAskKindIsACoreNeedsKind(t *testing.T) {
	if len(assistantwire.OwnerAskKinds) != len(assistantwire.CoreTaskNeedsKinds) {
		t.Fatalf("todo-view has %d ask kinds, task-core %d: add the new kind to CoreTaskNeedsKind in schema/wire/task-core.schema.json",
			len(assistantwire.OwnerAskKinds), len(assistantwire.CoreTaskNeedsKinds))
	}
	for _, kind := range assistantwire.OwnerAskKinds {
		if !assistantwire.CoreTaskNeedsKind(kind).Valid() {
			t.Errorf("ask kind %q is not a CoreTaskNeedsKind: add it in schema/wire/task-core.schema.json", kind)
		}
	}
}

func TestSummaryShowsFailedSupervisedStartAsIdle(t *testing.T) {
	failedAt := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		state *assistantwire.TodoDisplayState
	}{
		{name: "legacy"},
		{name: "canonical", state: &assistantwire.TodoDisplayState{
			Lifecycle: "open", ExecutionState: "start_failed", Section: "needs_you",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := todoview.Facts{
				CreatedAt: failedAt.Add(-time.Hour), UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "Agent did not start",
				Canonical: tc.state, Supervision: &todoview.Supervision{Supervisor: "owner"},
			}
			want := &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonStartFailed, Since: failedAt}
			check := func(now time.Time) {
				t.Helper()
				summary := Summary("assistant", &facts, todoview.View(facts, now), nil, false)
				if summary.Phase != assistantwire.CoreTaskPhaseIdle || !reflect.DeepEqual(summary.Idle, want) {
					t.Errorf("phase = %q, idle = %+v, want idle %+v", summary.Phase, summary.Idle, want)
				}
			}
			check(failedAt.Add(time.Minute))
			facts.Supervision.State = "pending_review"
			check(failedAt.Add(49 * time.Hour))
		})
	}
}

func TestSummaryUsesCurrentExecutionAfterAFailedStart(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	failedAt := now.Add(-time.Hour)
	for _, tc := range []struct {
		name      string
		execution assistantwire.TodoExecutionCode
		section   assistantwire.TodoDisplaySection
		phase     assistantwire.CoreTaskPhase
		idle      *assistantwire.CoreTaskIdle
	}{
		{"queued retry", "queued", "todo", assistantwire.CoreTaskPhaseIdle,
			&assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonQueued, Since: now}},
		{"running retry", "running", "working", assistantwire.CoreTaskPhaseWorking, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := todoview.Facts{StartError: "Previous Agent did not start", DoneAt: &failedAt, UpdatedAt: now,
				Canonical: &assistantwire.TodoDisplayState{Lifecycle: "open", ExecutionState: tc.execution, Section: tc.section}}
			summary := Summary("assistant", &facts, todoview.View(facts, now), nil, false)
			if summary.Phase != tc.phase || !reflect.DeepEqual(summary.Idle, tc.idle) {
				t.Fatalf("phase = %q, idle = %+v, want %q %+v", summary.Phase, summary.Idle, tc.phase, tc.idle)
			}
		})
	}
}

// A to-do the assistant saved with an outside wait ("waiting for the deploy") reads on the Tasks page as Waiting with
// what it waits for, the way the page words it ("Waiting · the deploy"), not as Open.
func TestSummaryShowsTheRecordedExternalWait(t *testing.T) {
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	facts := todoview.Facts{ID: "todo_release", Title: "Release check", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
		WaitingKind: "external", WaitingOn: "the deploy"}
	got := Summary("assistant", &facts, todoview.View(facts, now), todoview.Wait(facts, now), false)
	want := &assistantwire.CoreTaskWait{Kind: assistantwire.TaskWaitKindExternal, Reason: "the deploy"}
	if got.Phase != assistantwire.CoreTaskPhaseWaiting || got.Idle != nil || !reflect.DeepEqual(got.Wait, want) {
		t.Fatalf("summary = %+v (wait %+v), want waiting on %+v", got, got.Wait, want)
	}
	facts.WaitingKind, facts.WaitingOn = "", ""
	if open := Summary("assistant", &facts, todoview.View(facts, now), todoview.Wait(facts, now), false); open.Phase != assistantwire.CoreTaskPhaseIdle || open.Wait != nil {
		t.Fatalf("with no wait recorded: %+v", open)
	}
}

// Summary forwards TodoWait.Since onto CoreTaskWait.Since (UTC-normalized) for parked, runtime, usage-limit, and
// run-wait rows, and omits "since" on the wire when the wait start is unknown.
func TestSummaryProjectsWaitSince(t *testing.T) {
	startedCST := time.Date(2026, 12, 24, 17, 15, 0, 0, time.FixedZone("CST", 8*3600))
	startedUTC := startedCST.UTC()
	now := startedUTC.Add(2 * time.Hour)
	wakeAt := now.Add(time.Hour)
	until := now.Add(24 * time.Hour)
	linked := []todoview.Agent{{MachineID: "box", SessionID: "s1"}}

	for _, tc := range []struct {
		name      string
		facts     todoview.Facts
		wantKind  assistantwire.TaskWaitKind
		wantSince time.Time
	}{
		{
			name: "parked wait carries review start",
			facts: todoview.Facts{
				ID: "todo_parked", Title: "Wait on vendor", CreatedAt: startedUTC.Add(-time.Hour), UpdatedAt: now,
				Supervision: &todoview.Supervision{
					Supervisor: "main", State: "parked",
					Parked:  &todoview.Parked{Reason: "Vendor review", WaitingOn: "external_event", Until: until},
					Reviews: []todoview.Review{{At: startedCST, Verdict: "parked"}},
				},
			},
			wantKind: assistantwire.TaskWaitKindExternal, wantSince: startedUTC,
		},
		{
			name: "runtime wait carries normalized UTC start",
			facts: todoview.Facts{
				ID: "todo_runtime", Title: "Deploy check", CreatedAt: startedUTC.Add(-time.Hour), UpdatedAt: now,
				Phase: assistantwire.TaskPhaseWaiting, RuntimeAt: startedCST,
				WaitState: &assistantwire.TaskWaitState{
					WaitingOn: assistantwire.WaitExternal,
					Target:    assistantwire.TaskWaitTarget{Ref: "staging deploy"},
					Reason:    "Waiting on deploy",
					Until:     until,
				},
			},
			wantKind: assistantwire.TaskWaitKindExternal, wantSince: startedUTC,
		},
		{
			name: "usage limit wait carries session state start",
			facts: todoview.Facts{
				ID: "todo_limit", Title: "Batch job", CreatedAt: startedUTC.Add(-time.Hour), UpdatedAt: now,
				Agents: linked,
				Sessions: []proto.Session{{
					MachineID: "box", SessionID: "s1", State: proto.StateIdle, Status: proto.StatusIdle,
					StateSince: startedCST, UpdatedAt: startedCST,
					TurnError: "usage limit reached", TurnErrorKind: proto.TurnErrorUsageLimit,
					Work: &proto.WorkState{WakeAt: wakeAt},
				}},
			},
			wantKind: assistantwire.TaskWaitKindUsageLimit, wantSince: startedUTC,
		},
		{
			name: "run wait carries session state start",
			facts: todoview.Facts{
				ID: "todo_agent_wait", Title: "Cross-check", CreatedAt: startedUTC.Add(-time.Hour), UpdatedAt: now,
				Agents: linked,
				Sessions: []proto.Session{{
					MachineID: "box", SessionID: "s1", State: proto.StateIdle, Status: proto.StatusIdle,
					StateSince: startedCST, UpdatedAt: startedCST,
					Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitAgent, Wait: "Waiting on peer agent"},
				}},
			},
			wantKind: assistantwire.TaskWaitKindAgent, wantSince: startedUTC,
		},
		{
			name: "wait without recorded start omits since",
			facts: todoview.Facts{
				ID: "todo_no_since", Title: "Release check", CreatedAt: startedUTC.Add(-time.Hour), UpdatedAt: now,
				WaitingKind: "external", WaitingOn: "the deploy",
			},
			wantKind: assistantwire.TaskWaitKindExternal,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Summary("assistant", &tc.facts, todoview.View(tc.facts, now), todoview.Wait(tc.facts, now), false)
			if got.Phase != assistantwire.CoreTaskPhaseWaiting || got.Wait == nil {
				t.Fatalf("phase = %q wait = %+v, want waiting with non-nil wait", got.Phase, got.Wait)
			}
			if got.Wait.Kind != tc.wantKind {
				t.Fatalf("wait.kind = %q, want %q", got.Wait.Kind, tc.wantKind)
			}
			raw, err := json.Marshal(got.Wait)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]any
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if tc.wantSince.IsZero() {
				if !got.Wait.Since.IsZero() {
					t.Fatalf("wait.since = %v, want zero", got.Wait.Since)
				}
				if _, ok := wire["since"]; ok {
					t.Fatalf("wire wait should omit since when zero, got %s", raw)
				}
				return
			}
			if !got.Wait.Since.Equal(tc.wantSince) || got.Wait.Since.Location() != time.UTC {
				t.Fatalf("wait.since = %v (%v), want %v UTC", got.Wait.Since, got.Wait.Since.Location(), tc.wantSince)
			}
			if wire["since"] != tc.wantSince.Format(time.RFC3339) {
				t.Fatalf("wire wait.since = %v, want %s (raw %s)", wire["since"], tc.wantSince.Format(time.RFC3339), raw)
			}
		})
	}
}

// The additive scalar fields carry the same objective facts the rich To-dos read exposes, so consumers can migrate
// off /todos without a lossy projection (#34278, Plan C).
func TestSummaryProjectsAdditiveFields(t *testing.T) {
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))
	done := time.Date(2026, 12, 2, 11, 30, 0, 0, time.UTC)
	cancelled := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	due := time.Date(2026, 12, 4, 8, 15, 0, 0, time.UTC)
	facts := todoview.Facts{
		ID: "todo_x", Title: "Ship it", CreatedAt: created, DoneAt: &done, CancelledAt: &cancelled, DueAt: &due,
		Project: "proj-backend", EffectiveDirectionID: "dir_growth", EffectiveDirectionName: "Growth",
		Origin: "conv-main", Supervision: &todoview.Supervision{Supervisor: "dir_growth", State: "working"},
		Ask: &todoview.Ask{Question: "Approve?"}, Quiet: true, Priority: "high",
	}
	got := Summary("assistant", &facts, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou}, nil, false)
	if !got.CreatedAt.Equal(created.UTC()) {
		t.Errorf("created_at = %v, want %v UTC", got.CreatedAt, created.UTC())
	}
	if !got.DoneAt.Equal(done) || !got.CancelledAt.Equal(cancelled) || !got.DueAt.Equal(due) {
		t.Errorf("times = done %v cancelled %v due %v", got.DoneAt, got.CancelledAt, got.DueAt)
	}
	if got.Project != "proj-backend" || got.EffectiveDirectionID != wireids.ConversationID("dir_growth") || got.EffectiveDirectionName != "Growth" {
		t.Errorf("labels = project %q dir %q (%T) name %q", got.Project, got.EffectiveDirectionID, got.EffectiveDirectionID, got.EffectiveDirectionName)
	}
	if got.Origin != wireids.ConversationID("conv-main") || got.Supervisor != wireids.ConversationID("dir_growth") {
		t.Errorf("attribution = origin %q supervisor %q", got.Origin, got.Supervisor)
	}
	if !got.AskPending {
		t.Error("ask_pending = false, want true when facts carry an open ask")
	}
	if !got.Quiet {
		t.Error("quiet = false, want true from facts")
	}
	if got.Priority != assistantwire.CoreTaskPriorityHigh {
		t.Errorf("priority = %q, want %q", got.Priority, assistantwire.CoreTaskPriorityHigh)
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"created_at": "2026-12-01T08:00:00Z", "done_at": done.Format(time.RFC3339),
		"cancelled_at": cancelled.Format(time.RFC3339), "due_at": due.Format(time.RFC3339),
		"project": "proj-backend", "effective_direction_id": "dir_growth",
		"effective_direction_name": "Growth", "origin": "conv-main", "supervisor": "dir_growth",
		"ask_pending": true, "quiet": true, "priority": "high",
	} {
		if wire[key] != want {
			t.Errorf("wire[%q] = %v, want %v", key, wire[key], want)
		}
	}
}

// Empty optional scalars stay absent on the wire: the fields are additive omitempty/omitzero and must not introduce
// zero values or the year-one time.
func TestSummaryOmitsEmptyAdditiveFields(t *testing.T) {
	got := Summary("assistant", &todoview.Facts{ID: "todo_y", Title: "Plain"}, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo}, nil, false)
	if !got.CreatedAt.IsZero() || !got.DoneAt.IsZero() || !got.CancelledAt.IsZero() || !got.DueAt.IsZero() {
		t.Fatalf("optional times should be zero: %+v", got)
	}
	if got.Project != "" || got.EffectiveDirectionID != "" || got.EffectiveDirectionName != "" || got.Origin != "" || got.Supervisor != "" || got.AskPending || got.Quiet || got.Priority != "" {
		t.Fatalf("optional scalars should be empty: %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"created_at", "done_at", "cancelled_at", "due_at", "project", "effective_direction_id", "effective_direction_name", "origin", "supervisor", "ask_pending", "quiet", "priority"} {
		if _, ok := wire[key]; ok {
			t.Errorf("wire should omit %q, got %v", key, wire[key])
		}
	}
}

// Origin and supervisor carry the task's conversation attribution on the narrow summary, so a conversation
// outside the main chat or a direction can still place its pipelines without a detail read. A task without either
// keeps both fields absent, and WithoutEffectiveDirections leaves them as attribution rather than direction labels.
func TestSummaryProjectsConversationAttribution(t *testing.T) {
	directed := todoview.Facts{ID: "todo_a", Title: "Draft", Origin: "conv-side", EffectiveDirectionID: "dir-a"}
	got := Summary("assistant", &directed, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking}, nil, false)
	if got.Origin != wireids.ConversationID("conv-side") || got.Supervisor != "" {
		t.Errorf("origin/supervisor = %q/%q, want conv-side/empty", got.Origin, got.Supervisor)
	}
	if got.EffectiveDirectionID != wireids.ConversationID("dir-a") {
		t.Errorf("effective_direction_id = %q, want dir-a", got.EffectiveDirectionID)
	}
	supervised := todoview.Facts{ID: "todo_b", Title: "Review", Supervision: &todoview.Supervision{Supervisor: "conv-lead", State: "working"}}
	got = Summary("assistant", &supervised, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking}, nil, false)
	if got.Supervisor != wireids.ConversationID("conv-lead") || got.Origin != "" {
		t.Errorf("origin/supervisor = %q/%q, want empty/conv-lead", got.Origin, got.Supervisor)
	}
}

func TestBriefingHoldReleased(t *testing.T) {
	if BriefingHoldReleased(nil) {
		t.Fatal("nil view must not release briefing hold")
	}
	if BriefingHoldReleased(&assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou, Reason: assistantwire.TodoReasonCanWait, CanWait: true,
	}) {
		t.Fatal("can_wait view must keep briefing hold active")
	}
	if BriefingHoldReleased(&assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionCanWait, Reason: assistantwire.TodoReasonOwnerDecides,
	}) {
		t.Fatal("non-needs_you section must not release briefing hold")
	}
	if !BriefingHoldReleased(&assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou, Reason: assistantwire.TodoReasonOwnerDecides,
	}) {
		t.Fatal("needs_you + owner_decides must release briefing hold for Core detail rows")
	}

	type sampleAsk struct {
		Verdict     string
		ForBriefing bool
	}
	flag := func(a *sampleAsk) *bool { return &a.ForBriefing }
	releasedView := &assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou, Reason: assistantwire.TodoReasonOwnerDecides,
	}
	heldView := &assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou, Reason: assistantwire.TodoReasonCanWait, CanWait: true,
	}
	if got := ReleaseBriefingHold[sampleAsk](nil, flag, releasedView); got != nil {
		t.Fatalf("nil ask = %+v, want nil", got)
	}
	unheld := &sampleAsk{Verdict: "Choose", ForBriefing: false}
	if got := ReleaseBriefingHold(unheld, flag, releasedView); got != unheld {
		t.Fatal("unheld ask should be returned as-is")
	}
	held := &sampleAsk{Verdict: "Choose", ForBriefing: true}
	if got := ReleaseBriefingHold(held, flag, heldView); got != held || !got.ForBriefing {
		t.Fatalf("can_wait view should keep held ask intact: %+v", got)
	}
	if got := ReleaseBriefingHold(held, flag, releasedView); got == held || got.ForBriefing || !held.ForBriefing || got.Verdict != "Choose" {
		t.Fatalf("released view should return a shallow copy with ForBriefing=false without mutating input: got=%+v orig=%+v", got, held)
	}
}

// TestPriorityOfMapsStorageToClosedSet pins the P2 strong-type contract: the stored todos.priority vocabulary maps to
// the generated CoreTaskPriority closed enum, the empty normal default and unexpected dirty values become the zero
// value (so omitempty drops them rather than forging a legal priority), and the explicit historical "normal" alias is
// still represented.
func TestPriorityOfMapsStorageToClosedSet(t *testing.T) {
	cases := []struct {
		raw  string
		want assistantwire.CoreTaskPriority
	}{
		{"", ""},
		{"high", assistantwire.CoreTaskPriorityHigh},
		{"normal", assistantwire.CoreTaskPriorityNormal},
		{"low", assistantwire.CoreTaskPriorityLow},
		// Values outside todos_priority_known are not legal storage for this column; they must not become a member.
		{"urgent", ""},
		{"p0", ""},
		{"HIGH", ""}, // the adapter is exact; tododir.Priority normalizes case/space on the write path
		{" high ", ""},
	}
	for _, tc := range cases {
		if got := priorityOf(tc.raw); got != tc.want {
			t.Errorf("priorityOf(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

// TestPriorityWireSerialization verifies the typed field emits the enum's raw string for a known level and is absent
// for the zero value, including a dirty storage value the adapter reduced to zero.
func TestPriorityWireSerialization(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    assistantwire.CoreTaskPriority
		want string // the raw JSON fragment for the priority key; "" means the key must be absent
	}{
		{"high", assistantwire.CoreTaskPriorityHigh, `"priority":"high"`},
		{"normal", assistantwire.CoreTaskPriorityNormal, `"priority":"normal"`},
		{"low", assistantwire.CoreTaskPriorityLow, `"priority":"low"`},
		{"zero omitted", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(assistantwire.TaskSummary{ID: "todo_p", Title: "P", Phase: assistantwire.CoreTaskPhaseIdle, Priority: tc.p})
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if strings.Contains(string(raw), `"priority"`) {
					t.Fatalf("zero priority must be omitted, got %s", raw)
				}
				return
			}
			if !strings.Contains(string(raw), tc.want) {
				t.Fatalf("marshal %s missing %s: %s", raw, tc.want, raw)
			}
		})
	}
}

// A cancellation without its own cancelled_at marker (the legacy done_by=cancelled/review-verdict rows formatTodo
// normalizes) must still carry cancelled_at equal to the closed done_at, so /tasks summaries and the wide to-do/detail
// reads agree on the cancellation time (#34745).
func TestSummaryNormalizesLegacyCancelledAt(t *testing.T) {
	done := time.Date(2026, 12, 10, 15, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name string
		fact todoview.Facts
	}{
		{name: "done_by cancelled without marker", fact: todoview.Facts{DoneAt: &done, DoneBy: "cancelled"}},
		{name: "review verdict cancelled without marker", fact: todoview.Facts{
			DoneAt: &done, DoneBy: "review",
			Supervision: &todoview.Supervision{State: "cancelled", Reviews: []todoview.Review{{At: done, Verdict: "cancelled"}}},
		}},
		{name: "failed start its supervisor cancelled", fact: todoview.Facts{
			DoneAt: &done, StartError: "Worker did not start",
			Supervision: &todoview.Supervision{State: "cancelled", Reviews: []todoview.Review{{At: done.Add(time.Minute), Verdict: "cancelled"}}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := todoview.View(tc.fact, done.Add(30*24*time.Hour))
			got := Summary("assistant", &tc.fact, view, nil, false)
			if got.Phase != assistantwire.CoreTaskPhaseCancelled {
				t.Fatalf("phase = %q, want cancelled", got.Phase)
			}
			if !got.CancelledAt.Equal(done) {
				t.Fatalf("cancelled_at = %v, want done_at %v", got.CancelledAt, done)
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]any
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if wire["cancelled_at"] != done.Format(time.RFC3339) {
				t.Fatalf("wire cancelled_at = %v, want %s", wire["cancelled_at"], done.Format(time.RFC3339))
			}
		})
	}
}

// An open task's done_at must not be borrowed as cancelled_at even when a stale review reason is present.
func TestSummaryDoesNotDeriveCancelledAtForOpenTask(t *testing.T) {
	done := time.Date(2026, 12, 10, 15, 4, 5, 0, time.UTC)
	facts := todoview.Facts{DoneAt: &done, StartError: "Worker did not start"}
	got := Summary("assistant", &facts, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou}, nil, false)
	if got.Phase != assistantwire.CoreTaskPhaseNeedsYou || !got.CancelledAt.IsZero() {
		t.Fatalf("open failed start phase %q cancelled_at %v", got.Phase, got.CancelledAt)
	}
}

// WithoutEffectiveDirections is the extension-list visibility gate: it removes only the resolved direction pair and
// leaves the other additive fields intact.
func TestWithoutEffectiveDirectionsHidesOnlyDirection(t *testing.T) {
	got := Summary("assistant", &todoview.Facts{
		ID: "todo_dir", Title: "Dir", Project: "proj", EffectiveDirectionID: "dir_growth",
		EffectiveDirectionName: "Growth", Ask: &todoview.Ask{Question: "?"},
	}, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou}, nil, false)
	hidden := WithoutEffectiveDirections(got)
	if hidden.EffectiveDirectionID != "" || hidden.EffectiveDirectionName != "" {
		t.Fatalf("direction pair not cleared: %+v", hidden)
	}
	if hidden.Project != "proj" || !hidden.AskPending || hidden.ID != got.ID {
		t.Fatalf("other fields changed: %+v vs %+v", hidden, got)
	}
	if got.EffectiveDirectionID == "" {
		t.Fatal("input summary was mutated by the value receiver")
	}
	raw, err := json.Marshal(hidden)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"effective_direction_id", "effective_direction_name"} {
		if _, ok := wire[key]; ok {
			t.Errorf("wire should omit %q after hiding, got %v", key, wire[key])
		}
	}
	if wire["project"] != "proj" || wire["ask_pending"] != true {
		t.Errorf("non-direction fields lost on wire: %v", wire)
	}
}

// seen_at reads exactly as the write receipt's, and part_of is the stored parent; a task never looked at, and one that is
// no subtask, leave them out (#39005).
func TestSummarySaysWhenSeenAndWhoseSubtask(t *testing.T) {
	seen := time.Date(2026, 12, 23, 17, 30, 0, 0, time.FixedZone("x", 8*3600))
	facts := &todoview.Facts{ID: "todo_child", Title: "Book the van", SeenAt: &seen, PartOf: "todo_move"}
	view := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo}
	keys := func(v any) map[string]any {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]any
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		return wire
	}
	got, receipt := keys(Summary("assistant", facts, view, nil, false)), keys(Written("assistant", facts, false, ""))
	if got["seen_at"] != "2026-12-23T09:30:00Z" || got["seen_at"] != receipt["seen_at"] {
		t.Errorf("seen_at = %v, the receipt's %v", got["seen_at"], receipt["seen_at"])
	}
	if got["part_of"] != "todo_move" {
		t.Errorf("part_of = %v", got["part_of"])
	}
	plain := keys(Summary("assistant", &todoview.Facts{ID: "todo_move", Title: "Move house"}, view, nil, false))
	for _, key := range []string{"seen_at", "part_of"} {
		if value, ok := plain[key]; ok {
			t.Errorf("an unseen task that is no subtask carries %s = %v", key, value)
		}
	}
}

// The owner's apps get a summary whole. An extension's token gets a parent only when it is shown the parent too: one it is
// not shown, hidden or gone, leaves part_of out, and the rest of the summary stays.
func TestShownToKeepsAHiddenParentFromExtensions(t *testing.T) {
	id := func(s string) string { return s }
	child := assistantwire.TaskSummary{ID: "todo_child", Title: "Book the van", PartOf: "todo_move",
		StoryProgress: &assistantwire.TaskStoryProgress{Criterion: "Private acceptance criterion"},
		SeenAt:        time.Date(2026, 12, 23, 9, 30, 0, 0, time.UTC), EffectiveDirectionID: "dir_home", EffectiveDirectionName: "Home"}
	if got := ShownTo(false, []string{"todo_child"}, id)(child); got != child {
		t.Errorf("the owner's summary changed: %+v", got)
	}
	want := WithoutEffectiveDirections(child)
	want.StoryProgress = nil
	if got := ShownTo(true, []string{"todo_child", "todo_move"}, id)(child); got != want {
		t.Errorf("an extension shown the parent got %+v, want %+v", got, want)
	}
	want.PartOf = ""
	if got := ShownTo(true, []string{"todo_child"}, id)(child); got != want {
		t.Errorf("an extension not shown the parent got %+v, want %+v", got, want)
	}
}

// Fingerprint is the moved root digest and must cover the new fields so a projection change invalidates revisions.
func TestFingerprintCoversAdditiveFields(t *testing.T) {
	base := Summary("assistant", &todoview.Facts{ID: "todo_z", Title: "T"}, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo}, nil, false)
	withProject := base
	withProject.Project = "proj"
	withAsk := base
	withAsk.AskPending = true
	withQuiet := base
	withQuiet.Quiet = true
	withPriority := base
	withPriority.Priority = "high"
	withSeen := base
	withSeen.SeenAt = time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	withParent := base
	withParent.PartOf = "todo_parent"
	withWorking := base
	withWorking.Working = &assistantwire.CoreTaskWorking{Reason: assistantwire.CoreTaskWorkingReasonStarting}
	waitingBase := Summary("assistant", &todoview.Facts{ID: "todo_z", Title: "T"}, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWaiting},
		&assistantwire.TodoWait{Kind: assistantwire.TodoWaitKindExternalEvent}, false)
	withWaitSince := waitingBase
	withWaitSince.Wait = &assistantwire.CoreTaskWait{Kind: assistantwire.TaskWaitKindExternal, Since: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)}
	if Fingerprint(base) == Fingerprint(withProject) {
		t.Error("fingerprint unchanged when project changes")
	}
	if Fingerprint(base) == Fingerprint(withAsk) {
		t.Error("fingerprint unchanged when ask_pending changes")
	}
	if Fingerprint(base) == Fingerprint(withQuiet) {
		t.Error("fingerprint unchanged when quiet changes")
	}
	if Fingerprint(base) == Fingerprint(withPriority) {
		t.Error("fingerprint unchanged when priority changes")
	}
	if Fingerprint(base) == Fingerprint(withSeen) {
		t.Error("fingerprint unchanged when seen_at changes")
	}
	if Fingerprint(base) == Fingerprint(withParent) {
		t.Error("fingerprint unchanged when part_of changes")
	}
	if Fingerprint(base) == Fingerprint(withWorking) {
		t.Error("fingerprint unchanged when working changes")
	}
	if Fingerprint(waitingBase) == Fingerprint(withWaitSince) {
		t.Error("fingerprint unchanged when wait.since changes")
	}
	if Fingerprint(base) != Fingerprint(base) {
		t.Error("fingerprint is not deterministic")
	}
}

func TestSummaryAtCarriesDecisionFreshness(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	asked := func(age time.Duration) todoview.Facts {
		return todoview.Facts{ID: "todo_ask_fresh", LifecycleState: assistantwire.OverviewLifecycleNeedsRecheck,
			Ask: &todoview.Ask{AskedAt: now.Add(-age)}}
	}
	view := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou}
	for _, tc := range []struct {
		name       string
		facts      todoview.Facts
		wantGroup  string
		wantReason string
	}{
		{"fresh decision is current", todoview.Facts{ID: "todo_ask_fresh", LifecycleState: assistantwire.OverviewLifecycleActive, Ask: &todoview.Ask{AskedAt: now.Add(-2 * time.Hour)}}, "current", ""},
		{"needs_recheck inside 48h stays current", asked(30 * time.Hour), "current", ""},
		{"needs_recheck past 48h is recheck", asked(49 * time.Hour), "recheck", "needs_recheck_age"},
		{"week-old decision is recheck", todoview.Facts{ID: "todo_ask_old", LifecycleState: assistantwire.OverviewLifecycleActive, Ask: &todoview.Ask{AskedAt: now.Add(-8 * 24 * time.Hour)}}, "recheck", "aged"},
		{"non-decision has no freshness", todoview.Facts{ID: "todo_plain", LifecycleState: assistantwire.OverviewLifecycleActive}, "", ""},
		{"closed decision has no freshness", todoview.Facts{ID: "todo_ask_done", LifecycleState: assistantwire.OverviewLifecycleNeedsRecheck, DoneAt: &now, Ask: &todoview.Ask{AskedAt: now.Add(-72 * time.Hour)}}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := SummaryAt("assistant", &tc.facts, view, nil, false, now)
			if task.Freshness != tc.wantGroup || task.FreshnessReason != tc.wantReason {
				t.Fatalf("freshness = %q/%q, want %q/%q", task.Freshness, task.FreshnessReason, tc.wantGroup, tc.wantReason)
			}
		})
	}
}

func TestNextChangeBoundaryUsesFreshness(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	facts := todoview.Facts{ID: "todo_ask_age", LifecycleState: assistantwire.OverviewLifecycleNeedsRecheck,
		Ask: &todoview.Ask{AskedAt: now.Add(-47 * time.Hour)}}
	if got, want := todoview.NextChangeBoundary(now.Add(3*time.Hour), &facts, now), now.Add(time.Hour); !got.Equal(want) {
		t.Fatalf("NextChangeBoundary = %v, want freshness boundary %v", got, want)
	}
}

func TestSourceReportExpiresOnTheQuietTaskRevision(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	checked := now.Add(-22 * time.Hour)
	f := todoview.Facts{ID: "todo_ask_wait", LifecycleState: assistantwire.OverviewLifecycleNeedsRecheck,
		Ask: &todoview.Ask{AskedAt: now.Add(-72 * time.Hour), SourceCheck: assistantwire.DecisionCheck{At: checked, Outcome: assistantwire.DecisionCheckValid}}}
	view := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou}
	row := SummaryAt("assistant", &f, view, nil, false, now)
	boundary := todoview.NextChangeBoundary(time.Time{}, &f, now)
	if row.Freshness != "current" || row.FreshnessReason != "source_valid" || !row.FreshnessCheckedAt.Equal(checked) || !boundary.Equal(now.Add(2*time.Hour)) {
		t.Fatalf("unexpected checked summary: %+v, boundary %v", row, boundary)
	}
	after := SummaryAt("assistant", &f, view, nil, false, boundary)
	if todoview.ClassOf(view).ForPush(time.Time{}, &row) == todoview.ClassOf(view).ForPush(time.Time{}, &after) {
		t.Fatal("a quiet expiry will not tell listening clients to re-read the row")
	}
	if after.Freshness != "recheck" || after.FreshnessReason != "source_check_due" || !after.FreshnessCheckedAt.Equal(checked) {
		t.Fatalf("report stayed current: %+v", after)
	}
}
