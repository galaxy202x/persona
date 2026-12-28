package ownercard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestOwnerActionStoppedItemProposalOutcomeAndProjection(t *testing.T) {
	ctx := context.Background()
	book, _ := newOwnerActionTestBook(t)
	batch, err := book.Create(ctx, "machine-1", "session-1", []ActionDraft{
		{Tool: "persona_settings", Input: json.RawMessage(`{"action":"set","key":"a","value":1}`)},
		{Tool: "persona_settings", Input: json.RawMessage(`{"action":"set","key":"b","value":2}`)},
		{Tool: "persona_settings", Input: json.RawMessage(`{"action":"set","key":"c","value":3}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := book.Decide(ctx, validOwnerProof(batch.ID, ""), true); err != nil {
		t.Fatal(err)
	}

	exec0, err := book.ConsumeBuiltin(ctx, batch.MachineID, batch.SessionID, batch.Items[0].Tool, json.RawMessage(batch.Items[0].Canonical))
	if err != nil || exec0 == nil {
		t.Fatalf("consume item 0: exec=%+v err=%v", exec0, err)
	}
	if _, err := book.FinishBuiltin(ctx, *exec0, nil, true); err != nil {
		t.Fatal(err)
	}

	exec1, err := book.ConsumeBuiltin(ctx, batch.MachineID, batch.SessionID, batch.Items[1].Tool, json.RawMessage(batch.Items[1].Canonical))
	if err != nil || exec1 == nil {
		t.Fatalf("consume item 1: exec=%+v err=%v", exec1, err)
	}
	if _, err := book.FinishBuiltin(ctx, *exec1, errors.New("external catalog conflict"), false); err != nil {
		t.Fatal(err)
	}

	stored, found, err := book.Batch(ctx, batch.ID)
	if err != nil || !found {
		t.Fatalf("read batch: found=%v err=%v", found, err)
	}
	if stored.Items[2].State != ActionStopped {
		t.Fatalf("setup: item 2 state = %q, want %q", stored.Items[2].State, ActionStopped)
	}

	// ProposalOutcome must recognize ActionStopped as a settled, owner-approved state instead of returning an error.
	allow, settled, err := book.ProposalOutcome(ctx, batch.ID, batch.Items[2].ID)
	if err != nil || !settled || !allow {
		t.Fatalf("ProposalOutcome(stopped item) = (allow=%v, settled=%v, err=%v), want (true, true, nil)", allow, settled, err)
	}
	batchAllow, batchSettled, err := book.ProposalOutcome(ctx, batch.ID, "")
	if err != nil || !batchSettled || !batchAllow {
		t.Fatalf("ProposalOutcome(batch) = (allow=%v, settled=%v, err=%v), want (true, true, nil)", batchAllow, batchSettled, err)
	}

	// ProjectDecisions must project Allow=true onto the stopped item's card rather than Allow=false.
	projected := map[string]bool{}
	if err := ProjectDecisions(stored, func(ix proto.Interaction, r proto.Resolution) error {
		if r.Allow == nil {
			t.Fatalf("projected nil Allow for %s", ix.ID)
		}
		projected[ix.ID] = *r.Allow
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	item2CardID := ActionInteractionID(batch.ID, batch.Items[2].ID)
	gotAllow, ok := projected[item2CardID]
	if !ok || !gotAllow {
		t.Fatalf("ProjectDecisions(%s) = (ok=%v, allow=%v), want (true, true)", item2CardID, ok, gotAllow)
	}

	// Stopped item must still be blocked from executing.
	if exec2, err := book.ConsumeBuiltin(ctx, batch.MachineID, batch.SessionID, batch.Items[2].Tool, json.RawMessage(batch.Items[2].Canonical)); err == nil || exec2 != nil {
		t.Fatalf("ConsumeBuiltin allowed stopped item to run: exec=%+v err=%v", exec2, err)
	}
}

func TestOwnerActionBuiltinStateMachineProposalOutcomeProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		book, _ := newOwnerActionTestBook(t)
		n := rapid.IntRange(1, 5).Draw(rt, "items")
		drafts := make([]ActionDraft, n)
		for i := range n {
			drafts[i] = ActionDraft{
				Tool:  "persona_settings",
				Input: json.RawMessage(fmt.Sprintf(`{"action":"set","key":"k%d","value":%d}`, i, i)),
			}
		}
		batch, err := book.Create(ctx, "machine-1", "session-1", drafts)
		if err != nil {
			rt.Fatal(err)
		}

		// Record owner decisions per item (grant, deny, or leave pending).
		wantAllow := make(map[string]*bool, n)
		eventSeq := 0
		for _, item := range batch.Items {
			choice := rapid.IntRange(0, 2).Draw(rt, "decision")
			if choice == 0 {
				continue // pending
			}
			allow := choice == 1
			eventSeq++
			proof := validOwnerProof(batch.ID, item.ID)
			proof.EventID = fmt.Sprintf("evt-%d", eventSeq)
			if _, err := book.Decide(ctx, proof, allow); err != nil {
				rt.Fatal(err)
			}
			v := allow
			wantAllow[item.ID] = &v
		}

		// Execute granted items in order, optionally failing at an arbitrary item.
		for _, item := range batch.Items {
			w := wantAllow[item.ID]
			if w == nil || !*w {
				continue
			}
			exec, err := book.ConsumeBuiltin(ctx, batch.MachineID, batch.SessionID, item.Tool, json.RawMessage(item.Canonical))
			if err != nil {
				break // batch already stopped by earlier failure
			}
			if exec == nil {
				rt.Fatalf("expected execution for granted item %s", item.ID)
			}
			var runErr error
			if rapid.Bool().Draw(rt, "failItem") {
				runErr = errors.New("simulated failure")
			}
			if _, err := book.FinishBuiltin(ctx, *exec, runErr, runErr == nil); err != nil {
				rt.Fatal(err)
			}
		}

		stored, found, err := book.Batch(ctx, batch.ID)
		if err != nil || !found {
			rt.Fatalf("read batch: found=%v err=%v", found, err)
		}
		projected := map[string]bool{}
		if err := ProjectDecisions(stored, func(ix proto.Interaction, r proto.Resolution) error {
			if r.Allow != nil {
				projected[ix.ID] = *r.Allow
			}
			return nil
		}); err != nil {
			rt.Fatal(err)
		}

		for _, item := range stored.Items {
			allow, settled, err := book.ProposalOutcome(ctx, batch.ID, item.ID)
			if err != nil {
				rt.Fatalf("ProposalOutcome(%s state=%q) returned error: %v", item.ID, item.State, err)
			}
			want := wantAllow[item.ID]
			if want == nil {
				if settled || allow {
					rt.Fatalf("pending item %s got (allow=%v, settled=%v)", item.ID, allow, settled)
				}
				continue
			}
			if !settled || allow != *want {
				rt.Fatalf("item %s (state=%q) ProposalOutcome = (allow=%v, settled=%v), want (%v, true)", item.ID, item.State, allow, settled, *want)
			}
			cardID := ActionInteractionID(batch.ID, item.ID)
			gotProj, ok := projected[cardID]
			if !ok || gotProj != *want {
				rt.Fatalf("item %s (state=%q) ProjectDecisions = (ok=%v, allow=%v), want (true, %v)", item.ID, item.State, ok, gotProj, *want)
			}
		}
	})
}
