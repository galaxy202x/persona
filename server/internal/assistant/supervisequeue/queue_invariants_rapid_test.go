package supervisequeue

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidPickRelayIndexPriorityAndStuckSafety(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	const maxWait = 5 * time.Minute
	ranks := []int{RankAnswer, RankDecision, RankUrgentP0, RankUrgent, RankReport, RankHandover, RankOther}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 12).Draw(rt, "n")
		urgentRelay := rapid.Bool().Draw(rt, "urgentRelay")
		items := make([]RelayCandidate, n)
		for i := range n {
			var hold time.Duration
			if rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("held_%d", i)) == 0 {
				hold = time.Duration(rapid.IntRange(1, 300).Draw(rt, fmt.Sprintf("holdSec_%d", i))) * time.Second
			}
			stuck := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("stuck_%d", i)) == 0
			owner := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("owner_%d", i)) == 0
			rank := rapid.SampledFrom(ranks).Draw(rt, fmt.Sprintf("rank_%d", i))
			urgentConv := rank == RankUrgentP0 || rank == RankUrgent
			var queuedSince time.Time
			switch rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("ageMode_%d", i)) {
			case 1:
				queuedSince = now.Add(-time.Duration(rapid.IntRange(1, 240).Draw(rt, fmt.Sprintf("freshAge_%d", i))) * time.Second)
			case 2:
				queuedSince = now.Add(-maxWait - time.Duration(rapid.IntRange(0, 600).Draw(rt, fmt.Sprintf("oldAge_%d", i)))*time.Second)
			case 3:
				queuedSince = now
			}
			items[i] = NewRelayCandidate(hold, stuck, owner, urgentConv, rank, queuedSince)
		}

		idx, wait := PickRelayIndex(items, now, maxWait, urgentRelay)

		isUnagedStuck := func(m RelayCandidate) bool {
			return m.stuck && (m.queuedSince.IsZero() || now.Sub(m.queuedSince) < maxWait)
		}
		var minHold time.Duration
		hasHealthy := false
		firstUnagedStuck := -1
		hasHealthyOwner := false
		hasHealthyAnswer := false
		hasHealthyDecision := false

		for j, m := range items {
			if m.hold > 0 {
				if minHold == 0 || m.hold < minHold {
					minHold = m.hold
				}
				continue
			}
			if isUnagedStuck(m) {
				if firstUnagedStuck < 0 {
					firstUnagedStuck = j
				}
				continue
			}
			hasHealthy = true
			if m.owner {
				hasHealthyOwner = true
			}
			if m.rank == RankAnswer {
				hasHealthyAnswer = true
			}
			if m.rank <= RankDecision {
				hasHealthyDecision = true
			}
		}

		if !hasHealthy && firstUnagedStuck < 0 {
			if idx != -1 || wait != minHold {
				rt.Fatalf("all held/empty: got (%d, %v), want (-1, %v)", idx, wait, minHold)
			}
			return
		}

		if idx < 0 || idx >= len(items) || wait != 0 {
			rt.Fatalf("eligible item existed: got (%d, %v)", idx, wait)
		}
		chosen := items[idx]
		if chosen.hold > 0 {
			rt.Fatalf("picked held item %d with hold %v", idx, chosen.hold)
		}
		if hasHealthy {
			if isUnagedStuck(chosen) {
				rt.Fatalf("picked unaged stuck item %d while healthy candidate existed", idx)
			}
			if hasHealthyOwner && !chosen.owner {
				rt.Fatalf("picked non-owner item %d while eligible owner candidate existed", idx)
			}
			if !hasHealthyOwner && hasHealthyAnswer && chosen.rank != RankAnswer {
				rt.Fatalf("picked rank %d while eligible RankAnswer existed", chosen.rank)
			}
			if !hasHealthyOwner && hasHealthyDecision && chosen.rank > RankDecision {
				rt.Fatalf("picked rank %d while eligible decision candidate existed", chosen.rank)
			}
		} else if idx != firstUnagedStuck {
			rt.Fatalf("all-stuck fallback picked %d, want first unaged stuck %d", idx, firstUnagedStuck)
		}
	})
}

