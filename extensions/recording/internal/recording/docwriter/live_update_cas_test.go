package docwriter_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
	"pgregory.net/rapid"
)

func TestLiveUpdateAndSetPrivateCASRetryResetFlags(t *testing.T) {
	ctx := context.Background()

	t.Run("AppendExplanations does not double-count added across CAS retry", func(t *testing.T) {
		st, svc := newMemService(t)
		seedMeeting(t, ctx, svc, testDomain)

		var raced atomic.Bool
		st.beforeWrite = func(file string) {
			if file == "live.json" && !raced.Swap(true) {
				_, _ = svc.SetAsks(ctx, testDomain, []docwriter.LiveAsk{{ID: "ask-1", State: "pending"}})
			}
		}

		items := []docwriter.LiveExplanation{
			{ID: "exp-1", Term: "KV Cache", NormKey: "kv cache", Explanation: "Caches attention keys and values."},
			{ID: "exp-2", Term: "MoE", NormKey: "moe", Explanation: "Mixture of experts routing."},
		}
		live, added, err := svc.AppendExplanations(ctx, testDomain, 5, items, fixedClock, 100)
		if err != nil {
			t.Fatalf("AppendExplanations: %v", err)
		}
		if added != 2 {
			t.Fatalf("added = %d across CAS retry, want 2", added)
		}
		if len(live.Explanations) != 2 || live.ExplanationsRev != 1 {
			t.Fatalf("explanations=%d rev=%d, want 2/1", len(live.Explanations), live.ExplanationsRev)
		}
	})

	t.Run("AppendExplanations does not bump rev or report added when concurrent writer already added same terms", func(t *testing.T) {
		st, svc := newMemService(t)
		seedMeeting(t, ctx, svc, testDomain)

		items := []docwriter.LiveExplanation{
			{ID: "exp-1", Term: "KV Cache", NormKey: "kv cache", Explanation: "Caches attention keys and values."},
		}
		var raced atomic.Bool
		st.beforeWrite = func(file string) {
			if file == "live.json" && !raced.Swap(true) {
				_, _, _ = svc.AppendExplanations(ctx, testDomain, 5, items, fixedClock.Add(-time.Minute), 100)
			}
		}

		live, added, err := svc.AppendExplanations(ctx, testDomain, 5, items, fixedClock, 100)
		if err != nil {
			t.Fatalf("AppendExplanations: %v", err)
		}
		if added != 0 {
			t.Fatalf("added = %d when concurrent writer already added same term, want 0", added)
		}
		if live.ExplanationsRev != 1 {
			t.Fatalf("ExplanationsRev = %d, want 1 (no spurious bump on deduped retry)", live.ExplanationsRev)
		}
	})

	t.Run("SetExplainerConfig reports changed=false when concurrent writer already applied same config", func(t *testing.T) {
		st, svc := newMemService(t)
		seedMeeting(t, ctx, svc, testDomain)

		var raced atomic.Bool
		st.beforeWrite = func(file string) {
			if file == "live.json" && !raced.Swap(true) {
				_, _, _ = svc.SetExplainerConfig(ctx, testDomain, ptr(true), ptr("Systems"), fixedClock.Add(-time.Minute))
			}
		}

		live, changed, err := svc.SetExplainerConfig(ctx, testDomain, ptr(true), ptr("Systems"), fixedClock)
		if err != nil {
			t.Fatalf("SetExplainerConfig: %v", err)
		}
		if changed {
			t.Fatalf("changed = true after CAS retry saw identical config, want false")
		}
		if live.ExplainerRev != 1 {
			t.Fatalf("ExplainerRev = %d, want 1", live.ExplainerRev)
		}
	})

	t.Run("SetPrivate reports changed=false when concurrent writer already applied same flag", func(t *testing.T) {
		st := NewMemStore()
		var raced atomic.Bool
		var svc *docwriter.Service
		raceStore := &setPrivateRaceStore{
			memKBStore: st,
			onCommit: func() {
				if !raced.Swap(true) {
					_, _ = svc.SetPrivate(ctx, testDomain, true)
				}
			},
		}
		svc = newTestService(t, raceStore)
		seedMeeting(t, ctx, svc, testDomain)

		raceStore.arm.Store(true)
		changed, err := svc.SetPrivate(ctx, testDomain, true)
		if err != nil {
			t.Fatalf("SetPrivate: %v", err)
		}
		if changed {
			t.Fatalf("SetPrivate returned changed=true after CAS retry observed private already true")
		}
	})
}

