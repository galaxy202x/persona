package db

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
)

// retiredProbeManifest is the frozen last manifest a removed default-on
// built-in would have. It grants exactly the scopes the row must carry.
const retiredProbeID = "retired-probe"

func retiredProbeManifest() []byte {
	return retiredManifestFor(retiredProbeID)
}

func retiredManifestFor(id string) []byte {
	return []byte(`{
		"manifest_version": 1,
		"id":"` + id + `",
		"name":"Retired probe",
		"version":"1.4.2",
		"engines":{"extension_protocol":1},
		"runtime":{"command":"` + id + `","rpc":"stdio","http":true},
		"activation_events":["on_startup"],
		"permissions":{"hub":["review.run"]},
		"contributes":{"api":[{"id":"` + id + `","prefix":"` + id + `"}]}
	}`)
}

func retiredBackfillDB(t *testing.T) *DB {
	t.Helper()
	d := open(t)
	ctx := t.Context()
	lease, err := d.AcquireManagerWriterLease(ctx, "retired-backfill-test", 30*time.Second)
	if err != nil || lease == nil {
		t.Fatalf("AcquireManagerWriterLease: %+v err=%v", lease, err)
	}
	d.SetWriterLease(lease)
	t.Cleanup(func() { d.SetWriterLease(nil) })
	return d
}

func setRetiredSetting(t *testing.T, d *DB, key string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(t.Context(),
		`INSERT INTO settings(key,value) VALUES($1,$2::jsonb)
		 ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`,
		key, raw); err != nil {
		t.Fatalf("set %s: %v", key, err)
	}
}

func setRetiredModules(t *testing.T, d *DB, disabled ...string) {
	t.Helper()
	setRetiredSetting(t, d, ModulesSettingKey, map[string]any{"disabled": disabled})
}

func retiredMarkerKey(id string) string { return defaultOnMarker + id }

