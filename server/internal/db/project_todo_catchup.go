package db

// Durable catch-up claims. A claim is committed before the catch-up tool writes the old ledger and is released only by
// an explicit close: time, a lost connection or a manager restart never release it. While it is held this program's own
// writes of the scope's mapped to-dos (trackTodoWriteTx), finalize registration, approval registration and release
// refuse, so the approval the tool writes under stays valid. A write that goes round this program cannot be refused:
// resume and close record it and still succeed (nothing else frees a claim), and the next open, approval or release
// refuses with approval_facts_changed, as after an edit made right after the close.

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrCatchupInProgress is the domain error of a write refused because the scope's catch-up claim is held.
var ErrCatchupInProgress = errors.New("project todo: catchup_in_progress")

// CatchupClaim is one claim row (identifiers and digests only, never ledger or to-do content).
type CatchupClaim struct {
	ClaimID        string     `json:"claim_id"`
	ScopeID        string     `json:"scope_id"`
	ClaimSeq       int64      `json:"claim_seq"`
	OwnerID        string     `json:"owner_id"`
	OwnerEpoch     int64      `json:"owner_epoch"`
	ApprovalDigest string     `json:"approval_digest"`
	PlanDigest     string     `json:"plan_digest"`
	Item           int64      `json:"item"`
	State          string     `json:"state"`
	OpenedAt       time.Time  `json:"opened_at"`
	ClosedAt       *time.Time `json:"closed_at,omitempty"`
	CloseReason    *string    `json:"close_reason,omitempty"`
}

// ClaimOpen is a catch-up-window open.
type ClaimOpen struct {
	OwnerID        string `json:"owner_id"`
	Epoch          int64  `json:"owner_epoch"`
	Mode           string `json:"mode"`
	ApprovalDigest string `json:"approval_digest"`
	PlanDigest     string `json:"plan_digest"`
	Item           int64  `json:"item"`
}

const claimCols = `claim_id, scope_id, claim_seq, owner_id, owner_epoch, approval_digest, plan_digest, item, state, opened_at,
	closed_at, close_reason`

func scanClaim(row pgx.Row) (*CatchupClaim, error) {
	var c CatchupClaim
	err := row.Scan(&c.ClaimID, &c.ScopeID, &c.ClaimSeq, &c.OwnerID, &c.OwnerEpoch, &c.ApprovalDigest, &c.PlanDigest, &c.Item,
		&c.State, &c.OpenedAt, &c.ClosedAt, &c.CloseReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &c, err
}

// heldClaimTx is the scope's held claim, nil when none.
func heldClaimTx(ctx context.Context, tx pgx.Tx, scope string) (*CatchupClaim, error) {
	return scanClaim(tx.QueryRow(ctx, `SELECT `+claimCols+` FROM project_todo_catchup_claims WHERE scope_id = $1 AND state = 'held'`, scope))
}

// requireNoClaimTx refuses (409 catchup_in_progress) while the scope has a held claim. Callers hold the scope FOR
// UPDATE, which open's FOR SHARE excludes, so no claim lands between this check and their commit.
func requireNoClaimTx(ctx context.Context, tx pgx.Tx, scope string) error {
	c, err := heldClaimTx(ctx, tx, scope)
	if err != nil {
		return err
	}
	if c != nil {
		e := adminErr(409, "catchup_in_progress")
		e.Detail = map[string]any{"claim_id": c.ClaimID}
		return e
	}
	return nil
}

// claimAudit records a claim event with the state of the approval it is held under ("" is valid).
func claimAudit(ctx context.Context, tx pgx.Tx, s *ProjectTodoScope, c *CatchupClaim, event, actor string) error {
	stale, _, err := approvalValidTx(ctx, tx, s.ID, c.ApprovalDigest)
	if err != nil {
		return err
	}
	return auditTx(ctx, tx, s.ID, "catchup_claim", actor, map[string]any{"event": event, "scope_digest": s.Digest, "claim_seq": c.ClaimSeq,
		"owner_epoch": c.OwnerEpoch, "approval_digest": c.ApprovalDigest, "plan_digest": c.PlanDigest, "item": c.Item, "approval_stale": stale})
}

// OpenCatchupClaim is catchup-window open: in one transaction, checkCatchupTx (the window's locks and checks), then
// for write mode the held-claim check, the claim and its audit; commit. Closure mode only validates (nil claim).
func (d *DB) OpenCatchupClaim(ctx context.Context, scopeID string, in ClaimOpen) (*CatchupClaim, error) {
	if in.Item < 0 || in.OwnerID == "" || len(in.OwnerID) > 128 {
		return nil, adminErr(400, "invalid_body")
	}
	var out *CatchupClaim
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		out = nil
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, _, err := checkCatchupTx(ctx, tx, scopeID, in.OwnerID, in.Epoch, in.Mode, in.ApprovalDigest, in.PlanDigest)
		if err != nil || in.Mode == CatchupClosure {
			return err
		}
		if c, err := heldClaimTx(ctx, tx, s.ID); err != nil {
			return err
		} else if c != nil {
			e := adminErr(409, "catchup_claim_held")
			e.Detail = map[string]any{"claim_id": c.ClaimID}
			return e
		}
		row := tx.QueryRow(ctx, `INSERT INTO project_todo_catchup_claims (claim_id, scope_id, claim_seq, owner_id, owner_epoch,
			approval_digest, plan_digest, item) VALUES ($1, $2, coalesce((SELECT max(claim_seq) FROM project_todo_catchup_claims
			WHERE scope_id = $2), 0) + 1, $3, $4, $5, $6, $7) RETURNING `+claimCols,
			"ptq_"+randomHex(16), s.ID, in.OwnerID, in.Epoch, in.ApprovalDigest, in.PlanDigest, in.Item)
		if out, err = scanClaim(row); err != nil {
			var pg *pgconn.PgError
			if errors.As(err, &pg) && pg.Code == "23505" { // a concurrent open won the one held slot
				return adminErr(409, "catchup_claim_held")
			}
			return err
		}
		return claimAudit(ctx, tx, s, out, "open", in.OwnerID)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// lockClaimTx: the scope's to-do rows and their sync → scope FOR SHARE → owner row FOR SHARE → the claim FOR UPDATE; claim_unknown when it is not this
// scope's; claim_epoch_stale unless owner and epoch are the owner row's current ones.
func lockClaimTx(ctx context.Context, tx pgx.Tx, scopeID, claimID, owner string, epoch int64) (*ProjectTodoScope, *CatchupClaim, bool, error) {
	if err := lockScopeTodosTx(ctx, tx, scopeID); err != nil {
		return nil, nil, false, err
	}
	s, err := lockScope(ctx, tx, scopeID, false)
	if err != nil {
		return nil, nil, false, err
	}
	var holder string
	var have int64
	if err := tx.QueryRow(ctx, `SELECT owner_id, owner_epoch FROM project_todo_release_owner WHERE scope_id = $1 FOR SHARE`, s.ID).Scan(&holder, &have); err != nil {
		return nil, nil, false, adminErr(409, "no_owner_row")
	}
	c, err := scanClaim(tx.QueryRow(ctx, `SELECT `+claimCols+` FROM project_todo_catchup_claims WHERE claim_id = $1 AND scope_id = $2 FOR UPDATE`, claimID, s.ID))
	if err != nil {
		return nil, nil, false, err
	}
	if c == nil {
		return nil, nil, false, adminErr(404, "claim_unknown")
	}
	return s, c, have == epoch && holder == owner, nil
}

// ResumeCatchupClaim is catchup-window resume: the current owner (owner row, in the transaction) takes over a held
// claim; an older epoch is claim_epoch_stale, a closed or unknown claim is claim_unknown.
func (d *DB) ResumeCatchupClaim(ctx context.Context, scopeID, claimID, owner string, epoch int64) (*CatchupClaim, error) {
	var out *CatchupClaim
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, c, current, err := lockClaimTx(ctx, tx, scopeID, claimID, owner, epoch)
		switch {
		case err != nil:
			return err
		case c.State != "held":
			return adminErr(404, "claim_unknown")
		case !current:
			return adminErr(409, "claim_epoch_stale")
		}
		if out, err = scanClaim(tx.QueryRow(ctx, `UPDATE project_todo_catchup_claims SET owner_id = $2, owner_epoch = $3
			WHERE claim_id = $1 RETURNING `+claimCols, c.ClaimID, owner, epoch)); err != nil {
			return err
		}
		return claimAudit(ctx, tx, s, out, "resume", owner)
	})
	return out, err
}

