package db

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
)

// BackfillRetiredBuiltin writes the row a default-on built-in this build no
// longer compiles would have had, once per server and built-in. It runs all
// evidence and guard reads plus the insert in one transaction, so a restart
// cannot write a second row. The row is on and carries exactly the permissions
// of the frozen last manifest; the existing dormant/orphan takeover owns the
// rest afterwards (#45504).
func (d *DB) BackfillRetiredBuiltin(ctx context.Context, id string, manifestBytes json.RawMessage, moduleOff bool) (bool, error) {
	lease := d.WriterLease()
	if lease == nil || d.sets == HubSet {
		return false, ErrWriterLeaseLost
	}
	manifest, err := extension.Parse(manifestBytes)
	if err != nil {
		return false, err
	}
	if manifest.ID != id {
		return false, extension.ErrIdentity
	}

	written := false
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}

		// Evidence: the receipt the old build's default-on bootstrap claimed.
		var evidenceRaw []byte
		err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, defaultOnMarker+id).Scan(&evidenceRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			// No receipt: a new server, or one from before the receipt existed.
			// Not covered; leave the slot empty.
			return nil
		}
		if err != nil {
			return err
		}
		var evidence bool
		if err := json.Unmarshal(evidenceRaw, &evidence); err != nil {
			// The receipt is unreadable; write nothing and retry next start.
			return err
		}
		if !evidence {
			return nil
		}

		switchOff, err := retiredSwitchOff(ctx, tx, id)
		if err != nil {
			return err
		}
		var stopShell bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM settings WHERE key=$1)`,
			builtinStopShellPrefix+id).Scan(&stopShell); err != nil {
			return err
		}
		var retained bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM extension_retained_settings WHERE storage_id=$1 OR extension_key=$1)`,
			id).Scan(&retained); err != nil {
			return err
		}
		var occupied bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(
			SELECT 1 FROM plugins
			WHERE id=$1 OR public_id=$1
			   OR id=(SELECT plugin FROM plugin_identities WHERE name=$1))`,
			id).Scan(&occupied); err != nil {
			return err
		}

		facts := extension.NewRetiredBackfillFacts(
			evidence, switchOff, moduleOff, occupied, retained, stopShell)
		if !extension.RetiredBackfillShouldWrite(facts) {
			return nil
		}

		at := time.Now().UTC().Truncate(time.Microsecond)
		row := extension.Record{
			ID:              id,
			Source:          extension.SourceBuiltin,
			Version:         manifest.Version,
			Manifest:        manifestBytes,
			Granted:         manifest.Permissions,
			GrantedDigest:   extension.Digest(manifest),
			Enabled:         true,
			Config:          json.RawMessage(`{}`),
			InstalledAt:     at,
			UpdatedAt:       at,
			NewInstallation: true,
		}
		if err := putExtension(ctx, tx, row); err != nil {
			return err
		}
		written = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return written, nil
}

// retiredSwitchOff reports whether the modules setting disables the id for a
// default-on built-in, matching the bootstrap choice predicate. A missing row
// means the default (on).
func retiredSwitchOff(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, ModulesSettingKey).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var saved ModuleSwitch
	if err := json.Unmarshal(raw, &saved); err != nil {
		return false, err
	}
	// Apply the same implied-off expansion the manager's effective switch uses
	// (a parent module disabled withholds its child, e.g. knowledge-ui with
	// knowledge-history) even on a build where the removed child is not held.
	effective := modapi.WithImpliedOff(saved.Disabled)
	return slices.Contains(effective, id), nil
}
