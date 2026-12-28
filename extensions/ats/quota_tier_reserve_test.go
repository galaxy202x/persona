package main

import (
	"testing"

	"pgregory.net/rapid"
)

func TestPerTierReserveEnforcedIndependentlyOfOtherTiers(t *testing.T) {
	now := testStart
	const reserve = 30.0

	t.Run("fast_100_standard_10_holds_p2_medium_and_admits_p1_medium_and_p2_fast_strong", func(t *testing.T) {
		used0 := 0.0
		used90 := 0.9
		ga := GenericGatewayAccounts{
			Sources: []GenericGatewaySource{{ID: "pool", Name: "Pool", Type: "relay"}},
			Accounts: []GenericGatewayAccount{{
				Source:    "pool",
				AccountID: "acc_1",
				Status:    "active",
				Windows: []GenericGatewayWindow{
					{Label: "haiku", ScopedModel: "claude-haiku-4", UsedRatio: &used0},
					{Label: "sonnet", ScopedModel: "claude-sonnet-4", UsedRatio: &used90},
					{Label: "opus", ScopedModel: "claude-opus-4", UsedRatio: &used0},
				},
			}},
		}
		st := ParseGatewayAccounts(ga, now)
		if st.Exhausted || st.RemainingPct != 100 {
			t.Fatalf("healthy fast/strong tiers should keep overall RemainingPct=100, got %+v", st)
		}
		if st.TierRemainingPct[TierFast] != 100 || st.TierRemainingPct[TierStandard] != 10 || st.TierRemainingPct[TierStrong] != 100 {
			t.Fatalf("unexpected tier remaining: %+v", st.TierRemainingPct)
		}

		q := newTestQueue(t, DefaultQueueConfig())
		_ = q.SetMachines([]MachineSlot{{Name: testMachine, Online: true, MaxSlots: 8}})
		_ = q.SetQuotaStatus(st)

		p1Med := mustEnqueue(t, q, EnqueueInput{Title: "p1 med", Priority: PriorityP1, Difficulty: DifficultyMedium})
		p2Med := mustEnqueue(t, q, EnqueueInput{Title: "p2 med", Priority: PriorityP2, Difficulty: DifficultyMedium})
		p2Easy := mustEnqueue(t, q, EnqueueInput{Title: "p2 easy", Priority: PriorityP2, Difficulty: DifficultyEasy})
		p2Hard := mustEnqueue(t, q, EnqueueInput{Title: "p2 hard", Priority: PriorityP2, Difficulty: DifficultyHard})

		plan := q.PlanSchedule(now)
		if plan.AdmissionMode != AdmissionFull {
			t.Fatalf("admission mode = %s, want %s", plan.AdmissionMode, AdmissionFull)
		}
		admitted := map[string]ScheduledCandidate{}
		for _, c := range plan.AdmittedCandidates {
			admitted[c.TaskID] = c
		}
		deferred := map[string]ScheduledCandidate{}
		for _, c := range plan.DeferredCandidates {
			deferred[c.TaskID] = c
		}
		if _, ok := admitted[p1Med.ID]; !ok {
			t.Fatalf("p1 medium must be admitted when standard=10%%, deferred=%+v", deferred[p1Med.ID])
		}
		if _, ok := admitted[p2Easy.ID]; !ok {
			t.Fatalf("p2 easy must be admitted when fast=100%%, deferred=%+v", deferred[p2Easy.ID])
		}
		if _, ok := admitted[p2Hard.ID]; !ok {
			t.Fatalf("p2 hard must be admitted when strong=100%%, deferred=%+v", deferred[p2Hard.ID])
		}
		if c, ok := deferred[p2Med.ID]; !ok || c.HoldReason != "held_for_p0_p1_headroom_reserve" {
			t.Fatalf("fresh p2 medium must be held for reserve when standard=10%%, admitted=%v deferred=%+v", admitted[p2Med.ID], c)
		}
	})

	t.Run("evaluateTierAdmission_enforces_standard_and_fast_reserve_in_full_mode", func(t *testing.T) {
		quota := QuotaStatus{
			Provider:     "gateway",
			RemainingPct: 100,
			TierRemainingPct: map[string]float64{
				TierFast:     100,
				TierStandard: 10,
				TierStrong:   100,
			},
		}
		p2Med := &Task{Priority: PriorityP2, Difficulty: DifficultyMedium, ModelTier: TierStandard}
		if _, allowed, why := evaluateTierAdmission(p2Med, 0, AdmissionFull, quota, reserve); allowed || why != "held_for_p0_p1_headroom_reserve" {
			t.Fatalf("p2 medium in full mode with standard=10%%: allowed=%v why=%q, want false/held_for_p0_p1_headroom_reserve", allowed, why)
		}
		if _, allowed, why := evaluateTierAdmission(p2Med, 120, AdmissionFull, quota, reserve); !allowed {
			t.Fatalf("aged p2 medium (promoted to p1) with standard=10%%: allowed=%v why=%q, want true", allowed, why)
		}

		fastLowQuota := QuotaStatus{
			Provider:     "gateway",
			RemainingPct: 100,
			TierRemainingPct: map[string]float64{
				TierFast:     10,
				TierStandard: 100,
				TierStrong:   100,
			},
		}
		p2Easy := &Task{Priority: PriorityP2, Difficulty: DifficultyEasy, ModelTier: TierFast}
		if _, allowed, why := evaluateTierAdmission(p2Easy, 0, AdmissionFull, fastLowQuota, reserve); allowed || why != "held_for_p0_p1_headroom_reserve" {
			t.Fatalf("p2 easy in full mode with fast=10%%: allowed=%v why=%q, want false/held_for_p0_p1_headroom_reserve", allowed, why)
		}
		p1Easy := &Task{Priority: PriorityP1, Difficulty: DifficultyEasy, ModelTier: TierFast}
		if _, allowed, why := evaluateTierAdmission(p1Easy, 0, AdmissionFull, fastLowQuota, reserve); !allowed {
			t.Fatalf("p1 easy in full mode with fast=10%%: allowed=%v why=%q, want true", allowed, why)
		}
	})

	t.Run("near_exhausted_scoped_strong_does_not_pause_healthy_standard_and_fast", func(t *testing.T) {
		used20 := 0.20
		used96 := 0.96
		ga := GenericGatewayAccounts{
			Sources: []GenericGatewaySource{{ID: "pool", Name: "Pool", Type: "relay"}},
			Accounts: []GenericGatewayAccount{{
				Source:    "pool",
				AccountID: "acc_1",
				Status:    "active",
				Windows: []GenericGatewayWindow{
					{Label: "5h", UsedRatio: &used20},
					{Label: "opus-weekly", ScopedModel: "claude-opus-4", UsedRatio: &used96},
				},
			}},
		}
		st := ParseGatewayAccounts(ga, now)
		if st.Exhausted || st.RemainingPct != 80 {
			t.Fatalf("strong=4%% must not drag unscoped 80%% down to pause threshold, got %+v", st)
		}
		if st.TierRemainingPct[TierStrong] != 4 || st.TierRemainingPct[TierStandard] != 80 || st.TierRemainingPct[TierFast] != 80 {
			t.Fatalf("unexpected tier remaining: %+v", st.TierRemainingPct)
		}

		q := newTestQueue(t, DefaultQueueConfig())
		_ = q.SetMachines([]MachineSlot{{Name: testMachine, Online: true, MaxSlots: 4}})
		_ = q.SetQuotaStatus(st)

		p2Med := mustEnqueue(t, q, EnqueueInput{Title: "p2 med", Priority: PriorityP2, Difficulty: DifficultyMedium})
		p2Hard := mustEnqueue(t, q, EnqueueInput{Title: "p2 hard", Priority: PriorityP2, Difficulty: DifficultyHard})
		p0Ext := mustEnqueue(t, q, EnqueueInput{Title: "p0 extreme", Priority: PriorityP0, Difficulty: DifficultyExtreme})

		plan := q.PlanSchedule(now)
		if plan.AdmissionMode != AdmissionFull {
			t.Fatalf("admission mode = %s, want %s", plan.AdmissionMode, AdmissionFull)
		}
		admitted := map[string]string{}
		for _, c := range plan.AdmittedCandidates {
			admitted[c.TaskID] = c.EffectiveTier
		}
		if admitted[p2Med.ID] != TierStandard {
			t.Fatalf("p2 medium should run on healthy standard=80%%, admitted=%+v deferred=%+v", plan.AdmittedCandidates, plan.DeferredCandidates)
		}
		if admitted[p2Hard.ID] != TierStandard {
			t.Fatalf("p2 hard should fall back from strong=4%% to healthy standard=80%%, admitted=%+v", plan.AdmittedCandidates)
		}
		if _, ok := admitted[p0Ext.ID]; ok {
			t.Fatalf("p0 extreme must be held when strong=4%% <= 5%%, admitted=%+v", plan.AdmittedCandidates)
		}
	})
}

