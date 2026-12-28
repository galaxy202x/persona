package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type propertyCounts struct {
	steps        int
	writes       int
	deletes      int
	rejects      int
	queries      int
	typeSaves    int
	recordSaves  int
	prefsSaved   int
	sensitivity  int
	subjectSaves int
}

func propertyOverview(t *testing.T, app *vaultApp) bundleOverview {
	t.Helper()
	raw := queryData(t, app, "overview", "{}")
	var o bundleOverview
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		t.Fatalf("overview decode: %v", err)
	}
	return o
}

func propertyExpectCode(t *testing.T, err error, codes ...string) string {
	t.Helper()
	if err == nil {
		return ""
	}
	var rpc *ext.Error
	if !errors.As(err, &rpc) {
		t.Fatalf("unexpected error type: %v", err)
	}
	for _, code := range codes {
		if rpc.Code == code {
			return rpc.Code
		}
	}
	t.Fatalf("unexpected error code %q (%s)", rpc.Code, rpc.Message)
	return ""
}

func propertyRecordFields(rng *rand.Rand, templateID string, templates map[string]bundleTemplate) map[string]string {
	fields := map[string]string{}
	tmpl, ok := templates[templateID]
	if !ok {
		return fields
	}
	for _, spec := range tmpl.Fields {
		if rng.IntN(3) == 0 {
			continue
		}
		switch {
		case spec.Key == "gender" && templateID != "custom":
			fields[spec.Key] = []string{"male", "female"}[rng.IntN(2)]
		case spec.Type == vault.Phone:
			fields[spec.Key] = fmt.Sprintf("138%08d", rng.IntN(100000000))
		case spec.Type == vault.Email:
			fields[spec.Key] = fmt.Sprintf("u%d@example.org", rng.IntN(10000))
		case spec.Widget == string(vault.WidgetDate):
			fields[spec.Key] = "2031-05-0" + fmt.Sprint(1+rng.IntN(9))
		case spec.Widget == string(vault.WidgetSelect):
			if len(spec.Options) > 0 {
				fields[spec.Key] = spec.Options[rng.IntN(len(spec.Options))]
			}
		default:
			fields[spec.Key] = fmt.Sprintf("v%d", rng.IntN(100000))
		}
	}
	if len(fields) == 0 {
		for _, spec := range tmpl.Fields {
			if spec.Type == vault.Text && spec.Widget == string(vault.WidgetText) {
				fields[spec.Key] = fmt.Sprintf("v%d", rng.IntN(100000))
				break
			}
		}
	}
	if len(fields) == 0 && len(tmpl.Fields) > 0 {
		fields[tmpl.Fields[0].Key] = "value"
	}
	return fields
}

