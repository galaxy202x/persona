package schedule

// Real-code JSONL trace emitter for spec/formal/schedule/ScheduleRuntimeU1.tla.
//
// Each scenario drives deterministic operations through real production
// functions (Schedule.planDue, NewScheduledDispatchWait, ClaimDelayedWait,
// dispatchKernel.permission, DisabledTransition, editTask, CheckTask,
// Task.startManual, advanceInterval, DeleteTask, ScheduleRun.settle,
// phaseOvertaken, mergeTasksDelta, mergeRunsDelta, commitDue,
// schedulebackoff.Apply/Active/ClampNext, RetryCancelled,
// schedulebackoff.NextDailyRun via Task.Next and cronrule via Task.Next)
// and records the resulting bounded model state. When
// PERSONA_SCHEDULE_TRACE_DIR is set each scenario writes <scenario>.jsonl;
// when unset nothing is written and the same assertions still run.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const scheduleTraceEnv = "PERSONA_SCHEDULE_TRACE_DIR"

type scheduleTraceState struct {
	Component string `json:"component"`

	LClock      int    `json:"lClock"`
	LRepeat     string `json:"lRepeat"`
	LEnabled    bool   `json:"lEnabled"`
	LDeleted    bool   `json:"lDeleted"`
	LAt         int    `json:"lAt"`
	LLastRun    int    `json:"lLastRun"`
	LPhase      string `json:"lPhase"`
	LOccurrence int    `json:"lOccurrence"`
	LClaimedSet []int  `json:"lClaimedSet"`
	LFiredSet   []int  `json:"lFiredSet"`
	LClaimCount int    `json:"lClaimCount"`
	LFiredCount int    `json:"lFiredCount"`
	LPlanAnchor int    `json:"lPlanAnchor"`
	LPlanAt     int    `json:"lPlanAt"`

	RClock         int    `json:"rClock"`
	RRepeat        string `json:"rRepeat"`
	REnabled       bool   `json:"rEnabled"`
	RDeleted       bool   `json:"rDeleted"`
	RFails         int    `json:"rFails"`
	RBackoffUntil  int    `json:"rBackoffUntil"`
	RFailClock     int    `json:"rFailClock"`
	RAdmitted      bool   `json:"rAdmitted"`
	RAdmittedAt    int    `json:"rAdmittedAt"`
	RRetryState    string `json:"rRetryState"`
	RRetries       int    `json:"rRetries"`
	RFailures      int    `json:"rFailures"`
	RLaterRunAt    int    `json:"rLaterRunAt"`
	RLaterEvidence string `json:"rLaterEvidence"`
	RLaterProven   bool   `json:"rLaterProven"`

	CStoreRev     int    `json:"cStoreRev"`
	CWriterRev    int    `json:"cWriterRev"`
	CWrites       int    `json:"cWrites"`
	CStoreTitle   string `json:"cStoreTitle"`
	CBaseTitle    string `json:"cBaseTitle"`
	CStoreStatus  string `json:"cStoreStatus"`
	CBaseStatus   string `json:"cBaseStatus"`
	CTargetStatus string `json:"cTargetStatus"`
	CTitleEdited  bool   `json:"cTitleEdited"`
	CStaleMerges  int    `json:"cStaleMerges"`
	CLoaded       bool   `json:"cLoaded"`
	CStaleRejects int    `json:"cStaleRejects"`

	SPhase string   `json:"sPhase"`
	SSeen  []string `json:"sSeen"`

	KZone       string `json:"kZone"`
	KMode       string `json:"kMode"`
	KRule       string `json:"kRule"`
	KLastFire   int    `json:"kLastFire"`
	KNextFire   int    `json:"kNextFire"`
	KFireCount  int    `json:"kFireCount"`
	KFiredSlots []int  `json:"kFiredSlots"`
	KFiredDays  []int  `json:"kFiredDays"`
}

type scheduleTraceRow struct {
	Scenario string             `json:"scenario"`
	Seq      int                `json:"seq"`
	Actions  []string           `json:"actions"`
	State    scheduleTraceState `json:"state"`
}

type scheduleTraceRecorder struct {
	scenario string
	state    scheduleTraceState
	rows     []scheduleTraceRow
}

func newScheduleTraceState(component string) scheduleTraceState {
	s := scheduleTraceState{
		Component: component,

		LRepeat: "interval", LAt: 0, LPhase: "idle", LClaimedSet: []int{},
		LFiredSet: []int{},

		RRepeat: "interval", RRetryState: "none", RLaterEvidence: "none",

		CStoreTitle: "v1", CBaseTitle: "v1", CStoreStatus: "none",
		CBaseStatus: "none", CTargetStatus: "none", CLoaded: true,

		SPhase: "accepted", SSeen: []string{},

		KZone: "UTC", KMode: "plain", KRule: "daily", KFiredSlots: []int{},
		KFiredDays: []int{},
	}
	switch component {
	case "lifecycle":
		s.LEnabled = true
		s.LAt = 1
	case "retry":
		s.REnabled = true
	case "cas":
		s.CLoaded = true
	case "settle":
		s.SPhase = "accepted"
	case "calendar":
		s.KNextFire = 1
	}
	return s
}

func newScheduleTraceRecorder(component, scenario string) *scheduleTraceRecorder {
	return newScheduleTraceRecorderWith(component, scenario, nil)
}

func newScheduleTraceRecorderWith(component, scenario string, setup func(*scheduleTraceState)) *scheduleTraceRecorder {
	r := &scheduleTraceRecorder{scenario: scenario, state: newScheduleTraceState(component)}
	if setup != nil {
		setup(&r.state)
	}
	r.emit()
	return r
}

func (r *scheduleTraceRecorder) emit(actions ...string) {
	if actions == nil {
		actions = []string{}
	}
	state := r.state
	state.LClaimedSet = append([]int{}, r.state.LClaimedSet...)
	state.LFiredSet = append([]int{}, r.state.LFiredSet...)
	state.SSeen = append([]string{}, r.state.SSeen...)
	state.KFiredSlots = append([]int{}, r.state.KFiredSlots...)
	state.KFiredDays = append([]int{}, r.state.KFiredDays...)
	sort.Ints(state.LClaimedSet)
	sort.Ints(state.LFiredSet)
	sort.Strings(state.SSeen)
	sort.Ints(state.KFiredSlots)
	sort.Ints(state.KFiredDays)
	r.rows = append(r.rows, scheduleTraceRow{
		Scenario: r.scenario,
		Seq:      len(r.rows),
		Actions:  append([]string{}, actions...),
		State:    state,
	})
}

func traceAddInt(in []int, v int) []int {
	for _, x := range in {
		if x == v {
			return in
		}
	}
	out := append(append([]int{}, in...), v)
	sort.Ints(out)
	return out
}

func traceAddString(in []string, v string) []string {
	for _, x := range in {
		if x == v {
			return in
		}
	}
	out := append(append([]string{}, in...), v)
	sort.Strings(out)
	return out
}

func traceDueChecks() dueChecks {
	return dueChecks{
		lang:      func() i18n.Lang { return i18n.En },
		blocked:   func(Task) bool { return false },
		backoff:   func(Task) (bool, bool) { return false, false },
		busy:      func(*Task, map[string]time.Time) bool { return false },
		ownerHold: func(Task, time.Time) time.Duration { return 0 },
		retire:    func(Task) bool { return true },
	}
}

func traceSlot(base time.Time, slot int) time.Time {
	return base.Add(time.Duration(slot) * time.Hour)
}

func traceIntervalTask(base time.Time) Task {
	return Task{
		ID: "trace-interval", Title: "Trace interval", Prompt: "Check interval",
		Repeat: RepeatInterval, EveryMinutes: 60, At: traceSlot(base, 1), Enabled: true,
	}
}

func traceOnceTask(base time.Time) Task {
	return Task{
		ID: "trace-once", Title: "Trace once", Prompt: "Check once",
		Repeat: RepeatOnce, At: traceSlot(base, 1), Enabled: true,
	}
}

func tracePlan(t *testing.T, task Task, now time.Time) (dueTask, Task) {
	t.Helper()
	return tracePlanLoc(t, task, now, time.UTC)
}

func tracePlanLoc(t *testing.T, task Task, now time.Time, loc *time.Location) (dueTask, Task) {
	t.Helper()
	sc := &Schedule{Tasks: []Task{task}}
	batch := sc.planDue(now, loc, traceDueChecks())
	if len(batch.due) != 1 || len(batch.tasks) != 1 {
		t.Fatalf("planDue:%s due=%d tasks=%d", task.ID, len(batch.due), len(batch.tasks))
	}
	return batch.due[0], batch.tasks[0]
}

func tracePermission(t *testing.T, task Task, started time.Time, wait DelayedWait) error {
	t.Helper()
	return tracePermissionTasks(t, []Task{task}, started, wait)
}

func tracePermissionTasks(t *testing.T, tasks []Task, started time.Time, wait DelayedWait) error {
	t.Helper()
	sc := &Schedule{Tasks: tasks, Loaded: true}
	kernel := dispatchKernel{
		state:   sc,
		verify:  func(context.Context, *scheduledDispatchTracker) error { return nil },
		stopped: func() bool { return false },
		logf:    func(string, ...any) {},
	}
	dispatch := &scheduledDispatchTracker{
		ctx:        context.Background(),
		occurrence: started,
		definition: wait.Dispatch.Definition,
	}
	permissionTask := Task{ID: wait.Dispatch.TaskID, Repeat: wait.Dispatch.Repeat, LastRun: started}
	if len(tasks) > 0 {
		permissionTask = tasks[0]
	}
	return kernel.permission(permissionTask, dispatch)(context.Background())
}

