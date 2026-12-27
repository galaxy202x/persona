package upgrade_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

// A joining step crosses the commit boundary once from either start. Its precheck and budget only ever stop it before.
func TestJoiningStepCutover(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" || (runtime.GOOS != "linux" && runtime.GOOS != "darwin") {
		t.Skip("controlled recovery requires a disposable PostgreSQL cluster on Linux or macOS")
	}
	if err := backup.CheckControlledClients(); err != nil {
		t.Skip(err)
	}
	const claim = `INSERT INTO schema_migrations (version, name, part) VALUES (-3, 'upgrade:health-authority-claimed', 'upgrade:manager')`
	refused := errors.New("fixture data cannot be split")
	for _, tc := range []struct {
		name, setup                 string
		failPrecheck, wantPrechecks int
		budget                      time.Duration
		wantErr                     error
		wantReceipts                []int64
	}{
		{name: "ordinary", wantPrechecks: 2, wantReceipts: []int64{4}},
		{name: "Health claimed", setup: claim, wantPrechecks: 2, wantReceipts: []int64{3, 4}},
		{name: "frozen Health", setup: `UPDATE health_authority SET state='FROZEN', epoch=epoch+1`, wantPrechecks: 1, wantErr: refused},
		{name: "refused before the backup", failPrecheck: 1, wantPrechecks: 1, wantErr: refused},
		{name: "refused before the boundary", setup: claim, failPrecheck: 2, wantPrechecks: 2, wantErr: refused, wantReceipts: []int64{3}},
		{name: "budget", budget: time.Hour, wantPrechecks: 1, wantErr: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			url, drop, err := dbtest.Own(ctx, base)
			if err != nil {
				t.Fatal(err)
			}
			defer drop()
			if url == base {
				t.Skip("requires an isolated database")
			}
			track := db.ManagerMigrationTrack()
			d, err := db.Open(ctx, url, db.ManagerSet)
			if err != nil {
				t.Fatal(err)
			}
			if err := d.Transaction(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, tc.setup); return err }); err != nil {
				t.Fatal(err)
			}
			ledger, err := db.ReadMigrationLedger(ctx, d)
			var plan upgrade.CutoverPlan
			if err == nil {
				err = plan.Select(ctx, d, ledger, track, 3)
			}
			d.Close()
			if err != nil || plan.StartupGeneration(track, 1) != 4 {
				t.Fatalf("select: %v", err)
			}
			target, err := backup.ControlledTarget(track.String(), url)
			if err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			program := cutoverPreimage(t, home, "persona-manager")
			state := upgrade.InstallStateAt(home)
			candidate := upgrade.NewCandidateID()
			destination := state.BackupPath(candidate, time.Now())
			intent, err := upgrade.NewSwitchIntent(candidate, destination, plan.Parts(), []string{program.Prev})
			if err != nil {
				t.Fatal(err)
			}
			id, err := state.Begin(intent.WithCutover(plan, 2))
			if err != nil {
				t.Fatal(err)
			}
			if err := state.MarkQuiesced(id); err != nil {
				t.Fatal(err)
			}

			var progress []int
			prechecks, transforms, fences := 0, 0, 0
			var registry upgrade.Registry
			if err := registry.RegisterMigration(upgrade.NewMigrationUnit(db.ControlledMigration{
				Track: track, ID: db.TodosSplitReceipt, FromGeneration: 3, JoinsFrom: 1, MinCommitBudget: tc.budget,
				Precheck: func(ctx context.Context, sql db.MigrationSQL) error {
					prechecks++
					status, err := state.Inspect()
					if err != nil || status.Phase() != upgrade.Quiesced() || (len(progress) != 0) != (prechecks == 2) {
						t.Errorf("precheck %d at phase %s after backup progress %v: %v", prechecks, status.Phase(), progress, err)
					}
					var health string
					if err := sql.QueryRow(ctx, `SELECT state FROM health_authority`).Scan(&health); err != nil {
						return err
					}
					if health == db.HealthAuthorityFrozen || prechecks == tc.failPrecheck {
						return refused
					}
					return nil
				},
				Transform: func(ctx context.Context, sql db.MigrationSQL) error {
					transforms++
					_, err := sql.Exec(ctx, dbtest.SplitTodosSQL)
					return err
				},
				Assert: func(context.Context, db.MigrationSQL) error { return nil },
			}, true)); err != nil {
				t.Fatal(err)
			}
			window := db.GenerationRange{Min: 4, Max: 4}
			compatibility := func(track db.MigrationTrack) db.CompatibilityPolicy {
				return db.CompatibilityPolicy{Track: track, Read: window, Write: window}
			}
			runErr := state.ExecuteCutover(ctx, id, registry, cutoverRelease(0, 3), compatibility, []backup.Target{target},
				backup.NewControlledBackup(home, "old", "new", nil, i18n.En), []update.Swapped{program},
				func(p int) { progress = append(progress, p) }, func() { fences++ }, t.Logf)
			status, err := state.Inspect()
			if err != nil {
				t.Fatal(err)
			}
			if prechecks != tc.wantPrechecks {
				t.Fatalf("precheck ran %d times, want %d (%v)", prechecks, tc.wantPrechecks, runErr)
			}
			if tc.wantErr == nil {
				if runErr != nil || status.Phase() != upgrade.Committed() || transforms != 1 || fences != 1 {
					t.Fatalf("cutover: %v at %s, %d transforms, %d fences", runErr, status.Phase(), transforms, fences)
				}
			} else {
				if !errors.Is(runErr, tc.wantErr) || status.Phase() != upgrade.Quiesced() || transforms != 0 || fences != 0 {
					t.Fatalf("refusal crossed the boundary: %v at %s, %d transforms, %d fences", runErr, status.Phase(), transforms, fences)
				}
				_, statErr := os.Stat(filepath.Join(destination, "manifest.json"))
				if backedUp := statErr == nil; backedUp != (tc.failPrecheck == 2) {
					t.Fatalf("backup written = %t after %d prechecks", backedUp, prechecks)
				}
				if err := state.RollbackPrograms(id.String(), func() error { return nil }); err != nil {
					t.Fatalf("refusal prevented rollback: %v", err)
				}
			}

			d, err = db.Attach(ctx, url, db.ManagerSet)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			ledger, err = db.ReadMigrationLedger(ctx, d)
			if err != nil {
				t.Fatal(err)
			}
			var generations []int64
			for _, r := range ledger.Receipts(track) {
				generations = append(generations, r.Generation)
			}
			layout := db.ManagerUnsplit()
			if tc.wantErr == nil {
				layout = db.ManagerSplit()
			}
			if !slices.Equal(generations, tc.wantReceipts) || ledger.ManagerLayout(nil) != layout {
				t.Fatalf("receipts at %v, layout %s", generations, ledger.ManagerLayout(nil))
			}
		})
	}
}
