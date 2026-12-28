package handover_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

type traceCtxKey struct{}

// ctxHost wraps a fakeHost to enforce context cancellation (as real IPC/socket
// hosts do) and optionally record observed deadlines or run a hook on List/Probe.
type ctxHost struct {
	*fakeHost

	mu             sync.Mutex
	onList         func(context.Context) error
	onProbe        func(context.Context, sessionhost.Ref) error
	attachDeadline []time.Duration
	probeDeadline  []time.Duration
	attachTrace    []string
}

func (h *ctxHost) List(ctx context.Context) ([]sessionhost.Hosted, error) {
	h.mu.Lock()
	fn := h.onList
	h.mu.Unlock()
	if fn != nil {
		if err := fn(ctx); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return h.fakeHost.List(ctx)
}

func (h *ctxHost) Probe(ctx context.Context, ref sessionhost.Ref) (sessionhost.Health, error) {
	if err := ctx.Err(); err != nil {
		return sessionhost.Health{}, err
	}
	if dl, ok := ctx.Deadline(); ok {
		h.mu.Lock()
		h.probeDeadline = append(h.probeDeadline, time.Until(dl))
		h.mu.Unlock()
	}
	h.mu.Lock()
	fn := h.onProbe
	h.mu.Unlock()
	if fn != nil {
		if err := fn(ctx, ref); err != nil {
			return sessionhost.Health{}, err
		}
	}
	return h.fakeHost.Probe(ctx, ref)
}

func (h *ctxHost) Attach(ctx context.Context, ref sessionhost.Ref, cursor sessionhost.Cursor) (sessionhost.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.mu.Lock()
	if dl, ok := ctx.Deadline(); ok {
		h.attachDeadline = append(h.attachDeadline, time.Until(dl))
	}
	if v, ok := ctx.Value(traceCtxKey{}).(string); ok {
		h.attachTrace = append(h.attachTrace, v)
	}
	h.mu.Unlock()
	return h.fakeHost.Attach(ctx, ref, cursor)
}

type ctxRig struct {
	dir     string
	store   handover.Store
	stdio   *ctxHost
	pty     *ctxHost
	spawner *fakeSpawner
	locker  *fakeLocker
	c       *handover.Coordinator
}

func newCtxRig(t *testing.T, opts ...handover.Option) *ctxRig {
	t.Helper()
	stdio := &ctxHost{fakeHost: newFakeHost(sessionhost.KindStdio, sessionhost.ImplNodeRunner, 100)}
	pty := &ctxHost{fakeHost: newFakeHost(sessionhost.KindPTY, sessionhost.ImplHerdr, 500)}
	stdio.add("conv-a", "claude", false)
	stdio.add("conv-b", "codex", false)
	stdio.add("agy-companion", "agy", true)
	pty.add("conv-t", "terminal:claude", false)
	dir := t.TempDir()
	store := handover.NewStore(dir)
	spawner := &fakeSpawner{}
	locker := &fakeLocker{}
	all := append([]handover.Option{
		handover.WithClock(func() time.Time { return clock }),
		handover.WithInstance("node-old"),
	}, opts...)
	c, err := handover.New(store, []sessionhost.Host{stdio, pty}, spawner, locker, all...)
	if err != nil {
		t.Fatal(err)
	}
	return &ctxRig{dir: dir, store: store, stdio: stdio, pty: pty, spawner: spawner, locker: locker, c: c}
}

func TestRunRollbackSucceedsWhenCallerCanceledDuringSpawn(t *testing.T) {
	r := newCtxRig(t)
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), traceCtxKey{}, "trace-spawn"))
	r.spawner.spawn = func(sctx context.Context, _ sessionhost.Snapshot) error {
		cancel()
		return sctx.Err()
	}
	var rollbackTrace string
	r.spawner.rollback = func(rctx context.Context, _ sessionhost.Snapshot) error {
		if err := rctx.Err(); err != nil {
			return err
		}
		rollbackTrace, _ = rctx.Value(traceCtxKey{}).(string)
		return nil
	}

	report, attached, err := r.c.Run(ctx, "update-cancel-spawn")
	if !errors.Is(err, handover.ErrRolledBack) {
		t.Fatalf("Run err = %v, want ErrRolledBack", err)
	}
	if report.Outcome != sessionhost.OutcomeRolledBack || report.RollbackCause != "" {
		t.Fatalf("rollback failed under canceled caller ctx: %+v", report)
	}
	if got := convs(attached); !slices.Equal(got, everyone) {
		t.Fatalf("attached after rollback = %v, want %v", got, everyone)
	}
	if rollbackTrace != "trace-spawn" {
		t.Fatalf("rollback context value = %q, want %q", rollbackTrace, "trace-spawn")
	}
}

