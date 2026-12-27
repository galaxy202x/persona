package managedworkspace

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestReclaimRetentionStartsAtActivation(t *testing.T) {
	ctx := t.Context()
	var receipt taskworkspace.Record
	var removed int
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
		req := params.(taskworkspace.Request)
		switch method {
		case "task.workspace.prepare":
			receipt = readyReceipt(req)
		case "task.workspace.inspect":
		case "task.workspace.reclaim":
			removed++
			receipt.ReclaimAttempt = req.Reclaim.Attempt
			receipt.State = "removed"
			receipt.Cleanup = &taskworkspace.CleanupResult{Removed: true}
		default:
			t.Fatalf("unexpected Node call %s", method)
		}
		return receipt, nil
	})
	prepareReclaimFixture(t, c)
	now := time.Now().UTC().Truncate(time.Microsecond)
	setReclaimClosed(t, st, true, now.Add(-8*24*time.Hour))
	if got := c.Retention(ctx); got != "24h" {
		t.Fatalf("unset retention = %s", got)
	}
	c.ReclaimClosed(ctx, now)
	c.ReclaimClosed(ctx, now.Add(48*time.Hour))
	if removed != 0 {
		t.Fatal("the default backfilled a pre-upgrade closure")
	}
	setReclaimClosed(t, st, false, now.Add(time.Minute))
	closed := now.Add(2 * time.Minute)
	setReclaimClosed(t, st, true, closed)
	host := c.host.(workspaceTestHost)
	host.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{ClosedWorktreeTTLHours: new(0)}})
	c.ReclaimClosed(ctx, closed.Add(8*24*time.Hour))
	if got := c.Retention(ctx); got != "off" || removed != 0 {
		t.Fatalf("legacy zero: retention %s, removals %d", got, removed)
	}
	host.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{ClosedWorktreeTTLHours: new(37)}})
	c.ReclaimClosed(ctx, closed.Add(36*time.Hour))
	if got := c.Retention(ctx); got != "37h" || removed != 0 {
		t.Fatalf("legacy hours: retention %s, removals %d", got, removed)
	}
	host.SetHello(assistantwire.Hello{})
	c.ReclaimClosed(ctx, closed.Add(24*time.Hour-time.Microsecond))
	if removed != 0 {
		t.Fatal("the grace period ended early")
	}
	c.ReclaimClosed(ctx, closed.Add(24*time.Hour))
	if removed != 1 {
		t.Fatalf("removals after 24 hours = %d", removed)
	}
}

func TestReclaimClosureIsFencedAcrossNodeCall(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	var receipt taskworkspace.Record
	var st *repositorystore.Store
	var calls int
	var reopenDuringInspection bool
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
		req := params.(taskworkspace.Request)
		switch method {
		case "task.workspace.prepare":
			receipt = readyReceipt(req)
		case "task.workspace.inspect":
			if reopenDuringInspection {
				setReclaimClosed(t, st, false, now.Add(time.Microsecond))
				setReclaimClosed(t, st, true, now.Add(2*time.Microsecond))
				reopenDuringInspection = false
			}
		case "task.workspace.reclaim":
			calls++
			if _, err := st.UpdateTodo(ctx, testTodoID, nil, nil, new(false), now.Add(time.Minute)); !errors.Is(err, db.ErrTodoStateConflict) {
				t.Fatalf("reopen during claim: %v", err)
			}
			if calls == 1 {
				return nil, context.DeadlineExceeded
			}
			if !req.Reclaim.Abort || req.Reclaim.Attempt != receipt.ReclaimAttempt {
				t.Fatalf("unexpected retry after switching off: %+v", req.Reclaim)
			}
			receipt.Error = taskworkspace.Failure("reclaim_cancelled", "reclaim", req.OperationID, "", "")
		default:
			t.Fatalf("unexpected Node call %s", method)
		}
		return receipt, nil
	})
	ready := prepareReclaimFixture(t, c)
	setReclaimRetention(t, c, st, "immediate", now.Add(-time.Minute))
	setReclaimClosed(t, st, true, now)
	reopenDuringInspection = true
	c.ReclaimClosed(ctx, now.Add(time.Second))
	if calls != 0 {
		t.Fatal("a new completion during inspection let the stale pass claim the workspace")
	}
	c.ReclaimClosed(ctx, now.Add(time.Second))
	pending, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
	if err != nil || pending.State != "cleaning" || pending.ReclaimClaim == nil || pending.ReclaimError == nil || pending.ReclaimError.Code != "operation_unknown" {
		t.Fatalf("timed out reclaim: %+v %v", pending, err)
	}
	receipt.ReclaimAttempt = pending.ReclaimClaim.Attempt
	setReclaimRetention(t, c, st, "off", now.Add(time.Second))
	c.ReclaimClosed(ctx, now.Add(time.Second))
	kept, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
	if err != nil || kept.State != "ready" || kept.ReclaimClaim != nil || kept.ReclaimError == nil || kept.ReclaimError.Code != "reclaim_cancelled" {
		t.Fatalf("aborted reclaim: %+v %v", kept, err)
	}
	setReclaimClosed(t, st, false, now.Add(time.Minute))
}

