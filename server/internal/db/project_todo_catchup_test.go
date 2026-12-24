package db

// Durable catch-up claims: the claim API, the refusal of ordinary and system writes, the checks in finalize
// registration, approval registration and release, takeover and late closes. Isolated throwaway databases and synthetic
// data only.

import (
	"context"
	"errors"
	"testing"
	"time"
)

type claimFixture struct {
	ptFixture
	fin    Finalization
	ap     Approval
	epoch  int64
	todoID string
	plan   string
}

const claimOwner = "catchup-synth"

// ptClaimReady: a stopped scope with one mapped to-do, round 1, the final export, its approval and ownership at epoch
// 1.
func ptClaimReady(t *testing.T) claimFixture { return ptClaimReadyDone(t, false) }

// ptClaimReadyDone is ptClaimReady with the mapped to-do completed before handover when done is set.
func ptClaimReadyDone(t *testing.T, done bool) claimFixture {
	t.Helper()
	f := ptDelivering(t)
	ctx := context.Background()
	c := f.create(t, ptOpID(), 11, "eleven")
	if done {
		if _, err := f.d.EditTodo(ctx, c.Created.ID, TodoEdit{Done: &done}, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	fin := ptHandoverReady(t, f)
	if err := f.d.MarkProjectTodoStopped(ctx, f.scope.ID, Sha256Hex([]byte("e1")), "o"); err != nil {
		t.Fatal(err)
	}
	e2 := ptE2(t, f)
	plan := Sha256Hex([]byte("plan"))
	a, err := f.d.RegisterApproval(ctx, f.scope.ID, Approval{K: 1, R: 1, FinalizeDigest: fin.Digest, E2Digest: e2.ExportDigest,
		FactsDigest: e2.FactsDigest, PrevApproval: ApprovalGenesis(f.scope.Digest), PlanDigest: plan}, "owner-synth")
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := f.d.AcquireReleaseOwnership(ctx, f.scope.ID, claimOwner)
	if err != nil {
		t.Fatal(err)
	}
	return claimFixture{ptFixture: f, fin: fin, ap: a, epoch: epoch, todoID: c.Created.ID, plan: plan}
}

func (c claimFixture) open(t *testing.T, owner string, epoch int64) (*CatchupClaim, error) {
	t.Helper()
	return c.d.OpenCatchupClaim(context.Background(), c.scope.ID, ClaimOpen{OwnerID: owner, Epoch: epoch, Mode: CatchupWrite,
		ApprovalDigest: c.ap.Digest, PlanDigest: c.plan, Item: 1})
}

func (c claimFixture) held(t *testing.T) *CatchupClaim {
	t.Helper()
	cl, err := c.d.CatchupClaimStatus(context.Background(), c.scope.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	return cl
}

// Open checks: unknown approval, a second open, closure mode, stale epoch and plan; status by scope and by id.
func TestCatchupClaimOpenChecks(t *testing.T) {
	c := ptClaimReady(t)
	ctx := context.Background()
	if _, err := c.d.OpenCatchupClaim(ctx, c.scope.ID, ClaimOpen{OwnerID: claimOwner, Epoch: c.epoch, Mode: CatchupWrite,
		ApprovalDigest: Sha256Hex([]byte("none")), PlanDigest: c.plan, Item: 1}); !isCode(err, "approval_unknown") {
		t.Fatalf("unknown approval: %v", err)
	}
	if _, err := c.d.OpenCatchupClaim(ctx, c.scope.ID, ClaimOpen{OwnerID: claimOwner, Epoch: c.epoch, Mode: CatchupWrite,
		ApprovalDigest: c.ap.Digest, PlanDigest: Sha256Hex([]byte("other plan")), Item: 1}); !isCode(err, "plan_digest_mismatch") {
		t.Fatalf("other plan: %v", err)
	}
	if _, err := c.open(t, claimOwner, c.epoch+1); !isCode(err, "owner_epoch_stale") {
		t.Fatalf("stale epoch: %v", err)
	}
	if _, err := c.d.OpenCatchupClaim(ctx, c.scope.ID, ClaimOpen{OwnerID: claimOwner, Epoch: c.epoch, Mode: CatchupClosure,
		ApprovalDigest: c.ap.Digest, PlanDigest: c.plan, Item: 1}); !isCode(err, "approval_still_valid") {
		t.Fatalf("closure under a valid approval: %v", err)
	}
	if c.held(t) != nil {
		t.Fatal("a refused open left a claim")
	}
	cl, err := c.open(t, claimOwner, c.epoch)
	if err != nil || cl.State != "held" || cl.ClaimSeq != 1 || cl.OwnerEpoch != c.epoch || cl.ApprovalDigest != c.ap.Digest {
		t.Fatalf("open: %+v %v", cl, err)
	}
	if _, err := c.open(t, claimOwner, c.epoch); !isCode(err, "catchup_claim_held") {
		t.Fatalf("second open: %v", err)
	}
	if h := c.held(t); h == nil || h.ClaimID != cl.ClaimID {
		t.Fatalf("status by scope: %+v", h)
	}
	if got, err := c.d.CatchupClaimStatus(ctx, c.scope.ID, cl.ClaimID); err != nil || got.ClaimID != cl.ClaimID {
		t.Fatalf("status by id: %+v %v", got, err)
	}
	if _, err := c.d.CatchupClaimStatus(ctx, c.scope.ID, "ptq_0000000000000000"); !isCode(err, "claim_unknown") {
		t.Fatalf("unknown claim: %v", err)
	}
	// The database keeps at most one held claim per scope.
	if _, err := c.d.pool.Exec(ctx, `INSERT INTO project_todo_catchup_claims (claim_id, scope_id, claim_seq, owner_id, owner_epoch,
		approval_digest, plan_digest, item) VALUES ('ptq_00000000000000ff', $1, 99, 'x', 1, $2, $2, 1)`, c.scope.ID, c.plan); err == nil {
		t.Fatal("a second held claim was stored")
	}
	if _, err := c.d.CloseCatchupClaim(ctx, c.scope.ID, cl.ClaimID, claimOwner, c.epoch, "completed"); err != nil {
		t.Fatal(err)
	}
	// After a new round the approval is stale: write is refused, closure validates without a claim.
	fd2 := Sha256Hex([]byte("finalize-2-1"))
	if r, err := c.d.RegisterFinalization(ctx, c.scope.ID, Finalization{Round: 2, Attempt: 1, Digest: fd2, PrevSha: c.fin.Digest,
		AttemptID: AttemptID(c.scope.Digest, 2, 1, fd2)}, "p"); err != nil || r.Outcome != "registered" {
		t.Fatalf("round 2: %+v %v", r, err)
	}
	if _, err := c.open(t, claimOwner, c.epoch); !isCode(err, "approval_round_stale") {
		t.Fatalf("write after round 2: %v", err)
	}
	if cl, err := c.d.OpenCatchupClaim(ctx, c.scope.ID, ClaimOpen{OwnerID: claimOwner, Epoch: c.epoch, Mode: CatchupClosure,
		ApprovalDigest: c.ap.Digest, PlanDigest: c.plan, Item: 1}); err != nil || cl != nil || c.held(t) != nil {
		t.Fatalf("closure: %+v %v", cl, err)
	}
}

// Ordinary and system writes of the scope's mapped to-dos are refused while a claim is held; untracked fields
// and unmapped to-dos are untouched; after close the edit goes through.
func TestCatchupClaimBlocksWrites(t *testing.T) {
	c := ptClaimReady(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := c.d.CreateTodo(ctx, TodoRow{ID: "todo-unmapped", Title: "free", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	cl, err := c.open(t, claimOwner, c.epoch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.d.EditTodo(ctx, c.todoID, TodoEdit{Title: str("owner edit")}, now); !errors.Is(err, ErrCatchupInProgress) {
		t.Fatalf("ordinary edit under a claim: %v", err)
	}
	if err := c.d.DeleteTodo(ctx, c.todoID); !errors.Is(err, ErrCatchupInProgress) {
		t.Fatalf("delete under a claim: %v", err)
	}
	if _, err := c.d.FailTodo(ctx, c.todoID, "synthetic system failure", now); !errors.Is(err, ErrCatchupInProgress) {
		t.Fatalf("system write under a claim: %v", err)
	}
	if _, err := c.d.EditTodo(ctx, c.todoID, TodoEdit{Priority: str("high")}, now); err != nil {
		t.Fatalf("untracked field under a claim: %v", err)
	}
	if _, err := c.d.EditTodo(ctx, "todo-unmapped", TodoEdit{Title: str("still free")}, now); err != nil {
		t.Fatalf("unmapped to-do under a claim: %v", err)
	}
	if r, _ := c.d.GetTodo(ctx, c.todoID); r.Title != "eleven" || r.StartError != "" {
		t.Fatalf("a refused write landed: %+v", r)
	}
	if _, err := c.d.CloseCatchupClaim(ctx, c.scope.ID, cl.ClaimID, claimOwner, c.epoch, "completed"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.d.EditTodo(ctx, c.todoID, TodoEdit{Title: str("owner edit")}, now); err != nil {
		t.Fatalf("edit after close: %v", err)
	}
}

// Real concurrency: an edit already sent and waiting for the to-do row lock; open commits its claim meanwhile; the edit
// resumes, sees the claim, and rolls back whole.
func TestCatchupClaimWaitingEditSeesClaim(t *testing.T) {
	c := ptClaimReady(t)
	ctx := context.Background()
	hold, err := c.d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	if _, err := hold.Exec(ctx, `SELECT 1 FROM todos WHERE id = $1 FOR SHARE`, c.todoID); err != nil {
		t.Fatal(err)
	}
	edited := make(chan error, 1)
	go func() {
		_, err := c.d.EditTodo(ctx, c.todoID, TodoEdit{Title: str("racing owner edit")}, time.Now().UTC())
		edited <- err
	}()
	waitForPGBackendLock(t, c.d, ctx, "", edited)
	if _, err := c.open(t, claimOwner, c.epoch); err != nil {
		t.Fatalf("open while the edit waits: %v", err)
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-edited:
		if !errors.Is(err, ErrCatchupInProgress) {
			t.Fatalf("waiting edit after the claim committed: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the edit did not finish")
	}
	m, _ := c.mapping(t, c.todoID)
	if r, _ := c.d.GetTodo(ctx, c.todoID); r.Title != "eleven" || m.Revision != 1 {
		t.Fatalf("the edit landed: %q rev %d", r.Title, m.Revision)
	}
}

// Finalize registration, approval registration and release are refused while a claim is held; the registration check,
// decide, owner-acquire and release-verify are not, and neither of the last two clears the claim. Takeover by resume,
// stale-epoch resume and close, a late close, idempotent close; release after close.
func TestCatchupClaimTransactionsAndTakeover(t *testing.T) {
	c := ptClaimReady(t)
	ctx := context.Background()
	cl, err := c.open(t, claimOwner, c.epoch)
	if err != nil {
		t.Fatal(err)
	}
	fd2 := Sha256Hex([]byte("finalize-2-1"))
	f2 := Finalization{Round: 2, Attempt: 1, Digest: fd2, PrevSha: c.fin.Digest, AttemptID: AttemptID(c.scope.Digest, 2, 1, fd2)}
	if r, err := c.d.RegisterFinalization(ctx, c.scope.ID, f2, "p"); err != nil || r.Outcome != "rejected" || r.Code != "catchup_in_progress" {
		t.Fatalf("finalize under a claim: %+v %v", r, err)
	}
	if r, err := c.d.CheckFinalization(ctx, c.scope.ID, c.fin, "p"); err != nil || r.Outcome != "same" {
		t.Fatalf("registration check under a claim: %+v %v", r, err)
	}
	e2 := ptE2(t, c.ptFixture)
	if _, err := c.d.RegisterApproval(ctx, c.scope.ID, Approval{K: 2, R: 1, FinalizeDigest: c.fin.Digest, E2Digest: e2.ExportDigest,
		FactsDigest: e2.FactsDigest, PrevApproval: c.ap.Digest, PlanDigest: c.plan}, "o"); !isCode(err, "catchup_in_progress") {
		t.Fatalf("approval under a claim: %v", err)
	}
	rr := ReleaseRequest{Owner: claimOwner, Epoch: c.epoch, IntentSha: Sha256Hex([]byte("intent-1")), ApprovalDigest: c.ap.Digest, Round: 1,
		FinalizeDigest: c.fin.Digest, HostChecksSha: Sha256Hex([]byte("host"))}
	if err := c.d.ReleaseProjectTodoScope(ctx, c.scope.ID, rr); !isCode(err, "catchup_in_progress") {
		t.Fatalf("release under a claim: %v", err)
	}
	// The writer died: a taker advances the epoch (owner-acquire does not clear the claim) and resumes.
	e2nd, err := c.d.AcquireReleaseOwnership(ctx, c.scope.ID, "taker-synth")
	if err != nil {
		t.Fatal(err)
	}
	if h := c.held(t); h == nil || h.ClaimID != cl.ClaimID {
		t.Fatal("owner-acquire cleared the claim")
	}
	if _, err := c.d.ResumeCatchupClaim(ctx, c.scope.ID, cl.ClaimID, claimOwner, c.epoch); !isCode(err, "claim_epoch_stale") {
		t.Fatalf("old epoch resume: %v", err)
	}
	if _, err := c.d.CloseCatchupClaim(ctx, c.scope.ID, cl.ClaimID, claimOwner, c.epoch, "completed"); !isCode(err, "claim_epoch_stale") {
		t.Fatalf("old epoch close: %v", err)
	}
	if _, err := c.d.CloseCatchupClaim(ctx, c.scope.ID, cl.ClaimID, "taker-synth", e2nd, "completed"); !isCode(err, "claim_epoch_stale") {
		t.Fatalf("close before resume: %v", err)
	}
	if _, err := c.d.ResumeCatchupClaim(ctx, c.scope.ID, "ptq_0000000000000000", "taker-synth", e2nd); !isCode(err, "claim_unknown") {
		t.Fatalf("resume unknown: %v", err)
	}
	if r, err := c.d.ResumeCatchupClaim(ctx, c.scope.ID, cl.ClaimID, "taker-synth", e2nd); err != nil || r.OwnerEpoch != e2nd || r.OwnerID != "taker-synth" {
		t.Fatalf("resume: %+v %v", r, err)
	}
	// release-verify takes the epoch too, and does not clear the claim either.
	v, err := c.d.VerifyReleaseIntent(ctx, c.scope.ID, 1, rr.IntentSha, "verifier-synth")
	if err != nil || v.Outcome != "not_released" {
		t.Fatalf("verify: %+v %v", v, err)
	}
	if c.held(t) == nil {
		t.Fatal("release-verify cleared the claim")
	}
	if _, err := c.d.ResumeCatchupClaim(ctx, c.scope.ID, cl.ClaimID, "verifier-synth", v.Epoch); err != nil {
		t.Fatal(err)
	}
	// decide is not blocked by the claim.
	if err := c.d.DecideProjectTodoIntegrity(ctx, c.scope.ID, "followup:none#x", "no_action", "", "o"); err != nil {
		t.Fatalf("decide under a claim: %v", err)
	}
	if r, err := c.d.CloseCatchupClaim(ctx, c.scope.ID, cl.ClaimID, "verifier-synth", v.Epoch, "completed"); err != nil || r.State != "closed" {
		t.Fatalf("close: %+v %v", r, err)
	}
	if r, err := c.d.CloseCatchupClaim(ctx, c.scope.ID, cl.ClaimID, "verifier-synth", v.Epoch, "completed"); err != nil || r.State != "closed" {
		t.Fatalf("idempotent close: %+v %v", r, err)
	}
	if _, err := c.d.CloseCatchupClaim(ctx, c.scope.ID, cl.ClaimID, "taker-synth", e2nd, "completed"); !isCode(err, "claim_epoch_stale") {
		t.Fatalf("late close from an older epoch: %v", err)
	}
	if _, err := c.d.ResumeCatchupClaim(ctx, c.scope.ID, cl.ClaimID, "verifier-synth", v.Epoch); !isCode(err, "claim_unknown") {
		t.Fatalf("resume after close: %v", err)
	}
	// The decision moved the export's decisions digest: re-export and re-approve, then release.
	e2b := ptE2(t, c.ptFixture)
	a2, err := c.d.RegisterApproval(ctx, c.scope.ID, Approval{K: 2, R: 1, FinalizeDigest: c.fin.Digest, E2Digest: e2b.ExportDigest,
		FactsDigest: e2b.FactsDigest, PrevApproval: c.ap.Digest, PlanDigest: c.plan}, "o")
	if err != nil {
		t.Fatal(err)
	}
	rr.Owner, rr.Epoch, rr.ApprovalDigest = "verifier-synth", v.Epoch, a2.Digest
	if err := c.d.ReleaseProjectTodoScope(ctx, c.scope.ID, rr); err != nil {
		t.Fatalf("release after close: %v", err)
	}
}

// Two takers race for one claim: one resume wins, the other's epoch is stale.
func TestCatchupClaimTakeoverRace(t *testing.T) {
	c := ptClaimReady(t)
	ctx := context.Background()
	cl, err := c.open(t, claimOwner, c.epoch)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := c.d.AcquireReleaseOwnership(ctx, c.scope.ID, "taker-a")
	b, _ := c.d.AcquireReleaseOwnership(ctx, c.scope.ID, "taker-b")
	type res struct {
		who string
		err error
	}
	out := make(chan res, 2)
	go func() {
		_, err := c.d.ResumeCatchupClaim(ctx, c.scope.ID, cl.ClaimID, "taker-a", a)
		out <- res{"a", err}
	}()
	go func() {
		_, err := c.d.ResumeCatchupClaim(ctx, c.scope.ID, cl.ClaimID, "taker-b", b)
		out <- res{"b", err}
	}()
	got := map[string]error{}
	for range 2 {
		r := <-out
		got[r.who] = r.err
	}
	if !isCode(got["a"], "claim_epoch_stale") || got["b"] != nil {
		t.Fatalf("takeover race: a=%v b=%v", got["a"], got["b"])
	}
	if h := c.held(t); h == nil || h.OwnerID != "taker-b" || h.OwnerEpoch != b {
		t.Fatalf("holder: %+v", h)
	}
}

// Completing and reopening a mapped to-do under a held claim are refused as ErrCatchupInProgress (the done write goes
// through writeTodoDoneEdit, not the plain UPDATE).
func TestCatchupClaimRefusesDoneAndReopen(t *testing.T) {
	now := time.Now().UTC()
	yes, no := true, false
	for _, done := range []bool{false, true} {
		c := ptClaimReadyDone(t, done)
		if _, err := c.open(t, claimOwner, c.epoch); err != nil {
			t.Fatal(err)
		}
		e := TodoEdit{Done: &yes}
		if done {
			e = TodoEdit{Done: &no}
		}
		if _, err := c.d.EditTodo(context.Background(), c.todoID, e, now); !errors.Is(err, ErrCatchupInProgress) {
			t.Fatalf("done=%v edit under a claim: %v", !done, err)
		}
		if r, _ := c.d.GetTodo(context.Background(), c.todoID); (r.DoneAt != nil) != done {
			t.Fatalf("a refused done/reopen landed: %+v", r.DoneAt)
		}
	}
}

// Status by scope (and by claim id) on a scope id that does not exist is 404 scope_unknown, never a null "no claim"
// answer that a caller could mistake for a free scope.
func TestCatchupClaimStatusUnknownScope(t *testing.T) {
	c := ptClaimReady(t)
	ctx := context.Background()
	for _, claim := range []string{"", "ptq_0000000000000000"} {
		if got, err := c.d.CatchupClaimStatus(ctx, "pts_00000000000000000000000000000000", claim); !isCode(err, "scope_unknown") || got != nil {
			t.Fatalf("unknown scope, claim %q: %+v %v", claim, got, err)
		}
	}
	if got, err := c.d.CatchupClaimStatus(ctx, c.scope.ID, ""); err != nil || got != nil {
		t.Fatalf("known scope without a claim: %+v %v", got, err)
	}
}
