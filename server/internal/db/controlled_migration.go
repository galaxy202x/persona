package db

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// MigrationSQL is the SQL connection inside a controlled migration transaction. Callbacks use it for local SQL
// and leave transaction boundaries and the migration ledger to the runner.
type MigrationSQL struct {
	tx pgx.Tx
}

func (s MigrationSQL) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return s.tx.Exec(ctx, query, args...)
}

func (s MigrationSQL) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return s.tx.Query(ctx, query, args...)
}

func (s MigrationSQL) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return s.tx.QueryRow(ctx, query, args...)
}

// ControlledMigration declares one step to the next data generation. Unit IDs are stable within a track.
// RequiredMigrations are additive milestones. Transform and Assert use the same PostgreSQL transaction.
//
// JoinsFrom, when set, is the lowest generation the step also starts from. A database anywhere from JoinsFrom to
// FromGeneration then reaches FromGeneration+1 in this one step, with only this step's receipt added.
//
// Precheck, when set, reads the stopped database before the backup and again before the commit boundary. It sees the
// database as it is before any selected step has run, and an error leaves the previous program able to return.
// MinCommitBudget is the time the step needs once the boundary is crossed.
type ControlledMigration struct {
	Track              MigrationTrack
	ID                 string
	FromGeneration     int64
	JoinsFrom          int64
	CutoffVersion      int64 // Last ordinary SQL version in this catalog step's prerequisite prefix.
	RequiredMigrations []string
	MinCommitBudget    time.Duration
	Precheck           func(context.Context, MigrationSQL) error
	Transform          func(context.Context, MigrationSQL) error
	Assert             func(context.Context, MigrationSQL) error
	standaloneManager  string
}

// ForStandaloneManager binds a copy of a step to the stopped Manager's recovery set.
func (m ControlledMigration) ForStandaloneManager(identity string) ControlledMigration {
	m.standaloneManager = identity
	return m
}