func TestReclaimRequiresNodeCapability(t *testing.T) {
	ctx := t.Context()
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
		if method != "task.workspace.prepare" {
			t.Fatalf("unexpected preparation call %s", method)
		}
		return readyReceipt(params.(taskworkspace.Request)), nil
	})
	ready := prepareReclaimFixture(t, c)
	host := c.host.(workspaceTestHost)
	host.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method != "task.workspace.capabilities" {
			t.Fatalf("old Node was asked to handle %s", method)
		}
		return taskworkspace.Capabilities{Capability: taskworkspace.Capability}, nil
	})
	now := time.Now().UTC()
	setReclaimRetention(t, c, st, "immediate", now.Add(-time.Minute))
	setReclaimClosed(t, st, true, now)
	c.ReclaimClosed(ctx, now.Add(time.Second))
	kept, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
	if err != nil || kept.State != "ready" || kept.ReclaimClaim != nil || kept.ReclaimError == nil || kept.ReclaimError.Code != "unsupported" {
		t.Fatalf("old Node retention: %+v %v", kept, err)
	}
}

func prepareReclaimFixture(t *testing.T, c Component) *taskworkspace.Record {
	t.Helper()
	ready, err := c.PrepareIntent(t.Context(), testTodoID, NewNamingRequest("op_reclaim", "box", repositorywire.LayoutContainer, []string{}, nil))
	if err != nil || ready.State != "ready" {
		t.Fatalf("prepare: %+v %v", ready, err)
	}
	return ready
}

func setReclaimRetention(t *testing.T, c Component, st *repositorystore.Store, value taskworkspace.Retention, now time.Time) {
	t.Helper()
	saved, err := c.RetentionEdit(t.Context(), st, value, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), taskworkspace.RetentionSettingKey, saved); err != nil {
		t.Fatal(err)
	}
}

func setReclaimClosed(t *testing.T, st *repositorystore.Store, done bool, at time.Time) {
	t.Helper()
	if _, err := st.UpdateTodo(t.Context(), testTodoID, nil, nil, &done, at); err != nil {
		t.Fatal(err)
	}
}

type startingWorkspaceHost struct{ workspaceTestHost }

func (startingWorkspaceHost) TaskStartOnWay(id string) bool { return id == testTodoID }

func TestReclaimClosedPreservesLaunchDuringSkip(t *testing.T) {
	ctx := t.Context()
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
		if method != "task.workspace.prepare" {
			t.Fatalf("unexpected call during skip: %s", method)
		}
		return readyReceipt(params.(taskworkspace.Request)), nil
	})
	ready := prepareReclaimFixture(t, c)
	if _, err := st.MutateTaskWorkspace(ctx, testTodoID, ready.OperationID, ready.Revision, "acquire", "launch_old"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	setReclaimRetention(t, c, st, taskworkspace.RetentionImmediate, now.Add(-time.Hour))
	setReclaimClosed(t, st, true, now)
	check := func(reason string) {
		t.Helper()
		c.ReclaimClosed(ctx, now.Add(time.Minute))
		r, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || r == nil || r.ReclaimError == nil || r.ReclaimError.Code != reason ||
			r.ReclaimClaim != nil || r.ReclaimFailures != nil || len(r.Uses) != 1 || r.Uses[0] != "launch_old" {
			t.Fatalf("expected %s with the lease and retry budget intact: %+v %v", reason, r, err)
		}
	}
	host := c.host.(workspaceTestHost)
	host.SetDevices(assistantwire.Device{ID: "box"})
	check("node_unavailable")
	host.SetDevices(assistantwire.Device{ID: "box", Reachable: true})
	c = New(startingWorkspaceHost{host})
	check("worktree_in_use")
}

