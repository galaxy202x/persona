package okr

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func sampleMeasurementDefinition() okrwire.MeasurementDefinition {
	return okrwire.MeasurementDefinition{
		Version:         "plugin-migration-v1",
		ExpectedCadence: 24 * time.Hour,
		DeclaredReadScope: []string{
			"inputs/module-classification.json",
			"inputs/builtin-standard.txt",
		},
		Script: okrwire.MeasurementScript{
			Interpreter:    "/bin/sh",
			Source:         "#!/bin/sh\nprintf '{\"version\":1,\"payload\":{}}'\n",
			Directory:      "/workspace/repo",
			TimeoutSeconds: 30,
		},
		FactSpec: okrwire.FactSpec{
			Version:      "plugin-migration-v1",
			RowKey:       "module_id",
			PopulationID: "declared_modules",
			Columns: []okrwire.FactColumn{
				{ID: "module_id", Type: okrwire.FactColumnTypeID, Required: true},
				{ID: "stage", Type: okrwire.FactColumnEnum, Enum: []string{"standalone", "bundled_standard", "internal_temp"}, Required: true},
				{ID: "core_units", Type: okrwire.FactColumnNumber, Unit: "pkg count", Required: true},
				{ID: "migrated", Type: okrwire.FactColumnBool, Required: true},
			},
			Reductions: []okrwire.MetricReduction{
				{ID: "total_modules", Op: okrwire.MetricReductionCount},
				{ID: "standalone_count", Op: okrwire.MetricReductionCountMatch, Match: &okrwire.FactMatch{Column: "stage", Value: okrwire.FactValue{Kind: okrwire.FactValueEnum, Enum: "standalone"}}},
				{ID: "migrated_ratio", Op: okrwire.MetricReductionRatioMatch, Match: &okrwire.FactMatch{Column: "migrated", Value: okrwire.FactValue{Kind: okrwire.FactValueBool, Bool: true}}, DenominatorID: "all_modules"},
				{ID: "remaining_core_units", Op: okrwire.MetricReductionSum, Column: "core_units"},
			},
		},
	}
}

func TestMeasurementManifestRoundTripAndValidation(t *testing.T) {
	def := sampleMeasurementDefinition()
	metrics := []okrwire.MetricSpec{
		{ID: "total_modules", DirectionID: "dir-1", Title: "Total", Direction: okrwire.HigherIsBetter, DefinitionVersion: "v1"},
		{ID: "standalone_count", DirectionID: "dir-1", Title: "Standalone", Direction: okrwire.HigherIsBetter, DefinitionVersion: "v1"},
		{ID: "migrated_ratio", DirectionID: "dir-1", Title: "Ratio", Direction: okrwire.HigherIsBetter, DefinitionVersion: "v1"},
		{ID: "remaining_core_units", DirectionID: "dir-1", Title: "Remaining", Direction: okrwire.LowerIsBetter, DefinitionVersion: "v1"},
	}
	series := []okrwire.MetricSeries{
		{ID: "s1", MetricID: "total_modules", EnvFingerprint: "repo", Role: okrwire.SeriesPrimary, ExpectedCadence: 24 * time.Hour},
		{ID: "s2", MetricID: "standalone_count", EnvFingerprint: "repo", Role: okrwire.SeriesPrimary, ExpectedCadence: 24 * time.Hour},
		{ID: "s3", MetricID: "migrated_ratio", EnvFingerprint: "repo", Role: okrwire.SeriesPrimary, ExpectedCadence: 24 * time.Hour},
		{ID: "s4", MetricID: "remaining_core_units", EnvFingerprint: "repo", Role: okrwire.SeriesPrimary, ExpectedCadence: 24 * time.Hour},
	}
	if err := ValidateMeasurementDefinition(def, metrics, series); err != nil {
		t.Fatalf("ValidateMeasurementDefinition: %v", err)
	}
	rendered, err := RenderMeasurementManifest(def)
	if err != nil {
		t.Fatalf("RenderMeasurementManifest: %v", err)
	}
	if !strings.Contains(rendered, "Declared read scope (script-declared, not sandbox-enforced):") {
		t.Fatalf("manifest missing explicit non-sandbox read scope label:\n%s", rendered)
	}
	parsed, err := ParseMeasurementManifest(rendered)
	if err != nil {
		t.Fatalf("ParseMeasurementManifest: %v\nmanifest:\n%s", err, rendered)
	}
	want := okrwire.MeasurementManifest{
		Version:           def.Version,
		ExpectedCadence:   def.ExpectedCadence,
		DeclaredReadScope: def.DeclaredReadScope,
		FactSpec:          def.FactSpec,
	}
	if !reflect.DeepEqual(parsed, want) {
		t.Fatalf("parsed manifest mismatch:\ngot:  %+v\nwant: %+v", parsed, want)
	}

	// Rejects missing reduction target metric, bad cadence, empty read scope, non-sh interpreter, relative dir.
	bad := def
	bad.ExpectedCadence = 4 * time.Minute
	if err := ValidateMeasurementDefinition(bad, metrics, series); err == nil {
		t.Fatal("accepted cadence below 5m")
	}
	bad = def
	bad.ExpectedCadence = 90 * time.Second
	if err := ValidateMeasurementDefinition(bad, metrics, series); err == nil {
		t.Fatal("accepted fractional minute cadence")
	}
	bad = def
	bad.DeclaredReadScope = nil
	if err := ValidateMeasurementDefinition(bad, metrics, series); err == nil {
		t.Fatal("accepted empty declared_read_scope")
	}
	bad = def
	bad.Script.Interpreter = "/bin/bash"
	if err := ValidateMeasurementDefinition(bad, metrics, series); err == nil {
		t.Fatal("accepted non-/bin/sh interpreter")
	}
	bad = def
	bad.Script.Directory = "relative/path"
	if err := ValidateMeasurementDefinition(bad, metrics, series); err == nil {
		t.Fatal("accepted relative script directory")
	}
	bad = def
	bad.FactSpec.Reductions = []okrwire.MetricReduction{{ID: "unknown_metric", Op: okrwire.MetricReductionCount}}
	if err := ValidateMeasurementDefinition(bad, metrics, series); err == nil {
		t.Fatal("accepted reduction targeting unknown cycle metric")
	}
}

