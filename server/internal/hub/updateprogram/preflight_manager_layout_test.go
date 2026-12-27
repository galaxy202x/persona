package updateprogram_test

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hub/updateprogram/upgradetest"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// An update stopped by the Manager's own receipts or tables says so, whichever step of the check meets them first, and
// leaves the database as it was. Any other failure to read the databases keeps the general finding.
func TestPreflightNamesAnUnknownManagerDatabase(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	const (
		undeclared    = ``
		movesHub      = `{"format":1,"hub_from_generation":1}`
		movesManager  = `{"format":1,"manager_from_generation":1}`
		unknown       = `INSERT INTO schema_migrations (version, name, part) VALUES (-2, 'upgrade:fixture', 'upgrade:manager')`
		withoutTables = `INSERT INTO schema_migrations (version, name, part) VALUES (-4, 'upgrade:split-todos-storage', 'upgrade:manager')`
	)
	for _, tc := range []struct {
		name, declaration, setup string
		damagedConfig            bool
		affected                 proto.HubUpgradeAffected // "" lets the update go on
	}{
		{name: "no receipt", declaration: undeclared},
		{name: "unknown receipt", declaration: undeclared, setup: unknown, affected: proto.HubUpgradeAffectedManagerDatabase},
		{name: "unknown receipt, the Hub migrates", declaration: movesHub, setup: unknown, affected: proto.HubUpgradeAffectedManagerDatabase},
		{name: "unknown receipt, the Manager migrates", declaration: movesManager, setup: unknown, affected: proto.HubUpgradeAffectedManagerDatabase},
		{name: "receipt without its tables", declaration: undeclared, setup: withoutTables, affected: proto.HubUpgradeAffectedManagerDatabase},
		{name: "Manager database not found", declaration: undeclared, damagedConfig: true, affected: proto.HubUpgradeAffectedHubDatabase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			hubURL, _ := upgradetest.Database(t, base, db.HubSet)
			hub, err := db.Attach(t.Context(), hubURL, db.HubSet)
			if err != nil {
				t.Fatal(err)
			}
			defer hub.Close()
			manager, err := db.Attach(t.Context(), upgradetest.OwnManager(t, base, dir), db.ManagerSet)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			if tc.setup != "" {
				if err := manager.Transaction(t.Context(), func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), tc.setup)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.damagedConfig {
				if err := os.WriteFile(managerconf.DefaultFile(dir), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := managerCatalog(t, manager)

			manifest := &update.Manifest{Version: "v2.0.0", Build: 2, HubPreflight: json.RawMessage(tc.declaration)}
			result := updateprogram.CandidatePreflight(t.Context(), &update.Published{Manifest: manifest}, "/candidate/must/not/run",
				updateprogram.PreflightDeps{
					Config:    &updateprogram.DatabaseConfig{Dir: dir, DatabaseURL: hubURL, AssistantStartsBuiltin: true},
					ActiveHub: hub,
					Topology:  func(context.Context, installupgrade.CutoverPlan, bool) string { return "" },
				})

			if tc.affected == "" {
				if len(result.Checks()) != 0 || result.Problem() != "" {
					t.Fatalf("a known Manager database was refused: %q, %+v", result.Problem(), result.Checks())
				}
			} else if checks := result.Checks(); result.Problem() != "upgrade_database" || len(checks) != 1 ||
				checks[0].Code != proto.HubUpgradeCodeDatabaseIncompatible || checks[0].Severity != proto.HubUpgradeSeverityBlocking ||
				!slices.Equal(checks[0].Affected, []proto.HubUpgradeAffected{tc.affected}) {
				t.Fatalf("problem %q, checks %+v, want one incompatible database: %s", result.Problem(), checks, tc.affected)
			}
			if after := managerCatalog(t, manager); after != before {
				t.Fatalf("the check changed the Manager database:\n%s\nwas\n%s", after, before)
			}
		})
	}
}

// managerCatalog lists the Manager's migration records and tables with their row versions.
func managerCatalog(t *testing.T, d *db.DB) string {
	t.Helper()
	var catalog string
	if err := d.QueryRow(t.Context(), `SELECT
		(SELECT string_agg(concat_ws(' ', version, name, part, xmin), E'\n' ORDER BY part, version) FROM schema_migrations) || E'\n' ||
		(SELECT string_agg(concat_ws(' ', relname, xmin), E'\n' ORDER BY relname) FROM pg_catalog.pg_class
			WHERE relkind = 'r' AND relnamespace = current_schema()::regnamespace)`).Scan(&catalog); err != nil {
		t.Fatal(err)
	}
	return catalog
}