// TestBundleVaultCRUDProperty drives randomized but seeded bundle write/query
// sequences over built-in and custom type records and checks state invariants
// after every call. Anti-vacuity counters prove each operation class ran.
func TestBundleVaultCRUDProperty(t *testing.T) {
	for seed := uint64(1); seed <= 16; seed++ {
		t.Run(fmt.Sprintf("seed-%02d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, seed*7919+13))
			app := testBundle(t, seedSampleVault(t))
			startVersion := propertyOverview(t, app).Version
			counts := propertyCounts{}
			var recordIDs []string
			var typeIDs []string
			var subjectIDs []string

			write := func(action, params string, allowedRejects ...string) (bundleReceipt, bool) {
				t.Helper()
				res, err := runAction(t, app, action, params, testDeviceID)
				if err != nil {
					code := propertyExpectCode(t, err, allowedRejects...)
					if code != "" {
						counts.rejects++
						return bundleReceipt{}, false
					}
					return bundleReceipt{}, false
				}
				var receipt bundleReceipt
				if err := json.Unmarshal(res.Data, &receipt); err != nil {
					t.Fatalf("%s receipt: %v", action, err)
				}
				counts.writes++
				return receipt, true
			}

			opOffset := rng.IntN(10)
			for step := 0; step < 50; step++ {
				counts.steps++
				o := propertyOverview(t, app)
				counts.queries++
				if o.Status != "ready" {
					t.Fatalf("step %d: status %q", step, o.Status)
				}
				templates := map[string]bundleTemplate{}
				for _, tmpl := range o.Templates {
					templates[tmpl.ID] = tmpl
				}
				switch (opOffset + step) % 10 {
				case 0: // create custom type
					fieldCount := 1 + rng.IntN(3)
					var fields []string
					for i := 1; i <= fieldCount; i++ {
						widget := []string{"text", "number", "email", "phone", "date", "select"}[rng.IntN(6)]
						key := fmt.Sprintf("f_%d", i)
						spec := fmt.Sprintf(`{"key":%q,"label":"Field %d","widget":%q,"default_sensitivity":%d}`, key, i, widget, 1+rng.IntN(3))
						if widget == "select" {
							spec = fmt.Sprintf(`{"key":%q,"label":"Field %d","widget":"select","options":["A","B"],"default_sensitivity":%d}`, key, i, 1+rng.IntN(3))
						}
						if widget == "date" {
							spec = fmt.Sprintf(`{"key":%q,"label":"Field %d","widget":"date","expiry_alert":true,"default_sensitivity":%d}`, key, i, 1+rng.IntN(3))
						}
						fields = append(fields, spec)
					}
					params := fmt.Sprintf(`{"version":%d,"name":"Type %d","icon":"folder","fields":[%s]}`, o.Version, step, strings.Join(fields, ","))
					if receipt, ok := write("save_custom_type", params, "invalid", "forbidden", "conflict"); ok {
						counts.typeSaves++
						typeIDs = append(typeIDs, receipt.ID)
						if receipt.Version != o.Version+1 {
							t.Fatalf("step %d: save_custom_type version %d, want %d", step, receipt.Version, o.Version+1)
						}
					}
				case 1, 2: // create record on random template
					candidates := make([]string, 0, len(o.Templates))
					for _, tmpl := range o.Templates {
						candidates = append(candidates, tmpl.ID)
					}
					tmplID := candidates[rng.IntN(len(candidates))]
					if tmplID == "custom" {
						fields := fmt.Sprintf(`{"category":"c%d","entries":"K: v%d"}`, rng.IntN(1000), rng.IntN(1000))
						params := fmt.Sprintf(`{"version":%d,"template_id":"custom","fields":%s}`, o.Version, fields)
						if receipt, ok := write("save_record", params, "invalid", "forbidden", "conflict"); ok {
							counts.recordSaves++
							recordIDs = append(recordIDs, receipt.ID)
						}
						break
					}
					fields := propertyRecordFields(rng, tmplID, templates)
					rawFields, err := json.Marshal(fields)
					if err != nil {
						t.Fatal(err)
					}
					params := fmt.Sprintf(`{"version":%d,"template_id":%q,"fields":%s}`, o.Version, tmplID, rawFields)
					if receipt, ok := write("save_record", params, "invalid", "forbidden", "conflict"); ok {
						counts.recordSaves++
						recordIDs = append(recordIDs, receipt.ID)
						if receipt.Version != o.Version+1 {
							t.Fatalf("step %d: save_record version %d, want %d", step, receipt.Version, o.Version+1)
						}
					}
				case 3: // update random record field
					if len(recordIDs) == 0 {
						break
					}
					id := recordIDs[rng.IntN(len(recordIDs))]
					var rec bundleRecord
					if res, err := app.bundleQuery(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: "record", Params: json.RawMessage(fmt.Sprintf(`{"id":%q}`, id))}}); err == nil {
						_ = json.Unmarshal(res.Data, &rec)
					}
					if len(rec.Fields) == 0 {
						break
					}
					field := rec.Fields[rng.IntN(len(rec.Fields))]
					params := fmt.Sprintf(`{"version":%d,"id":%q,"fields":{%q:"updated-%d"}}`, o.Version, id, field.Key, step)
					write("save_record", params, "invalid", "forbidden", "conflict", "not_found")
				case 4: // change sensitivity
					if len(recordIDs) == 0 {
						break
					}
					id := recordIDs[rng.IntN(len(recordIDs))]
					var rec bundleRecord
					if res, err := app.bundleQuery(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: "record", Params: json.RawMessage(fmt.Sprintf(`{"id":%q}`, id))}}); err == nil {
						_ = json.Unmarshal(res.Data, &rec)
					}
					if len(rec.Fields) == 0 {
						break
					}
					field := rec.Fields[rng.IntN(len(rec.Fields))]
					level := 1 + rng.IntN(3)
					params := fmt.Sprintf(`{"version":%d,"id":%q,"field":%q,"level":%d,"confirmed":true}`, o.Version, id, field.Key, level)
					if _, ok := write("update_sensitivity", params, "invalid", "conflict", "not_found"); ok {
						counts.sensitivity++
					}
				case 5: // copy preference
					if len(o.Templates) == 0 {
						break
					}
					tmpl := o.Templates[rng.IntN(len(o.Templates))]
					if tmpl.ID == "custom" || len(tmpl.Fields) == 0 {
						break
					}
					var keys []string
					for _, spec := range tmpl.Fields {
						if rng.IntN(2) == 0 {
							keys = append(keys, spec.Key)
						}
					}
					rawKeys, err := json.Marshal(keys)
					if err != nil {
						t.Fatal(err)
					}
					params := fmt.Sprintf(`{"version":%d,"template_id":%q,"fields":%s}`, o.Version, tmpl.ID, rawKeys)
					if _, ok := write("save_copy_preference", params, "invalid", "conflict"); ok {
						counts.prefsSaved++
					}
				case 6: // delete record
					if len(recordIDs) == 0 {
						break
					}
					id := recordIDs[rng.IntN(len(recordIDs))]
					params := fmt.Sprintf(`{"version":%d,"id":%q}`, o.Version, id)
					if _, ok := write("delete_record", params, "in_use", "not_found", "conflict"); ok {
						counts.deletes++
						recordIDs = removeID(recordIDs, id)
					}
				case 7: // delete custom type
					if len(typeIDs) == 0 {
						break
					}
					id := typeIDs[rng.IntN(len(typeIDs))]
					params := fmt.Sprintf(`{"version":%d,"id":%q}`, o.Version, id)
					if _, ok := write("delete_custom_type", params, "in_use", "not_found", "conflict"); ok {
						counts.deletes++
						typeIDs = removeID(typeIDs, id)
					}
				case 9: // invalid request must never mutate the vault
					before := o.Version
					params := fmt.Sprintf(`{"version":%d,"template_id":"ct_missing_%d","fields":{"f_1":"x"}}`, before, step)
					write("save_record", params, "invalid", "forbidden", "conflict", "not_found")
					if propertyOverview(t, app).Version != before {
						t.Fatalf("step %d: rejected write changed the version", step)
					}
				case 8: // subject save or delete
					if len(subjectIDs) > 0 && rng.IntN(2) == 0 {
						id := subjectIDs[rng.IntN(len(subjectIDs))]
						params := fmt.Sprintf(`{"version":%d,"id":%q}`, o.Version, id)
						if _, ok := write("delete_subject", params, "in_use", "not_found", "conflict"); ok {
							counts.deletes++
							subjectIDs = removeID(subjectIDs, id)
						}
						break
					}
					params := fmt.Sprintf(`{"version":%d,"kind":"person","title":"Person %d"}`, o.Version, step)
					if receipt, ok := write("save_subject", params, "invalid", "conflict"); ok {
						counts.subjectSaves++
						subjectIDs = append(subjectIDs, receipt.ID)
					}
				}

				// Invariants after every step.
				after := propertyOverview(t, app)
				counts.queries++
				if after.Status != "ready" || after.Version < o.Version {
					t.Fatalf("step %d: invalid overview state %+v", step, after)
				}
				tmplIDs := map[string]bundleTemplate{}
				for _, tmpl := range after.Templates {
					tmplIDs[tmpl.ID] = tmpl
				}
				countsByTemplate := map[string]int{}
				seenIDs := map[string]bool{}
				for _, rec := range after.Records {
					if _, ok := tmplIDs[rec.TemplateID]; !ok {
						t.Fatalf("step %d: record %s references missing template %s", step, rec.ID, rec.TemplateID)
					}
					if rec.MaxLevel > vault.L3 || rec.MaxLevel == vault.Inherit {
						t.Fatalf("step %d: record %s has invalid level %d", step, rec.ID, rec.MaxLevel)
					}
					countsByTemplate[rec.TemplateID]++
					if seenIDs[rec.ID] {
						t.Fatalf("step %d: duplicate record %s", step, rec.ID)
					}
					seenIDs[rec.ID] = true
				}
				for i := 0; i < len(after.Records) && i < 3; i++ {
					rec := after.Records[rng.IntN(len(after.Records))]
					raw := queryData(t, app, "record", fmt.Sprintf(`{"id":%q}`, rec.ID))
					var detail bundleRecord
					if err := json.Unmarshal([]byte(raw), &detail); err != nil {
						t.Fatalf("step %d: record query %s: %v", step, rec.ID, err)
					}
					counts.queries++
					if detail.ID != rec.ID || detail.Version != after.Version || len(detail.Fields) == 0 || detail.Subject.ID == "" {
						t.Fatalf("step %d: inconsistent record detail for %s", step, rec.ID)
					}
					for _, f := range detail.Fields {
						if f.Level > vault.L3 {
							t.Fatalf("step %d: field %s has invalid level", step, f.Key)
						}
						if f.Sensitive != (f.Level == vault.L3) || f.Copyable == f.Sensitive || f.Display == "" {
							t.Fatalf("step %d: field projection mismatch for %s", step, f.Key)
						}
					}
				}
				for _, tmpl := range after.Templates {
					if after.Counts[tmpl.ID] != countsByTemplate[tmpl.ID] {
						t.Fatalf("step %d: count for %s = %d, want %d", step, tmpl.ID, after.Counts[tmpl.ID], countsByTemplate[tmpl.ID])
					}
				}
				for id, keys := range after.CopyPreferences {
					tmpl, ok := tmplIDs[id]
					if !ok || id == "custom" {
						t.Fatalf("step %d: copy preference for missing template %q", step, id)
					}
					if len(keys) == 0 {
						t.Fatalf("step %d: empty copy preference for %q", step, id)
					}
					for _, key := range keys {
						found := false
						for _, spec := range tmpl.Fields {
							if spec.Key == key {
								found = true
								break
							}
						}
						if !found {
							t.Fatalf("step %d: copy preference %q references missing field %q", step, id, key)
						}
					}
				}
				for _, rec := range after.Records {
					if _, ok := findSubjectID(after.Subjects, rec.SubjectID); !ok {
						t.Fatalf("step %d: record %s references missing subject %s", step, rec.ID, rec.SubjectID)
					}
				}
			}

			// Anti-vacuity gates: every operation class must have been exercised
			// and observed by the assertions above.
			t.Logf("seed %d counts: %+v", seed, counts)
			if counts.steps != 50 || counts.queries < 100 {
				t.Fatalf("insufficient query coverage: %+v", counts)
			}
			if counts.typeSaves < 3 || counts.recordSaves < 3 || counts.writes < 15 {
				t.Fatalf("insufficient write coverage: %+v", counts)
			}
			if counts.rejects < 4 || counts.deletes < 2 || counts.sensitivity < 2 || counts.prefsSaved < 2 || counts.subjectSaves < 1 {
				t.Fatalf("insufficient operation coverage: %+v", counts)
			}
			final := propertyOverview(t, app)
			counts.queries++
			if final.Version != startVersion+uint64(counts.writes) {
				t.Fatalf("version %d, want start %d + %d writes", final.Version, startVersion, counts.writes)
			}
			if len(final.Subjects) == 0 || final.Status != "ready" {
				t.Fatalf("final vault state invalid: %+v", final)
			}
		})
	}
}

func findRecordID(records []bundleSummary, id string) (bundleSummary, bool) {
	for _, rec := range records {
		if rec.ID == id {
			return rec, true
		}
	}
	return bundleSummary{}, false
}

func findSubjectID(subjects []vault.Subject, id string) (vault.Subject, bool) {
	for _, subject := range subjects {
		if subject.ID == id {
			return subject, true
		}
	}
	return vault.Subject{}, false
}

func removeID(ids []string, id string) []string {
	out := ids[:0]
	for _, candidate := range ids {
		if candidate != id {
			out = append(out, candidate)
		}
	}
	return out
}