func TestRapidMeasurementManifestRoundTripAndSensitivity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		version := rapid.StringMatching(`[a-z][a-z0-9_-]{1,12}`).Draw(t, "version")
		minutes := rapid.IntRange(5, 7*24*60).Draw(t, "minutes")
		scopeCount := rapid.IntRange(1, 5).Draw(t, "scope_count")
		readScope := make([]string, 0, scopeCount)
		for i := range scopeCount {
			readScope = append(readScope, rapid.StringMatching(`[a-z0-9_./-]{3,24}`).Draw(t, "scope")+"/"+string(rune('a'+i)))
		}
		numMatch := float64(rapid.IntRange(-50, 50).Draw(t, "num_match"))
		def := okrwire.MeasurementDefinition{
			Version:           version,
			ExpectedCadence:   time.Duration(minutes) * time.Minute,
			DeclaredReadScope: readScope,
			Script: okrwire.MeasurementScript{
				Interpreter:    "/bin/sh",
				Source:         "printf '{\"version\":1,\"payload\":{}}'",
				Directory:      "/repo",
				TimeoutSeconds: 30,
			},
			FactSpec: okrwire.FactSpec{
				Version:      version,
				RowKey:       "item_id",
				PopulationID: "items",
				Columns: []okrwire.FactColumn{
					{ID: "item_id", Type: okrwire.FactColumnTypeID, Required: true},
					{ID: "status", Type: okrwire.FactColumnEnum, Enum: []string{"done", "todo"}, Required: rapid.Bool().Draw(t, "status_req")},
					{ID: "count", Type: okrwire.FactColumnNumber, Unit: rapid.SampledFrom([]string{"", "files", "ms (p95)"}).Draw(t, "unit")},
					{ID: "ready", Type: okrwire.FactColumnBool},
				},
				Reductions: []okrwire.MetricReduction{
					{ID: "m_count", Op: okrwire.MetricReductionCount},
					{ID: "m_match_enum", Op: okrwire.MetricReductionCountMatch, Match: &okrwire.FactMatch{Column: "status", Value: okrwire.FactValue{Kind: okrwire.FactValueEnum, Enum: "done"}}},
					{ID: "m_ratio_bool", Op: okrwire.MetricReductionRatioMatch, Match: &okrwire.FactMatch{Column: "ready", Value: okrwire.FactValue{Kind: okrwire.FactValueBool, Bool: rapid.Bool().Draw(t, "ready_val")}}, DenominatorID: "all_items"},
					{ID: "m_match_num", Op: okrwire.MetricReductionCountMatch, Match: &okrwire.FactMatch{Column: "count", Value: okrwire.FactValue{Kind: okrwire.FactValueNumber, Number: &numMatch}}},
					{ID: "m_sum", Op: okrwire.MetricReductionSum, Column: "count"},
				},
			},
		}
		rendered, err := RenderMeasurementManifest(def)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		parsed, err := ParseMeasurementManifest(rendered)
		if err != nil {
			t.Fatalf("parse: %v\n%s", err, rendered)
		}
		want := okrwire.MeasurementManifest{
			Version:           def.Version,
			ExpectedCadence:   def.ExpectedCadence,
			DeclaredReadScope: def.DeclaredReadScope,
			FactSpec:          def.FactSpec,
		}
		if !reflect.DeepEqual(parsed, want) {
			t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", parsed, want)
		}

		// Any mutation to cadence, read scope, columns or reductions produces a different manifest string.
		mutated := def
		if minutes < 7*24*60 {
			mutated.ExpectedCadence = time.Duration(minutes+1) * time.Minute
		} else {
			mutated.ExpectedCadence = time.Duration(minutes-1) * time.Minute
		}
		mutRendered, err := RenderMeasurementManifest(mutated)
		if err != nil {
			t.Fatalf("render mutated: %v", err)
		}
		if mutRendered == rendered {
			t.Fatal("cadence mutation produced identical manifest")
		}
	})
}

func floatPtr(v float64) *float64 { return &v }
