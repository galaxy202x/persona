package fleetstate_test

import (
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
)

type testCard struct {
	ix        proto.Interaction
	claimed   bool
	told      bool
	prepared  bool
	terminal  bool
	waiting   bool
	durable   bool
	gen       uint64
	orphaned  bool
	stopped   atomic.Int32
	waitLabel string
}

func projectTestCard(c *testCard) fleetstate.ActiveCardView {
	display := c.ix
	display.AnswerWaitReason = c.waitLabel
	return fleetstate.NewActiveCardView(
		c.ix, display, c.ix.CreatedAt,
		c.claimed, c.told, false, false,
		c.prepared, c.waiting, c.terminal, c.durable, c.gen,
	)
}

func TestActiveCardConcurrentClaimAndTerminalRemovalWinsOnce(t *testing.T) {
	for round := 0; round < 16; round++ {
		var mu sync.Mutex
		id := fmt.Sprintf("ix-claim-%d", round)
		card := &testCard{
			ix: proto.Interaction{
				ID:        id,
				MachineID: "mac",
				SessionID: "s1",
				Kind:      proto.IxPlan,
				CreatedAt: time.Now().UTC(),
			},
			orphaned: true,
		}
		cards := map[string]*testCard{id: card}

		start := make(chan struct{})
		var (
			wg           sync.WaitGroup
			resolveWins  atomic.Int32
			unanswerWins atomic.Int32
			orphanWins   atomic.Int32
			externalWins atomic.Int32
			removeCount  atomic.Int32
		)
		onRemove := func(_ string, c *testCard) {
			c.stopped.Add(1)
			removeCount.Add(1)
		}

		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				won := false
				fleetstate.WithCards(&mu, func() {
					if cards[id] == card && !card.claimed {
						card.claimed = true
						won = true
					}
				})
				if won {
					resolveWins.Add(1)
					fleetstate.TakeCardIf(&mu, &cards, id, card, nil, onRemove)
				}
			}()
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			var res fleetstate.UnansweredClaimResult
			fleetstate.WithCards(&mu, func() {
				switch {
				case card.claimed:
					res = fleetstate.UnansweredAlreadyClaimed(true)
				case cards[id] != card:
					res = fleetstate.UnansweredNotCurrent()
				default:
					card.claimed = true
					res = fleetstate.UnansweredClaimed(card.ix)
				}
			})
			if res.Claimed() {
				unanswerWins.Add(1)
				fleetstate.TakeCardIf(&mu, &cards, id, card, nil, onRemove)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			won := false
			fleetstate.WithCards(&mu, func() {
				if cards[id] == card && card.orphaned && !card.claimed {
					card.claimed = true
					won = true
				}
			})
			if won {
				orphanWins.Add(1)
				fleetstate.TakeCardIf(&mu, &cards, id, card, nil, onRemove)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, ok := fleetstate.TakeCardIf(&mu, &cards, id, card, func(cur *testCard) bool {
				return !cur.prepared && !cur.claimed
			}, onRemove); ok {
				externalWins.Add(1)
			}
		}()

		close(start)
		wg.Wait()

		total := resolveWins.Load() + unanswerWins.Load() + orphanWins.Load() + externalWins.Load()
		if total != 1 {
			t.Fatalf("round %d: total terminal winners = %d (resolve=%d unanswered=%d orphan=%d external=%d), want 1",
				round, total, resolveWins.Load(), unanswerWins.Load(), orphanWins.Load(), externalWins.Load())
		}
		if removeCount.Load() != 1 || card.stopped.Load() != 1 {
			t.Fatalf("round %d: removeCount=%d stopped=%d, want 1 and 1", round, removeCount.Load(), card.stopped.Load())
		}
		if fleetstate.HasCard(&mu, &cards, id) {
			t.Fatalf("round %d: card still present after terminal removal", round)
		}
	}
}