func TestReclaimInspectWorkspaceDriftSkipsReclaimAndDeadLetters(t *testing.T) {
	t.Run("deleted checkout workspace_drift stays eligible for reclaim removal", func(t *testing.T) {
		ctx := t.Context()
		var reclaimCalls int
		c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
			req := params.(taskworkspace.Request)
			switch method {
			case "task.workspace.prepare":
				return readyReceipt(req), nil
			case "task.workspace.inspect":
				r := readyReceipt(req)
				r.Error = taskworkspace.Failure("workspace_drift", "inspect", req.OperationID, "web", req.Plan.RootPath)
				return r, nil
			case "task.workspace.reclaim":
				reclaimCalls++
				r := readyReceipt(req)
				r.ReclaimAttempt = req.Reclaim.Attempt
				r.State = "removed"
				r.Cleanup = &taskworkspace.CleanupResult{Removed: true}
				return r, nil
			default:
				t.Fatalf("unexpected Node call %s", method)
				return taskworkspace.Record{}, nil
			}
		})
		ready := prepareReclaimFixture(t, c)
		now := time.Now().UTC().Truncate(time.Microsecond)
		setReclaimRetention(t, c, st, taskworkspace.RetentionImmediate, now.Add(-time.Hour))
		setReclaimClosed(t, st, true, now)

		c.ReclaimClosed(ctx, now.Add(time.Minute))
		if reclaimCalls != 1 {
			t.Fatalf("reclaimCalls = %d, want 1", reclaimCalls)
		}
		r, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || r == nil || r.State != "removed" || r.ReclaimError != nil {
			t.Fatalf("expected removed workspace after deleted-checkout drift, got %+v %v", r, err)
		}
	})

	t.Run("permanent pre-claim inspect mismatch skips reclaim and dead-letters", func(t *testing.T) {
		ctx := t.Context()
		var inspectCalls, reclaimCalls int
		c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
			req := params.(taskworkspace.Request)
			switch method {
			case "task.workspace.prepare":
				return readyReceipt(req), nil
			case "task.workspace.inspect":
				inspectCalls++
				r := readyReceipt(req)
				r.Error = taskworkspace.Failure("identity_mismatch", "inspect", req.OperationID, "web", req.Plan.RootPath)
				return r, nil
			case "task.workspace.reclaim":
				reclaimCalls++
				t.Fatalf("unexpected reclaim call after inspect identity_mismatch")
				return taskworkspace.Record{}, nil
			default:
				t.Fatalf("unexpected Node call %s", method)
				return taskworkspace.Record{}, nil
			}
		})
		ready := prepareReclaimFixture(t, c)
		now := time.Now().UTC().Truncate(time.Microsecond)
		setReclaimRetention(t, c, st, taskworkspace.RetentionImmediate, now.Add(-time.Hour))
		setReclaimClosed(t, st, true, now)

		for range 12 {
			c.ReclaimClosed(ctx, now.Add(time.Minute))
		}
		if reclaimCalls != 0 {
			t.Fatalf("reclaimCalls = %d, want 0", reclaimCalls)
		}
		if inspectCalls != 8 {
			t.Fatalf("inspectCalls = %d, want 8 (dead-letter after reclaimFailureLimit)", inspectCalls)
		}
		r, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || r == nil || !r.ReclaimPaused(now) || r.ReclaimError == nil || r.ReclaimError.Code != "identity_mismatch" {
			t.Fatalf("expected paused identity_mismatch record, got %+v %v", r, err)
		}
	})
}