type setPrivateRaceStore struct {
	*memKBStore
	arm      atomic.Bool
	onCommit func()
}

func (s *setPrivateRaceStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	if s.arm.CompareAndSwap(true, false) && s.onCommit != nil {
		s.onCommit()
	}
	return s.memKBStore.Commit(ctx, c)
}

func TestRapidAppendExplanationsCASInvariants(t *testing.T) {
	ctx := context.Background()
	rapid.Check(t, func(rt *rapid.T) {
		st, svc := newMemService(t)
		seedMeeting(t, ctx, svc, testDomain)

		terms := []string{"kv-cache", "moe", "rag", "lora", "rope"}
		maxItems := rapid.IntRange(1, 5).Draw(rt, "max_items")
		batchSize := rapid.IntRange(0, 4).Draw(rt, "batch_size")
		items := make([]docwriter.LiveExplanation, batchSize)
		for i := 0; i < batchSize; i++ {
			term := rapid.SampledFrom(terms).Draw(rt, fmt.Sprintf("term_%d", i))
			items[i] = docwriter.LiveExplanation{
				ID:          fmt.Sprintf("exp-%d", i),
				Term:        term,
				NormKey:     term,
				Explanation: "desc " + term,
			}
		}

		// Optionally inject 0..2 competing writes before our first attempts succeed.
		races := rapid.IntRange(0, 2).Draw(rt, "races")
		raceSame := rapid.Bool().Draw(rt, "race_same_terms")
		var raceCount atomic.Int32
		st.beforeWrite = func(file string) {
			if file != "live.json" {
				return
			}
			n := int(raceCount.Add(1))
			if n > races {
				return
			}
			// Temporarily clear hook for the nested competing write.
			prev := st.beforeWrite
			st.beforeWrite = nil
			defer func() { st.beforeWrite = prev }()
			if raceSame && len(items) > 0 {
				_, _, _ = svc.AppendExplanations(ctx, testDomain, 1, items[:1], fixedClock.Add(-time.Second), maxItems)
			} else {
				_, _ = svc.SetAsks(ctx, testDomain, []docwriter.LiveAsk{{ID: fmt.Sprintf("ask-%d", n), State: "pending"}})
			}
		}

		beforeDoc, err := svc.ReadLiveDoc(ctx, testDomain)
		if err != nil {
			rt.Fatalf("ReadLiveDoc before: %v", err)
		}
		live, added, err := svc.AppendExplanations(ctx, testDomain, 10, items, fixedClock, maxItems)
		if err != nil {
			rt.Fatalf("AppendExplanations: %v", err)
		}
		// Count items contributed by the competing write vs ours.
		competingAdded := 0
		if races > 0 && raceSame && len(items) > 0 {
			competingAdded = 1
		}
		if len(live.Explanations) > maxItems {
			rt.Fatalf("explanations %d exceeded maxItems %d", len(live.Explanations), maxItems)
		}
		if gotTotal := len(live.Explanations) - len(beforeDoc.Explanations); gotTotal != competingAdded+added {
			rt.Fatalf("len delta = %d, want competing(%d) + added(%d)", gotTotal, competingAdded, added)
		}
		wantRev := int64(0)
		if competingAdded > 0 {
			wantRev++
		}
		if added > 0 {
			wantRev++
		}
		if live.ExplanationsRev != wantRev {
			rt.Fatalf("ExplanationsRev = %d, want %d (competing=%d added=%d)", live.ExplanationsRev, wantRev, competingAdded, added)
		}
	})
}
