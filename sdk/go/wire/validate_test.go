package wire

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
)

func TestIsShortJSONNumber(t *testing.T) {
	tests := []struct {
		in   string
		want bool
	}{
		{"0", true},
		{"-0", true},
		{"42", true},
		{"-1234567890", true},
		{"0.0", true},
		{"-0.125", true},
		{"1e0", true},
		{"1E+0", true},
		{"1e-9999", true},
		{"1.5E+1234", true},
		{"9007199254740993", true},
		// Rejected by RFC 8259 grammar or >4-digit exponent cap.
		{"", false},
		{"-", false},
		{"+1", false},
		{"01", false},
		{"-01", false},
		{"1.", false},
		{".5", false},
		{"1e", false},
		{"1e+", false},
		{"1e-", false},
		{"1e10000", false},
		{"1e-00001", false},
		{"0x10", false},
		{"1_000", false},
		{"Inf", false},
		{"NaN", false},
		{" 1", false},
		{"1 ", false},
	}
	for _, tc := range tests {
		if got := isShortJSONNumber(tc.in); got != tc.want {
			t.Errorf("isShortJSONNumber(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestFastNumberAndPreciseNumber(t *testing.T) {
	t.Run("fastNumber", func(t *testing.T) {
		tests := []struct {
			in     json.Number
			wantOK bool
			wantF  float64
		}{
			{"0", true, 0},
			{"-42.5", true, -42.5},
			{"1e2", true, 100},
			{"1e400", false, 0},    // overflows float64
			{"1e10000", false, 0},  // >4 exponent digits
			{"1e-10000", false, 0}, // >4 exponent digits
			{"Inf", false, 0},
			{"NaN", false, 0},
			{"0x10", false, 0},
			{"01", false, 0},
		}
		for _, tc := range tests {
			gotF, gotOK := fastNumber(tc.in)
			if gotOK != tc.wantOK || (gotOK && gotF != tc.wantF) {
				t.Errorf("fastNumber(%q) = (%v, %v), want (%v, %v)", tc.in, gotF, gotOK, tc.wantF, tc.wantOK)
			}
		}
	})

	t.Run("preciseNumber", func(t *testing.T) {
		validInputs := []any{
			json.Number("0"),
			json.Number("9007199254740993"),
			json.Number("-9007199254740993"),
			json.Number("1e400"),
			json.Number("1e-400"),
			float64(0),
			float64(-123.45),
			math.MaxFloat64,
		}
		for _, in := range validInputs {
			f, ok := preciseNumber(in)
			if !ok || f == nil {
				t.Errorf("preciseNumber(%#v) = (%v, %v), want valid", in, f, ok)
			}
		}

		invalidInputs := []any{
			json.Number(""),
			json.Number("abc"),
			json.Number("1e99999999999999999999"),
			math.NaN(),
			math.Inf(1),
			math.Inf(-1),
			"123",
			nil,
			true,
		}
		for _, in := range invalidInputs {
			if _, ok := preciseNumber(in); ok {
				t.Errorf("preciseNumber(%#v) = ok, want false", in)
			}
		}
	})
}

func TestCompareNumberPrecisionBoundaries(t *testing.T) {
	const pow53 = float64(1 << 53) // 9007199254740992
	tests := []struct {
		name    string
		n       json.Number
		bound   any
		wantCmp int
		wantOK  bool
	}{
		{"below_2_53", "9007199254740991", pow53, -1, true},
		{"equal_2_53", "9007199254740992", pow53, 0, true},
		{"above_2_53_plus_1", "9007199254740993", pow53, 1, true},
		{"above_2_53_half", "9007199254740992.5", pow53, 1, true},
		{"below_neg_2_53_minus_1", "-9007199254740993", -pow53, -1, true},
		{"sub_ulp_below_one", "0.9999999999999999999", 1.0, -1, true},
		{"sub_ulp_above_one", "1.0000000000000000001", 1.0, 1, true},
		{"scientific_equal", "1e2", 100.0, 0, true},
		{"negative_zero_equal", "-0.0", 0.0, 0, true},
		{"huge_pos_exp_above_maxfloat", "1e400", math.MaxFloat64, 1, true},
		{"huge_neg_exp_below_neg_maxfloat", "-1e400", -math.MaxFloat64, -1, true},
		{"tiny_pos_exp_above_zero", "1e-400", 0.0, 1, true},
		{"json_number_bound_cmp", "9007199254740993", json.Number("9007199254740992"), 1, true},
		{"nil_bound", "1", nil, 0, false},
		{"nan_bound", "1", math.NaN(), 0, false},
		{"inf_bound", "1", math.Inf(1), 0, false},
		{"string_bound", "1", "1", 0, false},
		{"invalid_number", "not-a-number", 1.0, 0, false},
		{"overflow_big_float", "1e99999999999999999999", 1.0, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotCmp, gotOK := compareNumber(tc.n, tc.bound)
			if gotOK != tc.wantOK || (gotOK && gotCmp != tc.wantCmp) {
				t.Fatalf("compareNumber(%q, %#v) = (%d, %v), want (%d, %v)",
					tc.n, tc.bound, gotCmp, gotOK, tc.wantCmp, tc.wantOK)
			}
		})
	}
}

func TestNumericBoundsEnforcement(t *testing.T) {
	t.Run("json_number_bounds_in_checker", func(t *testing.T) {
		schema := map[string]any{
			"type":    "integer",
			"minimum": float64(-(1 << 53)),
			"maximum": float64(1 << 53),
		}
		tests := []struct {
			val     json.Number
			wantErr string
		}{
			{"9007199254740992", ""},
			{"-9007199254740992", ""},
			{"9007199254740993", "$: above "},
			{"-9007199254740993", "$: below "},
			{"9007199254740992.5", "$: not of type integer"},
			{"1e400", "$: above "},
			{"1e2", ""},
		}
		for _, tc := range tests {
			c := checker{}
			c.check(schema, tc.val, "")
			if tc.wantErr == "" {
				if len(c.errs) != 0 {
					t.Errorf("val=%q: unexpected errors %v", tc.val, c.errs)
				}
			} else if len(c.errs) == 0 || !strings.HasPrefix(c.errs[0], tc.wantErr) {
				t.Errorf("val=%q: errors = %v, want prefix %q", tc.val, c.errs, tc.wantErr)
			}
		}
	})

	t.Run("float64_bounds_in_checker", func(t *testing.T) {
		schema := map[string]any{
			"type":    "number",
			"minimum": 10.0,
			"maximum": 20.0,
		}
		for _, tc := range []struct {
			val     float64
			wantErr string
		}{
			{10.0, ""},
			{20.0, ""},
			{9.99, "$: below 10"},
			{20.01, "$: above 20"},
			{math.NaN(), "$: not of type number"},
			{math.Inf(1), "$: not of type number"},
		} {
			c := checker{}
			c.check(schema, tc.val, "")
			if tc.wantErr == "" {
				if len(c.errs) != 0 {
					t.Errorf("val=%v: unexpected errors %v", tc.val, c.errs)
				}
			} else if len(c.errs) == 0 || c.errs[0] != tc.wantErr {
				t.Errorf("val=%v: errors = %v, want [%q]", tc.val, c.errs, tc.wantErr)
			}
		}
	})

	t.Run("UIStreamVersion_end_to_end", func(t *testing.T) {
		if err := ValidateJSON("UIStreamVersion", []byte("9007199254740991")); err != nil {
			t.Fatalf("max safe int rejected: %v", err)
		}
		for _, raw := range []string{"0", "9007199254740992", "9007199254740993", "1.0000000000000000001"} {
			if err := ValidateJSON("UIStreamVersion", []byte(raw)); err == nil {
				t.Errorf("UIStreamVersion accepted %s, want error", raw)
			}
		}
	})
}

func TestCombinatorsAndTrialBacktracking(t *testing.T) {
	t.Run("allOf_accumulates_all_failures", func(t *testing.T) {
		schema := map[string]any{
			"allOf": []any{
				map[string]any{"type": "string", "minLength": 4.0},
				map[string]any{"type": "string", "pattern": "^[A-Z]+$"},
			},
		}
		c := checker{}
		c.check(schema, "ab", "")
		if len(c.errs) != 2 {
			t.Fatalf("got %d errors (%v), want 2", len(c.errs), c.errs)
		}
		cOK := checker{}
		cOK.check(schema, "ABCD", "")
		if len(cOK.errs) != 0 {
			t.Fatalf("unexpected errors: %v", cOK.errs)
		}
	})

	t.Run("anyOf_trial_does_not_leak_errors", func(t *testing.T) {
		schema := map[string]any{
			"anyOf": []any{
				map[string]any{"type": "object", "required": []any{"a"}, "properties": map[string]any{"a": map[string]any{"type": "string"}}},
				map[string]any{"type": "object", "required": []any{"b"}, "properties": map[string]any{"b": map[string]any{"type": "number"}}},
			},
		}
		// Fails branch 0, passes branch 1: parent must have zero errors and clean path/keys.
		c := checker{}
		c.check(schema, map[string]any{"b": 3.0}, "")
		if len(c.errs) != 0 || len(c.path) != 0 || len(c.keys) != 0 {
			t.Fatalf("passing anyOf left state errs=%v path=%v keys=%v", c.errs, c.path, c.keys)
		}
		// Fails both branches: reports single summary error.
		cFail := checker{}
		cFail.check(schema, map[string]any{"c": true}, "")
		if len(cFail.errs) != 1 || cFail.errs[0] != "$: no matching anyOf branch" {
			t.Fatalf("failing anyOf errs = %v", cFail.errs)
		}
	})

	t.Run("oneOf_without_discriminator_and_siblings", func(t *testing.T) {
		schema := map[string]any{
			"type":     "object",
			"required": []any{"id"},
			"oneOf": []any{
				map[string]any{"required": []any{"x"}},
				map[string]any{"required": []any{"y"}},
			},
		}
		tests := []struct {
			name    string
			val     map[string]any
			wantErr []string
		}{
			{"exact_one_and_sibling_ok", map[string]any{"id": "1", "x": 1.0}, nil},
			{"exact_one_but_sibling_missing", map[string]any{"x": 1.0}, []string{"$: no id"}},
			{"matches_zero", map[string]any{"id": "1"}, []string{"$: matches 0 of oneOf, not one"}},
			{"matches_two", map[string]any{"id": "1", "x": 1.0, "y": 2.0}, []string{"$: matches 2 of oneOf, not one"}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				c := checker{}
				c.check(schema, tc.val, "")
				if fmt.Sprint(c.errs) != fmt.Sprint(tc.wantErr) {
					t.Fatalf("errs = %v, want %v", c.errs, tc.wantErr)
				}
			})
		}
	})

	t.Run("oneOf_with_discriminator_and_ref_overlay", func(t *testing.T) {
		loadOnce.Do(loadSchemas)
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		schema := map[string]any{
			"x-discriminator": "request",
			"oneOf": []any{
				map[string]any{
					"$ref":     "stream.schema.json#/$defs/UIStreamCloseRequest",
					"required": []any{"extra_overlay"},
				},
			},
		}
		// Matching discriminator must enforce both the $ref target and its sibling overlay.
		c := checker{}
		c.check(schema, map[string]any{
			"request":    "close",
			"protocol":   1.0,
			"request_id": "r1",
			"session":    "s1",
			"epoch":      "e1",
		}, "stream.schema.json")
		if len(c.errs) != 1 || c.errs[0] != "$: no extra_overlay" {
			t.Fatalf("discriminator overlay errs = %v, want [$: no extra_overlay]", c.errs)
		}

		// Unknown discriminator value.
		cUnknown := checker{}
		cUnknown.check(schema, map[string]any{"request": "other"}, "stream.schema.json")
		if len(cUnknown.errs) != 1 || cUnknown.errs[0] != `$: no variant with request "other"` {
			t.Fatalf("unknown tag errs = %v", cUnknown.errs)
		}

		// Non-object value must not panic and reports null tag.
		cNonObj := checker{}
		cNonObj.check(schema, "not-an-object", "stream.schema.json")
		if len(cNonObj.errs) != 1 || cNonObj.errs[0] != "$: no variant with request null" {
			t.Fatalf("non-object errs = %v", cNonObj.errs)
		}
	})

	t.Run("not_combinator", func(t *testing.T) {
		schema := map[string]any{
			"not": map[string]any{"const": "forbidden"},
		}
		cFail := checker{}
		cFail.check(schema, "forbidden", "")
		if len(cFail.errs) != 1 || cFail.errs[0] != "$: matches forbidden schema" {
			t.Fatalf("forbidden value errs = %v", cFail.errs)
		}
		cPass := checker{}
		cPass.check(schema, "allowed", "")
		if len(cPass.errs) != 0 {
			t.Fatalf("allowed value errs = %v", cPass.errs)
		}
	})
}

func TestRefResolutionAndSiblings(t *testing.T) {
	loadOnce.Do(loadSchemas)
	if loadErr != nil {
		t.Fatal(loadErr)
	}

	t.Run("dynamic_ref_node_keeps_siblings_and_ignores_description", func(t *testing.T) {
		// Dynamically created map is not in the precomputed siblings cache, exercising refSiblingsOf fallback.
		node := map[string]any{
			"$ref":        "stream.schema.json#/$defs/UIStreamVersion",
			"description": "ignored metadata",
			"maximum":     10.0,
		}
		rest := refSiblings(node)
		if _, hasDesc := rest["description"]; hasDesc {
			t.Fatalf("refSiblings kept description: %v", rest)
		}
		if _, hasRef := rest["$ref"]; hasRef {
			t.Fatalf("refSiblings kept $ref: %v", rest)
		}
		if rest["maximum"] != 10.0 {
			t.Fatalf("refSiblings dropped sibling maximum: %v", rest)
		}

		cOK := checker{}
		cOK.check(node, 10.0, "stream.schema.json")
		if len(cOK.errs) != 0 {
			t.Fatalf("unexpected errors for 10: %v", cOK.errs)
		}

		cFailSibling := checker{}
		cFailSibling.check(node, 11.0, "stream.schema.json")
		if len(cFailSibling.errs) != 1 || cFailSibling.errs[0] != "$: above 10" {
			t.Fatalf("sibling constraint not enforced: %v", cFailSibling.errs)
		}

		cFailRef := checker{}
		cFailRef.check(node, 0.0, "stream.schema.json")
		if len(cFailRef.errs) != 1 || cFailRef.errs[0] != "$: below 1" {
			t.Fatalf("ref target constraint not enforced: %v", cFailRef.errs)
		}
	})

	t.Run("missing_ref_reports_error", func(t *testing.T) {
		node := map[string]any{"$ref": "#/$defs/DefinitelyMissingDef"}
		c := checker{}
		c.check(node, "anything", "stream.schema.json")
		if len(c.errs) != 1 || c.errs[0] != "$: the schema has no #/$defs/DefinitelyMissingDef" {
			t.Fatalf("missing ref errs = %v", c.errs)
		}
	})

	t.Run("walkRef_empty_and_redundant_segments", func(t *testing.T) {
		doc, file := walkRef("stream.schema.json#/", "view.schema.json")
		if file != "stream.schema.json" || doc == nil {
			t.Fatalf("walkRef root failed: file=%q docNil=%v", file, doc == nil)
		}
		target, file := walkRef("#//$defs//UIStreamVersion", "stream.schema.json")
		if file != "stream.schema.json" || target == nil || target["type"] != "integer" {
			t.Fatalf("walkRef redundant slashes failed: file=%q target=%v", file, target)
		}
		missing, file := walkRef("nonexistent.schema.json#/$defs/X", "view.schema.json")
		if file != "nonexistent.schema.json" || missing != nil {
			t.Fatalf("walkRef missing file = (%v, %q), want (nil, nonexistent.schema.json)", missing, file)
		}
	})
}

func TestErrorsMostCapsCollectedErrors(t *testing.T) {
	schema := map[string]any{
		"type":  "array",
		"items": map[string]any{"type": "string"},
	}
	items := make([]any, 50)
	for i := range items {
		items[i] = float64(i)
	}
	c := checker{}
	c.check(schema, items, "")
	if len(c.errs) != errorsMost {
		t.Fatalf("len(c.errs) = %d, want errorsMost (%d)", len(c.errs), errorsMost)
	}
	if !c.full() {
		t.Fatal("checker.full() = false at errorsMost")
	}
	if c.errs[0] != "$[0]: not of type string" || c.errs[errorsMost-1] != fmt.Sprintf("$[%d]: not of type string", errorsMost-1) {
		t.Fatalf("unexpected error bounds: first=%q last=%q", c.errs[0], c.errs[errorsMost-1])
	}
}

func TestUniqueItemsAndEqual(t *testing.T) {
	t.Run("uniqueItems_nested_objects_arrays_and_numbers", func(t *testing.T) {
		schema := map[string]any{
			"type":        "array",
			"uniqueItems": true,
		}
		// Different key insertion order in Go maps still produces identical canonical JSON.
		dupObj := []any{
			map[string]any{"b": 1.0, "a": []any{2.0, 3.0}},
			map[string]any{"a": []any{2.0, 3.0}, "b": 1.0},
		}
		cObj := checker{}
		cObj.check(schema, dupObj, "")
		if len(cObj.errs) != 1 || !strings.HasPrefix(cObj.errs[0], "$[1]: ") || !strings.HasSuffix(cObj.errs[0], " twice") {
			t.Fatalf("duplicate nested object errs = %v", cObj.errs)
		}

		// 1 vs 1.0 as float64 both marshal to "1".
		cNum := checker{}
		cNum.check(schema, []any{1.0, float64(1)}, "")
		if len(cNum.errs) != 1 || cNum.errs[0] != "$[1]: 1 twice" {
			t.Fatalf("duplicate numeric errs = %v", cNum.errs)
		}

		// Distinct elements pass.
		cOK := checker{}
		cOK.check(schema, []any{
			map[string]any{"a": 1.0},
			map[string]any{"a": 2.0},
			[]any{1.0, 2.0},
			[]any{2.0, 1.0},
		}, "")
		if len(cOK.errs) != 0 {
			t.Fatalf("distinct items unexpected errs = %v", cOK.errs)
		}
	})

	t.Run("equal_semantics", func(t *testing.T) {
		tests := []struct {
			name string
			a, b any
			want bool
		}{
			{"json_num_1_vs_1_0", json.Number("1"), json.Number("1.0"), true},
			{"json_num_vs_float", json.Number("1.0"), 1.0, true},
			{"float_vs_json_num", 1.0, json.Number("1e0"), true},
			{"large_int_not_equal_float", json.Number("9007199254740993"), float64(1 << 53), false},
			{"nested_maps_equal", map[string]any{"a": 1.0, "b": []any{"x"}}, map[string]any{"b": []any{"x"}, "a": 1.0}, true},
			{"nested_maps_diff", map[string]any{"a": 1.0}, map[string]any{"a": 2.0}, false},
			{"nil_nil", nil, nil, true},
			{"nil_bool", nil, false, false},
			{"bool_equal", true, true, true},
			{"bool_diff", true, false, false},
			{"string_equal", "hello", "hello", true},
			{"string_diff", "hello", "world", false},
			{"invalid_utf8_fallback", "\xff", "\xfe", true}, // both marshal to U+FFFD
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				if got := equal(tc.a, tc.b); got != tc.want {
					t.Errorf("equal(%#v, %#v) = %v, want %v", tc.a, tc.b, got, tc.want)
				}
			})
		}
	})
}