func TestActiveCardDuplicateFinishAndReplacementIsolation(t *testing.T) {
	var mu sync.Mutex
	now := time.Now().UTC()
	old := &testCard{ix: proto.Interaction{ID: "ix-same", CreatedAt: now}}
	replacement := &testCard{ix: proto.Interaction{ID: "ix-same", CreatedAt: now.Add(2 * time.Second)}}
	cards := map[string]*testCard{"ix-same": replacement}

	start := make(chan struct{})
	var wg sync.WaitGroup
	var staleRemoved atomic.Int32
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, ok := fleetstate.TakeCardIf(&mu, &cards, old.ix.ID, old, nil, func(_ string, c *testCard) {
				c.stopped.Add(1)
			}); ok {
				staleRemoved.Add(1)
			}
			if _, ok := fleetstate.CardSnapshotIfCurrent(&mu, &cards, old.ix.ID, old, func(c *testCard) proto.Interaction {
				return c.ix
			}); ok {
				t.Error("CardSnapshotIfCurrent matched stale occurrence")
			}
		}()
	}
	close(start)
	wg.Wait()

	if staleRemoved.Load() != 0 {
		t.Fatalf("stale TakeCardIf removed replacement %d times", staleRemoved.Load())
	}
	if !fleetstate.IsCurrentCard(&mu, &cards, "ix-same", replacement) {
		t.Fatal("replacement card was disturbed by stale occurrence operations")
	}
	v, ok := fleetstate.CardView(&mu, &cards, "ix-same", projectTestCard)
	if !ok || !v.Ix().CreatedAt.Equal(replacement.ix.CreatedAt) {
		t.Fatalf("CardView = (%+v, %v), want replacement occurrence", v.Ix(), ok)
	}

	// Duplicate concurrent TakeCardIf on replacement must succeed at most once.
	start2 := make(chan struct{})
	var wins atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start2
			if _, ok := fleetstate.TakeCardIf(&mu, &cards, replacement.ix.ID, replacement, nil, func(_ string, c *testCard) {
				c.stopped.Add(1)
			}); ok {
				wins.Add(1)
			}
		}()
	}
	close(start2)
	wg.Wait()

	if wins.Load() != 1 || replacement.stopped.Load() != 1 {
		t.Fatalf("concurrent replacement removal: wins=%d stopped=%d, want 1 and 1", wins.Load(), replacement.stopped.Load())
	}
	if fleetstate.HasCard(&mu, &cards, "ix-same") {
		t.Fatal("replacement card still present after removal")
	}
}

func TestActiveCardProjectionReadOnlyIsolationUnderRace(t *testing.T) {
	var mu sync.Mutex
	now := time.Now().UTC().Truncate(time.Second)
	honored := true
	seenAt := now.Add(-time.Minute)
	card := &testCard{
		ix: proto.Interaction{
			ID:                    "ix-proj",
			MachineID:             "mac",
			SessionID:             "s1",
			Kind:                  proto.IxPermission,
			ToolName:              "Bash",
			ToolInput:             json.RawMessage(`{"command":"ls"}`),
			AlwaysKeys:            []string{"tool:Bash"},
			AlwaysHonored:         &honored,
			SeenAt:                &seenAt,
			NativeQuestionIndices: []int{1, 2},
			CreatedAt:             now,
		},
		told:     true,
		prepared: true,
		waiting:  true,
		durable:  true,
		gen:      3,
	}
	cards := map[string]*testCard{card.ix.ID: card}

	view, ok := fleetstate.CardView(&mu, &cards, card.ix.ID, projectTestCard)
	if !ok || !view.Told() || !view.HasPrepared() || !view.PreparedWaiting() || !view.PreparedDurable() || view.PreparedGen() != 3 || !view.StillPending() {
		t.Fatalf("unexpected CardView: ok=%v view=%+v", ok, view)
	}

	// Mutate every slice and pointer field returned by Ix() and Display().
	ixCopy := view.Ix()
	ixCopy.ToolInput[0] = 'X'
	ixCopy.AlwaysKeys[0] = "mutated"
	*ixCopy.AlwaysHonored = false
	*ixCopy.SeenAt = now.Add(time.Hour)
	ixCopy.NativeQuestionIndices[0] = 99

	dispCopy := view.Display()
	dispCopy.ToolInput[0] = 'Y'
	dispCopy.AlwaysKeys[0] = "mutated2"

	all := fleetstate.AllCardViews(&mu, &cards, projectTestCard)
	if len(all) != 1 {
		t.Fatalf("AllCardViews len = %d, want 1", len(all))
	}
	allIx := all[0].Ix()
	allIx.ToolInput[0] = 'Z'

	// Re-reading both the existing ActiveCardView and live card must be completely untouched.
	fresh, ok := fleetstate.CardView(&mu, &cards, card.ix.ID, projectTestCard)
	if !ok {
		t.Fatal("live card vanished")
	}
	for label, got := range map[string]proto.Interaction{
		"existing view": view.Ix(),
		"fresh view":    fresh.Ix(),
	} {
		if string(got.ToolInput) != `{"command":"ls"}` {
			t.Fatalf("%s ToolInput mutated: %s", label, got.ToolInput)
		}
		if len(got.AlwaysKeys) != 1 || got.AlwaysKeys[0] != "tool:Bash" {
			t.Fatalf("%s AlwaysKeys mutated: %v", label, got.AlwaysKeys)
		}
		if got.AlwaysHonored == nil || !*got.AlwaysHonored {
			t.Fatalf("%s AlwaysHonored mutated: %v", label, got.AlwaysHonored)
		}
		if got.SeenAt == nil || !got.SeenAt.Equal(seenAt) {
			t.Fatalf("%s SeenAt mutated: %v", label, got.SeenAt)
		}
		if len(got.NativeQuestionIndices) != 2 || got.NativeQuestionIndices[0] != 1 {
			t.Fatalf("%s NativeQuestionIndices mutated: %v", label, got.NativeQuestionIndices)
		}
	}

	// Concurrent read-only projection reads alongside locked mutations must be race-free.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					if v, ok := fleetstate.CardView(&mu, &cards, card.ix.ID, projectTestCard); ok {
						_ = v.Display()
						_ = v.Ix()
					}
					_ = fleetstate.AllCardViews(&mu, &cards, projectTestCard)
					_, _ = fleetstate.CardSnapshotIfCurrent(&mu, &cards, card.ix.ID, card, func(c *testCard) proto.Interaction {
						return c.ix
					})
					_ = fleetstate.HasMatchingCard(&mu, &cards, func(c *testCard) bool {
						return c.ix.MachineID == "mac" && c.ix.SessionID == "s1"
					})
				}
			}
		}()
	}
	for i := 0; i < 40; i++ {
		fleetstate.WithCards(&mu, func() {
			card.waitLabel = fmt.Sprintf("wait-%d", i)
			card.gen++
			card.told = i%2 == 0
		})
	}
	close(stop)
	wg.Wait()
}