func traceNewService(t *testing.T, tasks ...Task) (*Component, *platformtest.MemStore) {
	t.Helper()
	st := &platformtest.MemStore{}
	if err := st.PutSetting(t.Context(), TasksKey, tasks); err != nil {
		t.Fatal(err)
	}
	c := newServiceOnSK(t, readyHubST(), st)
	if c.LoadSchedule(t.Context()) == nil {
		t.Fatal("LoadSchedule returned nil")
	}
	return c, st
}

// ---------------------------------------------------------------------------
// Lifecycle scenarios
// ---------------------------------------------------------------------------

func traceOnceLifecycleRearm(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorderWith("lifecycle", "once_lifecycle_rearm", func(s *scheduleTraceState) {
		s.LRepeat = "once"
	})
	task := traceOnceTask(base)

	r.state.LClock = 1
	r.emit("LTick")
	now := traceSlot(base, 1)
	due, planned := tracePlan(t, task, now)
	if due.due != traceSlot(base, 1) || planned.Enabled || !planned.LastRun.Equal(now) {
		t.Fatalf("once plan: due=%v enabled=%v lastRun=%v", due.due, planned.Enabled, planned.LastRun)
	}
	r.state.LOccurrence = 1
	r.state.LPhase = "pending"
	r.state.LLastRun = 1
	r.state.LPlanAnchor = 1
	r.state.LPlanAt = 1
	r.state.LEnabled = false
	r.emit("LPlanDue")

	wait := NewScheduledDispatchWait(planned, due.due, now, now)
	c, _ := traceNewService(t, planned)
	if err := c.PersistScheduledDispatches(t.Context(), []DelayedWait{wait}); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := c.ClaimDelayedWait(t.Context(), wait.ID, "tok-1", now)
	if err != nil || !ok || claimed.Claim != "tok-1" {
		t.Fatalf("claim = (%+v, %v, %v)", claimed, ok, err)
	}
	if _, again, err := c.ClaimDelayedWait(t.Context(), wait.ID, "tok-2", now); err != nil || again {
		t.Fatalf("duplicate claim accepted: ok=%v err=%v", again, err)
	}
	r.state.LPhase = "claimed"
	r.state.LClaimedSet = traceAddInt(r.state.LClaimedSet, 1)
	r.state.LClaimCount = 1
	r.emit("LClaimOccurrence")

	if err := tracePermission(t, planned, now, wait); err != nil {
		t.Fatalf("fire permission: %v", err)
	}
	run := ScheduleRun{ID: "run-1", RefID: task.ID, Phase: assistantwire.ScheduleRunning, At: now, Of: now}
	if found, ok := findScheduledOccurrenceRun([]ScheduleRun{{ID: "run-1", RefID: task.ID, Due: due.due, At: now, Phase: assistantwire.ScheduleRunning}}, wait.Dispatch); ok && found.ID != "run-1" {
		t.Fatalf("recorded occurrence = %+v", found)
	}
	r.state.LFiredSet = traceAddInt(r.state.LFiredSet, 1)
	r.state.LFiredCount = 1
	r.emit("LFireOccurrence")

	if !run.settle(ScheduleRun{Phase: assistantwire.ScheduleRunning, SessionID: "s1"}, RunOK, "") ||
		run.Phase != assistantwire.ScheduleSucceeded {
		t.Fatalf("settle ok phase = %q", run.Phase)
	}
	r.state.LPhase = "done"
	r.emit("LSettleOK")

	oldDone := planned
	oldDone.LastPhase, oldDone.LastStatus = assistantwire.ScheduleSucceeded, RunOK
	in := oldDone
	in.Title, in.Prompt, in.Repeat, in.Enabled = oldDone.Title, oldDone.Prompt, RepeatOnce, true
	in.At = traceSlot(base, 2)
	rearmed := editTask(oldDone, in, now)
	if err := CheckTask(&rearmed, now); err != nil {
		t.Fatalf("rearm check: %v", err)
	}
	if !rearmed.Enabled || !rearmed.At.Equal(traceSlot(base, 2)) {
		t.Fatalf("rearm enabled=%v at=%v", rearmed.Enabled, rearmed.At)
	}
	r.state.LEnabled = true
	r.state.LAt = 2
	r.state.LPhase = "idle"
	r.emit("LReArmOnce")

	r.state.LClock = 2
	r.emit("LTick")
	now2 := traceSlot(base, 2)
	due2, planned2 := tracePlan(t, rearmed, now2)
	if planned2.Enabled || !planned2.LastRun.Equal(now2) {
		t.Fatalf("once replan: %+v", planned2)
	}
	r.state.LOccurrence = 2
	r.state.LPhase = "pending"
	r.state.LLastRun = 2
	r.state.LPlanAnchor = 2
	r.state.LPlanAt = 2
	r.state.LEnabled = false
	r.emit("LPlanDue")

	wait2 := NewScheduledDispatchWait(planned2, due2.due, now2, now2)
	if err := tracePermission(t, planned2, now2, wait2); err != nil {
		t.Fatalf("second fire permission: %v", err)
	}
	r.state.LPhase = "claimed"
	r.state.LClaimedSet = traceAddInt(r.state.LClaimedSet, 2)
	r.state.LClaimCount = 2
	r.emit("LClaimOccurrence")

	r.state.LFiredSet = traceAddInt(r.state.LFiredSet, 2)
	r.state.LFiredCount = 2
	r.emit("LFireOccurrence")

	run2 := ScheduleRun{ID: "run-2", RefID: task.ID, Phase: assistantwire.ScheduleRunning, At: now2, Of: now2}
	if !run2.settle(ScheduleRun{Phase: assistantwire.ScheduleSucceeded, SessionID: "s1"}, RunOK, "") ||
		run2.Phase != assistantwire.ScheduleSucceeded {
		t.Fatalf("second settle ok phase = %q", run2.Phase)
	}
	r.state.LPhase = "done"
	r.emit("LSettleOK")
	return r
}

func traceIntervalLifecycleReplan(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("lifecycle", "interval_lifecycle_replan")
	task := traceIntervalTask(base)

	r.state.LClock = 1
	r.emit("LTick")
	now := traceSlot(base, 1)
	due, planned := tracePlan(t, task, now)
	if !planned.Enabled || !planned.At.Equal(traceSlot(base, 2)) || !planned.LastRun.Equal(now) {
		t.Fatalf("interval plan enabled=%v at=%v lastRun=%v", planned.Enabled, planned.At, planned.LastRun)
	}
	r.state.LOccurrence = 1
	r.state.LPhase = "pending"
	r.state.LLastRun = 1
	r.state.LPlanAnchor = 1
	r.state.LPlanAt = 1
	r.state.LAt = 2
	r.state.LEnabled = true
	r.emit("LPlanDue")

	wait := NewScheduledDispatchWait(planned, due.due, now, now)
	if err := tracePermission(t, planned, now, wait); err != nil {
		t.Fatalf("interval permission: %v", err)
	}
	r.state.LPhase = "claimed"
	r.state.LClaimedSet = traceAddInt(r.state.LClaimedSet, 1)
	r.state.LClaimCount = 1
	r.emit("LClaimOccurrence")

	r.state.LFiredSet = traceAddInt(r.state.LFiredSet, 1)
	r.state.LFiredCount = 1
	r.emit("LFireOccurrence")

	run := ScheduleRun{ID: "run-i1", RefID: task.ID, Phase: assistantwire.ScheduleRunning, At: now, Of: now}
	if !run.settle(ScheduleRun{Phase: assistantwire.ScheduleRunning, SessionID: "s1"}, RunFailed, "boom") ||
		run.Phase != assistantwire.ScheduleFailed {
		t.Fatalf("settle fail phase = %q", run.Phase)
	}
	r.state.LPhase = "failed"
	r.emit("LSettleFail")

	r.state.LClock = 2
	r.emit("LTick")
	now2 := traceSlot(base, 2)
	due2, planned2 := tracePlan(t, planned, now2)
	if !planned2.At.Equal(traceSlot(base, 3)) || !planned2.LastRun.Equal(now2) {
		t.Fatalf("interval replan at=%v lastRun=%v", planned2.At, planned2.LastRun)
	}
	r.state.LOccurrence = 2
	r.state.LPhase = "pending"
	r.state.LLastRun = 2
	r.state.LPlanAnchor = 2
	r.state.LPlanAt = 2
	r.state.LAt = 3
	r.emit("LPlanDue")

	wait2 := NewScheduledDispatchWait(planned2, due2.due, now2, now2)
	if err := tracePermission(t, planned2, now2, wait2); err != nil {
		t.Fatalf("interval replan permission: %v", err)
	}
	r.state.LPhase = "claimed"
	r.state.LClaimedSet = traceAddInt(r.state.LClaimedSet, 2)
	r.state.LClaimCount = 2
	r.emit("LClaimOccurrence")

	r.state.LFiredSet = traceAddInt(r.state.LFiredSet, 2)
	r.state.LFiredCount = 2
	r.emit("LFireOccurrence")

	run2 := ScheduleRun{ID: "run-i2", RefID: task.ID, Phase: assistantwire.ScheduleRunning, At: now2, Of: now2}
	if !run2.settle(ScheduleRun{Phase: assistantwire.ScheduleSucceeded, SessionID: "s1"}, RunOK, "") ||
		run2.Phase != assistantwire.ScheduleSucceeded {
		t.Fatalf("second settle ok phase = %q", run2.Phase)
	}
	r.state.LPhase = "done"
	r.emit("LSettleOK")
	return r
}

