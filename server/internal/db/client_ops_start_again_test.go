package db

import (
	"context"
	"encoding/json"
	"testing"
)

// #42570: what the hub's repeated conversation start relies on in the store. The claim's mark stays in the target
// through a restart; a receipt without a result is taken back by one retry only, and a retry that learnt nothing
// puts it back without a result, where the next retry can take it again; one with a result gets that result back.
func TestClientOpStartTakenBackAndRestored(t *testing.T) {
	d, ctx := open(t), context.Background()
	const id = "00000000-0000-4000-8000-000000042570"
	target := json.RawMessage(`{"path":"/api/v1/assistant/conversations","query":"manager=assistant","start_dedup":true}`)
	if _, claimed, err := d.BeginClientOp(ctx, ClientOp{ID: id, Kind: "assistant_start", Target: target, Digest: "d"}); err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	read := func() *ClientOp {
		t.Helper()
		op, err := d.ClientOp(ctx, id)
		if err != nil || op == nil {
			t.Fatalf("receipt: %+v, %v", op, err)
		}
		var mark struct {
			StartDedup bool `json:"start_dedup"`
			Path       string
		}
		if err := json.Unmarshal(op.Target, &mark); err != nil || !mark.StartDedup || mark.Path != "/api/v1/assistant/conversations" {
			t.Fatalf("stored target %s lost the claim's mark: %v", op.Target, err)
		}
		return op
	}
	reopen := func(want bool) {
		t.Helper()
		if taken, err := d.ReopenClientOp(ctx, id, "unknown"); err != nil || taken != want {
			t.Fatalf("take back: %v %v, want %v", taken, err, want)
		}
	}
	if err := d.RecoverClientOps(ctx); err != nil { // the hub restarts while the start runs
		t.Fatal(err)
	}
	if op := read(); op.State != "unknown" || len(op.Result) != 0 || op.RecoveredAt == nil {
		t.Fatalf("after the restart: %+v", op)
	}
	reopen(true)
	reopen(false) // a second retry at the same moment finds it taken
	if op := read(); op.State != "pending" || len(op.Result) != 0 || op.RecoveredAt != nil {
		t.Fatalf("taken back: %+v", op)
	}
	// The repeat was refused: no result goes back, and none is invented.
	if err := d.FinishClientOp(ctx, id, "unknown", nil); err != nil {
		t.Fatal(err)
	}
	if op := read(); op.State != "unknown" || len(op.Result) != 0 || op.RecoveredAt != nil {
		t.Fatalf("restored without a result: %+v", op)
	}
	var null bool
	if err := d.pool.QueryRow(ctx, `SELECT result IS NULL FROM client_ops WHERE id = $1`, id).Scan(&null); err != nil || !null {
		t.Fatalf("stored result is NULL = %v, %v", null, err)
	}
	// A doubtful answer on record is restored as it was read.
	reopen(true)
	doubt := json.RawMessage(`{"status":502,"body":"eyJkZWxpdmVyZWQiOiJ1bmtub3duIn0="}`)
	if err := d.FinishClientOp(ctx, id, "unknown", doubt); err != nil {
		t.Fatal(err)
	}
	kept := read()
	reopen(true)
	if err := d.FinishClientOp(ctx, id, "unknown", kept.Result); err != nil {
		t.Fatal(err)
	}
	if op := read(); op.State != "unknown" || string(op.Result) != string(kept.Result) {
		t.Fatalf("restored %s, was %s", op.Result, kept.Result)
	}
	// The manager's answer is final: nothing takes the receipt back after it.
	reopen(true)
	if err := d.FinishClientOp(ctx, id, "done", json.RawMessage(`{"status":200,"body":"e30="}`)); err != nil {
		t.Fatal(err)
	}
	reopen(false)
	if op := read(); op.State != "done" {
		t.Fatalf("after the final answer: %+v", op)
	}
}
