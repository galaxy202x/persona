package workflowbudget

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type shadowWarnTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *shadowWarnTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *shadowWarnTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func observeShadow(ctrl *Controller, wf assistantwire.WorkflowID, dim Dimension) {
	ctrl.afterMutation(ModeShadow, db.WorkflowBudgetResult{
		Snapshot:          assistantwire.WorkflowBudgetSnapshot{WorkflowID: wf, ShadowBreachCount: 10},
		BreachedDimension: assistantwire.BudgetDimension(dim.String()), ShadowBreached: dim != DimNone,
	}, reservationDimensions)
}

func TestLogShadowBreachCoalescesByWorkflowAndDimension(t *testing.T) {
	clock := &shadowWarnTestClock{now: time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)}
	var logs bytes.Buffer
	ctrl := NewController(nil, WithMode(ModeShadow), WithClock(clock.Now))
	ctrl.log = slog.New(slog.NewTextHandler(&logs, nil))
	for _, step := range []time.Duration{0, time.Minute, 9 * time.Minute, 24 * time.Hour, -time.Hour} {
		clock.Advance(step)
		observeShadow(ctrl, "wf-1", DimTokens)
	}
	if got := strings.Count(logs.String(), "workflow budget shadow breach"); got != 1 {
		t.Fatalf("continuous breach emitted %d warnings, want 1: %s", got, &logs)
	}
	observeShadow(ctrl, "wf-1", DimNone)
	observeShadow(ctrl, "wf-1", DimNone)
	if strings.Count(logs.String(), "workflow_id=wf-1 dimension=tokens suppressed=4 reason=recovered\n") != 1 {
		t.Fatalf("want one recovery summary excluding the first observation: %s", &logs)
	}
	observeShadow(ctrl, "wf-1", DimTokens)
	if strings.Count(logs.String(), "workflow budget shadow breach") != 2 {
		t.Fatalf("missing immediate warning after recovery: %s", &logs)
	}
}

func TestLogShadowBreachMapRemainsBoundedUnderConcurrency(t *testing.T) {
	clock := &shadowWarnTestClock{now: time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)}
	ctrl := NewController(nil, WithMode(ModeShadow), WithClock(clock.Now))
	ctrl.log = slog.New(slog.NewTextHandler(io.Discard, nil))

	const workers = 32
	const entriesPerWorker = maxShadowWarnEntries / workers * 2
	var wg sync.WaitGroup
	for worker := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for entry := range entriesPerWorker {
				workflow := assistantwire.WorkflowID("wf-" + strconv.Itoa(worker*entriesPerWorker+entry))
				observeShadow(ctrl, workflow, DimTokens)
			}
		}(worker)
	}
	wg.Wait()

	ctrl.mu.Lock()
	got := len(ctrl.shadowWarnings)
	ctrl.mu.Unlock()
	if got > maxShadowWarnEntries {
		t.Fatalf("shadow warning map len = %d, exceeds cap %d", got, maxShadowWarnEntries)
	}
}

func TestLogShadowBreachMapEvictsOldestEntry(t *testing.T) {
	clock := &shadowWarnTestClock{now: time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)}
	ctrl := NewController(nil, WithMode(ModeShadow), WithClock(clock.Now))
	var logs bytes.Buffer
	ctrl.log = slog.New(slog.NewTextHandler(&logs, nil))

	for i := range maxShadowWarnEntries {
		observeShadow(ctrl, assistantwire.WorkflowID("wf-"+strconv.Itoa(i)), DimTokens)
	}
	first := shadowWarnKey{workflow: assistantwire.WorkflowID("wf-0"), dimension: DimTokens}
	observeShadow(ctrl, assistantwire.WorkflowID("wf-new"), DimTokens)

	ctrl.mu.Lock()
	_, stillPresent := ctrl.shadowWarnings[first]
	got := len(ctrl.shadowWarnings)
	ctrl.mu.Unlock()
	if stillPresent {
		t.Fatal("oldest shadow warning entry was not evicted")
	}
	if got != maxShadowWarnEntries {
		t.Fatalf("shadow warning map len = %d, want %d", got, maxShadowWarnEntries)
	}
}