func TestObjectArrayAndStringConstraints(t *testing.T) {
	t.Run("object_constraints_and_sorted_key_paths", func(t *testing.T) {
		schema := map[string]any{
			"type":                 "object",
			"required":             []any{"req"},
			"minProperties":        2.0,
			"maxProperties":        3.0,
			"additionalProperties": false,
			"propertyNames":        map[string]any{"pattern": "^[a-z]+$"},
			"properties": map[string]any{
				"req": map[string]any{"type": "string"},
				"ok":  map[string]any{"type": "integer"},
			},
		}
		c := checker{}
		c.check(schema, map[string]any{"BAD": 1.0}, "")
		// Missing req, fewer than 2 properties, propertyNames violation at $.<key>, unknown field BAD.
		want := []string{
			"$: no req",
			"$: fewer than 2 properties",
			`$.<key>: "BAD" does not match ^[a-z]+$`,
			"$: unknown field BAD",
		}
		if fmt.Sprint(c.errs) != fmt.Sprint(want) {
			t.Fatalf("errs = %q, want %q", c.errs, want)
		}

		// Exceeding maxProperties and deterministic sorted unknown field order.
		cMax := checker{}
		cMax.check(schema, map[string]any{"req": "v", "ok": 1.0, "z": 1.0, "a": 2.0}, "")
		wantMax := []string{
			"$: more than 3 properties",
			"$: unknown field a",
			"$: unknown field z",
		}
		if fmt.Sprint(cMax.errs) != fmt.Sprint(wantMax) {
			t.Fatalf("maxProperties errs = %q, want %q", cMax.errs, wantMax)
		}

		// additionalProperties as schema.
		schemaExtra := map[string]any{
			"type":                 "object",
			"additionalProperties": map[string]any{"type": "boolean"},
		}
		cExtra := checker{}
		cExtra.check(schemaExtra, map[string]any{"k": "not-bool"}, "")
		if len(cExtra.errs) != 1 || cExtra.errs[0] != "$.k: not of type boolean" {
			t.Fatalf("additionalProperties schema errs = %v", cExtra.errs)
		}
	})

	t.Run("array_min_max_items_and_enum_const", func(t *testing.T) {
		schema := map[string]any{
			"type":     "array",
			"minItems": 2.0,
			"maxItems": 3.0,
			"items":    map[string]any{"enum": []any{"a", "b"}},
		}
		cShort := checker{}
		cShort.check(schema, []any{"c"}, "")
		wantShort := []string{
			"$: fewer than 2 items",
			`$[0]: "c" is not one of ["a","b"]`,
		}
		if fmt.Sprint(cShort.errs) != fmt.Sprint(wantShort) {
			t.Fatalf("short array errs = %q, want %q", cShort.errs, wantShort)
		}
		cLong := checker{}
		cLong.check(schema, []any{"a", "b", "a", "b"}, "")
		if len(cLong.errs) != 1 || cLong.errs[0] != "$: more than 3 items" {
			t.Fatalf("long array errs = %v", cLong.errs)
		}
	})

	t.Run("string_utf8_rune_length_and_pattern", func(t *testing.T) {
		schema := map[string]any{
			"type":      "string",
			"minLength": 2.0,
			"maxLength": 3.0,
		}
		// "你好" is 2 runes (6 UTF-8 bytes): must pass minLength=2, maxLength=3.
		for _, okStr := range []string{"你好", "🚀a", "你好!"} {
			c := checker{}
			c.check(schema, okStr, "")
			if len(c.errs) != 0 {
				t.Errorf("string %q unexpected errs: %v", okStr, c.errs)
			}
		}
		// "你" is 1 rune (3 UTF-8 bytes): must fail minLength=2.
		cShort := checker{}
		cShort.check(schema, "你", "")
		if len(cShort.errs) != 1 || cShort.errs[0] != "$: shorter than 2" {
			t.Errorf("1-rune string errs = %v", cShort.errs)
		}
		// "你好世界" is 4 runes: must fail maxLength=3.
		cLong := checker{}
		cLong.check(schema, "你好世界", "")
		if len(cLong.errs) != 1 || cLong.errs[0] != "$: longer than 3" {
			t.Errorf("4-rune string errs = %v", cLong.errs)
		}

		// Invalid regex pattern returns nil and fails validation safely without panicking.
		if re := pattern("[unclosed"); re != nil {
			t.Fatalf("pattern([unclosed) = %v, want nil", re)
		}
		cBadPat := checker{}
		cBadPat.check(map[string]any{"type": "string", "pattern": "[unclosed"}, "abc", "")
		if len(cBadPat.errs) != 1 || cBadPat.errs[0] != `$: "abc" does not match [unclosed` {
			t.Fatalf("invalid pattern errs = %v", cBadPat.errs)
		}
	})
}