func TestRapidCollectBacklogTotalOrderAndCompaction(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	todos := []string{"todo_a", "todo_b", "todo_c"}
	kinds := []struct {
		kind, report string
		handoff      bool
	}{
		{"stalled", "", false},
		{"overdue", "", false},
		{"report", "progress", false},
		{"idle", "", false},
		{"idle", "", true},
		{"ask", "", false},
		{"needs_you", "", false},
		{"report", "question", false},
		{"review", "", false},
		{"all_stopped", "", false},
		{"pr_merged", "", false},
	}

	drawTime := func(rt *rapid.T, label string) time.Time {
		if rapid.IntRange(0, 3).Draw(rt, label+"_zero") == 0 {
			return time.Time{}
		}
		return base.Add(time.Duration(rapid.IntRange(0, 30).Draw(rt, label+"_min")) * time.Minute)
	}

	rapid.Check(t, func(rt *rapid.T) {
		// 1. Verify strict weak ordering axioms (reflexivity, antisymmetry, transitivity) of compareBacklogItems.
		n := rapid.IntRange(1, 8).Draw(rt, "n")
		items := make([]indexedBacklogItem[testRelay, testSignal], n)
		queue := make([]testRelay, n)
		for i := range n {
			qAt := drawTime(rt, fmt.Sprintf("qAt_%d", i))
			at := drawTime(rt, fmt.Sprintf("at_%d", i))
			sigCount := rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("sigCount_%d", i))
			sigs := make([]testSignal, sigCount)
			for j := range sigCount {
				k := rapid.SampledFrom(kinds).Draw(rt, fmt.Sprintf("kind_%d_%d", i, j))
				todo := rapid.SampledFrom(todos).Draw(rt, fmt.Sprintf("todo_%d_%d", i, j))
				sigs[j] = testSignal{
					todo:    todo,
					kind:    k.kind,
					report:  k.report,
					key:     fmt.Sprintf("k-%d-%d", i, j),
					detail:  fmt.Sprintf("d-%d-%d", i, j),
					handoff: k.handoff,
					at:      drawTime(rt, fmt.Sprintf("sigAt_%d_%d", i, j)),
				}
			}
			msg := testRelay{
				tool:     "supervise",
				tag:      fmt.Sprintf("msg-%d", i),
				queuedAt: qAt,
				at:       at,
				urgent:   rapid.Bool().Draw(rt, fmt.Sprintf("urgent_%d", i)),
				signals:  sigs,
			}
			queue[i] = msg
			items[i] = indexedBacklogItem[testRelay, testSignal]{
				origIndex: i,
				msg:       msg,
				signals:   sigs,
				meta:      testItemMeta(msg),
			}
		}

		for i := range n {
			if compareBacklogItems(items[i], items[i]) != 0 {
				rt.Fatalf("compareBacklogItems not reflexive at %d", i)
			}
			for j := range n {
				cIJ := compareBacklogItems(items[i], items[j])
				cJI := compareBacklogItems(items[j], items[i])
				if cIJ != -cJI {
					rt.Fatalf("compareBacklogItems not antisymmetric for (%d,%d): %d vs %d", i, j, cIJ, cJI)
				}
				for k := range n {
					cJK := compareBacklogItems(items[j], items[k])
					cIK := compareBacklogItems(items[i], items[k])
					if cIJ <= 0 && cJK <= 0 && cIK > 0 {
						rt.Fatalf("compareBacklogItems violated transitivity for (%d,%d,%d): %d,%d,%d", i, j, k, cIJ, cJK, cIK)
					}
				}
			}
		}

		// 2. Verify CollectBacklog never drops non-prunable decision/handoff signals and yields unique keys.
		compacted, absorbed, _, stats := CollectBacklog(queue, testEligible, testItemMeta, testSignalMeta, mergeTestSignal)
		if stats.AbsorbedMessages() != len(absorbed) || len(absorbed) != n-1 {
			rt.Fatalf("absorbed count mismatch: len=%d stats=%+v want=%d", len(absorbed), stats, n-1)
		}

		mustKeep := map[string]bool{}
		for _, m := range queue {
			for _, g := range m.signals {
				if !IsSupersededTransient(g.kind, g.report, g.handoff) {
					mustKeep[g.id()] = true
				}
			}
		}
		seenOut := map[string]bool{}
		for _, g := range compacted {
			id := g.id()
			if seenOut[id] {
				rt.Fatalf("duplicate canonical signal key %q survived compaction", id)
			}
			seenOut[id] = true
		}
		for id := range mustKeep {
			if !seenOut[id] {
				rt.Fatalf("non-prunable signal %q was dropped by CollectBacklog", id)
			}
		}

		rem, ok := RemoveAbsorbed(queue, absorbed, testRelayEqual)
		if !ok || len(rem) != 1 || !testRelayEqual(rem[0], queue[0]) {
			rt.Fatalf("RemoveAbsorbed failed conservation: ok=%v len=%d", ok, len(rem))
		}
	})
}