func traceIntervalPauseResumeStale(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("lifecycle", "interval_pause_resume_stale")
	task := traceIntervalTask(base)

	r.state.LClock = 1
	r.emit("LTick")
	now := traceSlot(base, 1)
	due, planned := tracePlan(t, task, now)
	r.state.LOccurrence = 1
	r.state.LPhase = "pending"
	r.state.LLastRun = 1
	r.state.LPlanAnchor = 1
	r.state.LPlanAt = 1
	r.state.LAt = 2
	r.state.LEnabled = true
	r.emit("LPlanDue")

	wait := NewScheduledDispatchWait(planned, due.due, now, now)
	r.state.LPhase = "claimed"
	r.state.LClaimedSet = traceAddInt(r.state.LClaimedSet, 1)
	r.state.LClaimCount = 1
	r.emit("LClaimOccurrence")

	paused := planned
	paused.Enabled = false
	DisabledTransition(planned, &paused, now)
	if paused.Enabled || paused.DisabledAt.IsZero() {
		t.Fatalf("pause enabled=%v disabledAt=%v", paused.Enabled, paused.DisabledAt)
	}
	if err := tracePermission(t, paused, now, wait); !errors.Is(err, errOccurrenceCancelled) {
		t.Fatalf("paused permission = %v, want errOccurrenceCancelled", err)
	}
	r.state.LEnabled = false
	r.emit("LPause")

	if err := tracePermission(t, paused, now, wait); !errors.Is(err, errOccurrenceCancelled) {
		t.Fatalf("stale permission = %v, want errOccurrenceCancelled", err)
	}
	r.state.LPhase = "idle"
	r.emit("LDropStale")

	resumed := paused
	resumed.Enabled = true
	DisabledTransition(paused, &resumed, now)
	if !resumed.Enabled || !resumed.DisabledAt.IsZero() {
		t.Fatalf("resume enabled=%v disabledAt=%v", resumed.Enabled, resumed.DisabledAt)
	}
	if err := tracePermission(t, resumed, now, wait); err != nil {
		t.Fatalf("resumed permission = %v", err)
	}
	r.state.LEnabled = true
	r.emit("LResume")
	return r
}

func traceIntervalPauseResumeClaimFire(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("lifecycle", "interval_pause_resume_claim_fire")
	task := traceIntervalTask(base)

	r.state.LClock = 1
	r.emit("LTick")
	now := traceSlot(base, 1)
	due, planned := tracePlan(t, task, now)
	r.state.LOccurrence = 1
	r.state.LPhase = "pending"
	r.state.LLastRun = 1
	r.state.LPlanAnchor = 1
	r.state.LPlanAt = 1
	r.state.LAt = 2
	r.state.LEnabled = true
	r.emit("LPlanDue")

	paused := planned
	paused.Enabled = false
	DisabledTransition(planned, &paused, now)
	r.state.LEnabled = false
	r.emit("LPause")

	resumed := paused
	resumed.Enabled = true
	DisabledTransition(paused, &resumed, now)
	if !resumed.Enabled {
		t.Fatal("resume did not enable the task")
	}
	r.state.LEnabled = true
	r.emit("LResume")

	wait := NewScheduledDispatchWait(planned, due.due, now, now)
	if err := tracePermission(t, resumed, now, wait); err != nil {
		t.Fatalf("claim permission: %v", err)
	}
	r.state.LPhase = "claimed"
	r.state.LClaimedSet = traceAddInt(r.state.LClaimedSet, 1)
	r.state.LClaimCount = 1
	r.emit("LClaimOccurrence")

	if err := tracePermission(t, resumed, now, wait); err != nil {
		t.Fatalf("fire permission: %v", err)
	}
	r.state.LFiredSet = traceAddInt(r.state.LFiredSet, 1)
	r.state.LFiredCount = 1
	r.emit("LFireOccurrence")

	runOut := ScheduleRun{ID: "run-i-fail", RefID: task.ID, Phase: assistantwire.ScheduleRunning, At: now, Of: now}
	if !runOut.settle(ScheduleRun{Phase: assistantwire.ScheduleSucceeded, SessionID: "s1"}, RunOK, "") ||
		runOut.Phase != assistantwire.ScheduleSucceeded {
		t.Fatalf("pause/resume settle ok phase = %q", runOut.Phase)
	}
	r.state.LPhase = "done"
	r.emit("LSettleOK")
	return r
}

func traceIntervalManualRunFences(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("lifecycle", "interval_manual_run_fences")
	task := traceIntervalTask(base)

	r.state.LClock = 1
	r.emit("LTick")
	now1 := traceSlot(base, 1)
	due, planned := tracePlan(t, task, now1)
	r.state.LOccurrence = 1
	r.state.LPhase = "pending"
	r.state.LLastRun = 1
	r.state.LPlanAnchor = 1
	r.state.LPlanAt = 1
	r.state.LAt = 2
	r.state.LEnabled = true
	r.emit("LPlanDue")

	wait := NewScheduledDispatchWait(planned, due.due, now1, now1)
	r.state.LPhase = "claimed"
	r.state.LClaimedSet = traceAddInt(r.state.LClaimedSet, 1)
	r.state.LClaimCount = 1
	r.emit("LClaimOccurrence")

	r.state.LClock = 2
	r.emit("LTick")
	now2 := traceSlot(base, 2)
	manual := planned
	manual.startManual(now2)
	if manual.Repeat == RepeatInterval && !manual.At.After(now2) {
		manual.advanceInterval(now2)
	}
	if !manual.LastRun.Equal(now2) || !manual.At.Equal(traceSlot(base, 3)) {
		t.Fatalf("manual lastRun=%v at=%v", manual.LastRun, manual.At)
	}
	if err := tracePermission(t, manual, now1, wait); !errors.Is(err, errOccurrenceCancelled) {
		t.Fatalf("manual fenced permission = %v, want errOccurrenceCancelled", err)
	}
	r.state.LLastRun = 2
	r.state.LAt = 3
	r.emit("LManualRun")

	r.state.LPhase = "idle"
	r.emit("LDropStale")
	return r
}

func traceTaskDeletedFences(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("lifecycle", "delete_task_fences")
	task := traceIntervalTask(base)

	r.state.LClock = 1
	r.emit("LTick")
	now1 := traceSlot(base, 1)
	due, planned := tracePlan(t, task, now1)
	r.state.LOccurrence = 1
	r.state.LPhase = "pending"
	r.state.LLastRun = 1
	r.state.LPlanAnchor = 1
	r.state.LPlanAt = 1
	r.state.LAt = 2
	r.state.LEnabled = true
	r.emit("LPlanDue")

	wait := NewScheduledDispatchWait(planned, due.due, now1, now1)
	c, _ := traceNewService(t, planned)
	if ok, err := c.DeleteTask(t.Context(), planned.ID); err != nil || !ok {
		t.Fatalf("DeleteTask = (%v, %v)", ok, err)
	}
	if err := tracePermissionTasks(t, nil, now1, wait); !errors.Is(err, errOccurrenceCancelled) {
		t.Fatalf("deleted permission = %v, want errOccurrenceCancelled", err)
	}
	r.state.LDeleted = true
	r.state.LEnabled = false
	r.state.LPhase = "idle"
	r.emit("LDelete")
	return r
}

// ---------------------------------------------------------------------------
// Retry scenarios
// ---------------------------------------------------------------------------

func traceRunAndRecord(t *testing.T, task Task, due, now time.Time) ScheduleRun {
	t.Helper()
	sess := proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle}
	c, h, base := newTransientHarness(t, task.ID, t.Context(), sess)
	h.models = models.New(fallbackModelsHost{&busyModelsHost{store: base.MemStore(), taskID: task.ID}, base})
	h.setItems(proto.Item{ID: "ok-1", Role: "assistant", Kind: proto.KindText, Text: "All good."})
	c.sched.Tasks = []Task{task}
	got, err := c.RunTask(task, due, now, false, false)
	if err != nil {
		t.Fatalf("RunTask dispatch: %v", err)
	}
	if got.SessionID == "" {
		t.Fatalf("RunTask session = %+v", got)
	}
	if times, _ := h.sendRecords(); len(times) != 1 {
		t.Fatalf("dispatch send count = %d, want 1", len(times))
	}
	run := ScheduleRun{
		ID: "run-retry-done", Kind: task.Kind(), RefID: task.ID, Title: task.Label(),
		Due: due, At: now, Of: now, Status: RunOK, MachineID: "mac", SessionID: got.SessionID,
		Phase: assistantwire.ScheduleSucceeded,
	}
	id := c.RecordRun(run)
	if id == "" {
		t.Fatal("RecordRun did not record the dispatched run")
	}
	c.sched.Mu.Lock()
	recorded := c.sched.Tasks[0].LastStatus
	c.sched.Mu.Unlock()
	if recorded != RunOK {
		t.Fatalf("recorded task status = %q, want ok", recorded)
	}
	return run
}