func TestIsTypeAllKinds(t *testing.T) {
	tests := []struct {
		kind string
		val  any
		want bool
	}{
		{"null", nil, true},
		{"null", "", false},
		{"string", "s", true},
		{"string", 1.0, false},
		{"boolean", true, true},
		{"boolean", "true", false},
		{"object", map[string]any{}, true},
		{"object", []any{}, false},
		{"array", []any{}, true},
		{"array", map[string]any{}, false},
		{"number", 1.5, true},
		{"number", math.NaN(), false},
		{"number", math.Inf(-1), false},
		{"integer", 2.0, true},
		{"integer", 2.5, false},
		{"integer", json.Number("9007199254740993"), true},
		{"integer", json.Number("9007199254740992.5"), false},
		{"integer", json.Number("1.5e1"), true},
		{"integer", json.Number("1.5e0"), false},
		{"integer", json.Number("1e400"), true},
		{"integer", json.Number("1e99999999999999999999"), false},
		{"unknown-kind", "anything", true},
	}
	for _, tc := range tests {
		if got := isType(tc.kind, tc.val); got != tc.want {
			t.Errorf("isType(%q, %#v) = %v, want %v", tc.kind, tc.val, got, tc.want)
		}
	}
}

func TestValidateAndValidateJSONEntrypoints(t *testing.T) {
	type closeReq struct {
		Request   string `json:"request"`
		Protocol  int    `json:"protocol"`
		RequestID string `json:"request_id"`
		Session   string `json:"session"`
		Epoch     string `json:"epoch"`
	}

	t.Run("Validate_go_struct_valid_and_invalid", func(t *testing.T) {
		valid := closeReq{
			Request:   "close",
			Protocol:  1,
			RequestID: "req-1",
			Session:   "sess-1",
			Epoch:     "ep-1",
		}
		if err := Validate("UIStreamCloseRequest", valid); err != nil {
			t.Fatalf("valid struct failed: %v", err)
		}
		invalid := valid
		invalid.Protocol = 2
		var ve *ValidationError
		err := Validate("UIStreamCloseRequest", invalid)
		if !errors.As(err, &ve) || ve.Def != "UIStreamCloseRequest" || len(ve.Errors) == 0 {
			t.Fatalf("invalid struct err = %#v, want *ValidationError", err)
		}
	})

	t.Run("Validate_nil_and_unmarshalable", func(t *testing.T) {
		var ve *ValidationError
		if err := Validate("UIStreamCloseRequest", nil); !errors.As(err, &ve) {
			t.Fatalf("nil err = %#v, want *ValidationError", err)
		}
		for _, bad := range []any{make(chan int), func() {}, struct{ F float64 }{F: math.NaN()}} {
			ve = nil
			err := Validate("UIStreamCloseRequest", bad)
			if !errors.As(err, &ve) || len(ve.Errors) != 1 || !strings.HasPrefix(ve.Errors[0], "$: ") {
				t.Fatalf("unmarshalable %T err = %#v, want *ValidationError with '$: '", bad, err)
			}
		}
	})

	t.Run("Validate_unknown_def", func(t *testing.T) {
		err := Validate("NoSuchSchemaDefinition", map[string]any{})
		if err == nil || !strings.Contains(err.Error(), "no definition NoSuchSchemaDefinition") {
			t.Fatalf("unknown def err = %v", err)
		}
		var ve *ValidationError
		if errors.As(err, &ve) {
			t.Fatalf("unknown def should not return *ValidationError, got %#v", ve)
		}
	})

	t.Run("ValidateJSON_boundaries", func(t *testing.T) {
		validClose := `{"request":"close","protocol":1,"request_id":"r","session":"s","epoch":"e"}`
		if err := ValidateJSON("UIStreamCloseRequest", []byte(validClose+"  \n\t ")); err != nil {
			t.Fatalf("UIStream with trailing whitespace failed: %v", err)
		}

		tests := []struct {
			name    string
			def     string
			raw     string
			wantSub string
		}{
			{"uistream_empty", "UIStreamCloseRequest", "", "$: EOF"},
			{"uistream_invalid_json", "UIStreamCloseRequest", "{bad", "$: "},
			{"uistream_trailing_object", "UIStreamCloseRequest", validClose + " {}", "$: trailing JSON data"},
			{"uistream_trailing_garbage", "UIStreamCloseRequest", validClose + " garbage", "$: trailing JSON data"},
			{"uistream_unknown_def", "UIStreamDoesNotExist", `{}`, "no definition UIStreamDoesNotExist"},
			{"legacy_empty", "View", "", "$: "},
			{"legacy_invalid_json", "View", "{bad", "$: "},
			{"legacy_trailing_token", "View", `{} {}`, "$: "},
			{"legacy_unknown_def", "DoesNotExist", `{}`, "no definition DoesNotExist"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				err := ValidateJSON(tc.def, []byte(tc.raw))
				if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("ValidateJSON(%q, %q) = %v, want substring %q", tc.def, tc.raw, err, tc.wantSub)
				}
			})
		}
	})
}

