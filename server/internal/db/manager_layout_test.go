package db

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// The published step does not exist yet. This one has its shape and only moves an empty database.
func splitTodosFixture(t *testing.T) ControlledMigration {
	t.Helper()
	plan, err := planMigrations(migrations, []string{"manager"})
	if err != nil {
		t.Fatal(err)
	}
	files := plan["manager"]
	return ControlledMigration{
		Track: ManagerMigrationTrack(), ID: TodosSplitReceipt, FromGeneration: 3, JoinsFrom: 1,
		CutoffVersion: files[len(files)-1].version,
		Transform: func(ctx context.Context, sql MigrationSQL) error {
			_, err := sql.Exec(ctx, dbtest.SplitTodosSQL)
			return err
		},
		Assert: func(ctx context.Context, sql MigrationSQL) error {
			var split bool
			err := sql.QueryRow(ctx, `SELECT to_regclass('todos') IS NULL AND to_regclass('tasks') IS NOT NULL`).Scan(&split)
			if err == nil && !split {
				return errors.New("to-dos are not split")
			}
			return err
		},
	}
}

func splitOptions(step ControlledMigration, target int64) []OpenOption {
	window := GenerationRange{target, target}
	return []OpenOption{
		WithMigrationCompatibility(CompatibilityPolicy{Track: ManagerMigrationTrack(), Read: window, Write: window}),
		func(c *openConfig) {
			c.stepCatalog = func(MigrationTrack) []ControlledMigration { return []ControlledMigration{step} }
		},
	}
}

const (
	insertCutover = `INSERT INTO schema_migrations (version, name, part) VALUES (-2, 'upgrade:manager-cutover', 'upgrade:manager');`
	insertClaim   = `INSERT INTO schema_migrations (version, name, part) VALUES (-3, 'upgrade:health-authority-claimed', 'upgrade:manager');`
	insertSplit   = `INSERT INTO schema_migrations (version, name, part) VALUES (-4, 'upgrade:split-todos-storage', 'upgrade:manager');`
)

