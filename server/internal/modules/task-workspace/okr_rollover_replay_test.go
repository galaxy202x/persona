package taskworkspace

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
	"pgregory.net/rapid"
)

func TestRolloverReplayRejectsCrossActionAndConflictingNextPayloads(t *testing.T) {
	t.Run("archive_only_does_not_replay_after_archive_and_start_next", func(t *testing.T) {
		store, _, _ := newGuidanceStore(t)
		ctx := t.Context()
		okrAuthorize(t, store, "dir-1", "tenure-1")
		if _, err := store.saveCycle(ctx, okrCycleRequest("dir-1", "tenure-1", "cycle-1", okrwire.CycleStatusActive)); err != nil {
			t.Fatal(err)
		}

		next := okrCycleRequest("", "tenure-1", "cycle-2", okrwire.CycleStatusDraft)
		if _, err := store.rollover(ctx, okrwire.RolloverRequest{
			DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-1", ExpectedRevision: 1,
			Action:    okrwire.RolloverArchiveAndStartNext,
			NextCycle: &okrwire.CycleInput{Cycle: next.Cycle, Metrics: next.Metrics, Series: next.Series},
		}); err != nil {
			t.Fatalf("archive_and_start_next: %v", err)
		}

		// A stale archive_only request for cycle-1 must conflict, never falsely replay.
		res, err := store.rollover(ctx, okrwire.RolloverRequest{
			DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-1", ExpectedRevision: 1,
			Action: okrwire.RolloverArchiveOnly,
		})
		if !errors.Is(err, errOKRConflict) {
			t.Fatalf("stale archive_only after archive_and_start_next = (%+v, %v), want errOKRConflict", res, err)
		}

		// Even after cycle-2 is archived (clearing the active pointer), cycle-1 still has a
		// committed successor, so a stale archive_only for cycle-1 must still conflict.
		if _, err := store.rollover(ctx, okrwire.RolloverRequest{
			DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-2", ExpectedRevision: 1,
			Action: okrwire.RolloverArchiveOnly,
		}); err != nil {
			t.Fatalf("archive cycle-2: %v", err)
		}
		res, err = store.rollover(ctx, okrwire.RolloverRequest{
			DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-1", ExpectedRevision: 1,
			Action: okrwire.RolloverArchiveOnly,
		})
		if !errors.Is(err, errOKRConflict) {
			t.Fatalf("stale archive_only after successor archived = (%+v, %v), want errOKRConflict", res, err)
		}
	})

	t.Run("archive_only_does_not_replay_non_rollover_archive", func(t *testing.T) {
		store, _, _ := newGuidanceStore(t)
		ctx := t.Context()
		okrAuthorize(t, store, "dir-1", "tenure-1")
		c := okrCycleRequest("dir-1", "tenure-1", "cycle-1", okrwire.CycleStatusActive)
		if _, err := store.saveCycle(ctx, c); err != nil {
			t.Fatal(err)
		}
		// Directly archive via saveCycle without setting CyclePhaseClosed.
		c.ExpectedRevision = 1
		c.Cycle.Status = okrwire.CycleStatusArchived
		c.Cycle.Phase = okrwire.CyclePhaseTracking
		if _, err := store.saveCycle(ctx, c); err != nil {
			t.Fatal(err)
		}

		res, err := store.rollover(ctx, okrwire.RolloverRequest{
			DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-1", ExpectedRevision: 1,
			Action: okrwire.RolloverArchiveOnly,
		})
		if !errors.Is(err, errOKRConflict) {
			t.Fatalf("archive_only after direct non-closed save = (%+v, %v), want errOKRConflict", res, err)
		}
	})

	t.Run("archive_and_start_next_rejects_mismatched_or_invalid_next_payload_on_replay", func(t *testing.T) {
		store, _, _ := newGuidanceStore(t)
		ctx := t.Context()
		okrAuthorize(t, store, "dir-1", "tenure-1")
		if _, err := store.saveCycle(ctx, okrCycleRequest("dir-1", "tenure-1", "cycle-1", okrwire.CycleStatusActive)); err != nil {
			t.Fatal(err)
		}

		nextA := okrCycleRequest("", "tenure-1", "", okrwire.CycleStatusDraft)
		nextA.Cycle.Title = "Cycle A"
		nextA.Cycle.Objective = "Ship objective A"
		reqA := okrwire.RolloverRequest{
			DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-1", ExpectedRevision: 1,
			Action:    okrwire.RolloverArchiveAndStartNext,
			NextCycle: &okrwire.CycleInput{Cycle: nextA.Cycle, Metrics: nextA.Metrics, Series: nextA.Series},
		}
		first, err := store.rollover(ctx, reqA)
		if err != nil || first.Replayed || first.Next == nil || first.Next.Cycle.ID != "cycle-1-next" {
			t.Fatalf("initial rollover = (%+v, %v)", first, err)
		}

		// Exact retry replays cleanly.
		replay, err := store.rollover(ctx, reqA)
		if err != nil || !replay.Replayed || replay.Next == nil || replay.Next.Cycle.ID != "cycle-1-next" {
			t.Fatalf("exact retry = (%+v, %v), want Replayed=true", replay, err)
		}

		// Competing request with default ID ("cycle-1-next") but different objective must conflict.
		nextB := okrCycleRequest("", "tenure-1", "", okrwire.CycleStatusDraft)
		nextB.Cycle.Title = "Cycle A"
		nextB.Cycle.Objective = "Ship completely different objective B"
		res, err := store.rollover(ctx, okrwire.RolloverRequest{
			DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-1", ExpectedRevision: 1,
			Action:    okrwire.RolloverArchiveAndStartNext,
			NextCycle: &okrwire.CycleInput{Cycle: nextB.Cycle, Metrics: nextB.Metrics, Series: nextB.Series},
		})
		if !errors.Is(err, errOKRConflict) {
			t.Fatalf("conflicting next objective = (%+v, %v), want errOKRConflict", res, err)
		}

		// Invalid next_cycle payload (no metrics) must conflict, never falsely replay.
		res, err = store.rollover(ctx, okrwire.RolloverRequest{
			DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-1", ExpectedRevision: 1,
			Action:    okrwire.RolloverArchiveAndStartNext,
			NextCycle: &okrwire.CycleInput{Cycle: okrwire.Cycle{ID: "cycle-1-next"}},
		})
		if !errors.Is(err, errOKRConflict) {
			t.Fatalf("invalid next payload = (%+v, %v), want errOKRConflict", res, err)
		}
	})
}