func traceRetryDone(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("retry", "retry_done")
	r.state.RRepeat = "interval"
	now := base
	task := Task{ID: "retry-task", Title: "Retry", Prompt: "Check", Repeat: RepeatInterval, EveryMinutes: 60, At: base.Add(-time.Minute), Enabled: true}
	fails, until := 0, time.Time{}
	if code := schedulebackoff.Apply(&fails, &until, RunFailed, proto.TurnErrorModelRoute, now); code != proto.TurnErrorModelRoute {
		t.Fatalf("backoff code = %q", code)
	}
	if fails != 1 || !until.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("backoff = (%d, %v)", fails, until)
	}
	task.DeterministicFails, task.FailureBackoffUntil = fails, until
	r.state.RFails = 1
	r.state.RFailures = 1
	r.state.RBackoffUntil = 1
	r.state.RFailClock = 0
	r.state.RRetryState = "pending"
	r.emit("RFailRun")

	gated := &Schedule{Tasks: []Task{task}}
	if before := gated.planDue(base, time.UTC, traceDueChecks()); len(before.due) != 0 || before.changed {
		t.Fatalf("planDue admitted during deterministic backoff: due=%d changed=%v", len(before.due), before.changed)
	}
	now1 := base.Add(5 * time.Minute)
	if schedulebackoff.Active(until, base) != true || schedulebackoff.Active(until, now1) != false {
		t.Fatal("backoff active boundary mismatch")
	}
	r.state.RClock = 1
	r.emit("RTick")

	admit := &Schedule{Tasks: []Task{task}}
	batch := admit.planDue(now1, time.UTC, traceDueChecks())
	if len(batch.due) != 1 || len(batch.tasks) != 1 || !batch.tasks[0].LastRun.Equal(now1) {
		t.Fatalf("post-deadline admission = due%d tasks%d lastRun=%v", len(batch.due), len(batch.tasks), batch.tasks[0].LastRun)
	}
	r.state.RAdmitted = true
	r.state.RAdmittedAt = 1
	r.emit("RAdmitAfterBackoff")

	admittedTask := batch.tasks[0]
	failed := ScheduleRun{ID: "run-f1", RefID: task.ID, At: now, Status: RunFailed, Phase: assistantwire.ScheduleFailed}
	if why := RetryCancelled(admittedTask, true, failed, []ScheduleRun{failed}, now1); why != "" {
		t.Fatalf("retry cancelled after admission: %s", why)
	}
	traceRunAndRecord(t, admittedTask, batch.due[0].due, now1)
	r.state.RRetryState = "done"
	r.state.RRetries = 1
	r.emit("RRetryAttempt")
	return r
}

func traceRetryAdmitSuccess(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("retry", "retry_admit_success")
	r.state.RRepeat = "interval"
	task := Task{ID: "retry-task", Repeat: RepeatInterval, EveryMinutes: 60, At: traceSlot(base, 1), Enabled: true}
	fails, until := 0, time.Time{}
	schedulebackoff.Apply(&fails, &until, RunFailed, proto.TurnErrorModelRoute, base)
	task.DeterministicFails, task.FailureBackoffUntil = fails, until
	r.state.RFails = 1
	r.state.RFailures = 1
	r.state.RBackoffUntil = 1
	r.state.RFailClock = 0
	r.state.RRetryState = "pending"
	r.emit("RFailRun")

	now1 := base.Add(5 * time.Minute)
	if schedulebackoff.Active(until, base) != true || schedulebackoff.Active(until, now1) != false {
		t.Fatal("backoff active boundary mismatch")
	}
	r.state.RClock = 1
	r.emit("RTick")

	next := traceSlot(base, 1)
	if got := schedulebackoff.ClampNext(true, next, until, now1); !got.Equal(next) {
		t.Fatalf("ClampNext = %v, want %v", got, next)
	}
	r.state.RAdmitted = true
	r.state.RAdmittedAt = 1
	r.emit("RAdmitAfterBackoff")

	if code := schedulebackoff.Apply(&fails, &until, RunOK, "", now1); code != "" || fails != 0 || !until.IsZero() {
		t.Fatalf("success reset = (%d, %v, %q)", fails, until, code)
	}
	r.state.RFails = 0
	r.state.RBackoffUntil = 0
	r.state.RFailClock = 0
	r.state.RAdmitted = false
	r.state.RAdmittedAt = 0
	r.state.RRetryState = "none"
	r.state.RLaterRunAt = 0
	r.emit("RSettleOK")
	return r
}

func traceRetryPauseResumeReset(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("retry", "retry_pause_resume_reset")
	r.state.RRepeat = "interval"
	task := Task{ID: "retry-task", Repeat: RepeatInterval, EveryMinutes: 60, At: traceSlot(base, 1), Enabled: true}
	fails, until := 0, time.Time{}
	schedulebackoff.Apply(&fails, &until, RunFailed, proto.TurnErrorModelRoute, base)
	task.DeterministicFails, task.FailureBackoffUntil = fails, until
	r.state.RFails = 1
	r.state.RFailures = 1
	r.state.RBackoffUntil = 1
	r.state.RFailClock = 0
	r.state.RRetryState = "pending"
	r.emit("RFailRun")

	paused := task
	paused.Enabled = false
	DisabledTransition(task, &paused, base)
	if paused.Enabled || paused.DisabledAt.IsZero() {
		t.Fatalf("retry pause enabled=%v disabledAt=%v", paused.Enabled, paused.DisabledAt)
	}
	failed := ScheduleRun{ID: "run-f1", RefID: task.ID, At: base, Status: RunFailed, Phase: assistantwire.ScheduleFailed}
	if why := RetryCancelled(paused, true, failed, []ScheduleRun{failed}, base); why != "switched off" {
		t.Fatalf("paused retry reason = %q", why)
	}
	r.state.REnabled = false
	r.emit("RPause")

	resumed := paused
	resumed.Enabled = true
	DisabledTransition(paused, &resumed, base)
	if !resumed.Enabled || resumed.DeterministicFails != 0 || !resumed.FailureBackoffUntil.IsZero() {
		t.Fatalf("retry resume enabled=%v fails=%d until=%v", resumed.Enabled, resumed.DeterministicFails, resumed.FailureBackoffUntil)
	}
	if why := RetryCancelled(resumed, true, failed, []ScheduleRun{failed}, base); why != "" {
		t.Fatalf("resumed retry reason = %q", why)
	}
	r.state.REnabled = true
	r.state.RFails = 0
	r.state.RBackoffUntil = 0
	r.state.RFailClock = 0
	r.state.RAdmitted = false
	r.state.RAdmittedAt = 0
	r.emit("RResume")
	return r
}

func traceRetryRearmCancel(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorderWith("retry", "retry_rearm_cancel", func(s *scheduleTraceState) {
		s.RRepeat = "once"
	})
	old := Task{ID: "retry-once", Repeat: RepeatOnce, Title: "Once", Prompt: "Check", At: traceSlot(base, 1), Enabled: true}
	fails, until := 0, time.Time{}
	schedulebackoff.Apply(&fails, &until, RunFailed, proto.TurnErrorModelRoute, base)
	old.DeterministicFails, old.FailureBackoffUntil = fails, until
	r.state.RFails = 1
	r.state.RFailures = 1
	r.state.RBackoffUntil = 1
	r.state.RFailClock = 0
	r.state.RRetryState = "pending"
	r.state.REnabled = false
	r.emit("RFailRun")

	consumed := old
	consumed.Enabled = false
	in := consumed
	in.Enabled = true
	in.At = traceSlot(base, 2)
	rearmed := editTask(consumed, in, base)
	if !rearmed.Enabled || !rearmed.At.Equal(traceSlot(base, 2)) || rearmed.DeterministicFails != 0 || !rearmed.FailureBackoffUntil.IsZero() {
		t.Fatalf("retry rearm = %+v", rearmed)
	}
	r.state.REnabled = true
	r.state.RFails = 0
	r.state.RBackoffUntil = 0
	r.state.RFailClock = 0
	r.state.RAdmitted = false
	r.state.RAdmittedAt = 0
	r.emit("RReArmOnce")

	failed := ScheduleRun{ID: "run-rf1", RefID: old.ID, At: base, Status: RunFailed, Phase: assistantwire.ScheduleFailed}
	if why := RetryCancelled(rearmed, true, failed, []ScheduleRun{failed}, base); why == "" {
		t.Fatal("re-armed one-off retry was not cancelled")
	}
	r.state.RRetryState = "cancelled"
	r.emit("RCancelRetry")
	return r
}

func traceRetryDeleteCancel(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorderWith("retry", "retry_delete_cancel", func(s *scheduleTraceState) {
		s.RRepeat = "once"
	})
	task := Task{ID: "retry-once", Repeat: RepeatOnce, Title: "Once", Prompt: "Check", At: traceSlot(base, 1), Enabled: true}
	fails, until := 0, time.Time{}
	schedulebackoff.Apply(&fails, &until, RunFailed, proto.TurnErrorModelRoute, base)
	r.state.RFails = 1
	r.state.RFailures = 1
	r.state.RBackoffUntil = 1
	r.state.RFailClock = 0
	r.state.RRetryState = "pending"
	r.state.REnabled = false
	r.emit("RFailRun")

	c, _ := traceNewService(t, task)
	if ok, err := c.DeleteTask(t.Context(), task.ID); err != nil || !ok {
		t.Fatalf("DeleteTask = (%v, %v)", ok, err)
	}
	r.state.RDeleted = true
	r.state.REnabled = false
	r.emit("RDelete")

	failed := ScheduleRun{ID: "run-rf1", RefID: task.ID, At: base, Status: RunFailed, Phase: assistantwire.ScheduleFailed}
	if why := RetryCancelled(Task{}, false, failed, []ScheduleRun{failed}, base); why != "deleted" {
		t.Fatalf("deleted retry reason = %q", why)
	}
	r.state.RRetryState = "cancelled"
	r.emit("RCancelRetry")
	return r
}