func TestCheckerPathAndValidationErrorFormatting(t *testing.T) {
	c := checker{
		path: []step{
			{member: "items", kind: memberStep},
			{item: 2, kind: itemStep},
			{member: "meta", kind: memberStep},
			{kind: keyStep},
		},
	}
	if got, want := c.at(), "$.items[2].meta.<key>"; got != want {
		t.Fatalf("at() = %q, want %q", got, want)
	}
	root := checker{}
	if got := root.at(); got != "$" {
		t.Fatalf("root at() = %q, want $", got)
	}

	single := &ValidationError{Def: "View", Errors: []string{"$: bad"}}
	if got := single.Error(); got != "$: bad" {
		t.Fatalf("single Error() = %q", got)
	}
	multi := &ValidationError{Def: "View", Errors: []string{"$: first", "$.a: second", "$.b: third"}}
	if got := multi.Error(); got != "$: first (and 2 more)" {
		t.Fatalf("multi Error() = %q", got)
	}
}

func TestValidateConcurrentRace(t *testing.T) {
	const workers = 16
	const iters = 30

	validClose := []byte(`{"request":"close","protocol":1,"request_id":"r1","session":"s1","epoch":"e1"}`)
	badVersion := []byte(`9007199254740993`)

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			pat := fmt.Sprintf("^worker-%d-[0-9]+$", id)
			schema := map[string]any{
				"type":    "string",
				"pattern": pat,
			}
			for i := range iters {
				if err := ValidateJSON("UIStreamCloseRequest", validClose); err != nil {
					errs <- fmt.Errorf("valid close failed: %w", err)
					return
				}
				if err := ValidateJSON("UIStreamVersion", badVersion); err == nil {
					errs <- errors.New("expected overflow UIStreamVersion to fail")
					return
				}
				if err := Validate("UIStreamVersion", json.Number("42")); err != nil {
					errs <- fmt.Errorf("valid version failed: %w", err)
					return
				}
				c := checker{}
				c.check(schema, fmt.Sprintf("worker-%d-%d", id, i), "")
				if len(c.errs) != 0 {
					errs <- fmt.Errorf("pattern check failed: %v", c.errs)
					return
				}
				if re := pattern(fmt.Sprintf("[bad-%d", id)); re != nil {
					errs <- fmt.Errorf("invalid pattern compiled: %v", re)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
