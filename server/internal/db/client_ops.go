package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type ClientOp struct {
	ID        string          `json:"id"`
	DeviceID  string          `json:"device_id"`
	Kind      string          `json:"kind"`
	Target    json.RawMessage `json:"target"`
	Digest    string          `json:"digest"`
	State     string          `json:"state"`
	Result    json.RawMessage `json:"result"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	// RecoveredAt: when a hub's start made it unknown (RecoverClientOps) before its executor wrote an outcome, which
	// that executor may still do (FinishClientOp); nil otherwise. Not part of the receipt the apps read.
	RecoveredAt *time.Time `json:"-"`
}

const beginClientOpSQL = `WITH ins AS (
	INSERT INTO client_ops (id, device_id, kind, target, digest)
	VALUES ($1, $2, $3, $4, $5)
	ON CONFLICT (id) DO NOTHING
	RETURNING id::text, device_id, kind, target, digest, state, result, created_at, updated_at,
		CASE WHEN state = 'unknown' AND result IS NULL THEN recovered_at END AS recovered_at,
		true AS claimed
)
SELECT id, device_id, kind, target, digest, state, result, created_at, updated_at, recovered_at, claimed FROM ins
UNION ALL
SELECT id::text, device_id, kind, target, digest, state, result, created_at, updated_at,
	CASE WHEN state = 'unknown' AND result IS NULL THEN recovered_at END,
	false AS claimed
FROM client_ops
WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM ins)`

// BeginClientOp atomically claims an ID and returns the stored row in one SQL statement.
// Only the successful inserter may execute it; a failed or timed-out call never leaves an orphan pending row.
func (d *DB) BeginClientOp(ctx context.Context, op ClientOp) (*ClientOp, bool, error) {
	// Under READ COMMITTED, a concurrent inserter that commits after our statement snapshot started causes
	// INSERT ON CONFLICT DO NOTHING to insert 0 rows while the UNION ALL SELECT cannot yet see the committed row,
	// returning pgx.ErrNoRows without inserting anything. Retry boundedly so a fresh snapshot reads or claims it.
	for range 4 {
		var stored ClientOp
		var claimed bool
		err := d.pool.QueryRow(ctx, beginClientOpSQL, op.ID, op.DeviceID, op.Kind, op.Target, op.Digest).Scan(
			&stored.ID, &stored.DeviceID, &stored.Kind, &stored.Target, &stored.Digest,
			&stored.State, &stored.Result, &stored.CreatedAt, &stored.UpdatedAt, &stored.RecoveredAt, &claimed,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		return &stored, claimed, nil
	}
	return nil, false, pgx.ErrNoRows
}

// ErrClientOpFenceMismatch is returned by fenced client_ops completion when another executor has already taken over
// the pending receipt (advancing its updated_at fencing token).
var ErrClientOpFenceMismatch = errors.New("client operation ownership superseded")

// ClaimOrphanClientOp atomically takes over an orphaned pending message receipt whose updated_at still matches
// expectedUpdatedAt, has remained quiet on the PostgreSQL server clock for at least staleAfter (protecting active
// peers during blue-green overlap without host clock skew), and for which sent_messages holds no record. On success
// it returns the new server-assigned updated_at as the fencing token for FinishClientOpFenced/ForgetClientOpFenced.
func (d *DB) ClaimOrphanClientOp(ctx context.Context, id string, expectedUpdatedAt time.Time, staleAfter time.Duration) (time.Time, bool, error) {
	var nextUpdatedAt time.Time
	err := d.pool.QueryRow(Send(ctx), `UPDATE client_ops
		SET updated_at = now()
		WHERE id = $1
		  AND kind = 'message'
		  AND state = 'pending'
		  AND result IS NULL
		  AND updated_at = $2
		  AND updated_at < now() - make_interval(secs => $3)
		  AND NOT EXISTS (SELECT 1 FROM sent_messages WHERE client_msg_id = $1::text)
		RETURNING updated_at`,
		id, expectedUpdatedAt, staleAfter.Seconds()).Scan(&nextUpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return nextUpdatedAt, true, nil
}

func (d *DB) ClientOp(ctx context.Context, id string) (*ClientOp, error) {
	var op ClientOp
	err := d.pool.QueryRow(ctx, `SELECT id::text, device_id, kind, target, digest, state, result, created_at, updated_at,
		CASE WHEN state = 'unknown' AND result IS NULL THEN recovered_at END
		FROM client_ops WHERE id = $1`, id).Scan(&op.ID, &op.DeviceID, &op.Kind, &op.Target, &op.Digest,
		&op.State, &op.Result, &op.CreatedAt, &op.UpdatedAt, &op.RecoveredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &op, nil
}

// unfinishedClientOp is the condition of a receipt its executor may still finish: pending, or made unknown by a
// hub's start (RecoverClientOps) while the executor ran on in the slot being switched away from, with no result yet.
const unfinishedClientOp = `(state = 'pending' OR (state = 'unknown' AND recovered_at IS NOT NULL AND result IS NULL))`

// FinishClientOp records the operation's outcome. Its executor writes it once: over a pending receipt, or over one the
// next hub's start made unknown before the executor got its answer (a slot switch behind the hub edge), so a retry
// reads the real outcome instead of unknown for good. A receipt finished already is left as it is.
func (d *DB) FinishClientOp(ctx context.Context, id, state string, result json.RawMessage) error {
	_, err := d.pool.Exec(ctx, `UPDATE client_ops SET state = $2, result = $3, recovered_at = NULL, updated_at = now()
		WHERE id = $1 AND `+unfinishedClientOp, id, state, result)
	return err
}

// FinishClientOpFenced records the operation's outcome only if the pending receipt's updated_at still matches
// expectedUpdatedAt (preventing a stale executor from overwriting a receipt taken over via ClaimOrphanClientOp),
// or if a new hub slot's RecoverClientOps marked it unknown with no result yet.
func (d *DB) FinishClientOpFenced(ctx context.Context, id, state string, result json.RawMessage, expectedUpdatedAt time.Time) (bool, error) {
	if expectedUpdatedAt.IsZero() {
		return true, d.FinishClientOp(ctx, id, state, result)
	}
	tag, err := d.pool.Exec(ctx, `UPDATE client_ops SET state = $2, result = $3, recovered_at = NULL, updated_at = now()
		WHERE id = $1 AND ((state = 'pending' AND updated_at = $4) OR (state = 'unknown' AND recovered_at IS NOT NULL AND result IS NULL))`,
		id, state, result, expectedUpdatedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ForgetClientOp drops an operation claimed and not finished, which did nothing: its retry runs it again. Like
// FinishClientOp it also takes one a hub's start made unknown while its executor still ran.
func (d *DB) ForgetClientOp(ctx context.Context, id string) error {
	_, err := d.pool.Exec(ctx, `DELETE FROM client_ops WHERE id = $1 AND `+unfinishedClientOp, id)
	return err
}

// ForgetClientOpFenced drops an unfinished receipt only if its pending updated_at still matches expectedUpdatedAt
// (preventing a stale executor from deleting a receipt taken over via ClaimOrphanClientOp), or if a new hub slot's
// RecoverClientOps marked it unknown with no result yet.
func (d *DB) ForgetClientOpFenced(ctx context.Context, id string, expectedUpdatedAt time.Time) (bool, error) {
	if expectedUpdatedAt.IsZero() {
		return true, d.ForgetClientOp(ctx, id)
	}
	tag, err := d.pool.Exec(ctx, `DELETE FROM client_ops
		WHERE id = $1 AND ((state = 'pending' AND updated_at = $2) OR (state = 'unknown' AND recovered_at IS NOT NULL AND result IS NULL))`,
		id, expectedUpdatedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// The startup statement of RecoverClientOps. It must stay answerable from the client_ops_pending partial index
// (migration 0417); TestPendingClientOpsIndexed checks the plan of this exact constant. recovered_at says the start,
// not the executor, made it unknown (migration 20261204190822).
const recoverClientOpsSQL = `UPDATE client_ops SET state = 'unknown', recovered_at = now(), updated_at = now() WHERE state = 'pending'`

// RecoverClientOps never retries operations whose executor disappeared during a restart. An executor that did not
// disappear (the slot switched away from, still finishing a request) may still write the outcome (FinishClientOp).
func (d *DB) RecoverClientOps(ctx context.Context) error {
	_, err := d.pool.Exec(ctx, recoverClientOpsSQL)
	return err
}

func (d *DB) CleanupClientOps(ctx context.Context, before time.Time) error {
	// Use the existing Hub cleanup cycle. Start input echoes only need the
	// one-day reconnect window, independently of the client operation TTL.
	if d.sets&HubSet != 0 {
		if _, err := d.pool.Exec(ctx, `DELETE FROM session_start_echoes WHERE created_at <= now() - interval '1 day'`); err != nil {
			return err
		}
	}
	_, err := d.pool.Exec(ctx, `DELETE FROM client_ops WHERE created_at < $1`, before)
	return err
}

// SettledOp is a receipt SettleClientOps settled: its op id, and the to-do its write named.
type SettledOp struct {
	ID, Todo string
}

// SettleClientOps settles the receipts of kinds that are still unknown and whose result keeps the settle of manager
// with ref (the hub's to-do writes a manager answered as recorded but not yet delivered, #25289) to state, done or
// failed, and returns them. One settled already, or never answered that way, is left as it is.
func (d *DB) SettleClientOps(ctx context.Context, kinds []string, manager, ref, state string) ([]SettledOp, error) {
	rows, err := d.pool.Query(ctx, `UPDATE client_ops SET state = $4, updated_at = now()
		WHERE state = 'unknown' AND kind = ANY($1) AND result->'settle'->>'manager' = $2 AND result->'settle'->>'ref' = $3
		RETURNING id::text, COALESCE(result->'settle'->>'todo', '')`, kinds, manager, ref, state)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SettledOp, error) {
		var op SettledOp
		return op, row.Scan(&op.ID, &op.Todo)
	})
}

// ReopenClientOp takes back a finished operation still in state, for one whose recorded answer says it did nothing (a
// message that reached no session): its retry runs it again. False when its state changed
// meanwhile (another retry took it first).
func (d *DB) ReopenClientOp(ctx context.Context, id, state string) (bool, error) {
	_, taken, err := d.ReopenClientOpFenced(ctx, id, state)
	return taken, err
}

// ReopenClientOpFenced reopens a finished operation and returns the new server-assigned updated_at fencing token.
func (d *DB) ReopenClientOpFenced(ctx context.Context, id, state string) (time.Time, bool, error) {
	var nextUpdatedAt time.Time
	err := d.pool.QueryRow(ctx, `UPDATE client_ops SET state = 'pending', result = NULL, recovered_at = NULL, updated_at = now()
		WHERE id = $1 AND state = $2 AND state <> 'pending' RETURNING updated_at`, id, state).Scan(&nextUpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return nextUpdatedAt, true, nil
}

// ReclaimClientOp takes back an operation a restart left unknown, for a kind whose call may run again (a meeting's
// follow-up: its creation record makes nothing twice); false when it is not unknown (finished, or taken already).
func (d *DB) ReclaimClientOp(ctx context.Context, id string) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE client_ops SET state = 'pending', updated_at = now() WHERE id = $1 AND state = 'unknown'`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