func traceRetryLaterRunCancel(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("retry", "retry_later_run_cancel")
	r.state.RRepeat = "interval"
	task := Task{ID: "retry-task", Repeat: RepeatInterval, EveryMinutes: 60, At: traceSlot(base, 1), Enabled: true}
	fails, until := 0, time.Time{}
	schedulebackoff.Apply(&fails, &until, RunFailed, proto.TurnErrorModelRoute, base)
	r.state.RFails = 1
	r.state.RFailures = 1
	r.state.RBackoffUntil = 1
	r.state.RFailClock = 0
	r.state.RRetryState = "pending"
	r.emit("RFailRun")

	now1 := base.Add(5 * time.Minute)
	r.state.RClock = 1
	r.emit("RTick")

	failed := ScheduleRun{ID: "run-f1", RefID: task.ID, At: base, Status: RunFailed, Phase: assistantwire.ScheduleFailed}
	later := ScheduleRun{ID: "run-f2", RefID: task.ID, At: now1, Status: RunOK, SessionID: "s1", Phase: assistantwire.ScheduleSucceeded}
	if why := RetryCancelled(task, true, failed, []ScheduleRun{failed, later}, now1); why != "run again" {
		t.Fatalf("later run retry reason = %q", why)
	}
	r.state.RLaterRunAt = 1
	r.state.RLaterEvidence = "session"
	r.state.RLaterProven = true
	r.emit("RLaterRun")

	r.state.RRetryState = "cancelled"
	r.emit("RCancelRetry")
	return r
}

func traceRetryLaterSkippedDone(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("retry", "retry_later_skipped_done")
	r.state.RRepeat = "interval"
	task := Task{ID: "retry-task", Title: "Retry", Prompt: "Check", Repeat: RepeatInterval, EveryMinutes: 60, At: base.Add(-time.Minute), Enabled: true}
	fails, until := 0, time.Time{}
	schedulebackoff.Apply(&fails, &until, RunFailed, proto.TurnErrorModelRoute, base)
	task.DeterministicFails, task.FailureBackoffUntil = fails, until
	r.state.RFails = 1
	r.state.RFailures = 1
	r.state.RBackoffUntil = 1
	r.state.RFailClock = 0
	r.state.RRetryState = "pending"
	r.emit("RFailRun")

	now1 := base.Add(5 * time.Minute)
	r.state.RClock = 1
	r.emit("RTick")
	batch := (&Schedule{Tasks: []Task{task}}).planDue(now1, time.UTC, traceDueChecks())
	if len(batch.due) != 1 || len(batch.tasks) != 1 {
		t.Fatalf("admission = due%d tasks%d", len(batch.due), len(batch.tasks))
	}
	admitted := batch.tasks[0]
	r.state.RAdmitted = true
	r.state.RAdmittedAt = 1
	r.emit("RAdmitAfterBackoff")

	failed := ScheduleRun{ID: "run-f1", RefID: task.ID, At: base, Status: RunFailed, Phase: assistantwire.ScheduleFailed}
	later := ScheduleRun{ID: "run-f2", RefID: task.ID, At: now1, Status: RunSkipped, SessionID: "s1", Phase: assistantwire.ScheduleSkipped}
	if why := RetryCancelled(admitted, true, failed, []ScheduleRun{failed, later}, now1); why != "" {
		t.Fatalf("skipped later run should not cancel retry: %q", why)
	}
	r.state.RLaterRunAt = 1
	r.state.RLaterEvidence = "skipped"
	r.emit("RLaterRun")

	if why := RetryCancelled(admitted, true, failed, []ScheduleRun{failed, later}, now1); why != "" {
		t.Fatalf("skipped later run retry attempt rejected: %q", why)
	}
	traceRunAndRecord(t, admitted, batch.due[0].due, now1)
	r.state.RRetryState = "done"
	r.state.RRetries = 1
	r.emit("RRetryAttempt")
	return r
}

func traceRetryLaterUnprovenDone(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("retry", "retry_later_unproven_done")
	r.state.RRepeat = "interval"
	task := Task{ID: "retry-task", Title: "Retry", Prompt: "Check", Repeat: RepeatInterval, EveryMinutes: 60, At: base.Add(-time.Minute), Enabled: true}
	fails, until := 0, time.Time{}
	schedulebackoff.Apply(&fails, &until, RunFailed, proto.TurnErrorModelRoute, base)
	task.DeterministicFails, task.FailureBackoffUntil = fails, until
	r.state.RFails = 1
	r.state.RFailures = 1
	r.state.RBackoffUntil = 1
	r.state.RFailClock = 0
	r.state.RRetryState = "pending"
	r.emit("RFailRun")

	now1 := base.Add(5 * time.Minute)
	r.state.RClock = 1
	r.emit("RTick")
	batch := (&Schedule{Tasks: []Task{task}}).planDue(now1, time.UTC, traceDueChecks())
	if len(batch.due) != 1 || len(batch.tasks) != 1 {
		t.Fatalf("admission = due%d tasks%d", len(batch.due), len(batch.tasks))
	}
	admitted := batch.tasks[0]
	r.state.RAdmitted = true
	r.state.RAdmittedAt = 1
	r.emit("RAdmitAfterBackoff")

	failed := ScheduleRun{ID: "run-f1", RefID: task.ID, At: base, Status: RunFailed, Phase: assistantwire.ScheduleFailed}
	later := ScheduleRun{ID: "run-f2", RefID: task.ID, At: now1, Status: RunFailed, Phase: assistantwire.ScheduleFailed}
	if why := RetryCancelled(admitted, true, failed, []ScheduleRun{failed, later}, now1); why != "" {
		t.Fatalf("unproven later run should not cancel retry: %q", why)
	}
	r.state.RLaterRunAt = 1
	r.state.RLaterEvidence = "unproven"
	r.emit("RLaterRun")

	if why := RetryCancelled(admitted, true, failed, []ScheduleRun{failed, later}, now1); why != "" {
		t.Fatalf("unproven later run retry attempt rejected: %q", why)
	}
	traceRunAndRecord(t, admitted, batch.due[0].due, now1)
	r.state.RRetryState = "done"
	r.state.RRetries = 1
	r.emit("RRetryAttempt")
	return r
}

func traceScheduledRunRetryCancelled(task Task, found bool, failed ScheduleRun, runs []ScheduleRun, now time.Time) string {
	projected := make([]scheduledrun.RetryRun, len(runs))
	for i, run := range runs {
		projected[i] = scheduledrun.NewRetryRun(run.RefID, run.At, run.Status, run.SessionID, run.DeliveryUnknown)
	}
	return scheduledrun.RetryCancelled(
		scheduledrun.NewRetryTask(task.ID, task.At, task.Enabled, task.Repeat == RepeatOnce), found,
		scheduledrun.NewRetryRun(failed.RefID, failed.At, failed.Status, failed.SessionID, failed.DeliveryUnknown),
		projected, now)
}

func traceRetryLaterOverwriteCancel(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("retry", "retry_later_overwrite_cancel")
	r.state.RRepeat = "interval"
	task := Task{ID: "retry-task", Repeat: RepeatInterval, EveryMinutes: 60, At: traceSlot(base, 1), Enabled: true}
	fails, until := 0, time.Time{}
	schedulebackoff.Apply(&fails, &until, RunFailed, proto.TurnErrorModelRoute, base)
	r.state.RFails = 1
	r.state.RFailures = 1
	r.state.RBackoffUntil = 1
	r.state.RFailClock = 0
	r.state.RRetryState = "pending"
	r.emit("RFailRun")

	now1 := base.Add(5 * time.Minute)
	r.state.RClock = 1
	r.emit("RTick")

	failed := ScheduleRun{ID: "run-f1", RefID: task.ID, At: base, Status: RunFailed, Phase: assistantwire.ScheduleFailed}
	laterSession := ScheduleRun{ID: "run-f2", RefID: task.ID, At: now1, Status: RunOK, SessionID: "s1", Phase: assistantwire.ScheduleSucceeded}
	if why := traceScheduledRunRetryCancelled(task, true, failed, []ScheduleRun{failed, laterSession}, now1); why != "run again" {
		t.Fatalf("scheduledrun newer session reason = %q, want run again", why)
	}
	r.state.RLaterRunAt = 1
	r.state.RLaterEvidence = "session"
	r.state.RLaterProven = true
	r.emit("RLaterRun")

	laterSkipped := ScheduleRun{ID: "run-f3", RefID: task.ID, At: now1, Status: RunSkipped, SessionID: "s1", Phase: assistantwire.ScheduleSkipped}
	if why := traceScheduledRunRetryCancelled(task, true, failed, []ScheduleRun{failed, laterSession, laterSkipped}, now1); why != "run again" {
		t.Fatalf("scheduledrun overwritten proof reason = %q, want run again", why)
	}
	r.state.RLaterEvidence = "skipped"
	r.emit("RLaterRun")

	r.state.RRetryState = "cancelled"
	r.emit("RCancelRetry")
	return r
}

func traceRetryLaterDeliveryCancel(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("retry", "retry_later_delivery_cancel")
	r.state.RRepeat = "interval"
	task := Task{ID: "retry-task", Title: "Retry", Prompt: "Check", Repeat: RepeatInterval, EveryMinutes: 60, At: traceSlot(base, 1), Enabled: true}
	fails, until := 0, time.Time{}
	schedulebackoff.Apply(&fails, &until, RunFailed, proto.TurnErrorModelRoute, base)
	r.state.RFails = 1
	r.state.RFailures = 1
	r.state.RBackoffUntil = 1
	r.state.RFailClock = 0
	r.state.RRetryState = "pending"
	r.emit("RFailRun")

	now1 := base.Add(5 * time.Minute)
	r.state.RClock = 1
	r.emit("RTick")

	failed := ScheduleRun{ID: "run-f1", RefID: task.ID, At: base, Status: RunFailed, Phase: assistantwire.ScheduleFailed}
	later := ScheduleRun{ID: "run-f2", RefID: task.ID, At: now1, Status: RunFailed, DeliveryUnknown: true, Phase: assistantwire.ScheduleUnconfirmed}
	if why := RetryCancelled(task, true, failed, []ScheduleRun{failed, later}, now1); why != "run again" {
		t.Fatalf("delivery-unknown later run retry reason = %q", why)
	}
	r.state.RLaterRunAt = 1
	r.state.RLaterEvidence = "delivery_unknown"
	r.state.RLaterProven = true
	r.emit("RLaterRun")

	r.state.RRetryState = "cancelled"
	r.emit("RCancelRetry")
	return r
}

