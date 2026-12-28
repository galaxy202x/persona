package clientop

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type finisher interface {
	FinishClientOp(ctx context.Context, id, state string, result json.RawMessage) error
}

type fencedStore interface {
	FinishClientOpFenced(ctx context.Context, id, state string, result json.RawMessage, expectedUpdatedAt time.Time) (bool, error)
	ForgetClientOpFenced(ctx context.Context, id string, expectedUpdatedAt time.Time) (bool, error)
}

type forgetter interface {
	ForgetClientOp(ctx context.Context, id string) error
}

var _ forgetter = (*db.DB)(nil)

type reopener interface {
	ReopenClientOp(ctx context.Context, id, state string) (bool, error)
}

type fencedReopener interface {
	ReopenClientOpFenced(ctx context.Context, id, state string) (time.Time, bool, error)
}

type reclaimer interface {
	ReclaimClientOp(ctx context.Context, id string) (bool, error)
}

type orphanClaimer interface {
	ClaimOrphanClientOp(ctx context.Context, id string, expectedUpdatedAt time.Time, staleAfter time.Duration) (time.Time, bool, error)
}

// Finish persists an operation receipt, enforcing expectedUpdatedAt when store supports fencing and fence is non-zero.
func Finish(ctx context.Context, store any, id, state string, result json.RawMessage, fence time.Time) error {
	if fs, ok := store.(fencedStore); ok && !fence.IsZero() {
		applied, err := fs.FinishClientOpFenced(ctx, id, state, result, fence)
		if err != nil {
			return err
		}
		if !applied {
			return db.ErrClientOpFenceMismatch
		}
		return nil
	}
	return store.(finisher).FinishClientOp(ctx, id, state, result)
}

// Forget drops an unfinished receipt when supported, enforcing expectedUpdatedAt when fence is non-zero.
// It reports whether forget was attempted and whether the caller should fall back to Finish on transient error.
func Forget(ctx context.Context, store any, id string, fence time.Time) (attempted, fallback bool, err error) {
	if fs, ok := store.(fencedStore); ok && !fence.IsZero() {
		applied, ferr := fs.ForgetClientOpFenced(ctx, id, fence)
		if ferr != nil {
			return true, true, ferr
		}
		if !applied {
			return true, false, db.ErrClientOpFenceMismatch
		}
		return true, false, nil
	}
	if f, ok := store.(forgetter); ok {
		ferr := f.ForgetClientOp(ctx, id)
		return true, ferr != nil, ferr
	}
	return false, false, nil
}

// Reopen atomically reopens a finished receipt, returning the new fencing token when supported.
func Reopen(ctx context.Context, store any, id, state string) (time.Time, bool) {
	if re, ok := store.(fencedReopener); ok {
		fence, taken, err := re.ReopenClientOpFenced(ctx, id, state)
		return fence, err == nil && taken
	}
	if re, ok := store.(reopener); ok {
		taken, err := re.ReopenClientOp(ctx, id, state)
		return time.Time{}, err == nil && taken
	}
	return time.Time{}, false
}

// Reclaim takes back an operation a restart left unknown, so that its call runs again. mayRerun is the caller's word
// that a second run of op's kind makes nothing twice.
func Reclaim(store any, op *db.ClientOp, mayRerun bool) bool {
	if !mayRerun || op.State != "unknown" {
		return false
	}
	re, ok := store.(reclaimer)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	taken, err := re.ReclaimClientOp(ctx, op.ID)
	return err == nil && taken
}

// ClaimOrphan atomically claims an aged pending message receipt via PostgreSQL server clock, returning its new fencing token.
func ClaimOrphan(ctx context.Context, store any, id string, expectedUpdatedAt time.Time, staleAfter time.Duration) (time.Time, bool) {
	claimer, ok := store.(orphanClaimer)
	if !ok {
		return time.Time{}, false
	}
	nextUpdatedAt, taken, err := claimer.ClaimOrphanClientOp(ctx, id, expectedUpdatedAt, staleAfter)
	return nextUpdatedAt, err == nil && taken
}

// orphanClientOpStaleAfter is how long an unowned pending message receipt must remain quiet before
// another request may take it over, protecting active in-flight sends on a peer slot during blue-green overlap.
const orphanClientOpStaleAfter = 15 * time.Second

func DBContext(ctx context.Context, kind string) context.Context {
	if kind == "message" {
		return db.Send(ctx)
	}
	return ctx
}

func (a *ActiveOps) RecoverOrphan(store any, op *db.ClientOp) (time.Time, func()) {
	if op.Kind != "message" || op.State != "pending" || len(op.Result) != 0 {
		return time.Time{}, nil
	}
	promote, abort, ok := a.EnterAdmit(op.ID)
	if !ok {
		return time.Time{}, nil
	}
	ctx, cancel := context.WithTimeout(db.Send(context.Background()), 5*time.Second)
	defer cancel()
	if next, taken := ClaimOrphan(ctx, store, op.ID, op.UpdatedAt, orphanClientOpStaleAfter); taken {
		return next, promote()
	}
	abort()
	return time.Time{}, nil
}
