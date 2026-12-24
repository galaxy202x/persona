package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTodoEditExpectedVersionAndStateRevision(t *testing.T) {
	d := open(t)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if err := d.CreateTodo(t.Context(), TodoRow{
		ID: "cas-1", Title: "Initial", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	got, err := d.GetTodo(t.Context(), "cas-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.StateRevision != 0 {
		t.Fatalf("initial StateRevision = %d, want 0", got.StateRevision)
	}

	// Non-done edit with matching expected_version=0 advances state_revision to 1.
	v0 := int64(0)
	title1 := "Updated once"
	row, err := d.EditTodo(t.Context(), "cas-1", TodoEdit{Title: &title1, ExpectedVersion: &v0}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("EditTodo v0->v1: %v", err)
	}
	if row.StateRevision != 1 {
		t.Fatalf("after first edit StateRevision = %d, want 1", row.StateRevision)
	}

	// Stale expected_version=0 fails with TodoVersionConflictError carrying current=1.
	titleStale := "Stale overwrite"
	_, err = d.EditTodo(t.Context(), "cas-1", TodoEdit{Title: &titleStale, ExpectedVersion: &v0}, now.Add(2*time.Minute))
	var vc *TodoVersionConflictError
	if !errors.As(err, &vc) || !errors.Is(err, ErrTodoVersionConflict) || !errors.Is(err, ErrTodoStateConflict) {
		t.Fatalf("expected TodoVersionConflictError, got %v", err)
	}
	if vc.ExpectedVersion() != 0 || vc.CurrentVersion() != 1 {
		t.Fatalf("unexpected conflict details: expected=%d current=%d", vc.ExpectedVersion(), vc.CurrentVersion())
	}

	// Negative expected_version fails with ErrInvalidExpectedVersion.
	neg := int64(-1)
	if _, err := d.EditTodo(t.Context(), "cas-1", TodoEdit{Title: &titleStale, ExpectedVersion: &neg}, now.Add(2*time.Minute)); !errors.Is(err, ErrInvalidExpectedVersion) {
		t.Fatalf("expected ErrInvalidExpectedVersion, got %v", err)
	}

	// Completion edit with expected_version=1 advances state_revision to exactly 2 (no double bump).
	v1 := int64(1)
	done := true
	row, err = d.EditTodo(t.Context(), "cas-1", TodoEdit{Done: &done, ExpectedVersion: &v1}, now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("EditTodo done v1->v2: %v", err)
	}
	if row.StateRevision != 2 || row.DoneAt == nil {
		t.Fatalf("after done edit: rev=%d doneAt=%v", row.StateRevision, row.DoneAt)
	}
}

func TestCancelTodoFSMAndVersionCAS(t *testing.T) {
	d := open(t)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if err := d.CreateTodo(t.Context(), TodoRow{
		ID: "cancel-1", Title: "Cancel me", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Wrong expected_version fails cleanly.
	v9 := int64(9)
	if _, err := d.CancelTodo(t.Context(), "cancel-1", "stale", &v9, now.Add(time.Minute)); !errors.Is(err, ErrTodoVersionConflict) {
		t.Fatalf("expected ErrTodoVersionConflict, got %v", err)
	}

	// Matching expected_version=0 transitions FSM lifecycle to cancelled.
	v0 := int64(0)
	row, err := d.CancelTodo(t.Context(), "cancel-1", "  No longer relevant  ", &v0, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("CancelTodo: %v", err)
	}
	if row.DoneAt == nil || row.DoneBy != DoneByCancelled || row.DoneReason != "No longer relevant" || row.StateRevision != 1 {
		t.Fatalf("unexpected cancelled row: %+v", row)
	}
	st := readTodoState(t, d, "cancel-1")
	if st.State.Lifecycle != "cancelled" || st.State.ExecutionState != "idle" {
		t.Fatalf("unexpected FSM state after cancel: %+v", st.State)
	}

	// Reopening a cancelled task increments reopen_epoch and state_revision.
	v1 := int64(1)
	openFlag := false
	reopened, err := d.EditTodo(t.Context(), "cancel-1", TodoEdit{Done: &openFlag, ExpectedVersion: &v1}, now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("reopen cancelled todo: %v", err)
	}
	if reopened.DoneAt != nil || reopened.StateRevision != 2 {
		t.Fatalf("unexpected reopened row: %+v", reopened)
	}
	st = readTodoState(t, d, "cancel-1")
	if st.State.Lifecycle != "open" || st.State.ReopenEpoch != 1 {
		t.Fatalf("unexpected FSM state after reopen: %+v", st.State)
	}

	// Open concern cannot be directly cancelled.
	if err := d.CreateTodo(t.Context(), TodoRow{
		ID: "concern-1", Title: "Owner concern", Kind: KindConcern, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CancelTodo(t.Context(), "concern-1", "try cancel", nil, now.Add(4*time.Minute)); !errors.Is(err, ErrConcernUnreported) {
		t.Fatalf("expected ErrConcernUnreported for concern cancel, got %v", err)
	}
}

func TestCommittedRevisionPropagatedAcrossLifecycleDBWrites(t *testing.T) {
	d := open(t)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	// 1. CommitTodoAnswer propagates writeTodoDoneEdit's bumped state_revision onto the returned row.
	if err := d.CreateTodo(t.Context(), TodoRow{
		ID: "rev-answer", Title: "Needs manual answer", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	answered, _, err := d.CommitTodoAnswer(t.Context(), "rev-answer", []TodoDecisionRow{{
		ID: "dec-1", TodoID: "rev-answer", Source: DecisionManual, Question: "Ship?", Choice: "Ship it", CreatedAt: now.Add(time.Minute),
	}}, map[string]any{}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("CommitTodoAnswer: %v", err)
	}
	stored, err := d.GetTodo(t.Context(), "rev-answer")
	if err != nil {
		t.Fatal(err)
	}
	if answered.StateRevision != stored.StateRevision || answered.StateRevision != 1 {
		t.Fatalf("CommitTodoAnswer StateRevision = %d, DB = %d, want 1", answered.StateRevision, stored.StateRevision)
	}

	// 2. TakeTodoRun (takeover from Someday) propagates queueTodoRun's bumped state_revision onto the returned row.
	if err := d.CreateTodo(t.Context(), TodoRow{
		ID: "rev-take", Title: "Deferred task", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	somedayUntil := now.Add(48 * time.Hour)
	deferred, err := d.SetTodoSomeday(t.Context(), "rev-take", &somedayUntil)
	if err != nil {
		t.Fatalf("SetTodoSomeday: %v", err)
	}
	taken, _, err := d.TakeTodoRun(t.Context(), "rev-take", false, nil)
	if err != nil {
		t.Fatalf("TakeTodoRun: %v", err)
	}
	stored, err = d.GetTodo(t.Context(), "rev-take")
	if err != nil {
		t.Fatal(err)
	}
	if taken.StateRevision != stored.StateRevision || taken.StateRevision != deferred.StateRevision+1 {
		t.Fatalf("TakeTodoRun StateRevision = %d, DB = %d, want %d", taken.StateRevision, stored.StateRevision, deferred.StateRevision+1)
	}

	// 3. FailTodo propagates the bumped state_revision onto the returned row.
	failed, err := d.FailTodo(t.Context(), "rev-take", "agent launch failed", now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("FailTodo: %v", err)
	}
	stored, err = d.GetTodo(t.Context(), "rev-take")
	if err != nil {
		t.Fatal(err)
	}
	if failed.StateRevision != stored.StateRevision || failed.StateRevision != taken.StateRevision+1 {
		t.Fatalf("FailTodo StateRevision = %d, DB = %d, want %d", failed.StateRevision, stored.StateRevision, taken.StateRevision+1)
	}
}

func TestCancelTodoGuardedLocksSupervisionWithStateEdit(t *testing.T) {
	d := open(t)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if err := d.CreateTodo(t.Context(), TodoRow{
		ID: "cancel-sup-lock", Title: "Guarded cancel", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutTodoSupervision(t.Context(), TodoSupervisionRow{
		TodoID: "cancel-sup-lock", Supervisor: "conv1", State: "pending_review", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	inGuard := make(chan struct{})
	releaseGuard := make(chan struct{})
	putDone := make(chan error, 1)
	guardErr := errors.New("handoff blocked")

	cancelDone := make(chan error, 1)
	go func() {
		_, err := d.CancelTodoGuarded(t.Context(), "cancel-sup-lock", "try cancel", nil, now.Add(time.Minute),
			func(_ context.Context, _ TodoRow, sup *TodoSupervisionRow, _ []TodoDecisionRow) error {
				if sup == nil || sup.TodoID != "cancel-sup-lock" {
					return errors.New("missing locked supervision row")
				}
				close(inGuard)
				<-releaseGuard
				return guardErr
			})
		cancelDone <- err
	}()

	<-inGuard
	resumedAt := now.Add(30 * time.Second)
	go func() {
		putDone <- d.PutTodoSupervision(t.Context(), TodoSupervisionRow{
			TodoID: "cancel-sup-lock", Supervisor: "conv1", State: "pending_review",
			ResumedAt: &resumedAt, UpdatedAt: resumedAt,
		})
	}()

	select {
	case err := <-putDone:
		t.Fatalf("PutTodoSupervision completed while CancelTodoGuarded held supervision lock (err=%v)", err)
	case <-time.After(150 * time.Millisecond):
	}

	close(releaseGuard)
	if err := <-cancelDone; !errors.Is(err, guardErr) {
		t.Fatalf("CancelTodoGuarded err = %v, want %v", err, guardErr)
	}
	if err := <-putDone; err != nil {
		t.Fatalf("PutTodoSupervision after rollback: %v", err)
	}
	row, err := d.GetTodo(t.Context(), "cancel-sup-lock")
	if err != nil || row.DoneAt != nil {
		t.Fatalf("rolled back cancel mutated row: %+v, %v", row, err)
	}
}