func TestRapidDirectionDenoiseBatchAndTrackerStateMachine(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	dirs := []string{"lead-alpha", "lead-beta"}
	todos := []string{"todo_1", "todo_2", "todo_3", "todo_4"}
	bodies := []string{"waiting on CI", "rebuilding index", "checking lint"}

	rapid.Check(t, func(rt *rapid.T) {
		var tracker DirectionNoiseTracker
		type pendingOp struct {
			confirm  func()
			rollback func()
			compKeys []string
			at       time.Time
		}
		var pending []pendingOp
		confirmedAt := map[string][]time.Time{}
		now := base
		steps := rapid.IntRange(1, 20).Draw(rt, "steps")

		for step := range steps {
			switch rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("op_%d", step)) {
			case 0: // Filter a batch with mixed urgent + routine + repeated primary todos.
				count := rapid.IntRange(1, 6).Draw(rt, fmt.Sprintf("batch_%d", step))
				notices := make([]DirectionNotice, count)
				entries := make([]denoiseEntry, count)
				signals := make([]denoiseSignal, count)
				urgentTodos := map[string]int{}
				for i := range count {
					dir := rapid.SampledFrom(dirs).Draw(rt, fmt.Sprintf("dir_%d_%d", step, i))
					todo := rapid.SampledFrom(todos).Draw(rt, fmt.Sprintf("todo_%d_%d", step, i))
					body := rapid.SampledFrom(bodies).Draw(rt, fmt.Sprintf("body_%d_%d", step, i))
					urgent := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("urg_%d_%d", step, i)) == 0
					kind := "stalled"
					report := ""
					if urgent {
						kind = "report"
						report = "blocked"
						urgentTodos[todo]++
					}
					sk := fmt.Sprintf("k-%d-%d", step, i)
					notices[i] = DescribeDirectionNotice(dir, todo, kind, report, body, urgent, now, sk)
					entries[i] = denoiseEntry{todo: todo, kind: kind, report: report, text: body}
					signals[i] = denoiseSignal{direction: dir, todo: todo, kind: kind, report: report, key: sk, immediate: urgent, at: now}
				}

				// Verify FoldDirectionBatch never drops folded sibling attribution even when primary repeats.
				keptE, _, _, supIdx, _ := FoldDirectionBatch(entries, signals, now, DefaultDirectionDenoiseWindow, nil, testNoticeOf, testAnnotate)
				if len(supIdx) != 0 {
					rt.Fatalf("empty seen map produced cross-batch suppression: %v", supIdx)
				}
				represented := map[string]bool{}
				for _, e := range keptE {
					represented[e.todo] = true
					for _, td := range todos {
						if strings.Contains(e.note, td) {
							represented[td] = true
						}
					}
				}
				for _, e := range entries {
					if !represented[e.todo] {
						rt.Fatalf("step %d: FoldDirectionBatch lost task %q (kept=%+v)", step, e.todo, keptE)
					}
				}

				var tokFn func(DirectionNotice) string
				switch rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("tokMode_%d", step)) {
				case 0:
					tokFn = nil
				case 1:
					tokFn = func(DirectionNotice) string { return "" }
				case 2:
					tokFn = func(n DirectionNotice) string { return DirectionReservationToken(n.todo, n.signalKey) }
				}

				kept, _, confirm, rollback, _ := tracker.Filter(notices, now, DefaultDirectionDenoiseWindow, tokFn)

				// Invariant: urgent/immediate notices are never dropped.
				gotUrgent := map[string]int{}
				for _, k := range kept {
					if k.immediate {
						gotUrgent[k.todo]++
					}
				}
				if !maps.Equal(gotUrgent, urgentTodos) {
					rt.Fatalf("step %d: urgent notices lost: got %v, want %v", step, gotUrgent, urgentTodos)
				}

				// Invariant: no routine notice is suppressed unless an earlier batch actually confirmed within window.
				var batchKeys []string
				keptKeys := map[string]bool{}
				for _, k := range kept {
					if bk, h, ok := DirectionFingerprint(k); ok {
						ck := DirectionCompositeKey(bk, h)
						keptKeys[ck] = true
						batchKeys = append(batchKeys, ck)
					}
				}
				for _, n := range notices {
					bk, h, ok := DirectionFingerprint(n)
					if !ok {
						continue
					}
					ck := DirectionCompositeKey(bk, h)
					if !keptKeys[ck] {
						matched := false
						for _, cat := range confirmedAt[ck] {
							if withinDirectionWindow(now, cat, DefaultDirectionDenoiseWindow) {
								matched = true
								break
							}
						}
						if !matched {
							rt.Fatalf("step %d: unconfirmed routine notice %q was suppressed (confirmed=%v now=%v)", step, ck, confirmedAt[ck], now)
						}
					}
				}
				pending = append(pending, pendingOp{confirm: confirm, rollback: rollback, compKeys: batchKeys, at: now})

			case 1: // Confirm one pending batch.
				if len(pending) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(pending)-1).Draw(rt, fmt.Sprintf("cf_%d", step))
				op := pending[idx]
				op.confirm()
				for _, ck := range op.compKeys {
					confirmedAt[ck] = append(confirmedAt[ck], op.at)
				}
				pending = slices.Delete(pending, idx, idx+1)

			case 2: // Rollback one pending batch.
				if len(pending) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(pending)-1).Draw(rt, fmt.Sprintf("rb_%d", step))
				op := pending[idx]
				op.rollback()
				pending = slices.Delete(pending, idx, idx+1)

			case 3: // Advance clock (occasionally step backward slightly to test clock skew).
				delta := rapid.SampledFrom([]time.Duration{-30 * time.Second, 10 * time.Second, 2 * time.Minute, 6 * time.Minute}).Draw(rt, fmt.Sprintf("dt_%d", step))
				now = now.Add(delta)
			}

			tracker.mu.Lock()
			total, byDir := countDirectionEntries(tracker.seen)
			tracker.mu.Unlock()
			if total > DefaultMaxDirectionFingerprintsGlobal {
				rt.Fatalf("global cap exceeded: %d > %d", total, DefaultMaxDirectionFingerprintsGlobal)
			}
			for dir, cnt := range byDir {
				if cnt > DefaultMaxDirectionFingerprintsPerDirection {
					rt.Fatalf("per-direction cap exceeded for %q: %d > %d", dir, cnt, DefaultMaxDirectionFingerprintsPerDirection)
				}
			}
		}
	})
}

