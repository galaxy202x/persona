package projecttodo

// catchup-window admin routes: open, resume, close, status by scope and by claim, structured errors, owner only.
// Synthetic data on an isolated database.

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestCatchupWindowRoutes(t *testing.T) {
	_, mux, d := adminEnv(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sc, err := d.CreateProjectTodoScope(ctx, "proj-synth", "ns-synth", ptTestManager, "o")
	must(err)
	f := db.FreezeRecord{FSha: db.Sha256Hex([]byte("l")), Entries: map[string]db.FreezeEntry{"1": {Sha: db.Sha256Hex([]byte("e")), State: "resolved"}},
		A: []int{}, X: []int{}, O: []int{1}}
	_, err = d.FreezeProjectTodoScope(ctx, sc.ID, f, db.ScopeSplitDigest(f.A, f.X, f.O), "o")
	must(err)
	v, err := d.VerifyProjectTodoScope(ctx, sc.ID, nil, testSeal(nil, 1), nil, "o")
	must(err)
	must(d.ApproveProjectTodoVerification(ctx, sc.ID, v.Seq, db.Sha256Hex([]byte("r")), "o"))
	must(d.EnableProjectTodoScope(ctx, sc.ID, nil, f.FSha, testSeal(nil, 1), nil, "o"))
	must(d.OpenProjectTodoDelivery(ctx, sc.ID, db.Sha256Hex([]byte("e")), "o"))
	sc, err = d.StopProjectTodoScope(ctx, sc.ID, "o", "")
	must(err)
	fd := db.Sha256Hex([]byte("fd-1-1"))
	_, err = d.RegisterFinalization(ctx, sc.ID, db.Finalization{Round: 1, Attempt: 1, Digest: fd, PrevSha: db.FinalizeGenesis(sc.Digest),
		AttemptID: db.AttemptID(sc.Digest, 1, 1, fd)}, "p")
	must(err)
	must(d.MarkProjectTodoStopped(ctx, sc.ID, db.Sha256Hex([]byte("e1")), "o"))
	e2, err := d.ExportHandover(ctx, sc.ID, "E2", nil, "o")
	must(err)
	plan := db.Sha256Hex([]byte("plan"))
	a, err := d.RegisterApproval(ctx, sc.ID, db.Approval{K: 1, R: 1, FinalizeDigest: fd, E2Digest: e2.ExportDigest, FactsDigest: e2.FactsDigest,
		PrevApproval: db.ApprovalGenesis(sc.Digest), PlanDigest: plan}, "o")
	must(err)
	epoch, err := d.AcquireReleaseOwnership(ctx, sc.ID, "catchup-synth")
	must(err)
	p := "/" + sc.ID + "/catchup-window"
	openBody := map[string]any{"owner_id": "catchup-synth", "owner_epoch": epoch, "mode": "write", "approval_digest": a.Digest, "plan_digest": plan, "item": 1}
	if code, out := adminDo(t, mux, assistantwire.ProjectTodoRole, "POST", p+"/open", openBody); code != 403 || dig(out, "error", "code") != "owner_only" {
		t.Fatalf("ptc_ open: %d %v", code, out)
	}
	code, out := adminDo(t, mux, "full", "POST", p+"/open", openBody)
	claimID, _ := dig(out, "claim", "claim_id").(string)
	if code != 200 || dig(out, "claim", "state") != "held" || claimID == "" {
		t.Fatalf("open: %d %v", code, out)
	}
	if code, out = adminDo(t, mux, "full", "POST", p+"/open", openBody); code != 409 || dig(out, "error", "code") != "catchup_claim_held" ||
		dig(out, "error", "detail", "claim_id") != claimID {
		t.Fatalf("second open: %d %v", code, out)
	}
	if code, out = adminDo(t, mux, "full", "GET", p, nil); code != 200 || dig(out, "claim", "claim_id") != claimID {
		t.Fatalf("status by scope: %d %v", code, out)
	}
	if code, out = adminDo(t, mux, "full", "GET", p+"/"+claimID, nil); code != 200 || dig(out, "claim", "state") != "held" {
		t.Fatalf("status by claim: %d %v", code, out)
	}
	if code, out = adminDo(t, mux, "full", "GET", p+"/ptq_0000000000000000", nil); code != 404 || dig(out, "error", "code") != "claim_unknown" {
		t.Fatalf("status unknown: %d %v", code, out)
	}
	if code, out = adminDo(t, mux, "full", "POST", "/"+sc.ID+"/approvals", map[string]any{"k": 2, "r": 1, "finalize_digest": fd,
		"e2_digest": e2.ExportDigest, "facts_digest": e2.FactsDigest, "prev_approval_digest": a.Digest, "plan_digest": plan}); code != 409 ||
		dig(out, "error", "code") != "catchup_in_progress" {
		t.Fatalf("approval under a claim: %d %v", code, out)
	}
	e2nd, err := d.AcquireReleaseOwnership(ctx, sc.ID, "taker-synth")
	must(err)
	if code, out = adminDo(t, mux, "full", "POST", p+"/resume", map[string]any{"claim_id": claimID, "owner_id": "catchup-synth", "owner_epoch": epoch}); code != 409 ||
		dig(out, "error", "code") != "claim_epoch_stale" {
		t.Fatalf("stale resume: %d %v", code, out)
	}
	if code, out = adminDo(t, mux, "full", "POST", p+"/resume", map[string]any{"claim_id": claimID, "owner_id": "taker-synth", "owner_epoch": e2nd}); code != 200 ||
		dig(out, "claim", "owner_id") != "taker-synth" {
		t.Fatalf("resume: %d %v", code, out)
	}
	closeBody := map[string]any{"claim_id": claimID, "owner_id": "taker-synth", "owner_epoch": e2nd, "close_reason": "completed"}
	for range 2 { // idempotent
		if code, out = adminDo(t, mux, "full", "POST", p+"/close", closeBody); code != 200 || dig(out, "claim", "state") != "closed" {
			t.Fatalf("close: %d %v", code, out)
		}
	}
	if code, out = adminDo(t, mux, "full", "GET", p, nil); code != 200 || out["claim"] != nil {
		t.Fatalf("status after close: %d %v", code, out)
	}
	openBody["mode"] = "closure"
	if code, out = adminDo(t, mux, "full", "POST", p+"/open", openBody); code != 409 || dig(out, "error", "code") != "owner_epoch_stale" {
		t.Fatalf("closure by the old owner: %d %v", code, out)
	}
}