// CloseCatchupClaim is catchup-window close: only the current owner that holds (opened or resumed) the claim closes
// it; a repeat of that close returns the closed claim; any other epoch is claim_epoch_stale.
func (d *DB) CloseCatchupClaim(ctx context.Context, scopeID, claimID, owner string, epoch int64, reason string) (*CatchupClaim, error) {
	if !reClosedReason(reason) {
		return nil, adminErr(400, "invalid_body")
	}
	var out *CatchupClaim
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, c, current, err := lockClaimTx(ctx, tx, scopeID, claimID, owner, epoch)
		if err != nil {
			return err
		}
		mine := c.OwnerID == owner && c.OwnerEpoch == epoch
		if c.State == "closed" {
			if !mine {
				return adminErr(409, "claim_epoch_stale")
			}
			out = c // idempotent repeat
			return nil
		}
		if !current || !mine {
			return adminErr(409, "claim_epoch_stale")
		}
		if out, err = scanClaim(tx.QueryRow(ctx, `UPDATE project_todo_catchup_claims SET state = 'closed', closed_at = clock_timestamp(),
			close_reason = $2 WHERE claim_id = $1 RETURNING `+claimCols, c.ClaimID, reason)); err != nil {
			return err
		}
		return claimAudit(ctx, tx, s, out, "close", owner)
	})
	return out, err
}

func reClosedReason(r string) bool {
	if r == "" || len(r) > 64 || r[0] < 'a' || r[0] > 'z' {
		return false
	}
	for _, ch := range r {
		if (ch < 'a' || ch > 'z') && ch != '_' {
			return false
		}
	}
	return true
}

// CatchupClaimStatus is catchup-window status (read only): claimID "" → the scope's held claim (nil when none);
// otherwise that claim, or claim_unknown.
func (d *DB) CatchupClaimStatus(ctx context.Context, scopeID, claimID string) (*CatchupClaim, error) {
	var out *CatchupClaim
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		var known bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project_todo_scopes WHERE scope_id = $1)`, scopeID).Scan(&known); err != nil {
			return err
		}
		if !known {
			return adminErr(404, "scope_unknown") // never a null "no claim" for a scope that does not exist
		}
		var err error
		if claimID == "" {
			out, err = heldClaimTx(ctx, tx, scopeID)
			return err
		}
		out, err = scanClaim(tx.QueryRow(ctx, `SELECT `+claimCols+` FROM project_todo_catchup_claims WHERE claim_id = $1 AND scope_id = $2`, claimID, scopeID))
		if err == nil && out == nil {
			err = adminErr(404, "claim_unknown")
		}
		return err
	})
	return out, err
}