func TestRapidDeliveredTrackerBoundedAndWithDeferredConsistency(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	targets := []string{"conv-1", "conv-2", "conv-3", "conv-4"}

	rapid.Check(t, func(rt *rapid.T) {
		var tr DeliveredTracker
		now := base
		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for step := range steps {
			now = now.Add(rapid.SampledFrom([]time.Duration{0, time.Hour, 12 * time.Hour, 25 * time.Hour}).Draw(rt, fmt.Sprintf("dt_%d", step)))
			target := rapid.SampledFrom(targets).Draw(rt, fmt.Sprintf("t_%d", step))
			key := SignalKey(fmt.Sprintf("sig-%d", rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("s_%d", step))), fmt.Sprintf("k-%d", step))
			tr.Record(target, []string{key}, now)

			cutoff := now.Add(-24 * time.Hour)
			for other, entries := range tr.byTarget {
				if len(entries) == 0 {
					rt.Fatalf("empty target bucket %q retained", other)
				}
				for k, at := range entries {
					if at.Before(cutoff) {
						rt.Fatalf("expired key %q on target %q not pruned (at=%v cutoff=%v)", k, other, at, cutoff)
					}
				}
			}
		}

		// WithDeferred staged entries must always match final merged entries in next.
		pending := map[string]testSignal{}
		if rapid.Bool().Draw(rt, "hasPending") {
			g := testSignal{todo: "todo_1", kind: "review", key: "existing", detail: "base"}
			pending[g.id()] = g
		}
		beforePending := maps.Clone(pending)
		dCount := rapid.IntRange(0, 6).Draw(rt, "dCount")
		deferred := make([]testSignal, dCount)
		for i := range dCount {
			deferred[i] = testSignal{
				todo:   rapid.SampledFrom([]string{"todo_1", "todo_2", "todo_3"}).Draw(rt, fmt.Sprintf("dtodo_%d", i)),
				kind:   "review",
				key:    fmt.Sprintf("dk-%d", i),
				detail: fmt.Sprintf("v%d", i),
			}
		}
		next, staged := WithDeferred(pending, deferred, testSignal.id, func(newer, older testSignal) testSignal {
			newer.detail += "+" + older.detail
			return newer
		})
		if !maps.Equal(pending, beforePending) {
			rt.Fatal("WithDeferred mutated input pending map")
		}
		seenStaged := map[string]bool{}
		for _, g := range staged {
			id := g.id()
			if seenStaged[id] {
				rt.Fatalf("duplicate staged id %q", id)
			}
			seenStaged[id] = true
			if _, existed := beforePending[id]; existed {
				rt.Fatalf("already-pending id %q returned in staged", id)
			}
			if next[id] != g {
				rt.Fatalf("staged[%q]=%+v diverged from next=%+v", id, g, next[id])
			}
		}
	})
}