func countRetiredRows(t *testing.T, d *DB, id string) int {
	t.Helper()
	var n int
	if err := d.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM plugins WHERE id=$1 OR COALESCE(NULLIF(public_id,''),id)=$1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestBackfillRetiredBuiltinWritesOldServerRow is the positive acceptance case:
// an older server that bootstrapped the built-in (default-on marker) but has no
// row gets the on row with the last manifest's exact permissions.
func TestBackfillRetiredBuiltinWritesOldServerRow(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if !written {
		t.Fatal("written = false, want true")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 1 {
		t.Fatalf("plugin rows = %d, want 1", n)
	}

	var source, version string
	var enabled bool
	var manifest, granted, digest []byte
	var installedAt time.Time
	err = d.pool.QueryRow(ctx, `SELECT source, version, enabled, manifest, granted, granted_digest, installed_at
		FROM plugins WHERE id=$1`, retiredProbeID).
		Scan(&source, &version, &enabled, &manifest, &granted, &digest, &installedAt)
	if err != nil {
		t.Fatal(err)
	}
	if source != extension.SourceBuiltin {
		t.Fatalf("source = %q, want %q", source, extension.SourceBuiltin)
	}
	if !enabled {
		t.Fatal("row must be on")
	}
	if version != "1.4.2" {
		t.Fatalf("version = %q, want 1.4.2", version)
	}
	var storedManifest, frozenManifest any
	if err := json.Unmarshal(manifest, &storedManifest); err != nil {
		t.Fatalf("stored manifest: %v", err)
	}
	if err := json.Unmarshal(retiredProbeManifest(), &frozenManifest); err != nil {
		t.Fatalf("frozen manifest: %v", err)
	}
	if !reflect.DeepEqual(storedManifest, frozenManifest) {
		t.Fatalf("manifest differs semantically: %s", manifest)
	}
	var grantedPerms extension.Permissions
	if err := json.Unmarshal(granted, &grantedPerms); err != nil {
		t.Fatal(err)
	}
	if len(grantedPerms.Hub) == 0 || !contains(grantedPerms.Hub, "review.run") {
		t.Fatalf("granted = %s, want exactly the manifest hub scope", granted)
	}
	m, err := extension.Parse(retiredProbeManifest())
	if err != nil {
		t.Fatal(err)
	}
	if string(digest) != extension.Digest(m) {
		t.Fatalf("granted_digest = %s, want %s", digest, extension.Digest(m))
	}
	// The slot identity is reserved so an alias cannot take the name later.
	var identity string
	if err := d.pool.QueryRow(ctx,
		`SELECT plugin FROM plugin_identities WHERE name=$1`, retiredProbeID).Scan(&identity); err != nil {
		t.Fatalf("identity: %v", err)
	}
	if identity != retiredProbeID {
		t.Fatalf("identity plugin = %q, want %q", identity, retiredProbeID)
	}
}

// TestBackfillRetiredBuiltinNewServerWritesNothing covers a brand-new server
// with no marker on its first and second start.
func TestBackfillRetiredBuiltinNewServerWritesNothing(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	id, manifest := retiredProbeID, retiredProbeManifest()

	for start := 1; start <= 2; start++ {
		written, err := d.BackfillRetiredBuiltin(ctx, id, manifest, false)
		if err != nil {
			t.Fatalf("start %d: %v", start, err)
		}
		if written {
			t.Fatalf("start %d: new server wrote a row without evidence", start)
		}
		if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
			t.Fatalf("start %d: rows = %d, want 0", start, n)
		}
	}
}

// TestBackfillRetiredBuiltinSkipsSwitchOff: the modules switch disables the id.
func TestBackfillRetiredBuiltinSkipsSwitchOff(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	setRetiredModules(t, d, retiredProbeID)

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("wrote a row while the switch is off")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

// TestBackfillRetiredBuiltinSkipsImpliedParentModuleOff covers the switch
// expansion the manager applies too: disabling a parent module with an implied
// child (knowledge-ui with knowledge-history, #16266) must withhold the child
// even when the child id is absent from the saved disabled list.
func TestBackfillRetiredBuiltinSkipsImpliedParentModuleOff(t *testing.T) {
	for parent, children := range modapi.ImpliedOff() {
		for _, child := range children {
			t.Run(parent+"-"+child, func(t *testing.T) {
				d := retiredBackfillDB(t)
				ctx := t.Context()
				setRetiredSetting(t, d, retiredMarkerKey(child), true)
				setRetiredModules(t, d, parent)

				written, err := d.BackfillRetiredBuiltin(ctx, child, retiredManifestFor(child), false)
				if err != nil {
					t.Fatalf("backfill: %v", err)
				}
				if written {
					t.Fatal("wrote the child row while its implied parent module is off")
				}
				if n := countRetiredRows(t, d, child); n != 0 {
					t.Fatalf("rows = %d, want 0", n)
				}
			})
		}
	}
}

// TestBackfillRetiredBuiltinSkipsModuleOff: the registry hold says the module
// that provides the slot is off (a parent/implied module the modules row does
// not name directly).
func TestBackfillRetiredBuiltinSkipsModuleOff(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), true)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("wrote a row while the module is off")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

// TestBackfillRetiredBuiltinSkipsUninstalled: the explicit stop-shell marker.
func TestBackfillRetiredBuiltinSkipsUninstalled(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	setRetiredSetting(t, d, builtinStopShellPrefix+retiredProbeID, true)

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("resurrected an uninstalled built-in")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

// TestBackfillRetiredBuiltinSkipsExistingRow: a row already occupies the slot,
// including a disabled one the old server wrote.
func TestBackfillRetiredBuiltinSkipsExistingRow(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	at := time.Now().UTC().Truncate(time.Microsecond)
	rec := extension.Record{
		ID: retiredProbeID, Source: extension.SourceBuiltin, Version: "0.9.0",
		Manifest: retiredProbeManifest(), Enabled: false,
		Config: json.RawMessage(`{}`), InstalledAt: at, UpdatedAt: at, NewInstallation: true,
	}
	if err := d.PutExtension(ctx, rec); err != nil {
		t.Fatalf("seed row: %v", err)
	}

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("wrote over an existing row")
	}
	var enabled bool
	if err := d.pool.QueryRow(ctx, `SELECT enabled FROM plugins WHERE id=$1`, retiredProbeID).Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	if enabled {
		t.Fatal("existing disabled row was switched on")
	}
}

// TestBackfillRetiredBuiltinSkipsAlias: the id is an identity alias of another
// installation, so the slot is occupied even without a row under the id.
func TestBackfillRetiredBuiltinSkipsAlias(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	const otherID = "other-extension"
	at := time.Now().UTC().Truncate(time.Microsecond)
	rec := extension.Record{
		ID: otherID, Source: extension.SourceInstalled, Version: "1.0.0",
		Manifest: json.RawMessage(`{"id":"` + otherID + `"}`), Enabled: true,
		Config: json.RawMessage(`{}`), InstalledAt: at, UpdatedAt: at, NewInstallation: true,
	}
	if err := d.PutExtension(ctx, rec); err != nil {
		t.Fatalf("seed other row: %v", err)
	}
	if _, err := d.pool.Exec(ctx,
		`INSERT INTO plugin_identities(name, plugin) VALUES($1,$2)
		 ON CONFLICT (name) DO NOTHING`, retiredProbeID, otherID); err != nil {
		t.Fatalf("seed alias: %v", err)
	}

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("wrote despite an alias holding the slot")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
		t.Fatalf("rows under the alias id = %d, want 0", n)
	}
}