func TestJoiningStepCatalog(t *testing.T) {
	split := splitTodosFixture(t)
	next := split
	next.ID, next.FromGeneration, next.JoinsFrom = "after-split", 4, 0
	if err := ValidateMigrationSteps(split.Track, []ControlledMigration{split, next}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		steps func() []ControlledMigration
		want  string
	}{
		{"no lower bound leaves a gap", func() []ControlledMigration { s := split; s.JoinsFrom = 0; return []ControlledMigration{s} }, "starts at generation 3, want 1"},
		{"bound above the baseline", func() []ControlledMigration { s := split; s.JoinsFrom = 2; return []ControlledMigration{s} }, "starts at generation 2, want 1"},
		{"bound below the baseline", func() []ControlledMigration { s := split; s.JoinsFrom = -1; return []ControlledMigration{s} }, "joins from generation -1"},
		{"bound is the predecessor", func() []ControlledMigration { s := split; s.JoinsFrom = 3; return []ControlledMigration{s} }, "joins from generation 3"},
		{"next step overlaps", func() []ControlledMigration { n := next; n.JoinsFrom = 2; return []ControlledMigration{split, n} }, "starts at generation 2, want 4"},
		{"next step leaves a gap", func() []ControlledMigration { n := next; n.FromGeneration = 5; return []ControlledMigration{split, n} }, "starts at generation 5, want 4"},
		{"negative budget", func() []ControlledMigration { s := split; s.MinCommitBudget = -1; return []ControlledMigration{s} }, "negative commit budget"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateMigrationSteps(split.Track, tc.steps()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// Every state a Manager database can be in, and what the step, the layout verdict and both openers make of it.
func TestJoiningStepManagerStates(t *testing.T) {
	split := splitTodosFixture(t)
	split.CutoffVersion = 0 // the template is fully migrated, and a forged row must not trigger ordinary SQL
	for _, tc := range []struct {
		name, setup string
		layout      ManagerLayout
		joins       bool
		receipts    []int64 // after the step
	}{
		{"ordinary", "", ManagerUnsplit(), true, []int64{4}},
		{"Health claimed", insertClaim, ManagerUnsplit(), true, []int64{3, 4}},
		{"cutover then claimed", insertCutover + insertClaim, ManagerUnsplit(), true, []int64{2, 3, 4}},
		{"cutover only", insertCutover, ManagerLayoutUnknown(), false, nil},
		{"already split", dbtest.SplitTodosSQL + ";" + insertSplit, ManagerSplit(), false, []int64{4}},
		{"split and claimed", dbtest.SplitTodosSQL + ";" + insertSplit + insertClaim, ManagerSplit(), false, []int64{3, 4}},
		{"receipt without the tables", insertSplit, ManagerLayoutUnknown(), false, []int64{4}},
		{"tables without the receipt", dbtest.SplitTodosSQL, ManagerLayoutUnknown(), false, nil},
		{"unknown receipt", `INSERT INTO schema_migrations (version, name, part) VALUES (-3, 'upgrade:forged', 'upgrade:manager')`, ManagerLayoutUnknown(), false, nil},
		{"wrong ID at generation 4", dbtest.SplitTodosSQL + `;INSERT INTO schema_migrations (version, name, part) VALUES (-4, 'upgrade:forged', 'upgrade:manager')`, ManagerLayoutUnknown(), false, nil},
		{"split receipt at another generation", dbtest.SplitTodosSQL + `;INSERT INTO schema_migrations (version, name, part) VALUES (-5, 'upgrade:split-todos-storage', 'upgrade:manager')`, ManagerLayoutUnknown(), false, nil},
		{"item_type kept", dbtest.SplitTodosSQL + `;ALTER TABLE tasks ADD COLUMN item_type text;` + insertSplit, ManagerLayoutUnknown(), false, []int64{4}},
		{"personal table still references tasks", dbtest.SplitTodosSQL + `;ALTER TABLE pt_items ADD FOREIGN KEY (id) REFERENCES tasks;` + insertSplit, ManagerLayoutUnknown(), false, []int64{4}},
		{"missing personal reference", dbtest.SplitTodosSQL + `;ALTER TABLE todo_imports DROP COLUMN item_id;` + insertSplit, ManagerLayoutUnknown(), false, []int64{4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			url := migratedDatabase(t, ManagerSet)
			d, err := Attach(ctx, url, ManagerSet)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if _, err := d.pool.Exec(ctx, tc.setup); err != nil {
				t.Fatal(err)
			}
			ledger, err := ReadMigrationLedger(ctx, d)
			if err != nil {
				t.Fatal(err)
			}
			if got := ledger.ManagerLayout(nil); got != tc.layout {
				t.Fatalf("layout = %s, want %s", got, tc.layout)
			}
			if got := split.Matches(ledger); got != tc.joins {
				t.Fatalf("step matches = %t, want %t", got, tc.joins)
			}
			before := startupDatabaseSnapshot(t, d)
			// A window that would admit any generation leaves the verdict to the layout alone.
			wide := CompatibilityPolicy{Track: ManagerMigrationTrack(), Read: GenerationRange{1, 9}, Write: GenerationRange{1, 9}}
			opened, err := Open(ctx, url, ManagerSet, WithMigrationCompatibility(wide))
			if err == nil {
				opened.Close()
			}
			if known := tc.layout != ManagerLayoutUnknown(); (err == nil) != known || !known && !errors.Is(err, ErrMigrationPrerequisite) {
				t.Fatalf("open with a wide window: %v", err)
			}
			// This release writes generation 1, and generation 3 only for an exact Health claim.
			published := tc.layout == ManagerUnsplit()
			if err := RequireExistingManagerCompatibility(ctx, url, false); (err == nil) != published || !published && !errors.Is(err, ErrUnsupportedGeneration) {
				t.Fatalf("admission: %v", err)
			}
			opened, err = Open(ctx, url, ManagerSet)
			if err == nil {
				opened.Close()
			}
			if (err == nil) != published || !published && !errors.Is(err, ErrUnsupportedGeneration) {
				t.Fatalf("open: %v", err)
			}
			if startupDatabaseSnapshot(t, d) != before {
				t.Fatal("reading the state changed the database")
			}

			receipt, err := ApplyControlledMigration(ctx, d, split, nil)
			if tc.receipts == nil {
				if !errors.Is(err, ErrMigrationPrerequisite) || startupDatabaseSnapshot(t, d) != before {
					t.Fatalf("blocked state was changed: %v", err)
				}
				return
			}
			if err != nil || receipt != split.receipt() {
				t.Fatalf("apply = %+v, %v", receipt, err)
			}
			ledger, err = ReadMigrationLedger(ctx, d)
			if err != nil {
				t.Fatal(err)
			}
			var generations []int64
			for _, r := range ledger.Receipts(ManagerMigrationTrack()) {
				generations = append(generations, r.Generation)
			}
			if !slices.Equal(generations, tc.receipts) {
				t.Fatalf("receipts at %v, want %v", generations, tc.receipts)
			}
			if tc.joins && ledger.ManagerLayout(nil) != ManagerSplit() {
				t.Fatal("the step did not leave a split layout")
			}
		})
	}
}

func TestJoiningStepBootstrap(t *testing.T) {
	ctx := t.Context()
	step := splitTodosFixture(t)
	track := ManagerMigrationTrack()
	oldURL := migratedDatabase(t, ManagerSet)
	old, err := Attach(ctx, oldURL, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := ApplyControlledMigration(ctx, old, step, nil); err != nil {
		t.Fatal(err)
	}

	url := freshDatabase(t)
	// The step ends at generation 4, so a build that wants 3 has no way to initialize a database.
	if d, err := Open(ctx, url, ManagerSet, splitOptions(step, 3)...); !errors.Is(err, ErrMigrationPrerequisite) {
		if err == nil {
			d.Close()
		}
		t.Fatalf("bootstrap into the middle of a joining step: %v", err)
	}
	fresh, err := Open(ctx, url, ManagerSet, splitOptions(step, 4)...)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	ledger, err := ReadMigrationLedger(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if got := ledger.Receipts(track); !slices.Equal(got, []MigrationReceipt{step.receipt()}) || ledger.ManagerLayout(nil) != ManagerSplit() {
		t.Fatalf("fresh receipts = %+v, layout %s", got, ledger.ManagerLayout(nil))
	}
	if !slices.Equal(records(t, old), records(t, fresh)) || startupDatabaseSnapshot(t, old).schema != startupDatabaseSnapshot(t, fresh).schema {
		t.Fatal("fresh and upgraded databases differ")
	}
	reopened, err := Open(ctx, url, ManagerSet, splitOptions(step, 4)...)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
	if d, err := Open(ctx, url, ManagerSet); !errors.Is(err, ErrUnsupportedGeneration) {
		if err == nil {
			d.Close()
		}
		t.Fatalf("this release opened a split database: %v", err)
	}
}

// The claim and the split are independent. Both orders end with the same receipts, tables and window.
func TestSplitAndHealthClaimCommute(t *testing.T) {
	window := GenerationRange{4, 4}
	policy := CompatibilityPolicy{Track: ManagerMigrationTrack(), Read: window, Write: window}
	run := func(splitFirst bool) ([]string, string) {
		t.Helper()
		ctx := t.Context()
		url := migratedDatabase(t, ManagerSet)
		d, err := Attach(ctx, url, ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		lease, err := d.TakeoverManagerWriterLease(ctx, "split-and-claim", time.Minute)
		if err != nil || lease == nil {
			t.Fatalf("lease: %+v, %v", lease, err)
		}
		d.SetWriterLease(lease)
		if err := d.EnableHealthAuthority(ctx); err != nil {
			t.Fatal(err)
		}
		split := func() {
			t.Helper()
			if _, err := ApplyControlledMigration(ctx, d, splitTodosFixture(t), &policy); err != nil {
				t.Fatal(err)
			}
		}
		if splitFirst {
			split()
		}
		frozen, err := d.FreezeHealthAuthority(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.ClaimHealthAuthority(ctx, HealthAuthorityClaim{ExpectedEpoch: frozen.Epoch,
			Target:   HealthAuthorityTarget{Extension: "health", StorageKey: "space", SpaceID: "space", InstallationGeneration: 1},
			Evidence: HealthAuthorityEvidence{Source: "confirmed"}}); err != nil {
			t.Fatal(err)
		}
		if !splitFirst {
			split()
		}
		reopened, err := Open(ctx, url, ManagerSet, WithMigrationCompatibility(HealthAuthorityCompatibility(policy)))
		if err != nil {
			t.Fatalf("restart with split first=%t: %v", splitFirst, err)
		}
		defer reopened.Close()
		if err := reopened.CheckHealthAuthorityStartup(ctx); err != nil {
			t.Fatal(err)
		}
		ledger, err := ReadMigrationLedger(ctx, reopened)
		if err != nil || ledger.ManagerLayout(nil) != ManagerSplit() || !healthAuthorityClaimed(ledger) || ledger.Generation(policy.Track) != 4 {
			t.Fatalf("split first=%t: %+v, %v", splitFirst, ledger.Receipts(policy.Track), err)
		}
		if err := RequireExistingManagerCompatibility(ctx, url, false); !errors.Is(err, ErrUnsupportedGeneration) {
			t.Fatalf("this release admitted a split database: %v", err)
		}
		if old, err := Open(ctx, url, ManagerSet); !errors.Is(err, ErrUnsupportedGeneration) {
			if err == nil {
				old.Close()
			}
			t.Fatalf("this release opened a split database: %v", err)
		}
		return records(t, reopened), startupDatabaseSnapshot(t, reopened).schema
	}
	rows, schema := run(true)
	otherRows, otherSchema := run(false)
	if !slices.Equal(rows, otherRows) || schema != otherSchema {
		t.Fatalf("orders differ: same ledger=%t, same schema=%t", slices.Equal(rows, otherRows), schema == otherSchema)
	}
}

func TestHealthClaimedWindowIsAMaximum(t *testing.T) {
	for _, tc := range []struct{ window, want GenerationRange }{
		{GenerationRange{1, 1}, GenerationRange{1, 3}},
		{GenerationRange{1, 4}, GenerationRange{1, 4}},
		{GenerationRange{4, 4}, GenerationRange{4, 4}},
	} {
		got := HealthAuthorityCompatibility(CompatibilityPolicy{Track: ManagerMigrationTrack(), Read: tc.window, Write: tc.window})
		if got.Read != tc.want || got.Write != tc.want {
			t.Errorf("window %+v became %+v and %+v, want %+v", tc.window, got.Read, got.Write, tc.want)
		}
	}
}

func TestPrecheckIsReadOnly(t *testing.T) {
	ctx := t.Context()
	d, err := Attach(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	step := splitTodosFixture(t)
	if err := PrecheckControlledMigration(ctx, d, step); err != nil {
		t.Fatalf("step without a precheck: %v", err)
	}
	step.Precheck = func(ctx context.Context, sql MigrationSQL) error {
		_, err := sql.Exec(ctx, "CREATE TABLE precheck_wrote (id int)")
		return err
	}
	if err := PrecheckControlledMigration(ctx, d, step); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("precheck could write: %v", err)
	}
}

// No release has a Manager step yet, so nothing about a current installation changes.
func TestNoManagerStepIsPublished(t *testing.T) {
	if steps := MigrationSteps(ManagerMigrationTrack()); len(steps) != 0 {
		t.Fatalf("published Manager steps: %d", len(steps))
	}
	window := GenerationRange{1, 1}
	if p := CurrentCompatibility(ManagerMigrationTrack()); p.Read != window || p.Write != window {
		t.Fatalf("Manager window = %+v", p)
	}
}