func TestRunRollbackSucceedsWhenCallerCanceledDuringVerify(t *testing.T) {
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), traceCtxKey{}, "trace-verify"))
	r := newCtxRig(t, handover.WithVerify(func(vctx context.Context, _ sessionhost.Report) error {
		cancel()
		return vctx.Err()
	}))
	r.spawner.rollback = func(rctx context.Context, _ sessionhost.Snapshot) error {
		return rctx.Err()
	}

	report, attached, err := r.c.Run(ctx, "update-cancel-verify")
	if !errors.Is(err, handover.ErrRolledBack) {
		t.Fatalf("Run err = %v, want ErrRolledBack", err)
	}
	if report.Outcome != sessionhost.OutcomeRolledBack || report.RollbackCause != "" {
		t.Fatalf("rollback failed under canceled verify ctx: %+v", report)
	}
	if got := convs(attached); !slices.Equal(got, everyone) {
		t.Fatalf("attached after rollback = %v, want %v", got, everyone)
	}
}

func TestRunUndoSnapshotSucceedsWhenCallerCanceledMidSnapshot(t *testing.T) {
	r := newCtxRig(t)
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), traceCtxKey{}, "trace-snap"))
	// stdio detaches first; cancel ctx when pty.List runs so undoSnapshot must
	// reattach all 3 detached stdio sessions using a live rollback context.
	r.pty.onList = func(lctx context.Context) error {
		cancel()
		return lctx.Err()
	}
	r.spawner.rollback = func(rctx context.Context, _ sessionhost.Snapshot) error {
		return rctx.Err()
	}

	report, attached, err := r.c.Run(ctx, "update-cancel-snap")
	if !errors.Is(err, handover.ErrRolledBack) {
		t.Fatalf("Run err = %v, want ErrRolledBack", err)
	}
	if report.FailedStage != sessionhost.StageSnapshot || report.Outcome != sessionhost.OutcomeRolledBack || report.RollbackCause != "" {
		t.Fatalf("undoSnapshot failed under canceled caller ctx: %+v", report)
	}
	want := []sessionhost.ConvID{"agy-companion", "conv-a", "conv-b"}
	if got := convs(attached); !slices.Equal(got, want) {
		t.Fatalf("reattached = %v, want %v", got, want)
	}
	if len(r.stdio.attachTrace) != 3 || r.stdio.attachTrace[0] != "trace-snap" {
		t.Fatalf("attach context values = %v, want 3 entries with trace-snap", r.stdio.attachTrace)
	}
}