func TestActiveCardSnapshotRulesAndTerminalReconciled(t *testing.T) {
	t0 := time.Now().UTC().Truncate(time.Second)
	t1 := t0.Add(time.Second)
	t2 := t0.Add(2 * time.Second)

	views := []fleetstate.ActiveCardView{
		fleetstate.NewActiveCardView(
			proto.Interaction{ID: "ix-2", CreatedAt: t2, ToolName: "Bash"},
			proto.Interaction{ID: "ix-2", CreatedAt: t2, ToolName: "Bash"},
			t2, false, true, false, false, false, false, false, false, 0,
		),
		fleetstate.NewActiveCardView(
			proto.Interaction{ID: "ix-stale-review", CreatedAt: t1, ToolName: "session_review"},
			proto.Interaction{ID: "ix-stale-review", CreatedAt: t1, ToolName: "session_review"},
			t1, true, false, false, false, false, false, false, false, 0,
		),
	}
	reviewCards := []proto.Interaction{{ID: "ix-review-live", CreatedAt: t0, ToolName: "session_review"}}

	out, told, receivedAt := fleetstate.BuildPendingCardsSnapshot(views, reviewCards, "session_review", func(ix proto.Interaction) proto.Interaction {
		ix.TaskTitle = "decorated"
		return ix
	})
	if len(out) != 2 || out[0].ID != "ix-review-live" || out[1].ID != "ix-2" || out[1].TaskTitle != "decorated" {
		t.Fatalf("BuildPendingCardsSnapshot out = %+v", out)
	}
	if !told["ix-2"] || told["ix-stale-review"] {
		t.Fatalf("told = %+v", told)
	}
	if !receivedAt["ix-2"].Equal(t2) {
		t.Fatalf("receivedAt = %+v", receivedAt)
	}
	if unclaimed := fleetstate.UnclaimedDisplayCards(views, true); len(unclaimed) != 1 || unclaimed[0].ID != "ix-2" {
		t.Fatalf("UnclaimedDisplayCards = %+v", unclaimed)
	}
	if raw := fleetstate.UnclaimedRawCards(views); len(raw) != 1 || raw[0].ID != "ix-2" {
		t.Fatalf("UnclaimedRawCards = %+v", raw)
	}

	planIx := proto.Interaction{Kind: proto.IxPlan, ToolName: "ExitPlanMode"}
	if !fleetstate.TerminalReconciled(planIx, false, false, false) {
		t.Fatal("ExitPlanMode unclaimed hook card must be terminal reconciled")
	}
	if fleetstate.TerminalReconciled(planIx, false, true, false) || fleetstate.TerminalReconciled(planIx, false, false, true) {
		t.Fatal("prepared or claimed card must not be terminal reconciled")
	}

	if !fleetstate.ExpectationMatches(&t1, nil, proto.Interaction{CreatedAt: t1}, nil) {
		t.Fatal("matching createdAt must pass ExpectationMatches")
	}
	if fleetstate.ExpectationMatches(&t1, nil, proto.Interaction{CreatedAt: t2}, nil) {
		t.Fatal("mismatched createdAt must fail ExpectationMatches")
	}

	status, r, ended := fleetstate.StoredOutcome("expired", nil, nil)
	if !ended || status != "expired" || !r.Dismiss || r.Reason != proto.DismissedExpired {
		t.Fatalf("StoredOutcome(expired) = (%q, %+v, %v)", status, r, ended)
	}
}

