package db

import (
	"encoding/json"
	"reflect"
	"testing"

	"pgregory.net/rapid"
)

// Whatever the owner did before the upgrade, and however toggles by this build, toggles by an older build after a
// rollback and rule writes follow each other, the base holds the owner's last choice and the rollback mirror agrees.
func TestPushGradingSwitchKeepsTheLastChoice(t *testing.T) {
	const baseKey, mirrorKey = "hub.push_grading", "hub.ln_mode"
	d, ctx := openPushGradingHubStore(t)
	migration, err := migrations.ReadFile("migrations/hub/20261228113543_push_grading_switch.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec := func(t *rapid.T, sql string, args ...any) {
		if _, err := d.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const upsert = `INSERT INTO hub_settings (key, value) VALUES ($1, $2::jsonb) ON CONFLICT (key) DO UPDATE SET value = $2::jsonb`
	rapid.Check(t, func(t *rapid.T) {
		choice := rapid.SampledFrom([]string{"", "true", "false"})
		exec(t, "TRUNCATE hub_settings")
		var want *bool
		set := func(raw string) {
			if raw != "" {
				on := raw == "true"
				want = &on
			}
		}
		// v0.10.1 and v0.27.0: the mirror holds the choice, and an explicit base value was the one delivery used.
		if old := choice.Draw(t, "mirror"); old != "" {
			exec(t, upsert, mirrorKey, old)
			set(old)
		}
		if rapid.Bool().Draw(t, "has base") {
			base := `{"version":1}`
			if old := choice.Draw(t, "base"); old != "" {
				base = `{"version":1,"enabled":` + old + `}`
				set(old)
			} else if rapid.Bool().Draw(t, "null") {
				base = `{"version":1,"enabled":null}`
			}
			exec(t, upsert, baseKey, base)
		}
		exec(t, string(migration))
		check := func(step string) {
			var version int
			var base, mirror *bool // read past the settings cache: some steps write as another process
			if err := d.pool.QueryRow(ctx, `SELECT (value->>'version')::int, (value->>'enabled')::boolean,
				(SELECT value::boolean FROM hub_settings WHERE key = $2) FROM hub_settings WHERE key = $1`,
				baseKey, mirrorKey).Scan(&version, &base, &mirror); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			if version != 1 || !reflect.DeepEqual(base, want) || !reflect.DeepEqual(mirror, want) {
				raw, _ := json.Marshal([]any{version, base, mirror, want})
				t.Fatalf("%s: version, base, mirror, want = %s", step, raw)
			}
		}
		check("upgrade")
		for range rapid.IntRange(0, 6).Draw(t, "steps") {
			on := rapid.SampledFrom([]string{"true", "false"}).Draw(t, "on")
			step := rapid.SampledFrom([]string{"toggle", "old toggle", "rules", "rules with switch", "migrate again"}).Draw(t, "step")
			switch step {
			case "toggle":
				if err := d.SetPushGradingSwitch(ctx, baseKey, mirrorKey, on == "true"); err != nil {
					t.Fatal(err)
				}
				set(on)
			case "old toggle": // both releases only update a base that exists
				exec(t, `UPDATE hub_settings SET value = jsonb_set(value, '{enabled}', $2::jsonb, true) WHERE key = $1`, baseKey, on)
				exec(t, upsert, mirrorKey, on)
				set(on)
			case "rules", "rules with switch":
				raw := rapid.SampledFrom([]string{`{"version":1,"dedup_window":"8h"}`, `{"version":1,"enabled":null}`}).Draw(t, "rules")
				if step != "rules" {
					raw = `{"version":1,"enabled":` + on + `}`
					set(on)
				}
				if err := d.PutPushGradingBase(ctx, baseKey, "hub.push_grading_layer", mirrorKey, json.RawMessage(raw)); err != nil {
					t.Fatal(err)
				}
			case "migrate again":
				exec(t, string(migration))
			}
			check(step)
		}
	})
}
