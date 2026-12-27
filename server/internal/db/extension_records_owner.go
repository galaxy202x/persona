package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/extension"
)

// The owner's read-only view of the structured records any extension stored (#42443). It selects a space by the
// extension's public ID, never by a running program, so it reads the same rows while the extension is on, switched off
// or uninstalled with its data kept. It is not an extension capability.

// OwnerRecordSpace is one installation's records: the current one's, or those an uninstall kept.
type OwnerRecordSpace struct {
	ID          string                  `json:"id"`
	Generation  time.Time               `json:"generation"`
	Retained    bool                    `json:"retained"`
	RetiredAt   time.Time               `json:"retired_at,omitzero"`
	Collections []OwnerRecordCollection `json:"collections"`
}

// OwnerRecordCollection is a collection and how many records it holds.
type OwnerRecordCollection struct {
	Name    extension.RecordCollection `json:"name"`
	Records int64                      `json:"records"`
}

// ownerRecordSpacesSQL are the spaces of extension $1. A built-in module's space has no plugin and is not retained, so
// it never matches.
const ownerRecordSpacesSQL = ` FROM extension_storage_spaces s
	LEFT JOIN plugins p ON p.id=s.plugin AND p.installed_at=s.installed_at
	WHERE (s.retained AND s.plugin IS NULL AND s.extension_key=$1
		OR NOT s.retained AND COALESCE(NULLIF(p.public_id,''),p.id)=$1)`

func checkOwnerRecordScope(scope extension.StorageScope) error {
	if !scope.Owner || !extension.ValidID(scope.PublicID) {
		return extension.ErrStorageDenied
	}
	return nil
}

// OwnerRecordSpaces lists the spaces of scope's extension that hold record collections, the current one first.
func (d *DB) OwnerRecordSpaces(ctx context.Context, scope extension.StorageScope) ([]OwnerRecordSpace, error) {
	if err := checkOwnerRecordScope(scope); err != nil {
		return nil, err
	}
	rows, err := d.pool.Query(WithRole(ctx, PoolExtension), `SELECT v.*, h.collection, h.row_count FROM (
		SELECT s.id, s.retained, s.retired_at, coalesce(s.installed_at,s.retained_installed_at,s.retired_at) AS generation`+
		ownerRecordSpacesSQL+`) v JOIN extension_record_heads h ON h.space_id=v.id
		ORDER BY v.retained, v.retired_at DESC, v.id, h.collection COLLATE "C"`, scope.PublicID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OwnerRecordSpace{}
	for rows.Next() {
		var space OwnerRecordSpace
		var retired *time.Time
		var collection OwnerRecordCollection
		if err := rows.Scan(&space.ID, &space.Retained, &retired, &space.Generation, &collection.Name, &collection.Records); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != space.ID {
			if retired != nil {
				space.RetiredAt = *retired
			}
			out = append(out, space)
		}
		last := &out[len(out)-1]
		last.Collections = append(last.Collections, collection)
	}
	return out, rows.Err()
}

// OwnerRecords reads one space in one read-only snapshot. Close ends it.
type OwnerRecords struct {
	tx      pgx.Tx
	spaceID string
}

// OpenOwnerRecords opens spaceID, which must be one of scope's extension (else extension.ErrStorageScope).
func (d *DB) OpenOwnerRecords(ctx context.Context, scope extension.StorageScope, spaceID string) (*OwnerRecords, error) {
	if err := checkOwnerRecordScope(scope); err != nil {
		return nil, err
	}
	tx, err := d.pool.BeginTx(WithRole(ctx, PoolExtension), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	view := &OwnerRecords{tx: tx}
	err = tx.QueryRow(ctx, `SELECT s.id`+ownerRecordSpacesSQL+` AND s.id=$2`, scope.PublicID, spaceID).Scan(&view.spaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = extension.ErrStorageScope
	}
	if err != nil {
		storageRollback(tx)
		return nil, err
	}
	return view, nil
}

// Close ends the snapshot.
func (v *OwnerRecords) Close() error {
	storageRollback(v.tx)
	return nil
}

// RecordCollections are the space's collections by name.
func (v *OwnerRecords) RecordCollections(ctx context.Context) ([]extension.RecordCollection, error) {
	rows, err := v.tx.Query(ctx, `SELECT collection FROM extension_record_heads WHERE space_id=$1 ORDER BY collection COLLATE "C"`, v.spaceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[extension.RecordCollection])
}

// RecordsAfter reads at most limit records of collection past sequence after, in sequence order. It is not named After:
// the store guard matches methods by name, and every time.Time.After would count as a read of these records.
func (v *OwnerRecords) RecordsAfter(ctx context.Context, collection extension.RecordCollection, after extension.RecordSequence, limit int) ([]extension.StorageRecord, error) {
	rows, err := v.tx.Query(ctx, `SELECT record_key,seq,sort_key,value_bytes FROM extension_records
		WHERE space_id=$1 AND collection=$2 AND seq > $3 ORDER BY seq LIMIT $4`, v.spaceID, collection, int64(after), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (extension.StorageRecord, error) {
		var key string
		var seq int64
		var record extension.StorageRecord
		err := row.Scan(&key, &seq, &record.SortKey, &record.Data)
		record.Key, record.Seq, record.Revision = extension.RecordLogicalKey(key), extension.RecordSequence(seq), extension.RecordSequence(seq)
		return record, err
	})
}