// RequirePrivateManagerDatabase checks the whole database because pg_dump and
// restore cover every schema, including Hub tables outside the Manager's path.
func RequirePrivateManagerDatabase(ctx context.Context, q queryRower) error {
	var shared bool
	err := q.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = ANY($1::text[]) AND c.relkind IN ('r','p','f','v','m')
		AND left(n.nspname, 3) <> 'pg_' AND n.nspname <> 'information_schema')`, hubOnlyTables()).Scan(&shared)
	if err != nil {
		return err
	}
	if shared {
		return errors.New("controlled Manager upgrades require a separate database")
	}
	return nil
}

func (m ControlledMigration) Validate() error {
	if m.Track.part == "" || m.ID == "" || m.FromGeneration < BaselineGeneration || m.FromGeneration == math.MaxInt64 ||
		m.Transform == nil || m.Assert == nil {
		return errors.New("controlled migration requires a track, ID, predecessor generation, transform and assertion")
	}
	if m.JoinsFrom != 0 && (m.JoinsFrom < BaselineGeneration || m.JoinsFrom >= m.FromGeneration) {
		return fmt.Errorf("controlled migration %q joins from generation %d, want one below its predecessor %d", m.ID, m.JoinsFrom, m.FromGeneration)
	}
	if m.MinCommitBudget < 0 {
		return fmt.Errorf("controlled migration %q has a negative commit budget", m.ID)
	}
	if m.ID == freshInstallReceiptID {
		return fmt.Errorf("controlled migration ID %q is reserved for fresh installations", m.ID)
	}
	return nil
}

func (m ControlledMigration) lowestStart() int64 {
	if m.JoinsFrom != 0 {
		return m.JoinsFrom
	}
	return m.FromGeneration
}

// Covers reports whether this generation lies in the range the step carries to its target. Two steps of one track
// cannot cover the same generation. StartsFrom decides whether a database may take the step.
func (m ControlledMigration) Covers(generation int64) bool {
	return m.lowestStart() <= generation && generation <= m.FromGeneration
}

// StartsFrom reports whether a database at this generation with these receipts may take the step. Above its lower bound
// a joining step starts only from an exact Health claim, the one state known to skip a generation.
func (m ControlledMigration) StartsFrom(generation int64, receipts []MigrationReceipt) bool {
	return generation == m.lowestStart() ||
		m.Covers(generation) && m.Track == ManagerMigrationTrack() && HealthAuthorityClaimedReceipts(receipts)
}

// TargetGeneration is the generation the step's receipt records.
func (m ControlledMigration) TargetGeneration() int64 { return m.FromGeneration + 1 }

// Matches determines whether the snapshot has the part-aware ledger, generation and milestones a unit requires.
func (m ControlledMigration) Matches(l MigrationLedger) bool {
	if !l.hasPart || !m.StartsFrom(l.Generation(m.Track), l.receipts[m.Track]) || l.latestMigration(m.Track) == 0 {
		return false
	}
	if m.Track == ManagerMigrationTrack() && !l.todosMatchReceipts() {
		return false
	}
	for _, name := range m.RequiredMigrations {
		if !l.HasMigration(m.Track, name) {
			return false
		}
	}
	return true
}

// ErrMigrationPrerequisite means the locked database state does not match the declared transition.
var ErrMigrationPrerequisite = errors.New("controlled migration prerequisites are unsatisfied")

// ApplyControlledMigration is the database half of opt-in migration execution. The caller supplies installation
// permission and any required writer stop and backup before invoking it. The lock, recheck, transform, assertion and
// receipt all belong to one transaction. Supply the candidate policy only on the final step to finish ordinary SQL
// and verify writable startup. A repeat with the same unit ID and generation returns the durable receipt.
func ApplyControlledMigration(ctx context.Context, d *DB, m ControlledMigration, final *CompatibilityPolicy) (MigrationReceipt, error) {
	if err := m.Validate(); err != nil {
		return MigrationReceipt{}, err
	}
	if final != nil && final.Track != m.Track {
		return MigrationReceipt{}, ErrMigrationPrerequisite
	}
	receipt := m.receipt()
	// Use a fresh statement snapshot after waiting for a concurrent migration to commit.
	err := d.pool.txFunc(WithAcquireWait(ctx, 0), pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockMigrationTx(ctx, tx); err != nil {
			return err
		}
		layout, err := readMigrationLayout(ctx, tx)
		if err != nil {
			return err
		}
		if m.standaloneManager != "" {
			identity, err := layout.identity(ctx, tx)
			if err != nil {
				return err
			}
			if identity != m.standaloneManager {
				return fmt.Errorf("%w: standalone Manager database or schema changed", ErrMigrationPrerequisite)
			}
			if err := RequirePrivateManagerDatabase(ctx, tx); err != nil {
				return err
			}
			if err := layout.useMigrationSchema(ctx, tx); err != nil {
				return err
			}
		}
		if !layout.split {
			return ErrMigrationPrerequisite
		}
		l, err := layout.read(ctx, tx)
		if err != nil {
			return err
		}
		if recorded, ok := l.Receipt(m.Track, m.ID); ok {
			if recorded != receipt {
				return fmt.Errorf("%w: unit ID already recorded at generation %d", ErrMigrationPrerequisite, recorded.Generation)
			}
			return nil
		}
		if !m.Matches(l.normalizedCopy()) {
			return ErrMigrationPrerequisite
		}
		return applyStepTx(ctx, tx, layout, &l, m, final)
	})
	if err != nil {
		return MigrationReceipt{}, fmt.Errorf("controlled migration %s/%s: %w", m.Track, m.ID, err)
	}
	return receipt, nil
}

// PrecheckControlledMigration runs the step's check in a read-only snapshot. The step's SQL resolves names in the same
// schema as its transform. PostgreSQL refuses any write.
func PrecheckControlledMigration(ctx context.Context, d *DB, m ControlledMigration) error {
	if m.Precheck == nil {
		return nil
	}
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		layout, err := readMigrationLayout(ctx, tx)
		if err != nil {
			return err
		}
		if err := layout.useMigrationSchema(ctx, tx); err != nil {
			return err
		}
		return m.Precheck(ctx, MigrationSQL{tx: tx})
	})
	if err != nil {
		return fmt.Errorf("controlled migration %s/%s precheck: %w", m.Track, m.ID, err)
	}
	return nil
}

func lockMigrationTx(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, schemaMigrationLock)
	return err
}