// ---------------------------------------------------------------------------
// CAS scenarios
// ---------------------------------------------------------------------------

type traceAdmissionStore struct {
	tasksRev int64
	waitsRev int64
	tasks    []Task
	waits    DelayedWaitDoc
	saves    int
}

func (s *traceAdmissionStore) SettingWithRevision(_ context.Context, key string, out any) (int64, bool, error) {
	switch key {
	case TasksKey:
		if ptr, ok := out.(*[]Task); ok {
			*ptr = cloneTasks(s.tasks)
		}
		return s.tasksRev, true, nil
	case DelayedWaitsKey:
		if ptr, ok := out.(*DelayedWaitDoc); ok {
			*ptr = s.waits
		}
		return s.waitsRev, true, nil
	}
	return 0, false, nil
}

func (s *traceAdmissionStore) CompareSettingsRevisions(_ context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if s.tasksRev != expected[TasksKey] {
		return nil, false, nil
	}
	if want, ok := expected[DelayedWaitsKey]; ok && s.waitsRev != want {
		return nil, false, nil
	}
	for key, value := range values {
		switch key {
		case TasksKey:
			if tasks, ok := value.([]Task); ok {
				s.tasks = cloneTasks(tasks)
			}
			s.tasksRev++
		case RunsKey:
			s.tasksRev++
		case DelayedWaitsKey:
			if doc, ok := value.(DelayedWaitDoc); ok {
				s.waits = doc
			}
			s.waitsRev++
		}
	}
	s.saves++
	return map[string]int64{TasksKey: s.tasksRev, DelayedWaitsKey: s.waitsRev, RunsKey: s.tasksRev}, true, nil
}

func traceCASStaleReplay(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("cas", "cas_stale_replay")
	baseTask := Task{ID: "cas-task", Title: "v1", Prompt: "Check", Repeat: RepeatInterval, EveryMinutes: 60, At: traceSlot(base, 1), Enabled: true}
	ctx := t.Context()
	st := newCASTestStore()
	if err := st.PutSetting(ctx, TasksKey, []Task{baseTask}); err != nil {
		t.Fatal(err)
	}
	var seed []Task
	rev, ok, err := st.SettingWithRevision(ctx, TasksKey, &seed)
	if err != nil || !ok || len(seed) != 1 {
		t.Fatalf("seed reload = (%d, %v, %v)", rev, ok, err)
	}

	in := baseTask
	in.Title = "v2"
	editedTask := editTask(baseTask, in, base)
	newRev, saved, err := st.CompareSettingRevision(ctx, TasksKey, rev, []Task{editedTask})
	if err != nil || !saved || newRev != rev+1 {
		t.Fatalf("concurrent title edit = (%d, %v, %v) base rev %d", newRev, saved, err, rev)
	}
	r.state.CStoreTitle = "v2"
	r.state.CTitleEdited = true
	r.state.CStoreRev = 1
	r.state.CWrites = 1
	r.emit("CConcurrentTitleEdit")

	target := baseTask
	target.LastStatus, target.LastPhase = RunOK, assistantwire.ScheduleSucceeded
	r.state.CTargetStatus = "ok"
	r.emit("CStageStatus")

	if _, saved, err := st.CompareSettingRevision(ctx, TasksKey, rev, []Task{target}); err != nil || saved {
		t.Fatalf("stale writer revision unexpectedly saved: saved=%v err=%v", saved, err)
	}
	var fresh []Task
	freshRev, ok, err := st.SettingWithRevision(ctx, TasksKey, &fresh)
	if err != nil || !ok || freshRev != newRev || len(fresh) != 1 || fresh[0].Title != "v2" {
		t.Fatalf("fresh reload = (%d, %v, %v, %+v)", freshRev, ok, err, fresh)
	}
	merged := mergeTasksDelta([]Task{baseTask}, []Task{target}, fresh)
	if len(merged) != 1 || merged[0].Title != "v2" || merged[0].LastStatus != RunOK {
		t.Fatalf("mergeTasksDelta = %+v", merged)
	}
	newRev, saved, err = st.CompareSettingRevision(ctx, TasksKey, freshRev, merged)
	if err != nil || !saved || newRev != freshRev+1 {
		t.Fatalf("replay commit = (%d, %v, %v) fresh rev %d", newRev, saved, err, freshRev)
	}
	var stored []Task
	if _, ok, err := st.SettingWithRevision(ctx, TasksKey, &stored); err != nil || !ok || len(stored) != 1 || stored[0].Title != "v2" || stored[0].LastStatus != RunOK {
		t.Fatalf("stored replay = (%+v, %v)", stored, err)
	}
	r.state.CStoreTitle = "v2"
	r.state.CStoreStatus = "ok"
	r.state.CStoreRev = 2
	r.state.CWrites = 2
	r.state.CWriterRev = 2
	r.state.CBaseTitle = "v2"
	r.state.CBaseStatus = "ok"
	r.state.CTargetStatus = "none"
	r.state.CStaleMerges = 1
	r.emit("CStaleReplay")
	return r
}

func traceCASLoadReplay(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("cas", "cas_load_direct_commit")
	baseTask := Task{ID: "cas-task", Title: "v1", Prompt: "Check", Repeat: RepeatInterval, EveryMinutes: 60, At: traceSlot(base, 1), Enabled: true}
	edited := baseTask
	edited.Title = "v2"

	// Real concurrent edit via editTask and a revision-checked store write.
	st := newCASTestStore()
	ctx := t.Context()
	if err := st.PutSetting(ctx, TasksKey, []Task{baseTask}); err != nil {
		t.Fatal(err)
	}
	var seeded []Task
	rev, ok, err := st.SettingWithRevision(ctx, TasksKey, &seeded)
	if err != nil || !ok || len(seeded) != 1 {
		t.Fatalf("seed reload = (%d, %v, %v, %+v)", rev, ok, err, seeded)
	}
	in := baseTask
	in.Title = "v2"
	edited = editTask(baseTask, in, base)
	newRev, saved, err := st.CompareSettingRevision(ctx, TasksKey, rev, []Task{edited})
	if err != nil || !saved || newRev != rev+1 {
		t.Fatalf("concurrent edit cas = (%d, %v, %v), base rev %d", newRev, saved, err, rev)
	}
	r.state.CStoreTitle = "v2"
	r.state.CTitleEdited = true
	r.state.CStoreRev = 1
	r.state.CWrites = 1
	r.emit("CConcurrentTitleEdit")

	var fresh []Task
	freshRev, ok, err := st.SettingWithRevision(ctx, TasksKey, &fresh)
	if err != nil || !ok || freshRev != rev+1 || len(fresh) != 1 || fresh[0].Title != "v2" {
		t.Fatalf("reload fresh = (%d, %v, %v, %+v)", freshRev, ok, err, fresh)
	}
	r.state.CWriterRev = 1
	r.state.CBaseTitle = "v2"
	r.state.CBaseStatus = "none"
	r.state.CTargetStatus = "none"
	r.emit("CLoadWriter")

	target := fresh[0]
	target.LastStatus, target.LastPhase = RunOK, assistantwire.ScheduleSucceeded
	if got := mergeTasksDelta(fresh, []Task{target}, fresh); len(got) != 1 || got[0].LastStatus != RunOK || got[0].Title != "v2" {
		t.Fatalf("fresh merge = %+v", got)
	}
	r.state.CTargetStatus = "ok"
	r.emit("CStageStatus")

	targetSaved := mergeTasksDelta(fresh, []Task{target}, fresh)
	newRev, saved, err = st.CompareSettingRevision(ctx, TasksKey, freshRev, targetSaved)
	if err != nil || !saved || newRev != freshRev+1 {
		t.Fatalf("direct commit cas = (%d, %v, %v)", newRev, saved, err)
	}
	r.state.CStoreTitle = "v2"
	r.state.CStoreStatus = "ok"
	r.state.CStoreRev = 2
	r.state.CWrites = 2
	r.state.CWriterRev = 2
	r.state.CBaseStatus = "ok"
	r.state.CTargetStatus = "none"
	r.emit("CDirectCommit")
	return r
}

func traceCASStaleVerifyReload(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("cas", "cas_stale_verify_reload")
	task := Task{ID: "cas-task", Title: "v2", Prompt: "Check", Repeat: RepeatInterval, EveryMinutes: 60, At: traceSlot(base, 1), Enabled: true}
	r.state.CStoreTitle = "v2"
	r.state.CTitleEdited = true
	r.state.CStoreRev = 1
	r.state.CWrites = 1
	r.emit("CConcurrentTitleEdit")

	store := &traceAdmissionStore{tasksRev: 1, waitsRev: 1, tasks: []Task{task}}
	sc := &Schedule{Tasks: []Task{{ID: "cas-task", Title: "v1", Prompt: "Check", Repeat: RepeatInterval, EveryMinutes: 60, At: traceSlot(base, 1), Enabled: true}}, Loaded: true}
	err := sc.commitDue(t.Context(), store, dueBatch{tasks: sc.Tasks}, nil)
	if !errors.Is(err, ErrScheduleCASConflict) || sc.Loaded {
		t.Fatalf("stale commitDue = (%v, loaded=%v)", err, sc.Loaded)
	}
	r.state.CLoaded = false
	r.state.CStaleRejects = 1
	r.emit("CVerifyStale")

	var fresh []Task
	rev, ok, err := store.SettingWithRevision(t.Context(), TasksKey, &fresh)
	if err != nil || !ok || rev != 1 || len(fresh) != 1 || fresh[0].Title != "v2" {
		t.Fatalf("reload fresh = (%d, %v, %v, %+v)", rev, ok, err, fresh)
	}
	r.state.CLoaded = true
	r.state.CWriterRev = 1
	r.state.CBaseTitle = "v2"
	r.state.CBaseStatus = "none"
	r.state.CTargetStatus = "none"
	r.emit("CReload")
	return r
}