func TestPerTierReserveAdmissionProperty(t *testing.T) {
	now := testStart
	rapid.Check(t, func(rt *rapid.T) {
		reserve := float64(rapid.SampledFrom([]int{15, 20, 30, 40}).Draw(rt, "reserve"))
		hasUnscoped := rapid.Bool().Draw(rt, "has_unscoped")
		unscopedRem := float64(rapid.IntRange(0, 100).Draw(rt, "unscoped_rem"))
		fastRem := float64(rapid.IntRange(0, 100).Draw(rt, "fast_rem"))
		stdRem := float64(rapid.IntRange(0, 100).Draw(rt, "std_rem"))
		strongRem := float64(rapid.IntRange(0, 100).Draw(rt, "strong_rem"))

		mkWin := func(label, model string, rem float64) GenericGatewayWindow {
			used := (100.0 - rem) / 100.0
			return GenericGatewayWindow{
				Label:       label,
				ScopedModel: model,
				UsedRatio:   &used,
				Exhausted:   rem <= 0,
			}
		}

		var wins []GenericGatewayWindow
		if hasUnscoped {
			wins = append(wins, mkWin("5h", "", unscopedRem))
		}
		wins = append(wins,
			mkWin("haiku", "claude-haiku-4", fastRem),
			mkWin("sonnet", "claude-sonnet-4", stdRem),
			mkWin("opus", "claude-opus-4", strongRem),
		)

		ga := GenericGatewayAccounts{
			Sources: []GenericGatewaySource{{ID: "pool", Name: "Pool", Type: "relay"}},
			Accounts: []GenericGatewayAccount{{
				Source:    "pool",
				AccountID: "acc_1",
				Status:    "active",
				Windows:   wins,
			}},
		}
		st := ParseGatewayAccounts(ga, now)
		mode := determineAdmissionMode(st, reserve, now)

		// Monotonicity check: dropping strongRem to 0 must never increase overall RemainingPct.
		winsStrongZero := append([]GenericGatewayWindow(nil), wins[:len(wins)-1]...)
		winsStrongZero = append(winsStrongZero, mkWin("opus", "claude-opus-4", 0))
		stZero := ParseGatewayAccounts(GenericGatewayAccounts{
			Sources:  ga.Sources,
			Accounts: []GenericGatewayAccount{{Source: "pool", AccountID: "acc_1", Status: "active", Windows: winsStrongZero}},
		}, now)
		if stZero.RemainingPct > st.RemainingPct {
			rt.Fatalf("non-monotonic RemainingPct when dropping strong from %.0f%% to 0%%: %.1f%% -> %.1f%%",
				strongRem, st.RemainingPct, stZero.RemainingPct)
		}

		// Check admission invariants for every (priority, difficulty) pair.
		specs := []struct {
			diff string
			tier string
		}{
			{DifficultyEasy, TierFast},
			{DifficultyMedium, TierStandard},
			{DifficultyHard, TierStrong},
			{DifficultyExtreme, TierStrong},
		}
		for _, sp := range specs {
			effTierRem := tierRemaining(st, sp.tier)
			for _, prio := range []string{PriorityP0, PriorityP1, PriorityP2, PriorityP3} {
				task := &Task{Priority: prio, Difficulty: sp.diff, ModelTier: sp.tier}
				if mode == AdmissionPausedQuota {
					// Global pause is only valid when no tier is above the 5% pause line.
					if effTierRem > 5.0 {
						rt.Fatalf("paused_quota while tier %s still has %.1f%% remaining (quota=%+v)", sp.tier, effTierRem, st)
					}
					continue
				}
				chosenTier, allowed, _ := evaluateTierAdmission(task, 0, mode, st, reserve)

				// Any admitted task must run on a tier with > 5% remaining.
				if allowed && tierRemaining(st, chosenTier) <= 5.0 {
					rt.Fatalf("admitted (%s,%s) onto exhausted tier %s (%.1f%%)", prio, sp.diff, chosenTier, tierRemaining(st, chosenTier))
				}

				// Any fresh P2/P3 task whose chosen tier is below reserve must NEVER be admitted.
				if allowed && (prio == PriorityP2 || prio == PriorityP3) && tierRemaining(st, chosenTier) < reserve {
					rt.Fatalf("fresh %s %s admitted onto %s below reserve (%.1f%% < %.1f%%, mode=%s, quota=%+v)",
						prio, sp.diff, chosenTier, tierRemaining(st, chosenTier), reserve, mode, st)
				}

				// Healthy tier (>= reserve) in AdmissionFull must admit every priority on its requested tier.
				if mode == AdmissionFull && effTierRem >= reserve {
					if !allowed || chosenTier != sp.tier {
						rt.Fatalf("healthy tier %s (%.1f%% >= %.1f%%) in full mode rejected (%s,%s): allowed=%v chosen=%s",
							sp.tier, effTierRem, reserve, prio, sp.diff, allowed, chosenTier)
					}
				}

				// Consistency with panel.go tierRow: when a tier has 5 < rem < reserve, P0 must still be admitted on it.
				if effTierRem > 5.0 && effTierRem < reserve && prio == PriorityP0 {
					if !allowed || chosenTier != sp.tier {
						rt.Fatalf("P0 (%s) rejected on tier %s with %.1f%% remaining (>5%%): allowed=%v chosen=%s",
							sp.diff, sp.tier, effTierRem, allowed, chosenTier)
					}
				}
			}
		}
	})
}