func TestShadowWarningsIndependentWindowsAndFlush(t *testing.T) {
	var logs bytes.Buffer
	ctrl := NewController(nil, WithMode(ModeShadow))
	ctrl.log = slog.New(slog.NewTextHandler(&logs, nil))
	for range 2 {
		observeShadow(ctrl, "a", DimTokens)
		observeShadow(ctrl, "a", DimCostUSD)
		observeShadow(ctrl, "b", DimTokens)
	}
	observeShadow(ctrl, "a", DimCostUSD)
	observeShadow(ctrl, "a", DimNone)
	if strings.Contains(logs.String(), "workflow_id=b dimension=tokens suppressed") {
		t.Fatalf("recovery crossed workflows: %s", &logs)
	}
	observeShadow(ctrl, "b", DimTokens)
	observeShadow(ctrl, "b", DimTokens)
	ctrl.FlushShadowWarnings()
	ctrl.FlushShadowWarnings()
	observeShadow(ctrl, "b", DimTokens)
	observeShadow(ctrl, "b", DimNone)
	for _, want := range []string{
		"workflow_id=a dimension=tokens suppressed=1 reason=recovered",
		"workflow_id=a dimension=cost_usd suppressed=2 reason=recovered",
		"workflow_id=b dimension=tokens suppressed=3 reason=flush",
		"workflow_id=b dimension=tokens suppressed=1 reason=recovered",
	} {
		if strings.Count(logs.String(), want) != 1 {
			t.Errorf("want one %q: %s", want, &logs)
		}
	}
	if strings.Count(logs.String(), "level=WARN") != 3 || strings.Count(logs.String(), "level=INFO") != 4 {
		t.Fatalf("unexpected warning or summary: %s", &logs)
	}
}

func TestShadowWarningsConcurrentFlushCountsEachRepeatOnce(t *testing.T) {
	var logs bytes.Buffer
	ctrl := NewController(nil, WithMode(ModeShadow))
	ctrl.log = slog.New(slog.NewTextHandler(&logs, nil))
	const workers, repeats = 32, 100
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range repeats {
				observeShadow(ctrl, "wf", DimTokens)
			}
			ctrl.FlushShadowWarnings()
		})
	}
	wg.Wait()
	ctrl.FlushShadowWarnings()
	total := 0
	for field := range strings.FieldsSeq(logs.String()) {
		if raw, ok := strings.CutPrefix(field, "suppressed="); ok {
			n, err := strconv.Atoi(raw)
			if err != nil || n <= 0 {
				t.Fatalf("bad suppressed count %q", raw)
			}
			total += n
		}
	}
	if strings.Count(logs.String(), "level=WARN") != 1 || total != workers*repeats-1 {
		t.Fatalf("want one warning and %d suppressions, got %d: %s", workers*repeats-1, total, &logs)
	}
}

func TestShadowWarningsCloseOnModeExitAndCompletion(t *testing.T) {
	var logs bytes.Buffer
	ctrl := NewController(nil, WithMode(ModeShadow))
	ctrl.log = slog.New(slog.NewTextHandler(&logs, nil))
	for range 2 {
		observeShadow(ctrl, "wf", DimTokens)
	}
	ctrl.SetMode(ModeShadow)
	observeShadow(ctrl, "wf", DimTokens)
	ctrl.SetMode(ModeEnforce)
	observeShadow(ctrl, "wf", DimTokens) // Late result while shadow mode is disabled.
	ctrl.SetMode(ModeShadow)
	for range 2 {
		observeShadow(ctrl, "wf", DimDepth)
	}
	if err := ctrl.SetPolicy(assistantwire.WorkflowBudgetPolicy{Mode: assistantwire.BudgetModeOff}); err != nil {
		t.Fatal(err)
	}
	ctrl.SetMode(ModeShadow)
	for range 2 {
		observeShadow(ctrl, "wf", DimAttempts)
	}
	ctrl.afterMutation(ModeShadow, db.WorkflowBudgetResult{Snapshot: assistantwire.WorkflowBudgetSnapshot{
		WorkflowID: "wf", State: assistantwire.BudgetStateCompleted,
	}}, nil)
	if strings.Count(logs.String(), "level=WARN") != 3 || len(ctrl.shadowWarnings) != 0 ||
		!strings.Contains(logs.String(), "dimension=tokens suppressed=2 reason=mode_change") ||
		!strings.Contains(logs.String(), "dimension=depth suppressed=1 reason=mode_change") ||
		!strings.Contains(logs.String(), "dimension=attempts suppressed=1 reason=completed") {
		t.Fatalf("unexpected mode change or completion logs: %s", &logs)
	}
}