// ---------------------------------------------------------------------------
// Settle scenarios
// ---------------------------------------------------------------------------

func traceSettleSuccess(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("settle", "settle_success")
	cur := ScheduleRun{ID: "run-s1", RefID: "settle-task", Phase: assistantwire.ScheduleAccepted, At: base}
	if !cur.settle(ScheduleRun{Phase: assistantwire.ScheduleRunning}, "", "") || cur.Phase != assistantwire.ScheduleRunning {
		t.Fatalf("running settle phase = %q", cur.Phase)
	}
	r.state.SPhase = "running"
	r.emit("SProgressRunning")

	if !cur.settle(ScheduleRun{Phase: assistantwire.ScheduleUnconfirmed}, "", "") || cur.Phase != assistantwire.ScheduleUnconfirmed {
		t.Fatalf("unconfirmed settle phase = %q", cur.Phase)
	}
	r.state.SPhase = "unconfirmed"
	r.emit("SMarkUnconfirmed")

	if !cur.settle(ScheduleRun{Phase: assistantwire.ScheduleSucceeded, Summary: "done"}, RunOK, "") || cur.Phase != assistantwire.ScheduleSucceeded {
		t.Fatalf("success settle phase = %q", cur.Phase)
	}
	r.state.SPhase = "succeeded"
	r.state.SSeen = traceAddString(r.state.SSeen, "succeeded")
	r.emit("SFinishSuccess")

	if cur.settle(ScheduleRun{Phase: assistantwire.ScheduleRunning}, "", "") || cur.Phase != assistantwire.ScheduleSucceeded {
		t.Fatal("late running progress overwrote the confirmed success")
	}
	if !phaseOvertaken(assistantwire.ScheduleAccepted, assistantwire.ScheduleRunning, assistantwire.ScheduleFailed) {
		t.Fatal("phaseOvertaken refused the confirmed failure")
	}
	if phaseOvertaken(assistantwire.ScheduleAccepted, assistantwire.ScheduleFailed, assistantwire.ScheduleRunning) {
		t.Fatal("phaseOvertaken accepted stale running progress")
	}
	mergedRuns := mergeRunsDelta(
		[]ScheduleRun{{ID: "run-s1", RefID: "settle-task", Phase: assistantwire.ScheduleAccepted, Status: RunOK}},
		[]ScheduleRun{{ID: "run-s1", RefID: "settle-task", Phase: assistantwire.ScheduleFailed, Status: RunFailed}},
		[]ScheduleRun{{ID: "run-s1", RefID: "settle-task", Phase: assistantwire.ScheduleRunning, Status: RunOK}},
		nil,
	)
	if len(mergedRuns) != 1 || mergedRuns[0].Phase != assistantwire.ScheduleFailed {
		t.Fatalf("mergeRunsDelta confirmed = %+v", mergedRuns)
	}
	return r
}

func traceSettleFailure(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("settle", "settle_failure")
	cur := ScheduleRun{ID: "run-s2", RefID: "settle-task", Phase: assistantwire.ScheduleAccepted, At: base}
	if !cur.settle(ScheduleRun{Phase: assistantwire.ScheduleRunning}, RunFailed, "boom") || cur.Phase != assistantwire.ScheduleFailed {
		t.Fatalf("failure settle phase = %q", cur.Phase)
	}
	if cur.Status != RunFailed || cur.Error != "boom" {
		t.Fatalf("failure fields = (%q, %q)", cur.Status, cur.Error)
	}
	r.state.SPhase = "failed"
	r.state.SSeen = traceAddString(r.state.SSeen, "failed")
	r.emit("SFinishFailure")
	return r
}

func traceSettleSkip(t *testing.T, base time.Time) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("settle", "settle_skip")
	cur := ScheduleRun{ID: "run-s3", RefID: "settle-task", Phase: assistantwire.ScheduleAccepted, At: base}
	if !cur.settle(ScheduleRun{}, RunSkipped, i18n.T(i18n.En, "assistant-schedule.until")) ||
		cur.Phase != assistantwire.ScheduleSkipped {
		t.Fatalf("skip settle phase = %q", cur.Phase)
	}
	if cur.Status != RunSkipped {
		t.Fatalf("skip status = %q", cur.Status)
	}
	r.state.SPhase = "skipped"
	r.state.SSeen = traceAddString(r.state.SSeen, "skipped")
	r.emit("SSkipRun")
	return r
}

// ---------------------------------------------------------------------------
// Calendar scenarios
// ---------------------------------------------------------------------------

func traceCalendarSpringDaily(t *testing.T) *scheduleTraceRecorder {
	r := newScheduleTraceRecorderWith("calendar", "calendar_spring_daily", func(s *scheduleTraceState) {
		s.KZone = "America/New_York"
		s.KMode = "spring"
		s.KRule = "daily"
	})
	loc := mustZone(t, "America/New_York")
	after := time.Date(2026, 3, 8, 0, 0, 0, 0, loc)
	task := Task{ID: "spring-daily", Title: "Spring", Prompt: "Check", Repeat: RepeatDaily, Time: "02:30", Enabled: true, ArmedAt: after}
	first := task.Next(after, loc)
	if !first.Equal(time.Date(2026, 3, 8, 7, 30, 0, 0, time.UTC)) {
		t.Fatalf("spring daily first = %v", first)
	}
	if got := first.In(loc); got.Hour() != 3 || got.Minute() != 30 {
		t.Fatalf("spring daily shifted wall = %v", got)
	}
	firstDue, due := task.CalendarDue(first.Add(time.Minute), loc)
	if !firstDue.Equal(first) || !due.Equal(first) {
		t.Fatalf("CalendarDue = (%v, %v), want %v", firstDue, due, first)
	}
	plannedDue, plannedTask := tracePlanLoc(t, task, first.Add(time.Minute), loc)
	if !plannedDue.due.Equal(first) || !plannedTask.LastRun.Equal(first.Add(time.Minute)) {
		t.Fatalf("planned due = %v lastRun = %v, want %v", plannedDue.due, plannedTask.LastRun, first)
	}

	r.state.KLastFire = 1
	r.state.KNextFire = 2
	r.state.KFireCount = 1
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 1)
	r.state.KFiredDays = traceAddInt(r.state.KFiredDays, 0)
	r.emit("KFireDaily")

	second := task.Next(first, loc)
	if !second.Equal(time.Date(2026, 3, 9, 6, 30, 0, 0, time.UTC)) || !second.After(first) {
		t.Fatalf("spring daily second = %v", second)
	}
	r.state.KLastFire = 2
	r.state.KNextFire = 3
	r.state.KFireCount = 2
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 2)
	r.state.KFiredDays = traceAddInt(r.state.KFiredDays, 1)
	r.emit("KFireDaily")

	third := task.Next(second, loc)
	if !third.Equal(time.Date(2026, 3, 10, 6, 30, 0, 0, time.UTC)) || !third.After(second) {
		t.Fatalf("spring daily third = %v", third)
	}
	r.state.KLastFire = 3
	r.state.KNextFire = 0
	r.state.KFireCount = 3
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 3)
	r.state.KFiredDays = traceAddInt(r.state.KFiredDays, 2)
	r.emit("KFireDaily")
	return r
}

func traceCalendarFallDaily(t *testing.T) *scheduleTraceRecorder {
	r := newScheduleTraceRecorderWith("calendar", "calendar_fall_daily", func(s *scheduleTraceState) {
		s.KZone = "America/New_York"
		s.KMode = "fall"
		s.KRule = "daily"
	})
	loc := mustZone(t, "America/New_York")
	after := time.Date(2026, 11, 1, 0, 0, 0, 0, loc)
	task := Task{ID: "fall-daily", Title: "Fall", Prompt: "Check", Repeat: RepeatDaily, Time: "01:30", Enabled: true, ArmedAt: after}
	first := task.Next(after, loc)
	if !first.Equal(time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)) {
		t.Fatalf("fall daily first = %v", first)
	}
	r.state.KLastFire = 1
	r.state.KNextFire = 2
	r.state.KFireCount = 1
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 1)
	r.state.KFiredDays = traceAddInt(r.state.KFiredDays, 0)
	r.emit("KFireDaily")

	second := task.Next(first, loc)
	if !second.Equal(time.Date(2026, 11, 2, 6, 30, 0, 0, time.UTC)) {
		t.Fatalf("fall daily second = %v", second)
	}
	r.state.KLastFire = 2
	r.state.KNextFire = 3
	r.state.KFireCount = 2
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 2)
	r.state.KFiredDays = traceAddInt(r.state.KFiredDays, 1)
	r.emit("KFireDaily")

	third := task.Next(second, loc)
	if !third.Equal(time.Date(2026, 11, 3, 6, 30, 0, 0, time.UTC)) {
		t.Fatalf("fall daily third = %v", third)
	}
	r.state.KLastFire = 3
	r.state.KNextFire = 0
	r.state.KFireCount = 3
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 3)
	r.state.KFiredDays = traceAddInt(r.state.KFiredDays, 2)
	r.emit("KFireDaily")
	return r
}

