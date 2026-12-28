package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

var errPushGradingOwnerConflict = errors.New("push grading layer owner conflict")

// pushGradingWrite serializes every base/layer mutation, including a first
// insert or a delete where no row exists to lock. Extension layer mutations
// never read or write the owner-controlled legacy switch.
func (d *DB) pushGradingWrite(ctx context.Context, write func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "push_grading:hub_settings"); err != nil {
			return err
		}
		return write(tx)
	})
}

// PutPushGradingBase replaces the owner's rules. An omitted or null enabled
// keeps the saved choice. Only a new boolean needs a rollback mirror write.
func (d *DB) PutPushGradingBase(ctx context.Context, baseKey, _, mirrorKey string, value any) error {
	defer d.hubSettings.invalidate(baseKey, mirrorKey)
	raw, err := marshalSettingJSONB(baseKey, value)
	if err != nil {
		return err
	}
	var base struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.Unmarshal(raw, &base); err != nil {
		return err
	}
	return d.pushGradingWrite(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO `+d.settingsTable()+` AS base (key, value) VALUES ($1, $2::jsonb)
			ON CONFLICT (key) DO UPDATE SET updated_at = now(), value = CASE
				WHEN EXCLUDED.value->>'enabled' IS NULL AND jsonb_typeof(base.value->'enabled') = 'boolean'
				THEN jsonb_set(EXCLUDED.value, '{enabled}', base.value->'enabled')
				ELSE EXCLUDED.value END`, baseKey, raw)
		if err != nil || base.Enabled == nil {
			return err
		}
		return d.PutSettingsTx(ctx, tx, map[string]any{mirrorKey: *base.Enabled})
	})
}

// SetPushGradingSwitch creates a minimal base on first use and otherwise
// changes just enabled. Keep the mirror in this transaction until every
// supported rollback target reads the switch from the base.
func (d *DB) SetPushGradingSwitch(ctx context.Context, baseKey, mirrorKey string, enabled bool) error {
	defer d.hubSettings.invalidate(baseKey, mirrorKey)
	return d.pushGradingWrite(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO `+d.settingsTable()+` AS base (key, value)
			VALUES ($1, jsonb_build_object('version', 1, 'enabled', $2::boolean))
			ON CONFLICT (key) DO UPDATE SET updated_at = now(),
				value = jsonb_set(base.value, '{enabled}', EXCLUDED.value->'enabled')`, baseKey, enabled)
		if err != nil {
			return err
		}
		return d.PutSettingsTx(ctx, tx, map[string]any{mirrorKey: enabled})
	})
}

// PutPushGradingLayer claims or renews only the extension layer. A different
// owner changes no row. Neither success nor conflict touches the legacy switch.
func (d *DB) PutPushGradingLayer(ctx context.Context, _, layerKey, _, manager, source string, value any, out any) (bool, error) {
	defer d.hubSettings.invalidate(layerKey)
	raw, err := marshalSettingJSONB(layerKey, value)
	if err != nil {
		return false, err
	}
	err = d.pushGradingWrite(ctx, func(tx pgx.Tx) error {
		var stored []byte
		err := tx.QueryRow(ctx, `INSERT INTO `+d.settingsTable()+` AS s (key, value, updated_at)
			VALUES ($1, $2::jsonb, now())
			ON CONFLICT (key) DO UPDATE SET
				value = jsonb_set($2::jsonb, '{revision}', to_jsonb(COALESCE((s.value->>'revision')::bigint, 0) + 1), false),
				updated_at = now()
			WHERE s.value->>'manager' = $3 AND s.value->>'source' = $4
			RETURNING value`, layerKey, raw, manager, source).Scan(&stored)
		if errors.Is(err, pgx.ErrNoRows) {
			return errPushGradingOwnerConflict
		}
		if err != nil {
			return err
		}
		if out != nil {
			return json.Unmarshal(stored, out)
		}
		return nil
	})
	if errors.Is(err, errPushGradingOwnerConflict) {
		return false, nil
	}
	return err == nil, err
}

// DeletePushGradingLayer deletes only the still-matching owner/revision. It
// never changes the legacy switch, including when no base row exists.
func (d *DB) DeletePushGradingLayer(ctx context.Context, _, layerKey, _, manager, source string, revision int64) (bool, error) {
	defer d.hubSettings.invalidate(layerKey)
	deleted := false
	err := d.pushGradingWrite(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM `+d.settingsTable()+`
			WHERE key = $1 AND value->>'manager' = $2 AND value->>'source' = $3
			AND ($4::bigint = 0 OR COALESCE((value->>'revision')::bigint, 0) = $4)`, layerKey, manager, source, revision)
		if err != nil {
			return err
		}
		deleted = tag.RowsAffected() == 1
		return nil
	})
	if err != nil {
		return false, err
	}
	return deleted, nil
}

// ClearPushGradingLayer deletes the singleton extension layer when it matches
// the optional manager and source filters. It runs under the serialized push
// grading write lock and never touches the owner-controlled legacy switch.
func (d *DB) ClearPushGradingLayer(ctx context.Context, layerKey, manager, source string) (bool, error) {
	defer d.hubSettings.invalidate(layerKey)
	deleted := false
	err := d.pushGradingWrite(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM `+d.settingsTable()+`
			WHERE key = $1
			AND ($2 = '' OR value->>'manager' = $2)
			AND ($3 = '' OR value->>'source' = $3)`, layerKey, manager, source)
		if err != nil {
			return err
		}
		deleted = tag.RowsAffected() == 1
		return nil
	})
	if err != nil {
		return false, err
	}
	return deleted, nil
}

// PrunePushGradingLayer deletes the singleton extension layer when it belongs
// to manager and its source is no longer in keepSources (after extension
// disable, uninstall, or push.grading scope removal). It never touches another
// manager's layer or the owner-controlled legacy switch.
func (d *DB) PrunePushGradingLayer(ctx context.Context, layerKey, manager string, keepSources []string) (bool, error) {
	defer d.hubSettings.invalidate(layerKey)
	if strings.TrimSpace(manager) == "" {
		return false, errors.New("push grading layer prune requires a manager")
	}
	if keepSources == nil {
		keepSources = []string{}
	}
	deleted := false
	err := d.pushGradingWrite(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM `+d.settingsTable()+`
			WHERE key = $1
			AND value->>'manager' = $2
			AND NOT (COALESCE(value->>'source', '') = ANY($3::text[]))`, layerKey, manager, keepSources)
		if err != nil {
			return err
		}
		deleted = tag.RowsAffected() == 1
		return nil
	})
	if err != nil {
		return false, err
	}
	return deleted, nil
}