type shadowStore struct {
	Store
	result db.WorkflowBudgetResult
}

func (s *shadowStore) ReserveWorkflowBudget(context.Context, db.WorkflowBudgetReserveParams) (db.WorkflowBudgetResult, error) {
	return s.result, nil
}

func (s *shadowStore) RecordWorkflowUsage(context.Context, db.WorkflowUsageParams) (db.WorkflowBudgetResult, error) {
	return s.result, nil
}

func (s *shadowStore) ResumeWorkflowBudget(context.Context, assistantwire.WorkflowID, assistantwire.WorkflowBudgetResumeRequest) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	return s.result.Snapshot, true, nil
}

func TestShadowWarningsOnlyRecoverEvaluatedDimensions(t *testing.T) {
	var logs bytes.Buffer
	store := &shadowStore{}
	ctrl := NewController(store, WithMode(ModeShadow))
	ctrl.log = slog.New(slog.NewTextHandler(&logs, nil))
	sc := TodoScope("root", "", "", 0)
	s := assistantwire.WorkflowBudgetSnapshot{WorkflowID: sc.WorkflowID(), ShadowBreachCount: 9, Revision: 10}
	for _, dim := range []Dimension{DimAttempts, DimTokens} {
		store.result = db.WorkflowBudgetResult{Allowed: true, ShadowBreached: true, BreachedDimension: assistantwire.BudgetDimension(dim.String()), Snapshot: s}
		for range 2 {
			got, err := ctrl.Reserve(t.Context(), NewReservation(sc, 0, 1, 0))
			if err != nil || !got.Allowed() || !got.ShadowBreached() || got.Dimension() != dim || got.Snapshot().DTO() != s {
				t.Fatalf("reserve changed result: %+v, %v", got, err)
			}
		}
	}
	// A pure release applies no usage. A stale success cannot clear a newer breach either.
	store.result = db.WorkflowBudgetResult{Allowed: true, Snapshot: s}
	if _, err := ctrl.RecordModelUsage(t.Context(), sc, NewUsageDelta(0, 0, 0, 0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	store.result.Snapshot.Revision--
	if _, err := ctrl.Reserve(t.Context(), NewReservation(sc, 0, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if len(ctrl.shadowWarnings) != 2 {
		t.Fatalf("premature recovery: %s", &logs)
	}
	store.result.Snapshot.Revision = 11
	store.result.AppliedTokens = 1
	if _, err := ctrl.RecordModelUsage(t.Context(), sc, NewUsageDelta(1, 0, 0, 0, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if len(ctrl.shadowWarnings) != 1 || !strings.Contains(logs.String(), "dimension=tokens suppressed=1 reason=recovered") {
		t.Fatalf("usage must leave attempts alone: %s", &logs)
	}
	if _, ok, err := ctrl.Resume(t.Context(), sc.WorkflowID(), assistantwire.WorkflowBudgetResumeRequest{}); !ok || err != nil {
		t.Fatalf("resume: found=%v err=%v", ok, err)
	}
	if len(ctrl.shadowWarnings) != 0 || !strings.Contains(logs.String(), "dimension=attempts suppressed=1 reason=resumed") || ctrl.Digest().PendingCount() != 0 {
		t.Fatalf("unexpected resume or digest: %s", &logs)
	}
}

func TestMarkChildChargedExistingKeyAtCapDoesNotClearMap(t *testing.T) {
	ctrl := NewController(nil)
	for i := range maxChargedChildren {
		ctrl.MarkChildCharged("todo-" + strconv.Itoa(i))
	}
	// Re-marking an already-tracked child at capacity must not wipe all 4096 entries.
	ctrl.MarkChildCharged("todo-0")
	if !ctrl.ChildCharged("todo-1") || !ctrl.ChildCharged("todo-"+strconv.Itoa(maxChargedChildren-1)) {
		t.Fatal("MarkChildCharged wiped existing chargedChildren on duplicate key at cap")
	}
}