func TestResumeRollbackSucceedsWhenCallerCanceledDuringVerify(t *testing.T) {
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), traceCtxKey{}, "trace-resume"))
	r := newCtxRig(t, handover.WithVerify(func(vctx context.Context, _ sessionhost.Report) error {
		cancel()
		return vctx.Err()
	}))
	var rollbackTrace string
	r.spawner.rollback = func(rctx context.Context, _ sessionhost.Snapshot) error {
		if err := rctx.Err(); err != nil {
			return err
		}
		rollbackTrace, _ = rctx.Value(traceCtxKey{}).(string)
		return nil
	}
	snap := sessionhost.Snapshot{Update: "update-resume", Generation: 1}
	for _, h := range []*ctxHost{r.stdio, r.pty} {
		listed, err := h.fakeHost.List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range listed {
			if e.Companion {
				snap.Companions = append(snap.Companions, e)
			} else {
				snap.Entries = append(snap.Entries, e)
			}
		}
	}
	if _, err := r.store.Write(snap); err != nil {
		t.Fatal(err)
	}

	report, attached, err := r.c.Resume(ctx, 1)
	if !errors.Is(err, handover.ErrRolledBack) {
		t.Fatalf("Resume err = %v, want ErrRolledBack", err)
	}
	if attached != nil {
		t.Fatalf("Resume returned attached %v on rollback", convs(attached))
	}
	if report.Outcome != sessionhost.OutcomeRolledBack || report.RollbackCause != "" {
		t.Fatalf("Resume rollback failed under canceled caller ctx: %+v", report)
	}
	if rollbackTrace != "trace-resume" {
		t.Fatalf("Resume rollback context value = %q, want %q", rollbackTrace, "trace-resume")
	}
}