// TestBackfillRetiredBuiltinSkipsRetainedSettings: an uninstalled generation's
// retained settings block the automatic path.
func TestBackfillRetiredBuiltinSkipsRetainedSettings(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	if _, err := d.pool.Exec(ctx, `INSERT INTO extension_retained_settings
		(storage_id, extension_key, installed_at, provider, version, config)
		VALUES ($1,$2,now(),'fixture-provider','1.0.0','{}'::jsonb)`,
		retiredProbeID, retiredProbeID); err != nil {
		t.Fatalf("seed retained: %v", err)
	}

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("wrote despite retained settings")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

// TestBackfillRetiredBuiltinUnreadableEvidenceWritesNothing: a marker whose
// value cannot be read as the boolean receipt returns an error and writes no
// row; the next start retries.
func TestBackfillRetiredBuiltinUnreadableEvidenceWritesNothing(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	// A JSON string where the receipt is always a JSON boolean.
	if _, err := d.pool.Exec(ctx,
		`INSERT INTO settings(key,value) VALUES($1, '"not-a-bool"'::jsonb)`,
		retiredMarkerKey(retiredProbeID)); err != nil {
		t.Fatal(err)
	}

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), false)
	if err == nil {
		t.Fatal("unreadable evidence must return an error so startup retries")
	}
	if written {
		t.Fatal("wrote despite unreadable evidence")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

// TestBackfillRetiredBuiltinSecondStartDoesNotDuplicate: after a successful
// write the next start finds the row (occupied) and inserts nothing.
func TestBackfillRetiredBuiltinSecondStartDoesNotDuplicate(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	id, manifest := retiredProbeID, retiredProbeManifest()

	if written, err := d.BackfillRetiredBuiltin(ctx, id, manifest, false); err != nil || !written {
		t.Fatalf("first start: written=%v err=%v", written, err)
	}
	if written, err := d.BackfillRetiredBuiltin(ctx, id, manifest, false); err != nil || written {
		t.Fatalf("second start: written=%v err=%v, want false, nil", written, err)
	}
	var n int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM plugins WHERE id=$1`, retiredProbeID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("rows = %d, want exactly 1", n)
	}
}

// TestBackfillRetiredBuiltinEvidenceFalseSkips: a present but false receipt is
// not evidence of use.
func TestBackfillRetiredBuiltinEvidenceFalseSkips(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), false)

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("wrote for a false receipt")
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// TestBackfillRowReachesExistingTakeover is the hand-off acceptance: after the
// row is written and the registry loads it, the dormant orphan path the
// #45088 takeover uses sees it, and the same permission gate the automatic
// adoption applies says continue for a package asking nothing more and pause
// for one asking for an extra scope.
func TestBackfillRowReachesExistingTakeover(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	if written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), false); err != nil || !written {
		t.Fatalf("backfill written=%v err=%v", written, err)
	}

	reg := extension.NewRegistry(t.TempDir(), d, nil, 20261228000000)
	if err := reg.Load(ctx); err != nil {
		t.Fatalf("Load: %v", err)
	}
	orphan := reg.Orphan(retiredProbeID)
	if orphan == nil {
		t.Fatal("backfilled row is not an orphan the takeover lists")
	}
	if !orphan.Record.Enabled || orphan.Record.Source != extension.SourceBuiltin {
		t.Fatalf("orphan row shape wrong: %+v", orphan.Record)
	}

	// Same capabilities: the official successor asks nothing more and covers
	// every contribution, so the existing automatic adoption gate continues it.
	equal, err := extension.Parse(retiredProbeManifest())
	if err != nil {
		t.Fatal(err)
	}
	if !extension.OffersEvery(orphan.Full.Contributions(), equal) {
		t.Fatal("equal successor does not cover the built-in contributions")
	}
	if extension.AutoUpgradeNeedsConsent(orphan, equal) {
		t.Fatal("a successor asking nothing more must be auto-adoptable")
	}

	// One extra hub scope: the row stays paused and the owner confirms.
	moreManifest := strings.Replace(string(retiredProbeManifest()),
		`"review.run"`, `"review.run","models.catalog.read"`, 1)
	more, err := extension.Parse([]byte(moreManifest))
	if err != nil {
		t.Fatal(err)
	}
	if !extension.OffersEvery(orphan.Full.Contributions(), more) {
		t.Fatal("more-permission successor should still cover contributions")
	}
	if !extension.AutoUpgradeNeedsConsent(orphan, more) {
		t.Fatal("a successor asking for more must require confirmation (pause + one notice)")
	}
}