func TestRapidReportRateOutOfOrderAndConcurrency(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	const window = 10 * time.Minute

	rapid.Check(t, func(rt *rapid.T) {
		var rate ReportRate
		limit := rapid.IntRange(1, 5).Draw(rt, "limit")
		sessions := []string{"s1", "s2", "s3"}
		steps := rapid.IntRange(1, 25).Draw(rt, "steps")
		var activeS1 []time.Time

		for step := range steps {
			sess := rapid.SampledFrom(sessions).Draw(rt, fmt.Sprintf("sess_%d", step))
			offset := time.Duration(rapid.IntRange(-15, 20).Draw(rt, fmt.Sprintf("off_%d", step))) * time.Minute
			now := base.Add(offset)
			ok, retry := rate.AllowRetry("box", sess, now, limit, window)
			if !ok {
				if retry < time.Second || retry > window {
					rt.Fatalf("step %d: retry=%v out of [1s, %v]", step, retry, window)
				}
			}
			if sess == "s1" {
				pruned := activeS1[:0]
				for _, at := range activeS1 {
					if now.Sub(at) < window {
						pruned = append(pruned, at)
					}
				}
				activeS1 = pruned
				if ok {
					activeS1 = append(activeS1, now)
				}
			} else if ok && len(activeS1) > 0 {
				var newestS1 time.Time
				for _, at := range activeS1 {
					if at.After(newestS1) {
						newestS1 = at
					}
				}
				if now.Sub(newestS1) >= window {
					activeS1 = nil
				}
			}
			// Verify s1's entries in rate.seen remain sorted whenever present.
			rate.mu.Lock()
			list := slices.Clone(rate.seen[[2]string{"box", "s1"}])
			rate.mu.Unlock()
			if !slices.IsSortedFunc(list, time.Time.Compare) {
				rt.Fatalf("step %d: timestamps for s1 not sorted: %v", step, list)
			}
			if len(activeS1) > 0 && len(list) == 0 {
				rt.Fatalf("step %d: active s1 history %v wiped by %s at %v", step, activeS1, sess, now)
			}
		}
	})

	// Concurrency race verification for ReportRate.
	var concurrent ReportRate
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			sess := fmt.Sprintf("sess-%d", worker%3)
			for i := range 20 {
				at := base.Add(time.Duration((i*7)%19-5) * time.Minute)
				if ok, _ := concurrent.AllowRetry("box", sess, at, 5, window); ok && i%3 == 0 {
					concurrent.Release("box", sess, at)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestRapidHeldAsksPermutationInvarianceAndRelayRateBounds(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 8).Draw(rt, "n")
		asks := make([]proto.Interaction, n)
		for i := range n {
			// Deliberately small timestamp domain so ties happen frequently.
			created := base.Add(time.Duration(rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("ts_%d", i))) * time.Second)
			asks[i] = proto.Interaction{
				ID:        fmt.Sprintf("ix-%02d", rapid.IntRange(0, 20).Draw(rt, fmt.Sprintf("id_%d", i))),
				MachineID: fmt.Sprintf("m-%d", rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("m_%d", i))),
				SessionID: fmt.Sprintf("s-%d", i),
				CreatedAt: created,
				ExpiresAt: base.Add(time.Hour),
			}
		}
		var listA, listB HeldAsks
		for _, ix := range asks {
			listA.Add(ix, 0, false, true, base)
		}
		perm := rapid.Permutation(asks).Draw(rt, "perm")
		for _, ix := range perm {
			listB.Add(ix, 0, false, true, base)
		}
		snapB := slices.Clone(listB)
		outA := listA.Render(func(id string) string { return id }, func(ix proto.Interaction) string { return ix.ID })
		outB := listB.Render(func(id string) string { return id }, func(ix proto.Interaction) string { return ix.ID })
		if !slices.Equal(outA, outB) {
			rt.Fatalf("HeldAsks.Render depended on input order: A=%+v B=%+v", outA, outB)
		}
		if !slices.EqualFunc(listB, snapB, func(a, b heldAsk) bool {
			return a.ix.ID == b.ix.ID && a.ix.SessionID == b.ix.SessionID && a.ix.CreatedAt.Equal(b.ix.CreatedAt)
		}) {
			rt.Fatal("HeldAsks.Render mutated caller slice")
		}

		// RelayRateDue must never panic on non-positive limits and never mutate input slices.
		pLen := rapid.IntRange(0, 6).Draw(rt, "pLen")
		fLen := rapid.IntRange(0, 6).Draw(rt, "fLen")
		pairTs := make([]time.Time, pLen)
		fromTs := make([]time.Time, fLen)
		for i := range pLen {
			pairTs[i] = base.Add(time.Duration(rapid.IntRange(0, 300).Draw(rt, fmt.Sprintf("p_%d", i))) * time.Second)
		}
		for i := range fLen {
			fromTs[i] = base.Add(time.Duration(rapid.IntRange(0, 300).Draw(rt, fmt.Sprintf("f_%d", i))) * time.Second)
		}
		pairSnap := slices.Clone(pairTs)
		fromSnap := slices.Clone(fromTs)
		pairMax := rapid.IntRange(-2, 5).Draw(rt, "pairMax")
		fromMax := rapid.IntRange(-2, 5).Draw(rt, "fromMax")
		exempt := rapid.Bool().Draw(rt, "exempt")

		due, _, _, _ := RelayRateDue(pairTs, fromTs, 10*time.Minute, pairMax, fromMax, exempt)
		if !slices.Equal(pairTs, pairSnap) || !slices.Equal(fromTs, fromSnap) {
			rt.Fatal("RelayRateDue mutated caller timestamp slices")
		}
		if pairMax <= 0 && (exempt || fromMax <= 0) && !due.IsZero() {
			rt.Fatalf("non-positive limits returned non-zero due %v", due)
		}
	})
}