func TestReclaimDriftBusyBackoffAndRecovery(t *testing.T) {
	t.Run("repeated workspace_drift and unchanged worktree_in_use caps at 24h and recovers when launch stops silently", func(t *testing.T) {
		ctx := t.Context()
		var inspectCalls, reclaimCalls int
		busy := true
		launch := &taskworkspace.Launch{UseID: "launch_old", SessionID: "sess_1"}
		c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
			req := params.(taskworkspace.Request)
			switch method {
			case "task.workspace.prepare":
				return readyReceipt(req), nil
			case "task.workspace.inspect":
				inspectCalls++
				r := readyReceipt(req)
				r.Uses = []string{"launch_old"}
				r.Launch = launch
				r.Error = taskworkspace.Failure("workspace_drift", "inspect", req.OperationID, "", req.Plan.RootPath)
				return r, nil
			case "task.workspace.reclaim":
				reclaimCalls++
				r := readyReceipt(req)
				r.ReclaimAttempt = req.Reclaim.Attempt
				if busy {
					r.Uses = []string{"launch_old"}
					r.Launch = launch
					r.Error = taskworkspace.Failure("worktree_in_use", taskworkspace.ReclaimMethod, req.OperationID, "", req.Plan.RootPath)
					return r, nil
				}
				r.Uses = []string{}
				r.Launch = nil
				r.ReconciledAttempt = req.Reclaim.Attempt
				r.State = "removed"
				r.Cleanup = &taskworkspace.CleanupResult{Removed: true}
				return r, nil
			default:
				t.Fatalf("unexpected Node call %s", method)
				return taskworkspace.Record{}, nil
			}
		})
		ready := prepareReclaimFixture(t, c)
		if _, err := st.MutateTaskWorkspace(ctx, testTodoID, ready.OperationID, ready.Revision, "acquire", "launch_old"); err != nil {
			t.Fatal(err)
		}
		closed := time.Now().UTC().Truncate(time.Microsecond)
		setReclaimRetention(t, c, st, taskworkspace.RetentionImmediate, closed.Add(-time.Hour))
		setReclaimClosed(t, st, true, closed)

		at := closed.Add(time.Minute)
		// Burst sweeps within the first backoff window only attempt once.
		for i := range 5 {
			c.ReclaimClosed(ctx, at.Add(time.Duration(i)*10*time.Minute))
		}
		if inspectCalls != 1 || reclaimCalls != 1 {
			t.Fatalf("burst calls = (%d, %d), want (1, 1)", inspectCalls, reclaimCalls)
		}
		afterFirst, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || afterFirst == nil || afterFirst.State != "ready" || len(afterFirst.Uses) != 1 || afterFirst.Uses[0] != "launch_old" ||
			afterFirst.ReclaimError == nil || afterFirst.ReclaimError.Code != "worktree_in_use" || !afterFirst.ReclaimDeferred(closed, at.Add(59*time.Minute)) {
			t.Fatalf("unexpected record after first drift-busy refusal: %+v %v", afterFirst, err)
		}

		// Advancing across backoff windows caps at 24h and keeps slow probes past 8 attempts without pausing.
		steps := []time.Duration{
			time.Hour,
			2 * time.Hour,
			4 * time.Hour,
			8 * time.Hour,
			16 * time.Hour,
			24 * time.Hour,
			24 * time.Hour,
			24 * time.Hour,
		}
		for _, step := range steps {
			at = at.Add(step)
			c.ReclaimClosed(ctx, at)
		}
		if inspectCalls != 9 || reclaimCalls != 9 {
			t.Fatalf("capped probe calls = (%d, %d), want (9, 9)", inspectCalls, reclaimCalls)
		}
		// Hourly sweeps within the 24h window are deferred with zero extra RPCs.
		for h := 1; h < 24; h++ {
			c.ReclaimClosed(ctx, at.Add(time.Duration(h)*time.Hour))
		}
		if inspectCalls != 9 || reclaimCalls != 9 {
			t.Fatalf("deferred window calls = (%d, %d), want (9, 9)", inspectCalls, reclaimCalls)
		}
		deferred, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || deferred == nil || deferred.ReclaimPaused(closed) || !deferred.ReclaimDeferred(closed, at.Add(23*time.Hour)) ||
			deferred.State != "ready" || len(deferred.Uses) != 1 || deferred.Uses[0] != "launch_old" ||
			deferred.ReclaimError == nil || deferred.ReclaimError.Code != "worktree_in_use" {
			t.Fatalf("expected capped deferred record with preserved lease, got %+v %v", deferred, err)
		}

		// Silent late stop: no explicit MutateTaskWorkspace release; the next 24h probe reconciles and removes it.
		busy = false
		c.ReclaimClosed(ctx, at.Add(24*time.Hour))
		if inspectCalls != 10 || reclaimCalls != 10 {
			t.Fatalf("late silent stop recovery calls = (%d, %d), want (10, 10)", inspectCalls, reclaimCalls)
		}
		removed, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || removed == nil || removed.State != "removed" || removed.ReclaimError != nil || removed.ReclaimFailures != nil || len(removed.Uses) != 0 {
			t.Fatalf("expected removed workspace after silent stop, got %+v %v", removed, err)
		}
	})

	t.Run("lost reclaim reply followed by pending-claim replay preserves drift backoff until fresh non-drift inspect", func(t *testing.T) {
		ctx := t.Context()
		var inspectCalls, reclaimCalls int
		drift := true
		dropSecondReclaim := true
		launch := &taskworkspace.Launch{UseID: "launch_old", SessionID: "sess_1"}
		c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
			req := params.(taskworkspace.Request)
			switch method {
			case "task.workspace.prepare":
				return readyReceipt(req), nil
			case "task.workspace.inspect":
				inspectCalls++
				r := readyReceipt(req)
				r.Uses = []string{"launch_old"}
				r.Launch = launch
				if drift {
					r.Error = taskworkspace.Failure("workspace_drift", "inspect", req.OperationID, "", req.Plan.RootPath)
				}
				return r, nil
			case "task.workspace.reclaim":
				reclaimCalls++
				if reclaimCalls == 2 && dropSecondReclaim {
					return nil, context.DeadlineExceeded
				}
				r := readyReceipt(req)
				r.ReclaimAttempt = req.Reclaim.Attempt
				r.Uses = []string{"launch_old"}
				r.Launch = launch
				r.Error = taskworkspace.Failure("worktree_in_use", taskworkspace.ReclaimMethod, req.OperationID, "", req.Plan.RootPath)
				return r, nil
			default:
				t.Fatalf("unexpected Node call %s", method)
				return taskworkspace.Record{}, nil
			}
		})
		ready := prepareReclaimFixture(t, c)
		if _, err := st.MutateTaskWorkspace(ctx, testTodoID, ready.OperationID, ready.Revision, "acquire", "launch_old"); err != nil {
			t.Fatal(err)
		}
		closed := time.Now().UTC().Truncate(time.Microsecond)
		setReclaimRetention(t, c, st, taskworkspace.RetentionImmediate, closed.Add(-time.Hour))
		setReclaimClosed(t, st, true, closed)

		// Attempt 1: fresh drift inspect + busy reclaim -> 1h backoff.
		at := closed.Add(time.Minute)
		c.ReclaimClosed(ctx, at)
		if inspectCalls != 1 || reclaimCalls != 1 {
			t.Fatalf("attempt 1 calls = (%d, %d), want (1, 1)", inspectCalls, reclaimCalls)
		}
		// Attempt 2 at +1h: fresh drift inspect + claim + lost reclaim reply -> pending claim remains.
		at = at.Add(time.Hour)
		c.ReclaimClosed(ctx, at)
		pending, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || pending == nil || pending.ReclaimClaim == nil || pending.State != "cleaning" {
			t.Fatalf("expected pending claim after lost reply, got %+v %v", pending, err)
		}
		// Replay of pending claim 5m later skips inspect and receives cached worktree_in_use.
		// Backoff must NOT be cleared; it advances to 2h.
		at = at.Add(5 * time.Minute)
		c.ReclaimClosed(ctx, at)
		if inspectCalls != 2 || reclaimCalls != 3 {
			t.Fatalf("replay calls = (%d, %d), want (2, 3)", inspectCalls, reclaimCalls)
		}
		replayed, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || replayed == nil || replayed.ReclaimClaim != nil || replayed.ReclaimFailures == nil ||
			!replayed.ReclaimDeferred(closed, at.Add(2*time.Hour-time.Minute)) || replayed.ReclaimDeferred(closed, at.Add(2*time.Hour)) {
			t.Fatalf("expected preserved 2h backoff after replayed claim, got %+v %v", replayed, err)
		}
		// Sweeps within the 2h window are deferred.
		c.ReclaimClosed(ctx, at.Add(time.Hour))
		if inspectCalls != 2 || reclaimCalls != 3 {
			t.Fatalf("deferred sweep after replay should not call Node: (%d, %d)", inspectCalls, reclaimCalls)
		}
		// Once drift actually clears and a fresh non-drift inspect runs at +2h, drift backoff clears.
		drift = false
		c.ReclaimClosed(ctx, at.Add(2*time.Hour))
		if inspectCalls != 3 || reclaimCalls != 4 {
			t.Fatalf("post-backoff non-drift calls = (%d, %d), want (3, 4)", inspectCalls, reclaimCalls)
		}
		cleared, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || cleared == nil || cleared.ReclaimFailures != nil || cleared.ReclaimDeferred(closed, at.Add(2*time.Hour)) {
			t.Fatalf("fresh non-drift inspect should clear drift backoff, got %+v %v", cleared, err)
		}
	})

	t.Run("transient worktree_in_use after workspace_drift recovers after backoff elapses", func(t *testing.T) {
		ctx := t.Context()
		var inspectCalls, reclaimCalls int
		busy := true
		c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
			req := params.(taskworkspace.Request)
			switch method {
			case "task.workspace.prepare":
				return readyReceipt(req), nil
			case "task.workspace.inspect":
				inspectCalls++
				r := readyReceipt(req)
				r.Uses = []string{"launch_old"}
				r.Launch = &taskworkspace.Launch{UseID: "launch_old", SessionID: "sess_1"}
				r.Error = taskworkspace.Failure("workspace_drift", "inspect", req.OperationID, "", req.Plan.RootPath)
				return r, nil
			case "task.workspace.reclaim":
				reclaimCalls++
				r := readyReceipt(req)
				r.ReclaimAttempt = req.Reclaim.Attempt
				if busy {
					r.Uses = []string{"launch_old"}
					r.Launch = &taskworkspace.Launch{UseID: "launch_old", SessionID: "sess_1"}
					r.Error = taskworkspace.Failure("worktree_in_use", taskworkspace.ReclaimMethod, req.OperationID, "", req.Plan.RootPath)
					return r, nil
				}
				r.Uses = []string{}
				r.Launch = nil
				r.ReconciledAttempt = req.Reclaim.Attempt
				r.State = "removed"
				r.Cleanup = &taskworkspace.CleanupResult{Removed: true}
				return r, nil
			default:
				t.Fatalf("unexpected Node call %s", method)
				return taskworkspace.Record{}, nil
			}
		})
		ready := prepareReclaimFixture(t, c)
		if _, err := st.MutateTaskWorkspace(ctx, testTodoID, ready.OperationID, ready.Revision, "acquire", "launch_old"); err != nil {
			t.Fatal(err)
		}
		closed := time.Now().UTC().Truncate(time.Microsecond)
		setReclaimRetention(t, c, st, taskworkspace.RetentionImmediate, closed.Add(-time.Hour))
		setReclaimClosed(t, st, true, closed)

		at := closed.Add(time.Minute)
		c.ReclaimClosed(ctx, at)
		busy = false
		c.ReclaimClosed(ctx, at.Add(30*time.Minute))
		if inspectCalls != 1 || reclaimCalls != 1 {
			t.Fatalf("expected defer before 1h, got calls (%d, %d)", inspectCalls, reclaimCalls)
		}
		c.ReclaimClosed(ctx, at.Add(time.Hour))
		if inspectCalls != 2 || reclaimCalls != 2 {
			t.Fatalf("expected recovery at 1h, got calls (%d, %d)", inspectCalls, reclaimCalls)
		}
		removed, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || removed == nil || removed.State != "removed" || removed.ReclaimError != nil || removed.ReclaimFailures != nil || len(removed.Uses) != 0 {
			t.Fatalf("expected transient recovery to remove workspace, got %+v %v", removed, err)
		}
	})

	t.Run("reopen and re-close clears drift-busy backoff immediately", func(t *testing.T) {
		ctx := t.Context()
		busy := true
		c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
			req := params.(taskworkspace.Request)
			switch method {
			case "task.workspace.prepare":
				return readyReceipt(req), nil
			case "task.workspace.inspect":
				r := readyReceipt(req)
				r.Uses = []string{"launch_old"}
				r.Launch = &taskworkspace.Launch{UseID: "launch_old", SessionID: "sess_1"}
				r.Error = taskworkspace.Failure("workspace_drift", "inspect", req.OperationID, "", req.Plan.RootPath)
				return r, nil
			case "task.workspace.reclaim":
				r := readyReceipt(req)
				r.ReclaimAttempt = req.Reclaim.Attempt
				if busy {
					r.Uses = []string{"launch_old"}
					r.Launch = &taskworkspace.Launch{UseID: "launch_old", SessionID: "sess_1"}
					r.Error = taskworkspace.Failure("worktree_in_use", taskworkspace.ReclaimMethod, req.OperationID, "", req.Plan.RootPath)
					return r, nil
				}
				r.Uses = []string{}
				r.Launch = nil
				r.ReconciledAttempt = req.Reclaim.Attempt
				r.State = "removed"
				r.Cleanup = &taskworkspace.CleanupResult{Removed: true}
				return r, nil
			default:
				t.Fatalf("unexpected Node call %s", method)
				return taskworkspace.Record{}, nil
			}
		})
		ready := prepareReclaimFixture(t, c)
		if _, err := st.MutateTaskWorkspace(ctx, testTodoID, ready.OperationID, ready.Revision, "acquire", "launch_old"); err != nil {
			t.Fatal(err)
		}
		closed := time.Now().UTC().Truncate(time.Microsecond)
		setReclaimRetention(t, c, st, taskworkspace.RetentionImmediate, closed.Add(-time.Hour))
		setReclaimClosed(t, st, true, closed)

		at := closed.Add(time.Minute)
		for range 8 {
			c.ReclaimClosed(ctx, at)
			at = at.Add(24 * time.Hour)
		}
		deferred, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || deferred == nil || deferred.ReclaimPaused(closed) || !deferred.ReclaimDeferred(closed, at.Add(-time.Hour)) {
			t.Fatalf("expected deferred record, got %+v %v", deferred, err)
		}
		busy = false
		setReclaimClosed(t, st, false, at.Add(-2*time.Hour))
		reclosed := at.Add(-time.Hour)
		setReclaimClosed(t, st, true, reclosed)
		c.ReclaimClosed(ctx, reclosed.Add(time.Minute))
		removed, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || removed == nil || removed.State != "removed" || removed.ReclaimFailures != nil {
			t.Fatalf("expected recovery after reopen/re-close, got %+v %v", removed, err)
		}
	})

	t.Run("intact busy worktree stays eligible without drift backoff", func(t *testing.T) {
		ctx := t.Context()
		var reclaimCalls int
		busy := true
		c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
			req := params.(taskworkspace.Request)
			switch method {
			case "task.workspace.prepare":
				return readyReceipt(req), nil
			case "task.workspace.inspect":
				// Intact checkout: inspect succeeds with Error == nil.
				r := readyReceipt(req)
				r.Uses = []string{"launch_old"}
				r.Launch = &taskworkspace.Launch{UseID: "launch_old", SessionID: "sess_live"}
				return r, nil
			case "task.workspace.reclaim":
				reclaimCalls++
				r := readyReceipt(req)
				r.ReclaimAttempt = req.Reclaim.Attempt
				if busy {
					r.Uses = []string{"launch_old"}
					r.Launch = &taskworkspace.Launch{UseID: "launch_old", SessionID: "sess_live"}
					r.Error = taskworkspace.Failure("worktree_in_use", taskworkspace.ReclaimMethod, req.OperationID, "", req.Plan.RootPath)
					return r, nil
				}
				r.Uses = []string{}
				r.Launch = nil
				r.ReconciledAttempt = req.Reclaim.Attempt
				r.State = "removed"
				r.Cleanup = &taskworkspace.CleanupResult{Removed: true}
				return r, nil
			default:
				t.Fatalf("unexpected Node call %s", method)
				return taskworkspace.Record{}, nil
			}
		})
		ready := prepareReclaimFixture(t, c)
		if _, err := st.MutateTaskWorkspace(ctx, testTodoID, ready.OperationID, ready.Revision, "acquire", "launch_old"); err != nil {
			t.Fatal(err)
		}
		closed := time.Now().UTC().Truncate(time.Microsecond)
		setReclaimRetention(t, c, st, taskworkspace.RetentionImmediate, closed.Add(-time.Hour))
		setReclaimClosed(t, st, true, closed)

		at := closed.Add(time.Minute)
		for range 10 {
			c.ReclaimClosed(ctx, at)
		}
		if reclaimCalls != 10 {
			t.Fatalf("intact busy worktree reclaimCalls = %d, want 10 (never deferred or paused)", reclaimCalls)
		}
		kept, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || kept == nil || kept.ReclaimFailures != nil || kept.ReclaimPaused(closed) || kept.State != "ready" || len(kept.Uses) != 1 {
			t.Fatalf("intact busy worktree unexpectedly deferred or altered: %+v %v", kept, err)
		}
		busy = false
		c.ReclaimClosed(ctx, at.Add(time.Hour))
		removed, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || removed == nil || removed.State != "removed" || len(removed.Uses) != 0 {
			t.Fatalf("intact busy worktree did not reclaim after agent stopped: %+v %v", removed, err)
		}
	})

	t.Run("open terminal after workspace_drift stays protected without dead-letter", func(t *testing.T) {
		ctx := t.Context()
		var reclaimCalls int
		c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
			req := params.(taskworkspace.Request)
			switch method {
			case "task.workspace.prepare":
				return readyReceipt(req), nil
			case "task.workspace.inspect":
				r := readyReceipt(req)
				r.Uses = []string{"launch_old"}
				r.Error = taskworkspace.Failure("workspace_drift", "inspect", req.OperationID, "", req.Plan.RootPath)
				return r, nil
			case "task.workspace.reclaim":
				reclaimCalls++
				r := readyReceipt(req)
				r.ReclaimAttempt = req.Reclaim.Attempt
				r.Uses = []string{"launch_old"}
				r.Error = taskworkspace.Failure("worktree_terminal_open", taskworkspace.ReclaimMethod, req.OperationID, "", req.Plan.RootPath)
				return r, nil
			default:
				t.Fatalf("unexpected Node call %s", method)
				return taskworkspace.Record{}, nil
			}
		})
		ready := prepareReclaimFixture(t, c)
		if _, err := st.MutateTaskWorkspace(ctx, testTodoID, ready.OperationID, ready.Revision, "acquire", "launch_old"); err != nil {
			t.Fatal(err)
		}
		closed := time.Now().UTC().Truncate(time.Microsecond)
		setReclaimRetention(t, c, st, taskworkspace.RetentionImmediate, closed.Add(-time.Hour))
		setReclaimClosed(t, st, true, closed)

		at := closed.Add(time.Minute)
		for range 10 {
			c.ReclaimClosed(ctx, at)
		}
		if reclaimCalls != 10 {
			t.Fatalf("open terminal reclaimCalls = %d, want 10", reclaimCalls)
		}
		kept, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || kept == nil || kept.ReclaimFailures != nil || kept.ReclaimPaused(closed) || kept.State != "ready" || len(kept.Uses) != 1 {
			t.Fatalf("open terminal unexpectedly deferred or altered: %+v %v", kept, err)
		}
	})

	t.Run("changed receipt resets drift-busy backoff and identity mismatch skips reclaim", func(t *testing.T) {
		ctx := t.Context()
		sessionID := "sess_1"
		mismatch := false
		var reclaimCalls int
		c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
			req := params.(taskworkspace.Request)
			switch method {
			case "task.workspace.prepare":
				return readyReceipt(req), nil
			case "task.workspace.inspect":
				r := readyReceipt(req)
				r.Uses = []string{"launch_old"}
				r.Launch = &taskworkspace.Launch{UseID: "launch_old", SessionID: sessionID}
				r.Error = taskworkspace.Failure("workspace_drift", "inspect", req.OperationID, "", req.Plan.RootPath)
				if mismatch {
					r.NodeOperationID = "op_other"
				}
				return r, nil
			case "task.workspace.reclaim":
				reclaimCalls++
				r := readyReceipt(req)
				r.ReclaimAttempt = req.Reclaim.Attempt
				r.Uses = []string{"launch_old"}
				r.Launch = &taskworkspace.Launch{UseID: "launch_old", SessionID: sessionID}
				r.Error = taskworkspace.Failure("worktree_in_use", taskworkspace.ReclaimMethod, req.OperationID, "", req.Plan.RootPath)
				return r, nil
			default:
				t.Fatalf("unexpected Node call %s", method)
				return taskworkspace.Record{}, nil
			}
		})
		ready := prepareReclaimFixture(t, c)
		if _, err := st.MutateTaskWorkspace(ctx, testTodoID, ready.OperationID, ready.Revision, "acquire", "launch_old"); err != nil {
			t.Fatal(err)
		}
		closed := time.Now().UTC().Truncate(time.Microsecond)
		setReclaimRetention(t, c, st, taskworkspace.RetentionImmediate, closed.Add(-time.Hour))
		setReclaimClosed(t, st, true, closed)

		at := closed.Add(time.Minute)
		c.ReclaimClosed(ctx, at)
		at = at.Add(time.Hour)
		c.ReclaimClosed(ctx, at)
		// Count is now 2 (backoff 2h). Changing the observed session resets backoff back to 1h.
		sessionID = "sess_2"
		at = at.Add(2 * time.Hour)
		c.ReclaimClosed(ctx, at)
		cur, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || cur == nil || cur.ReclaimDeferred(closed, at.Add(time.Hour)) {
			t.Fatalf("changed receipt should reset backoff to 1h, got %+v %v", cur, err)
		}
		// Mismatched identity during drift inspect must skip reclaim and dead-letter.
		mismatch = true
		beforeReclaim := reclaimCalls
		at = at.Add(time.Hour)
		for range 10 {
			c.ReclaimClosed(ctx, at)
		}
		if reclaimCalls != beforeReclaim {
			t.Fatalf("identity mismatch triggered reclaim: before=%d after=%d", beforeReclaim, reclaimCalls)
		}
		paused, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
		if err != nil || paused == nil || !paused.ReclaimPaused(closed) || paused.ReclaimError == nil || paused.ReclaimError.Code != "identity_mismatch" {
			t.Fatalf("expected dead-lettered identity_mismatch, got %+v %v", paused, err)
		}
	})
}