func TestTakeBackAndRollbackUseRollbackLimitNotVerifyLimit(t *testing.T) {
	const (
		verifyLimit   = 50 * time.Millisecond
		rollbackLimit = 5 * time.Second
	)
	t.Run("take_back", func(t *testing.T) {
		r := newCtxRig(t,
			handover.WithLimit(sessionhost.StageVerify, verifyLimit),
			handover.WithLimit(sessionhost.StageRollback, rollbackLimit),
		)
		snap := sessionhost.Snapshot{Update: "update-tb", Generation: 1}
		for _, h := range []*ctxHost{r.stdio, r.pty} {
			listed, err := h.fakeHost.List(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range listed {
				if e.Companion {
					snap.Companions = append(snap.Companions, e)
				} else {
					snap.Entries = append(snap.Entries, e)
				}
			}
		}
		if _, err := r.store.Write(snap); err != nil {
			t.Fatal(err)
		}

		report, attached, err := r.c.TakeBack(context.Background(), 1)
		if err != nil || report.Outcome != sessionhost.OutcomeRolledBack || len(attached) != 4 {
			t.Fatalf("TakeBack = %+v, %d, %v", report, len(attached), err)
		}
		for _, rem := range append(slices.Clone(r.stdio.probeDeadline), r.stdio.attachDeadline...) {
			if rem < time.Second {
				t.Fatalf("TakeBack reattach deadline remaining = %v, want governed by StageRollback (%v) rather than StageVerify (%v)",
					rem, rollbackLimit, verifyLimit)
			}
		}
	})

	t.Run("run_rollback", func(t *testing.T) {
		r := newCtxRig(t,
			handover.WithLimit(sessionhost.StageVerify, verifyLimit),
			handover.WithLimit(sessionhost.StageRollback, rollbackLimit),
		)
		r.spawner.spawn = func(context.Context, sessionhost.Snapshot) error {
			return errors.New("spawn failed")
		}

		report, attached, err := r.c.Run(context.Background(), "update-rb-limit")
		if !errors.Is(err, handover.ErrRolledBack) || report.Outcome != sessionhost.OutcomeRolledBack || len(attached) != 4 {
			t.Fatalf("Run rollback = %+v, %d, %v", report, len(attached), err)
		}
		for _, rem := range append(slices.Clone(r.stdio.probeDeadline), r.stdio.attachDeadline...) {
			if rem < time.Second {
				t.Fatalf("Run rollback reattach deadline remaining = %v, want governed by StageRollback (%v) rather than StageVerify (%v)",
					rem, rollbackLimit, verifyLimit)
			}
		}
	})
}

func TestRollbackContextAndLimitInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scenario := rapid.SampledFrom([]string{
			"snapshot_cancel",
			"spawn_cancel",
			"verify_cancel",
			"resume_verify_cancel",
			"takeback",
		}).Draw(rt, "scenario")
		// Choose distinct verify/rollback budgets well above execution overhead (>50ms)
		// so deadline-ratio checks are exact and never race wall time.
		verifyMs := rapid.IntRange(200, 1000).Draw(rt, "verify_ms")
		rollbackMs := rapid.IntRange(2500, 8000).Draw(rt, "rollback_ms")
		if rapid.Bool().Draw(rt, "swap_limits") {
			verifyMs, rollbackMs = rollbackMs, verifyMs
		}
		verifyLimit := time.Duration(verifyMs) * time.Millisecond
		rollbackLimit := time.Duration(rollbackMs) * time.Millisecond

		r := newCtxRig(t,
			handover.WithLimit(sessionhost.StageVerify, verifyLimit),
			handover.WithLimit(sessionhost.StageRollback, rollbackLimit),
		)
		traceVal := "trace-" + scenario
		ctx, cancel := context.WithCancel(context.WithValue(context.Background(), traceCtxKey{}, traceVal))
		defer cancel()

		var rollbackObservedErr error
		var rollbackObservedRem time.Duration
		var rollbackObservedTrace string
		var rollbackRan bool
		r.spawner.rollback = func(rctx context.Context, _ sessionhost.Snapshot) error {
			rollbackRan = true
			rollbackObservedErr = rctx.Err()
			if dl, ok := rctx.Deadline(); ok {
				rollbackObservedRem = time.Until(dl)
			}
			rollbackObservedTrace, _ = rctx.Value(traceCtxKey{}).(string)
			return rctx.Err()
		}

		writeSnap := func() {
			snap := sessionhost.Snapshot{Update: "u-rapid", Generation: 1}
			for _, h := range []*ctxHost{r.stdio, r.pty} {
				listed, err := h.fakeHost.List(context.Background())
				if err != nil {
					rt.Fatal(err)
				}
				for _, e := range listed {
					if e.Companion {
						snap.Companions = append(snap.Companions, e)
					} else {
						snap.Entries = append(snap.Entries, e)
					}
				}
			}
			if _, err := r.store.Write(snap); err != nil {
				rt.Fatal(err)
			}
		}

		switch scenario {
		case "snapshot_cancel":
			r.pty.onList = func(lctx context.Context) error {
				cancel()
				return lctx.Err()
			}
			report, attached, err := r.c.Run(ctx, "u-rapid")
			if !errors.Is(err, handover.ErrRolledBack) || report.Outcome != sessionhost.OutcomeRolledBack || report.RollbackCause != "" {
				rt.Fatalf("snapshot_cancel: report=%+v err=%v", report, err)
			}
			if len(attached) != 3 {
				rt.Fatalf("snapshot_cancel: reattached=%d want 3", len(attached))
			}
		case "spawn_cancel":
			r.spawner.spawn = func(sctx context.Context, _ sessionhost.Snapshot) error {
				cancel()
				return sctx.Err()
			}
			report, attached, err := r.c.Run(ctx, "u-rapid")
			if !errors.Is(err, handover.ErrRolledBack) || report.Outcome != sessionhost.OutcomeRolledBack || report.RollbackCause != "" {
				rt.Fatalf("spawn_cancel: report=%+v err=%v", report, err)
			}
			if len(attached) != 4 {
				rt.Fatalf("spawn_cancel: reattached=%d want 4", len(attached))
			}
			for _, rem := range r.stdio.attachDeadline {
				if rem > rollbackLimit+50*time.Millisecond || rem < rollbackLimit-150*time.Millisecond {
					rt.Fatalf("spawn_cancel: rollback attach budget=%v want ~%v (verify=%v)", rem, rollbackLimit, verifyLimit)
				}
			}
		case "verify_cancel":
			var verifyRem time.Duration
			r = newCtxRig(t,
				handover.WithLimit(sessionhost.StageVerify, verifyLimit),
				handover.WithLimit(sessionhost.StageRollback, rollbackLimit),
				handover.WithVerify(func(vctx context.Context, _ sessionhost.Report) error {
					if dl, ok := vctx.Deadline(); ok {
						verifyRem = time.Until(dl)
					}
					cancel()
					return vctx.Err()
				}),
			)
			r.spawner.rollback = func(rctx context.Context, _ sessionhost.Snapshot) error {
				rollbackRan = true
				rollbackObservedErr = rctx.Err()
				if dl, ok := rctx.Deadline(); ok {
					rollbackObservedRem = time.Until(dl)
				}
				rollbackObservedTrace, _ = rctx.Value(traceCtxKey{}).(string)
				return rctx.Err()
			}
			report, attached, err := r.c.Run(ctx, "u-rapid")
			if !errors.Is(err, handover.ErrRolledBack) || report.Outcome != sessionhost.OutcomeRolledBack || report.RollbackCause != "" {
				rt.Fatalf("verify_cancel: report=%+v err=%v", report, err)
			}
			if len(attached) != 4 {
				rt.Fatalf("verify_cancel: reattached=%d want 4", len(attached))
			}
			if verifyRem > verifyLimit+50*time.Millisecond || verifyRem < verifyLimit-150*time.Millisecond {
				rt.Fatalf("verify_cancel: verify budget=%v want ~%v", verifyRem, verifyLimit)
			}
			// Last 3 attaches on stdio are from rollback take-back.
			rbAttaches := r.stdio.attachDeadline[len(r.stdio.attachDeadline)-3:]
			for _, rem := range rbAttaches {
				if rem > rollbackLimit+50*time.Millisecond || rem < rollbackLimit-150*time.Millisecond {
					rt.Fatalf("verify_cancel: rollback attach budget=%v want ~%v (verify=%v)", rem, rollbackLimit, verifyLimit)
				}
			}
		case "resume_verify_cancel":
			r = newCtxRig(t,
				handover.WithLimit(sessionhost.StageVerify, verifyLimit),
				handover.WithLimit(sessionhost.StageRollback, rollbackLimit),
				handover.WithVerify(func(vctx context.Context, _ sessionhost.Report) error {
					cancel()
					return vctx.Err()
				}),
			)
			r.spawner.rollback = func(rctx context.Context, _ sessionhost.Snapshot) error {
				rollbackRan = true
				rollbackObservedErr = rctx.Err()
				if dl, ok := rctx.Deadline(); ok {
					rollbackObservedRem = time.Until(dl)
				}
				rollbackObservedTrace, _ = rctx.Value(traceCtxKey{}).(string)
				return rctx.Err()
			}
			writeSnap()
			report, attached, err := r.c.Resume(ctx, 1)
			if !errors.Is(err, handover.ErrRolledBack) || attached != nil || report.Outcome != sessionhost.OutcomeRolledBack || report.RollbackCause != "" {
				rt.Fatalf("resume_verify_cancel: report=%+v err=%v", report, err)
			}
		case "takeback":
			writeSnap()
			report, attached, err := r.c.TakeBack(ctx, 1)
			if err != nil || report.Outcome != sessionhost.OutcomeRolledBack || len(attached) != 4 {
				rt.Fatalf("takeback: report=%+v len=%d err=%v", report, len(attached), err)
			}
			for _, rem := range append(slices.Clone(r.stdio.probeDeadline), r.stdio.attachDeadline...) {
				if rem > rollbackLimit+50*time.Millisecond || rem < rollbackLimit-150*time.Millisecond {
					rt.Fatalf("takeback: budget=%v want ~%v (verify=%v)", rem, rollbackLimit, verifyLimit)
				}
			}
			return
		}

		if !rollbackRan {
			rt.Fatal("expected rollback hook to run")
		}
		if rollbackObservedErr != nil {
			rt.Fatalf("rollback hook got canceled context: %v", rollbackObservedErr)
		}
		if rollbackObservedTrace != traceVal {
			rt.Fatalf("rollback hook trace = %q, want %q", rollbackObservedTrace, traceVal)
		}
		if rollbackObservedRem > rollbackLimit+50*time.Millisecond || rollbackObservedRem < rollbackLimit-150*time.Millisecond {
			rt.Fatalf("rollback hook budget = %v, want ~%v", rollbackObservedRem, rollbackLimit)
		}
	})
}