func TestRapidRolloverReplayConsistency(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		records := newMemoryRecords()
		store := newOKRStore(records)
		baseTime := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
		store.now = func() time.Time { return baseTime }
		ctx := context.Background()

		if _, err := store.setControls(ctx, okrwire.ControlsPatch{
			DirectionID: "dir-prop", TenureID: "tenure-prop",
			TargetAccepted: okrBool(true), CollectionAuthorized: okrBool(true),
		}); err != nil {
			rt.Fatalf("controls: %v", err)
		}
		if _, err := store.saveCycle(ctx, okrCycleRequest("dir-prop", "tenure-prop", "c1", okrwire.CycleStatusActive)); err != nil {
			rt.Fatalf("saveCycle: %v", err)
		}

		initialStartNext := rapid.Bool().Draw(rt, "initial_start_next")
		titleA := rapid.SampledFrom([]string{"Alpha", "Beta", "Gamma"}).Draw(rt, "title_a")
		objA := rapid.SampledFrom([]string{"Obj-1", "Obj-2", "Obj-3"}).Draw(rt, "obj_a")
		explicitID := rapid.SampledFrom([]okrwire.CycleID{"", "c2", "c-next"}).Draw(rt, "explicit_id")

		makeNextReq := func(id okrwire.CycleID, title, obj string) okrwire.RolloverRequest {
			n := okrCycleRequest("", "tenure-prop", string(id), okrwire.CycleStatusDraft)
			n.Cycle.Title = title
			n.Cycle.Objective = obj
			return okrwire.RolloverRequest{
				DirectionID: "dir-prop", TenureID: "tenure-prop", CycleID: "c1", ExpectedRevision: 1,
				Action:    okrwire.RolloverArchiveAndStartNext,
				NextCycle: &okrwire.CycleInput{Cycle: n.Cycle, Metrics: n.Metrics, Series: n.Series},
			}
		}
		archiveOnlyReq := okrwire.RolloverRequest{
			DirectionID: "dir-prop", TenureID: "tenure-prop", CycleID: "c1", ExpectedRevision: 1,
			Action: okrwire.RolloverArchiveOnly,
		}

		var initialReq okrwire.RolloverRequest
		if initialStartNext {
			initialReq = makeNextReq(explicitID, titleA, objA)
		} else {
			initialReq = archiveOnlyReq
		}
		first, err := store.rollover(ctx, initialReq)
		if err != nil || first.Replayed {
			rt.Fatalf("initial rollover failed: res=%+v err=%v", first, err)
		}

		// Advance clock before replay to ensure deterministic replay normalization does not depend on wall-clock drift.
		store.now = func() time.Time { return baseTime.Add(5 * time.Minute) }

		// Exact retry of the winning action must always replay cleanly.
		retry, err := store.rollover(ctx, initialReq)
		if err != nil || !retry.Replayed || retry.Action != initialReq.Action {
			rt.Fatalf("exact retry failed: res=%+v err=%v", retry, err)
		}

		// Opposite action with the same ExpectedRevision must always conflict.
		if initialStartNext {
			if res, err := store.rollover(ctx, archiveOnlyReq); !errors.Is(err, errOKRConflict) {
				rt.Fatalf("archive_only after archive_and_start_next: res=%+v err=%v, want errOKRConflict", res, err)
			}
			// Mutated title or objective for archive_and_start_next must also conflict.
			otherTitle := titleA + "-changed"
			if res, err := store.rollover(ctx, makeNextReq(explicitID, otherTitle, objA)); !errors.Is(err, errOKRConflict) {
				rt.Fatalf("mutated title replay: res=%+v err=%v, want errOKRConflict", res, err)
			}
			otherObj := objA + "-changed"
			if res, err := store.rollover(ctx, makeNextReq(explicitID, titleA, otherObj)); !errors.Is(err, errOKRConflict) {
				rt.Fatalf("mutated objective replay: res=%+v err=%v, want errOKRConflict", res, err)
			}
		} else {
			if res, err := store.rollover(ctx, makeNextReq(explicitID, titleA, objA)); !errors.Is(err, errOKRConflict) {
				rt.Fatalf("archive_and_start_next after archive_only: res=%+v err=%v, want errOKRConflict", res, err)
			}
		}
	})
}