func TestActiveCardNilMapLazyInitConcurrentReadsRaceFree(t *testing.T) {
	var mu sync.Mutex
	var cards map[string]*testCard // nil initially, initialized lazily under mu
	card := &testCard{ix: proto.Interaction{ID: "ix-lazy", MachineID: "mac", SessionID: "s1"}}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 20; j++ {
				_ = fleetstate.AllCardViews(&mu, &cards, projectTestCard)
				_, _ = fleetstate.CardView(&mu, &cards, card.ix.ID, projectTestCard)
				_ = fleetstate.HasCard(&mu, &cards, card.ix.ID)
				_ = fleetstate.IsCurrentCard(&mu, &cards, card.ix.ID, card)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		fleetstate.WithCards(&mu, func() {
			fleetstate.EnsureCardMap(&cards)[card.ix.ID] = card
		})
	}()
	close(start)
	wg.Wait()

	if !fleetstate.HasCard(&mu, &cards, card.ix.ID) {
		t.Fatal("lazily initialized card missing")
	}
}

// A view is one moment's copy: what it says of the end and the route stays, and what it hands out is the reader's own.
func TestActiveCardViewEndingAndRoute(t *testing.T) {
	seen := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ix := proto.Interaction{ID: "ix", MachineID: "mac", SessionID: "run", ToolInput: json.RawMessage(`{"a":1}`), SeenAt: &seen}
	plain := fleetstate.NewActiveCardView(ix, ix, seen, false, false, false, false, false, false, false, false, 0)
	if plain.GraceEnded() || plain.Expired() || plain.Routed() || plain.RouteWaking() || plain.RouteTodo()+plain.RouteWork() != "" {
		t.Fatalf("a card with no route and no end: %+v", plain)
	}
	routed := plain.WithEnding(true, false).WithRoute("todo", "work", true)
	if !routed.GraceEnded() || routed.Expired() || !routed.Routed() || !routed.RouteWaking() || routed.RouteTodo() != "todo" || routed.RouteWork() != "work" {
		t.Fatalf("routed view: %+v", routed)
	}
	if plain.Routed() || plain.GraceEnded() {
		t.Fatal("adding facts changed the view they were added to")
	}
	if routed.ID() != "ix" || routed.MachineID() != "mac" || routed.SessionID() != "run" {
		t.Fatalf("identity: %s %s %s", routed.ID(), routed.MachineID(), routed.SessionID())
	}
	ix.ToolInput[2], *ix.SeenAt = 'b', seen.Add(time.Hour)
	routed.Ix().ToolInput[2] = 'c'
	if got := string(routed.Ix().ToolInput); got != `{"a":1}` || !routed.Ix().SeenAt.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("the view shares the live card's memory: %s %v", got, routed.Ix().SeenAt)
	}
}

func TestPermissionReconciledOnlyWithACallIdentity(t *testing.T) {
	permission := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, ToolUseID: "c", Resumable: true}
	exactInput := permission
	exactInput.ToolUseID, exactInput.ToolName, exactInput.ToolInput = "", "Bash", json.RawMessage(`{"command":"synthetic"}`)
	if !fleetstate.TerminalReconciled(exactInput, false, false, false) {
		t.Fatal("a Claude Code permission with exact input was not eligible for reconciliation")
	}
	codex, notResumable, noIdentity := permission, permission, permission
	codex.Agent, notResumable.Resumable, noIdentity.ToolUseID = "codex", false, ""
	for _, ix := range []proto.Interaction{codex, notResumable, noIdentity} {
		if fleetstate.TerminalReconciled(ix, false, false, false) {
			t.Fatalf("a permission without a safe Claude Code call identity was reconciled: %+v", ix)
		}
	}
	if fleetstate.TerminalReconciled(permission, false, true, false) {
		t.Fatal("a prepared approval's permission was reconciled")
	}
}