func traceCalendarSpringCron(t *testing.T) *scheduleTraceRecorder {
	r := newScheduleTraceRecorderWith("calendar", "calendar_spring_cron", func(s *scheduleTraceState) {
		s.KZone = "America/New_York"
		s.KMode = "spring"
		s.KRule = "cron30"
	})
	loc := mustZone(t, "America/New_York")
	after := time.Date(2026, 3, 8, 6, 30, 0, 0, time.UTC)
	task := Task{ID: "spring-cron", Title: "Spring cron", Prompt: "Check", Repeat: RepeatCron, Cron: "*/30 * * * *", Enabled: true}
	first := task.Next(after, loc)
	second := task.Next(first, loc)
	third := task.Next(second, loc)
	want := []time.Time{
		time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 8, 7, 30, 0, 0, time.UTC),
		time.Date(2026, 3, 8, 8, 0, 0, 0, time.UTC),
	}
	got := []time.Time{first, second, third}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Fatalf("spring cron run %d = %v, want %v", i, got[i], want[i])
		}
	}
	for i := 1; i < len(got); i++ {
		if !got[i].After(got[i-1]) {
			t.Fatalf("spring cron not increasing: %v", got)
		}
	}
	r.state.KLastFire = 1
	r.state.KNextFire = 2
	r.state.KFireCount = 1
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 1)
	r.state.KFiredDays = traceAddInt(r.state.KFiredDays, 0)
	r.emit("KFireCron30")

	r.state.KLastFire = 2
	r.state.KNextFire = 3
	r.state.KFireCount = 2
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 2)
	r.emit("KFireCron30")

	r.state.KLastFire = 3
	r.state.KNextFire = 0
	r.state.KFireCount = 3
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 3)
	r.emit("KFireCron30")
	return r
}

func traceCalendarFallCron(t *testing.T) *scheduleTraceRecorder {
	r := newScheduleTraceRecorderWith("calendar", "calendar_fall_cron", func(s *scheduleTraceState) {
		s.KZone = "America/New_York"
		s.KMode = "fall"
		s.KRule = "cron30"
	})
	loc := mustZone(t, "America/New_York")
	after := time.Date(2026, 11, 1, 4, 45, 0, 0, time.UTC)
	task := Task{ID: "fall-cron", Title: "Fall cron", Prompt: "Check", Repeat: RepeatCron, Cron: "*/30 * * * *", Enabled: true}
	first := task.Next(after, loc)
	second := task.Next(first, loc)
	third := task.Next(second, loc)
	want := []time.Time{
		time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC),
		time.Date(2026, 11, 1, 7, 0, 0, 0, time.UTC),
	}
	got := []time.Time{first, second, third}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Fatalf("fall cron run %d = %v, want %v", i, got[i], want[i])
		}
	}
	r.state.KLastFire = 1
	r.state.KNextFire = 2
	r.state.KFireCount = 1
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 1)
	r.state.KFiredDays = traceAddInt(r.state.KFiredDays, 0)
	r.emit("KFireCron30")

	r.state.KLastFire = 2
	r.state.KNextFire = 3
	r.state.KFireCount = 2
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 2)
	r.emit("KFireCron30")

	r.state.KLastFire = 3
	r.state.KNextFire = 0
	r.state.KFireCount = 3
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 3)
	r.emit("KFireCron30")
	return r
}

func traceCalendarPlainDaily(t *testing.T) *scheduleTraceRecorder {
	r := newScheduleTraceRecorder("calendar", "calendar_plain_daily")
	loc := time.UTC
	after := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	task := Task{ID: "plain-daily", Title: "Plain", Prompt: "Check", Repeat: RepeatDaily, Time: "09:00", Enabled: true, ArmedAt: after}
	first := task.Next(after, loc)
	second := task.Next(first, loc)
	third := task.Next(second, loc)
	fourth := task.Next(third, loc)
	want := []time.Time{
		time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC),
	}
	got := []time.Time{first, second, third, fourth}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Fatalf("plain daily run %d = %v, want %v", i, got[i], want[i])
		}
	}
	r.state.KLastFire = 1
	r.state.KNextFire = 2
	r.state.KFireCount = 1
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 1)
	r.state.KFiredDays = traceAddInt(r.state.KFiredDays, 0)
	r.emit("KFireDaily")

	r.state.KLastFire = 2
	r.state.KNextFire = 3
	r.state.KFireCount = 2
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 2)
	r.state.KFiredDays = traceAddInt(r.state.KFiredDays, 1)
	r.emit("KFireDaily")

	r.state.KLastFire = 3
	r.state.KNextFire = 4
	r.state.KFireCount = 3
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 3)
	r.state.KFiredDays = traceAddInt(r.state.KFiredDays, 2)
	r.emit("KFireDaily")

	r.state.KLastFire = 4
	r.state.KNextFire = 0
	r.state.KFireCount = 4
	r.state.KFiredSlots = traceAddInt(r.state.KFiredSlots, 4)
	r.state.KFiredDays = traceAddInt(r.state.KFiredDays, 3)
	r.emit("KFireDaily")
	return r
}

func scheduleTraceScenarios(t *testing.T) []*scheduleTraceRecorder {
	t.Helper()
	base := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	return []*scheduleTraceRecorder{
		traceOnceLifecycleRearm(t, base),
		traceIntervalLifecycleReplan(t, base),
		traceIntervalPauseResumeStale(t, base),
		traceIntervalPauseResumeClaimFire(t, base),
		traceIntervalManualRunFences(t, base),
		traceTaskDeletedFences(t, base),
		traceRetryDone(t, base),
		traceRetryAdmitSuccess(t, base),
		traceRetryPauseResumeReset(t, base),
		traceRetryRearmCancel(t, base),
		traceRetryDeleteCancel(t, base),
		traceRetryLaterRunCancel(t, base),
		traceRetryLaterSkippedDone(t, base),
		traceRetryLaterUnprovenDone(t, base),
		traceRetryLaterOverwriteCancel(t, base),
		traceRetryLaterDeliveryCancel(t, base),
		traceCASStaleReplay(t, base),
		traceCASLoadReplay(t, base),
		traceCASStaleVerifyReload(t, base),
		traceSettleSuccess(t, base),
		traceSettleFailure(t, base),
		traceSettleSkip(t, base),
		traceCalendarSpringDaily(t),
		traceCalendarFallDaily(t),
		traceCalendarSpringCron(t),
		traceCalendarFallCron(t),
		traceCalendarPlainDaily(t),
	}
}

// TestScheduleRuntimeTraceExport drives deterministic scenarios through real
// schedule functions and exports the bounded model state as JSONL when
// PERSONA_SCHEDULE_TRACE_DIR is set.
func TestScheduleRuntimeTraceExport(t *testing.T) {
	recorders := scheduleTraceScenarios(t)
	if len(recorders) < 12 {
		t.Fatalf("expected at least 12 trace scenarios, got %d", len(recorders))
	}
	requiredActions := []string{
		"LTick", "LPlanDue", "LClaimOccurrence", "LFireOccurrence", "LSettleOK",
		"LSettleFail", "LPause", "LResume", "LReArmOnce", "LDelete", "LManualRun",
		"LDropStale", "RTick", "RFailRun", "RAdmitAfterBackoff", "RSettleOK",
		"RPause", "RResume", "RReArmOnce", "RDelete", "RLaterRun", "RRetryAttempt",
		"RCancelRetry", "CLoadWriter", "CConcurrentTitleEdit", "CStageStatus",
		"CDirectCommit", "CStaleReplay", "CVerifyStale", "CReload",
		"SProgressRunning", "SMarkUnconfirmed", "SFinishSuccess",
		"SFinishFailure", "SSkipRun", "KFireDaily", "KFireCron30",
	}
	seenActions := make(map[string]bool)
	for _, rec := range recorders {
		for _, row := range rec.rows {
			for _, action := range row.Actions {
				seenActions[action] = true
			}
		}
	}
	var missingActions []string
	for _, action := range requiredActions {
		if !seenActions[action] {
			missingActions = append(missingActions, action)
		}
	}
	if len(missingActions) > 0 {
		t.Fatalf("trace corpus misses required modeled actions: %v", missingActions)
	}
	outDir := os.Getenv(scheduleTraceEnv)
	seen := make(map[string]bool, len(recorders))
	for _, rec := range recorders {
		if rec == nil {
			t.Fatal("scenario returned a nil recorder")
		}
		if len(rec.rows) == 0 {
			t.Fatalf("scenario %q produced no trace rows", rec.scenario)
		}
		if seen[rec.scenario] {
			t.Fatalf("duplicate scenario name %q", rec.scenario)
		}
		seen[rec.scenario] = true
		for i, row := range rec.rows {
			if row.Seq != i {
				t.Fatalf("%s row %d has seq %d", rec.scenario, i, row.Seq)
			}
			if row.State.Component != rec.state.Component {
				t.Fatalf("%s row %d component = %v, want %s", rec.scenario, i, row.State.Component, rec.state.Component)
			}
		}
		if outDir == "" {
			continue
		}
		var buf []byte
		for _, row := range rec.rows {
			line, err := json.Marshal(row)
			if err != nil {
				t.Fatalf("marshal %s: %v", rec.scenario, err)
			}
			buf = append(buf, line...)
			buf = append(buf, '\n')
		}
		if err := os.WriteFile(filepath.Join(outDir, rec.scenario+".jsonl"), buf, 0o644); err != nil {
			t.Fatalf("write %s trace: %v", rec.scenario, err)
		}
	}
}
