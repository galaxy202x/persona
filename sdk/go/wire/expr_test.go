package wire

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestCheckDataModelContracts(t *testing.T) {
	t.Run("nil_and_valid_struct", func(t *testing.T) {
		if err := CheckDataModel(nil); err != nil {
			t.Fatalf("CheckDataModel(nil) failed: %v", err)
		}
		valid := &DataModel{
			AdditionalProperties: ExtraJSON{
				"title":  json.RawMessage(`"hello"`),
				"count":  json.RawMessage(`42`),
				"flag":   json.RawMessage(`true`),
				"empty":  json.RawMessage(`null`),
				"nested": json.RawMessage(`{"items":[{"k":"v"},1,false]}`),
			},
		}
		if err := CheckDataModel(valid); err != nil {
			t.Fatalf("CheckDataModel(valid) failed: %v", err)
		}
	})

	t.Run("marshal_error_in_datamodel", func(t *testing.T) {
		bad := &DataModel{
			AdditionalProperties: ExtraJSON{
				"broken": json.RawMessage(`{invalid`),
			},
		}
		if err := CheckDataModel(bad); err == nil || !strings.Contains(err.Error(), "model:") {
			t.Fatalf("expected marshal error with model prefix, got %v", err)
		}
	})

	// Construct a valid JSON object whose trimmed byte length is exactly DataModelBytesMost (32768)
	// while keeping every leaf string <= 2000 runes and total keys <= 128.
	buildExactSizeModel := func(target int) []byte {
		var parts []string
		// 16 keys * 2000 bytes of string content = 32000 bytes, plus overhead.
		for i := range 16 {
			parts = append(parts, fmt.Sprintf(`"k%02d":"%s"`, i, strings.Repeat("x", 2000)))
		}
		base := "{" + strings.Join(parts, ",") + `,"pad":"`
		rem := target - len(base) - len(`"}`)
		if rem < 0 || rem > DataModelStringMost {
			t.Fatalf("invalid target size %d (rem=%d)", target, rem)
		}
		return []byte(base + strings.Repeat("p", rem) + `"}`)
	}
	exactBytesJSON := buildExactSizeModel(DataModelBytesMost)
	overBytesJSON := buildExactSizeModel(DataModelBytesMost + 1)

	buildKeyCountModel := func(n int) []byte {
		// Put half in root and half inside a nested object (counting the nested key itself).
		var rootParts []string
		rootParts = append(rootParts, `"sub":{`)
		subCount := n / 2
		rootOnlyCount := n - 1 - subCount
		var subParts []string
		for i := range subCount {
			subParts = append(subParts, fmt.Sprintf(`"s%d":%d`, i, i))
		}
		rootParts[0] += strings.Join(subParts, ",") + "}"
		for i := range rootOnlyCount {
			rootParts = append(rootParts, fmt.Sprintf(`"r%d":%d`, i, i))
		}
		return []byte("{" + strings.Join(rootParts, ",") + "}")
	}

	buildArrayModel := func(n int) []byte {
		elems := make([]string, n)
		for i := range n {
			elems[i] = "1"
		}
		return []byte(`{"arr":[` + strings.Join(elems, ",") + `]}`)
	}

	validCases := []struct {
		name string
		raw  []byte
	}{
		{"empty_bytes", nil},
		{"whitespace_only", []byte(" \t\n ")},
		{"null_literal", []byte("null")},
		{"padded_null_literal", []byte("  null \n")},
		{"empty_object", []byte(`{}`)},
		{"exact_bytes_limit", exactBytesJSON},
		{"exact_keys_limit_128", buildKeyCountModel(DataModelKeysMost)},
		{"exact_depth_4_objects", []byte(`{"a":{"b":{"c":{"d":1}}}}`)},
		{"exact_depth_4_arrays", []byte(`{"a":[[[1]]]}`)},
		{"exact_depth_4_mixed", []byte(`{"a":[{"b":true}]}`)},
		{"exact_array_limit_256", buildArrayModel(DataModelArrayMost)},
		{"exact_key_128_runes", []byte(`{"` + strings.Repeat("k", 128) + `":1}`)},
		{"exact_string_2000_multibyte_runes", []byte(`{"s":"` + strings.Repeat("\u00e9", DataModelStringMost) + `"}`)},
		{"proto_lookalike_keys_allowed", []byte(`{"proto":1,"__PROTO__":2,"constructors":3,"my_prototype":4}`)},
		{"large_finite_numbers", []byte(`{"max":1.7976931348623157e308,"min":-1.7976931348623157e308,"int":9007199254740991}`)},
	}
	for _, tc := range validCases {
		t.Run("valid_"+tc.name, func(t *testing.T) {
			if err := CheckDataModelJSON(tc.raw); err != nil {
				t.Fatalf("expected valid DataModel JSON, got error: %v", err)
			}
		})
	}

	invalidCases := []struct {
		name    string
		raw     []byte
		wantSub string
	}{
		{"over_bytes_limit", overBytesJSON, "serialized size"},
		{"invalid_json", []byte(`{"a":`), "invalid JSON"},
		{"trailing_second_object_proto", []byte(`{"ok":1}{"__proto__":1}`), "invalid JSON"},
		{"trailing_garbage_text", []byte(`{"ok":1} trailing`), "invalid JSON"},
		{"trailing_number", []byte(`{"ok":1} 2`), "invalid JSON"},
		{"top_level_array", []byte(`[1,2,3]`), "must be a JSON object"},
		{"top_level_number", []byte(`123`), "must be a JSON object"},
		{"top_level_string", []byte(`"abc"`), "must be a JSON object"},
		{"top_level_bool", []byte(`true`), "must be a JSON object"},
		{"empty_key", []byte(`{"":1}`), "1..128 characters"},
		{"key_129_runes", []byte(`{"` + strings.Repeat("k", 129) + `":1}`), "1..128 characters"},
		{"proto_root___proto__", []byte(`{"__proto__":1}`), "forbidden prototype-chain key"},
		{"proto_root_constructor", []byte(`{"constructor":1}`), "forbidden prototype-chain key"},
		{"proto_root_prototype", []byte(`{"prototype":1}`), "forbidden prototype-chain key"},
		{"proto_dotted_segment", []byte(`{"a.__proto__.b":1}`), "forbidden prototype-chain key"},
		{"proto_nested_object", []byte(`{"a":{"constructor":1}}`), "forbidden prototype-chain key"},
		{"proto_inside_array_object", []byte(`{"a":[{"prototype":true}]}`), "forbidden prototype-chain key"},
		{"over_keys_limit_129", buildKeyCountModel(DataModelKeysMost + 1), "total keys exceed"},
		{"depth_5_objects", []byte(`{"a":{"b":{"c":{"d":{"e":1}}}}}`), "nesting depth exceeds"},
		{"depth_5_arrays", []byte(`{"a":[[[[1]]]]}`), "array nesting depth exceeds"},
		{"depth_5_object_in_array", []byte(`{"a":{"b":{"c":[{"d":1}]}}}`), "nesting depth exceeds"},
		{"over_array_limit_257", buildArrayModel(DataModelArrayMost + 1), "array length"},
		{"invalid_element_in_array", []byte(`{"a":["` + strings.Repeat("x", DataModelStringMost+1) + `"]}`), "leaf string exceeds"},
		{"leaf_string_2001_runes", []byte(`{"s":"` + strings.Repeat("x", DataModelStringMost+1) + `"}`), "leaf string exceeds"},
		{"non_finite_pos_overflow", []byte(`{"n":1e309}`), "non-finite number"},
		{"non_finite_neg_overflow", []byte(`{"n":-1e999}`), "non-finite number"},
	}
	for _, tc := range invalidCases {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			err := CheckDataModelJSON(tc.raw)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got %v", tc.wantSub, err)
			}
		})
	}

	t.Run("internal_checkDataModelValue_direct_types", func(t *testing.T) {
		totalKeys := 0
		if err := checkDataModelValue(3.14, 1, &totalKeys); err != nil {
			t.Fatalf("finite float64 rejected: %v", err)
		}
		for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
			if err := checkDataModelValue(bad, 1, &totalKeys); err == nil || !strings.Contains(err.Error(), "non-finite") {
				t.Fatalf("expected non-finite error for %v, got %v", bad, err)
			}
		}
		if err := checkDataModelValue(struct{}{}, 1, &totalKeys); err == nil || !strings.Contains(err.Error(), "unsupported value type") {
			t.Fatalf("expected unsupported type error, got %v", err)
		}
	})
}

func TestCheckExprCallAndNodeContracts(t *testing.T) {
	// Helper to build nested ["add", 1, ["add", 1, ...]] with exact call depth d.
	buildNestedExpr := func(depth int, wrapObjects bool) string {
		cur := "1"
		for i := 0; i < depth; i++ {
			arr := `["add",1,` + cur + `]`
			if wrapObjects && i < depth-1 {
				cur = `{"$expr":` + arr + `}`
			} else {
				cur = arr
			}
		}
		return `{"$expr":` + cur + `}`
	}

	buildArgsExpr := func(argCount int) string {
		args := make([]string, argCount)
		for i := range argCount {
			args[i] = "1"
		}
		return `{"$expr":["add",` + strings.Join(args, ",") + `]}`
	}

	buildLookupTable := func(n int) string {
		entries := make([]string, n)
		for i := range n {
			entries[i] = fmt.Sprintf(`"k%d":%d`, i, i)
		}
		return `{"$expr":["lookup","k0",{` + strings.Join(entries, ",") + `}]}`
	}

	// Build an AST whose node count in CheckExprCall is exact:
	// Root ["add", c1, c2, ...] -> 1 node for root array.
	// Each child ["add", 1, ..., 1] (with k scalar args) adds: 1 (checkExprValue) + 1 (checkExprArray) + k (scalars) = k+2 nodes.
	buildNodeCountExpr := func(groups int, scalarsPerGroup int, extraScalars int) string {
		var parts []string
		for range groups {
			scalars := make([]string, scalarsPerGroup)
			for i := range scalarsPerGroup {
				scalars[i] = "1"
			}
			parts = append(parts, `["add",`+strings.Join(scalars, ",")+`]`)
		}
		for range extraScalars {
			parts = append(parts, "1")
		}
		return `{"$expr":["add",` + strings.Join(parts, ",") + `]}`
	}

	t.Run("all_28_allowlisted_ops_accepted", func(t *testing.T) {
		if len(ExprOps) != 28 {
			t.Fatalf("expected 28 allowlisted ExprOps, got %d", len(ExprOps))
		}
		for _, op := range ExprOps {
			var raw string
			if op == ExprOpGet {
				raw = `{"$expr":["get","a"]}`
			} else {
				raw = fmt.Sprintf(`{"$expr":[%q]}`, op)
			}
			if err := CheckExprCall(json.RawMessage(raw)); err != nil {
				t.Errorf("op %q rejected by CheckExprCall: %v", op, err)
			}
			if err := CheckExprNode(json.RawMessage(raw)); err != nil {
				t.Errorf("op %q rejected by CheckExprNode: %v", op, err)
			}
		}
	})

	validCalls := []struct {
		name string
		raw  string
	}{
		{"exact_depth_8_bare_arrays", buildNestedExpr(ExprDepthMost, false)},
		{"exact_depth_8_wrapped_objects", buildNestedExpr(ExprDepthMost, true)},
		{"exact_args_limit_16_items", buildArgsExpr(ExprArgsMost - 1)},
		// 1 (root) + 11*(15+2) + 12 = 1 + 187 + 12 = 200 nodes (uses 11+12? Wait: root args <= 15!).
		// Use 12 groups of 14 scalars (12*16 = 192) + 7 extra? 12+7 = 19 > 15 args.
		// Use 11 groups of 15 scalars (11*17 = 187) + 12? No, 12 groups * 15 = 180 + 1?
		// Let's use nested 2-level exact 200 nodes: 1 + 12*(14+2) + 3? 1+192+3 = 196 <= 200 (15 root args).
		{"under_nodes_limit_196", buildNodeCountExpr(12, 14, 3)},
		{"exact_lookup_128_entries", buildLookupTable(DataModelKeysMost)},
		{"sibling_maps_allowed", `{"$expr":["concat",["map",["get","a"],["get","$item"]],["map",["get","b"],["get","$item"]]]}`},
		{"get_multiple_segments", `{"$expr":["get","items",0,"name"]}`},
		{"string_literal_2000_runes", `{"$expr":["concat","` + strings.Repeat("a", DataModelStringMost) + `"]}`},
		{"lookup_with_expr_key_and_default", `{"$expr":["lookup",["get","k"],{"a":1,"":0},"fallback"]}`},
	}
	for _, tc := range validCalls {
		t.Run("valid_call_"+tc.name, func(t *testing.T) {
			if err := CheckExprCall(json.RawMessage(tc.raw)); err != nil {
				t.Fatalf("expected valid call, got error: %v", err)
			}
		})
	}

	invalidCalls := []struct {
		name    string
		raw     string
		wantSub string
	}{
		{"empty", "", "empty expression"},
		{"whitespace", "   \n\t ", "empty expression"},
		{"invalid_json", `{"$expr":[`, "invalid JSON"},
		{"trailing_object", `{"$expr":["add",1,2]}{"extra":1}`, "invalid JSON"},
		{"trailing_garbage", `{"$expr":["add",1,2]} trailing`, "invalid JSON"},
		{"non_object_array", `["add",1,2]`, "expected {$expr: [op, ...args]} object"},
		{"non_object_scalar", `42`, "expected {$expr: [op, ...args]} object"},
		{"extra_key", `{"$expr":["add",1,2],"extra":true}`, "only the $expr key"},
		{"missing_expr_key", `{"other":["add",1,2]}`, "$expr must be an array"},
		{"non_array_expr", `{"$expr":"add"}`, "$expr must be an array"},
		{"null_expr", `{"$expr":null}`, "$expr must be an array"},
		{"empty_call_array", `{"$expr":[]}`, "call array length 0"},
		{"over_args_limit_17_items", buildArgsExpr(ExprArgsMost), "call array length 17"},
		{"non_string_op", `{"$expr":[123,1,2]}`, "not in the allowlist"},
		{"disallowed_op_eval", `{"$expr":["eval","1+1"]}`, "not in the allowlist"},
		{"disallowed_op_filter", `{"$expr":["filter",["get","a"],true]}`, "not in the allowlist"},
		{"disallowed_op_uppercase", `{"$expr":["ADD",1,2]}`, "not in the allowlist"},
		{"depth_9_bare_arrays", buildNestedExpr(ExprDepthMost+1, false), "AST depth exceeds"},
		{"depth_9_wrapped_objects", buildNestedExpr(ExprDepthMost+1, true), "AST depth exceeds"},
		{"over_nodes_limit_205", buildNodeCountExpr(12, 15, 0), "AST node count exceeds"},
		{"nested_map_in_body", `{"$expr":["map",["get","a"],["map",["get","b"],["get","$item"]]]}`, "nested map is not allowed"},
		{"nested_map_in_source", `{"$expr":["map",["map",["get","a"],["get","$item"]],["get","$item"]]}`, "nested map is not allowed"},
		{"get_zero_segments", `{"$expr":["get"]}`, "get requires at least one path segment"},
		{"get_proto_key", `{"$expr":["get","__proto__"]}`, "forbidden prototype-chain key"},
		{"get_dotted_constructor", `{"$expr":["get","a.constructor.b"]}`, "forbidden prototype-chain key"},
		{"get_second_seg_prototype", `{"$expr":["get","a","prototype"]}`, "forbidden prototype-chain key"},
		{"lookup_literal_proto_key", `{"$expr":["lookup","__proto__",{"a":1}]}`, "forbidden prototype-chain key"},
		{"lookup_literal_dotted_proto", `{"$expr":["lookup","a.prototype",{"a":1}]}`, "forbidden prototype-chain key"},
		{"lookup_table_proto_key", `{"$expr":["lookup","a",{"constructor":1}]}`, "forbidden prototype-chain key"},
		{"lookup_table_129_entries", buildLookupTable(DataModelKeysMost + 1), "lookup table exceeds"},
		{"lookup_table_invalid_nested_obj", `{"$expr":["lookup","a",{"a":{"b":1}}]}`, "unexpected object in expression AST"},
		{"lookup_table_string_too_long", `{"$expr":["lookup","a",{"a":"` + strings.Repeat("z", DataModelStringMost+1) + `"}]}`, "string literal exceeds"},
		{"unexpected_plain_object_in_add", `{"$expr":["add",{"a":1},2]}`, "unexpected object in expression AST"},
		{"unexpected_plain_object_in_lookup_arg0", `{"$expr":["lookup",{"a":1},{"b":2}]}`, "unexpected object in expression AST"},
		{"unexpected_plain_object_in_lookup_default", `{"$expr":["lookup","a",{"b":2},{"c":3}]}`, "unexpected object in expression AST"},
		{"string_literal_2001_runes", `{"$expr":["concat","` + strings.Repeat("a", DataModelStringMost+1) + `"]}`, "string literal exceeds"},
		{"non_finite_number_literal", `{"$expr":["add",1e999,1]}`, "non-finite number"},
	}
	for _, tc := range invalidCalls {
		t.Run("invalid_call_"+tc.name, func(t *testing.T) {
			err := CheckExprCall(json.RawMessage(tc.raw))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got %v", tc.wantSub, err)
			}
		})
	}

	t.Run("CheckExprNode_scalars_and_errors", func(t *testing.T) {
		validNodes := []string{
			`null`,
			`true`,
			`false`,
			`0`,
			`-12.5`,
			`"hello"`,
			`"` + strings.Repeat("r", DataModelStringMost) + `"`,
			`["add",1,2]`,
			`{"$expr":["add",1,2]}`,
		}
		for _, raw := range validNodes {
			if err := CheckExprNode(json.RawMessage(raw)); err != nil {
				t.Errorf("CheckExprNode(%s) unexpected error: %v", raw, err)
			}
		}

		invalidNodes := []struct {
			name    string
			raw     string
			wantSub string
		}{
			{"empty", "", "empty node"},
			{"whitespace", "  \n ", "empty node"},
			{"invalid_json", `{bad`, "invalid JSON"},
			{"trailing_tokens", `42 {"evil":1}`, "invalid JSON"},
			{"trailing_after_expr", `{"$expr":["add",1,2]} extra`, "invalid JSON"},
			{"plain_object", `{"a":1}`, "unexpected object"},
			{"overlong_string", `"` + strings.Repeat("s", DataModelStringMost+1) + `"`, "string literal exceeds"},
			{"non_finite_number", `1e999`, "non-finite number"},
			{"extra_key_on_expr_obj", `{"$expr":["add",1,2],"extra":1}`, "unexpected object"},
		}
		for _, tc := range invalidNodes {
			t.Run(tc.name, func(t *testing.T) {
				err := CheckExprNode(json.RawMessage(tc.raw))
				if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("CheckExprNode(%s): want error containing %q, got %v", tc.raw, tc.wantSub, err)
				}
			})
		}
	})

	t.Run("internal_checkExprValue_and_array_edges", func(t *testing.T) {
		nodes := 0
		if err := checkExprValue(1.5, 0, &nodes, false, false); err != nil {
			t.Fatalf("finite float64 rejected: %v", err)
		}
		for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
			nodes = 0
			if err := checkExprValue(bad, 0, &nodes, false, false); err == nil || !strings.Contains(err.Error(), "non-finite") {
				t.Fatalf("expected non-finite error for %v, got %v", bad, err)
			}
		}
		nodes = 0
		if err := checkExprValue("ok", ExprDepthMost+1, &nodes, false, false); err == nil || !strings.Contains(err.Error(), "AST depth exceeds") {
			t.Fatalf("expected depth error, got %v", err)
		}
		nodes = 0
		if err := checkExprValue(struct{}{}, 0, &nodes, false, false); err == nil || !strings.Contains(err.Error(), "unsupported AST value") {
			t.Fatalf("expected unsupported AST value error, got %v", err)
		}
		// Trigger node budget check directly inside checkExprArray.
		nodes = ExprNodesMost
		if err := checkExprArray([]any{"add", 1.0}, 1, &nodes, false); err == nil || !strings.Contains(err.Error(), "AST node count exceeds") {
			t.Fatalf("expected node count error in checkExprArray, got %v", err)
		}
	})
}

func TestEvalExprArithmeticAndNumericBoundaries(t *testing.T) {
	model := map[string]any{
		"str":        "not-a-num",
		"nan":        math.NaN(),
		"pos_inf":    math.Inf(1),
		"neg_inf":    math.Inf(-1),
		"num_bad":    json.Number("1e999"),
		"big_int":    int64(9007199254740991),
		"neg_zero":   math.Copysign(0, -1),
		"non_finite": []any{math.NaN(), math.Inf(1), math.Inf(-1), json.Number("1e999")},
		"nf_tbl":     map[string]any{"nan": math.NaN(), "inf": math.Inf(1)},
	}

	tests := []struct {
		name string
		expr string
		want any
	}{
		// add
		{"add_zero_args", `{"$expr":["add"]}`, 0.0},
		{"add_multi", `{"$expr":["add",1,-2.5,4.5]}`, 3.0},
		{"add_non_number", `{"$expr":["add",1,["get","str"]]}`, nil},
		{"add_overflow_inf", `{"$expr":["add",1e308,1e308]}`, nil},
		{"add_nan_from_model", `{"$expr":["add",1,["get","nan"]]}`, nil},
		{"add_large_int", `{"$expr":["add",["get","big_int"],0]}`, 9007199254740991.0},

		// sub
		{"sub_zero_args", `{"$expr":["sub"]}`, nil},
		{"sub_unary_neg", `{"$expr":["sub",5]}`, -5.0},
		{"sub_unary_neg_non_number", `{"$expr":["sub","x"]}`, nil},
		{"sub_chain", `{"$expr":["sub",10,3,2]}`, 5.0},
		{"sub_non_number_second", `{"$expr":["sub",10,"x"]}`, nil},
		{"sub_overflow", `{"$expr":["sub",-1e308,1e308]}`, nil},

		// mul
		{"mul_zero_args", `{"$expr":["mul"]}`, 1.0},
		{"mul_multi", `{"$expr":["mul",2,3,-4]}`, -24.0},
		{"mul_non_number", `{"$expr":["mul",2,"x"]}`, nil},
		{"mul_overflow", `{"$expr":["mul",1e308,2]}`, nil},

		// div
		{"div_too_few_args", `{"$expr":["div",10]}`, nil},
		{"div_normal", `{"$expr":["div",7,2]}`, 3.5},
		{"div_by_zero", `{"$expr":["div",10,0]}`, nil},
		{"div_by_neg_zero", `{"$expr":["div",10,["get","neg_zero"]]}`, nil},
		{"div_non_number", `{"$expr":["div","a",2]}`, nil},
		{"div_overflow", `{"$expr":["div",1e308,1e-10]}`, nil},

		// mod
		{"mod_too_few_args", `{"$expr":["mod",10]}`, nil},
		{"mod_normal", `{"$expr":["mod",10,3]}`, 1.0},
		{"mod_negative", `{"$expr":["mod",-10,3]}`, -1.0},
		{"mod_by_zero", `{"$expr":["mod",10,0]}`, nil},
		{"mod_non_number", `{"$expr":["mod",10,"b"]}`, nil},

		// round
		{"round_zero_args", `{"$expr":["round"]}`, nil},
		{"round_non_number", `{"$expr":["round","x"]}`, nil},
		{"round_default_zero_digits", `{"$expr":["round",3.6]}`, 4.0},
		{"round_two_digits", `{"$expr":["round",3.14159,2]}`, 3.14},
		{"round_negative_digits_clamped", `{"$expr":["round",3.6,-5]}`, 4.0},
		{"round_high_digits_clamped_10", `{"$expr":["round",1.12345678904,50]}`, 1.123456789},
		{"round_fractional_digits_truncated", `{"$expr":["round",3.14159,2.9]}`, 3.14},
		{"round_non_number_digits_defaults_0", `{"$expr":["round",3.6,"bad"]}`, 4.0},
		{"round_overflow_returns_nil", `{"$expr":["round",1e305,10]}`, nil},

		// clamp
		{"clamp_too_few_args", `{"$expr":["clamp",5,0]}`, nil},
		{"clamp_non_number", `{"$expr":["clamp","x",0,10]}`, nil},
		{"clamp_below_lo", `{"$expr":["clamp",-5,0,10]}`, 0.0},
		{"clamp_in_range", `{"$expr":["clamp",5,0,10]}`, 5.0},
		{"clamp_above_hi", `{"$expr":["clamp",15,0,10]}`, 10.0},
		{"clamp_inverted_bounds_prefers_lo", `{"$expr":["clamp",5,10,0]}`, 10.0},

		// min / max
		{"min_zero_args", `{"$expr":["min"]}`, nil},
		{"min_single", `{"$expr":["min",7]}`, 7.0},
		{"min_multi", `{"$expr":["min",5,-2,9,0]}`, -2.0},
		{"min_first_non_number", `{"$expr":["min","x",1]}`, nil},
		{"min_later_non_number", `{"$expr":["min",1,"x"]}`, nil},
		{"max_zero_args", `{"$expr":["max"]}`, nil},
		{"max_single", `{"$expr":["max",7]}`, 7.0},
		{"max_multi", `{"$expr":["max",-5,-2,-9]}`, -2.0},
		{"max_first_non_number", `{"$expr":["max","x",1]}`, nil},
		{"max_later_non_number", `{"$expr":["max",1,"x"]}`, nil},

		// Non-finite float64 normalization regression (must degrade to nil everywhere)
		{"get_nan_normalizes_to_nil", `{"$expr":["get","nan"]}`, nil},
		{"get_pos_inf_normalizes_to_nil", `{"$expr":["get","pos_inf"]}`, nil},
		{"get_neg_inf_normalizes_to_nil", `{"$expr":["get","neg_inf"]}`, nil},
		{"index_nan_normalizes_to_nil", `{"$expr":["index",["get","non_finite"],0]}`, nil},
		{"index_inf_normalizes_to_nil", `{"$expr":["index",["get","non_finite"],1]}`, nil},
		{"lookup_nan_normalizes_to_nil", `{"$expr":["lookup","nan",["get","nf_tbl"]]}`, nil},
		{"lookup_inf_normalizes_to_nil", `{"$expr":["lookup","inf",["get","nf_tbl"]]}`, nil},
		{"map_non_finite_normalizes_to_nil", `{"$expr":["map",["get","non_finite"],["get","$item"]]}`, []any{nil, nil, nil, nil}},
		{"fmt_nan_from_model_formats_empty", `{"$expr":["fmt","v={0}",["get","nan"]]}`, "v="},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EvalExpr(json.RawMessage(tc.expr), model)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v (%T), want %#v (%T)", got, got, tc.want, tc.want)
			}
		})
	}
}

func TestEvalExprLogicalConditionalAndShortCircuit(t *testing.T) {
	chunk := strings.Repeat("a", DataModelStringMost)
	model := map[string]any{
		"s":          chunk,
		"empty_str":  "",
		"empty_list": []any{},
		"full_list":  []any{1.0},
		"empty_map":  map[string]any{},
		"full_map":   map[string]any{"k": 1.0},
		"nil_val":    nil,
		"nan":        math.NaN(),
	}
	// Schema-valid concat that always fails at eval time by exceeding DataModelBytesMost (40,000 > 32,768).
	ten := `["concat",["get","s"],["get","s"],["get","s"],["get","s"],["get","s"],["get","s"],["get","s"],["get","s"],["get","s"],["get","s"]]`
	boom := `["concat",` + ten + `,` + ten + `]`

	tests := []struct {
		name    string
		expr    string
		want    any
		wantErr bool
	}{
		{"if_too_few_args", `{"$expr":["if",true]}`, nil, false},
		{"if_two_args_truthy", `{"$expr":["if",true,"yes"]}`, "yes", false},
		{"if_two_args_falsy", `{"$expr":["if",false,"yes"]}`, nil, false},
		{"if_three_args_false", `{"$expr":["if",false,"yes","no"]}`, "no", false},
		{"if_short_circuits_else_on_true", `{"$expr":["if",true,"ok",` + boom + `]}`, "ok", false},
		{"if_short_circuits_then_on_false", `{"$expr":["if",false,` + boom + `,"ok"]}`, "ok", false},
		{"if_propagates_cond_error", `{"$expr":["if",` + boom + `,"a","b"]}`, nil, true},

		{"and_zero_args", `{"$expr":["and"]}`, true, false},
		{"and_all_truthy", `{"$expr":["and",1,"hi",["get","full_list"],["get","full_map"]]}`, true, false},
		{"and_short_circuits_on_falsy", `{"$expr":["and",false,` + boom + `]}`, false, false},
		{"and_propagates_error", `{"$expr":["and",true,` + boom + `]}`, nil, true},

		{"or_zero_args", `{"$expr":["or"]}`, false, false},
		{"or_all_falsy", `{"$expr":["or",false,0,"",null,["get","empty_list"],["get","empty_map"],["get","nan"]]}`, false, false},
		{"or_short_circuits_on_truthy", `{"$expr":["or","non-empty",` + boom + `]}`, true, false},
		{"or_propagates_error", `{"$expr":["or",false,` + boom + `]}`, nil, true},

		{"not_zero_args", `{"$expr":["not"]}`, true, false},
		{"not_empty_str", `{"$expr":["not",["get","empty_str"]]}`, true, false},
		{"not_nonempty_str", `{"$expr":["not","abc"]}`, false, false},
		{"not_empty_list", `{"$expr":["not",["get","empty_list"]]}`, true, false},
		{"not_full_list", `{"$expr":["not",["get","full_list"]]}`, false, false},
		{"not_empty_map", `{"$expr":["not",["get","empty_map"]]}`, true, false},
		{"not_full_map", `{"$expr":["not",["get","full_map"]]}`, false, false},
		{"not_propagates_error", `{"$expr":["not",` + boom + `]}`, nil, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EvalExpr(json.RawMessage(tc.expr), model)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got value %#v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}

	t.Run("truthy_unknown_type_is_false", func(t *testing.T) {
		if truthy(struct{}{}) {
			t.Fatal("expected unknown struct type to be falsy")
		}
	})
}

func TestEvalExprComparisonsAndEquality(t *testing.T) {
	type customTag struct{ ID int }
	model := map[string]any{
		"nil_val":  nil,
		"neg_zero": math.Copysign(0, -1),
		"int_val":  2,
		"num_val":  json.Number("2.0"),
		"arr1":     []any{1.0, 2.0},
		"arr_diff": []any{1.0},
		"map1":     map[string]any{"a": 1.0, "b": "x"},
		"map_miss": map[string]any{"a": 1.0, "c": "x"},
		"map_len":  map[string]any{"a": 1.0},
		"tag1":     customTag{ID: 7},
		"tag2":     customTag{ID: 7},
		"tag3":     customTag{ID: 8},
	}

	tests := []struct {
		name string
		expr string
		want bool
	}{
		// eq / ne
		{"eq_too_few_args", `{"$expr":["eq",1]}`, false},
		{"ne_too_few_args", `{"$expr":["ne",1]}`, false},
		{"eq_nil_nil", `{"$expr":["eq",null,["get","nil_val"]]}`, true},
		{"eq_nil_non_nil", `{"$expr":["eq",null,0]}`, false},
		{"eq_non_nil_nil", `{"$expr":["eq",0,null]}`, false},
		{"eq_neg_zero_pos_zero", `{"$expr":["eq",["get","neg_zero"],0]}`, true},
		{"eq_int_and_json_number", `{"$expr":["eq",["get","int_val"],["get","num_val"]]}`, true},
		{"eq_number_vs_string", `{"$expr":["eq",1,"1"]}`, false},
		{"eq_number_vs_bool", `{"$expr":["eq",1,true]}`, false},
		{"eq_strings_true", `{"$expr":["eq","abc","abc"]}`, true},
		{"eq_strings_false", `{"$expr":["eq","abc","def"]}`, false},
		{"eq_string_vs_bool", `{"$expr":["eq","true",true]}`, false},
		{"eq_bools_true", `{"$expr":["eq",true,true]}`, true},
		{"eq_bools_false", `{"$expr":["eq",true,false]}`, false},
		{"eq_slice_diff_len", `{"$expr":["eq",["get","arr1"],["get","arr_diff"]]}`, false},
		{"eq_map_diff_len", `{"$expr":["eq",["get","map1"],["get","map_len"]]}`, false},
		{"eq_map_missing_key", `{"$expr":["eq",["get","map1"],["get","map_miss"]]}`, false},
		{"eq_map_vs_slice", `{"$expr":["eq",["get","map1"],["get","arr1"]]}`, false},
		{"eq_custom_struct_equal", `{"$expr":["eq",["get","tag1"],["get","tag2"]]}`, true},
		{"eq_custom_struct_diff", `{"$expr":["eq",["get","tag1"],["get","tag3"]]}`, false},
		{"ne_custom_struct_diff", `{"$expr":["ne",["get","tag1"],["get","tag3"]]}`, true},

		// lt / lte / gt / gte
		{"lt_too_few", `{"$expr":["lt",1]}`, false},
		{"lt_non_number", `{"$expr":["lt","1",2]}`, false},
		{"lt_true", `{"$expr":["lt",-3,2]}`, true},
		{"lt_equal_false", `{"$expr":["lt",2,2]}`, false},
		{"lte_equal_true", `{"$expr":["lte",2,2]}`, true},
		{"lte_greater_false", `{"$expr":["lte",3,2]}`, false},
		{"gt_true", `{"$expr":["gt",3,2]}`, true},
		{"gt_equal_false", `{"$expr":["gt",2,2]}`, false},
		{"gte_equal_true", `{"$expr":["gte",2,2]}`, true},
		{"gte_less_false", `{"$expr":["gte",1,2]}`, false},
		{"gte_non_number", `{"$expr":["gte",2,null]}`, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EvalExpr(json.RawMessage(tc.expr), model)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			b, ok := got.(bool)
			if !ok || b != tc.want {
				t.Fatalf("got %#v, want %v", got, tc.want)
			}
		})
	}
}

func TestEvalExprStringsFmtConcatFixedPercent(t *testing.T) {
	model := map[string]any{
		"nil_val": nil,
		"bool_t":  true,
		"num":     json.Number("42.5"),
		"slice":   []any{1.0, 2.0},
		"chunk":   strings.Repeat("a", DataModelStringMost),
	}

	t.Run("fmt_concat_fixed_percent_cases", func(t *testing.T) {
		tests := []struct {
			name string
			expr string
			want string
		}{
			{"fmt_zero_args", `{"$expr":["fmt"]}`, ""},
			{"fmt_template_only", `{"$expr":["fmt","plain {0} text"]}`, "plain {0} text"},
			{"fmt_all_value_types", `{"$expr":["fmt","n={0}|b={1}|f={2}|s={3}",["get","nil_val"],["get","bool_t"],["get","num"],["get","slice"]]}`, "n=|b=true|f=42.5|s=[1 2]"},
			{"fmt_placeholder_boundaries", `{"$expr":["fmt","{0} {} {01} {2} {0a} {0","x","y"]}`, "x {} {01} {2} {0a} {0"},
			{"concat_zero_args", `{"$expr":["concat"]}`, ""},
			{"concat_mixed_types", `{"$expr":["concat","id=",["get","num"],":",["get","bool_t"],":",["get","nil_val"]]}`, "id=42.5:true:"},
			{"fixed_zero_args", `{"$expr":["fixed"]}`, ""},
			{"fixed_non_number", `{"$expr":["fixed","abc",2]}`, ""},
			{"fixed_default_digits", `{"$expr":["fixed",12.7]}`, "13"},
			{"fixed_clamped_digits", `{"$expr":["fixed",1.5,-2]}`, "2"},
			{"fixed_max_digits_10", `{"$expr":["fixed",1.5,99]}`, "1.5000000000"},
			{"fixed_non_number_digits", `{"$expr":["fixed",1.5,"bad"]}`, "2"},
			{"percent_zero_args", `{"$expr":["percent"]}`, ""},
			{"percent_non_number", `{"$expr":["percent","abc",1]}`, ""},
			{"percent_default_digits", `{"$expr":["percent",0.5]}`, "50%"},
			{"percent_clamped_digits", `{"$expr":["percent",0.12345,2.9]}`, "12.35%"},
			{"percent_overflow", `{"$expr":["percent",1e308,1]}`, ""},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got, err := EvalExpr(json.RawMessage(tc.expr), model)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if got != tc.want {
					t.Fatalf("got %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("evalFmt_byte_budget_exact_boundaries", func(t *testing.T) {
		// No args: exact maxBytes passes, maxBytes+1 fails.
		if got, err := evalFmt("abcde", nil, 5); err != nil || got != "abcde" {
			t.Fatalf("exact no-arg limit failed: got (%q, %v)", got, err)
		}
		if _, err := evalFmt("abcdef", nil, 5); err == nil {
			t.Fatal("expected error when no-arg template exceeds maxBytes")
		}

		// Placeholder substitution hitting exact maxBytes passes; +1 fails.
		if got, err := evalFmt("{0}{1}", []any{"ab", "cde"}, 5); err != nil || got != "abcde" {
			t.Fatalf("exact placeholder limit failed: got (%q, %v)", got, err)
		}
		if _, err := evalFmt("{0}{1}", []any{"ab", "cdef"}, 5); err == nil {
			t.Fatal("expected error when placeholder expansion exceeds maxBytes")
		}

		// Trailing empty placeholder at exact maxBytes passes; trailing literal byte fails.
		if got, err := evalFmt("{0}{1}", []any{"abcde", ""}, 5); err != nil || got != "abcde" {
			t.Fatalf("empty placeholder at exact limit failed: got (%q, %v)", got, err)
		}
		if _, err := evalFmt("{0}!", []any{"abcde"}, 5); err == nil {
			t.Fatal("expected error when literal byte after placeholder exceeds maxBytes")
		}

		// Direct exprString json.Number path.
		if got := exprString(json.Number("9876543210")); got != "9876543210" {
			t.Fatalf("exprString(json.Number) = %q, want %q", got, "9876543210")
		}
	})

	t.Run("concat_exact_byte_budget_and_overflow", func(t *testing.T) {
		// 16 chunks of 2000 bytes = 32000 bytes; plus 768 bytes = exact 32768 (DataModelBytesMost).
		eight := `["concat",["get","chunk"],["get","chunk"],["get","chunk"],["get","chunk"],["get","chunk"],["get","chunk"],["get","chunk"],["get","chunk"]]`
		exactExpr := `{"$expr":["concat",` + eight + `,` + eight + `,"` + strings.Repeat("b", 768) + `"]}`
		got, err := EvalExpr(json.RawMessage(exactExpr), model)
		if err != nil {
			t.Fatalf("expected exact %d-byte concat to succeed, got error: %v", DataModelBytesMost, err)
		}
		if len(got.(string)) != DataModelBytesMost {
			t.Fatalf("got len=%d, want %d", len(got.(string)), DataModelBytesMost)
		}

		overExpr := `{"$expr":["concat",` + eight + `,` + eight + `,"` + strings.Repeat("b", 769) + `"]}`
		if _, err := EvalExpr(json.RawMessage(overExpr), model); err == nil {
			t.Fatalf("expected %d-byte concat to fail", DataModelBytesMost+1)
		}
	})
}

func TestEvalExprPathListMapIndexLookupAndBudgets(t *testing.T) {
	overList := make([]any, DataModelArrayMost+1)
	for i := range overList {
		overList[i] = float64(i)
	}
	maxList := make([]any, DataModelArrayMost)
	for i := range maxList {
		maxList[i] = float64(i)
	}

	model := map[string]any{
		"user": map[string]any{
			"name": "Alice",
			"tags": []any{"go", "wire"},
			"meta": map[string]any{"score": json.Number("99")},
		},
		"items": []any{
			map[string]any{"name": "alpha", "v": 1.0},
			map[string]any{"name": "beta", "v": 2.0},
		},
		"scalar":       42.0,
		"utf8_str":     "\u4f60\u597d\U0001F600", // 3 runes, 10 bytes
		"__proto__":    "secret-proto",
		"constructor":  "secret-ctor",
		"nested_proto": map[string]any{"prototype": "secret-nested"},
		"over_list":    overList,
		"max_list":     maxList,
		"idx_neg":      -1,
		"idx_oob":      99,
		"idx_frac":     1.9,
		"idx_bad":      "not-num",
		"chunk":        strings.Repeat("a", DataModelStringMost),
	}

	t.Run("get_len_index_lookup_map_contracts", func(t *testing.T) {
		tests := []struct {
			name string
			expr string
			m    map[string]any
			want any
		}{
			// get
			{"get_nil_model", `{"$expr":["get","user"]}`, nil, nil},
			{"get_dotted_path", `{"$expr":["get","user.name"]}`, model, "Alice"},
			{"get_multi_segment_with_array_index", `{"$expr":["get","user","tags",1]}`, model, "wire"},
			{"get_fractional_index_truncates", `{"$expr":["get","user","tags",["get","idx_frac"]]}`, model, "wire"},
			{"get_negative_index_returns_nil", `{"$expr":["get","user","tags",["get","idx_neg"]]}`, model, nil},
			{"get_oob_index_returns_nil", `{"$expr":["get","user","tags",["get","idx_oob"]]}`, model, nil},
			{"get_non_number_index_returns_nil", `{"$expr":["get","user","tags",["get","idx_bad"]]}`, model, nil},
			{"get_index_on_non_slice_returns_nil", `{"$expr":["get","scalar",0]}`, model, nil},
			{"get_field_on_non_map_returns_nil", `{"$expr":["get","scalar","sub"]}`, model, nil},
			{"get_runtime_dynamic_proto_blocked", `{"$expr":["get",["concat","__pro","to__"]]}`, model, nil},
			{"get_runtime_dynamic_dotted_proto_blocked", `{"$expr":["get",["concat","nested_proto.","prototype"]]}`, model, nil},
			{"get_normalizes_nested_json_number", `{"$expr":["get","user.meta.score"]}`, model, 99.0},

			// len
			{"len_zero_args", `{"$expr":["len"]}`, model, 0.0},
			{"len_utf8_counts_runes", `{"$expr":["len",["get","utf8_str"]]}`, model, 3.0},
			{"len_slice", `{"$expr":["len",["get","items"]]}`, model, 2.0},
			{"len_map", `{"$expr":["len",["get","user"]]}`, model, 3.0},
			{"len_scalar_returns_zero", `{"$expr":["len",["get","scalar"]]}`, model, 0.0},
			{"len_nil_returns_zero", `{"$expr":["len",null]}`, model, 0.0},

			// index
			{"index_too_few_args", `{"$expr":["index",["get","items"]]}`, model, nil},
			{"index_non_number", `{"$expr":["index",["get","user","tags"],"bad"]}`, model, nil},
			{"index_fractional_truncates", `{"$expr":["index",["get","user","tags"],1.8]}`, model, "wire"},
			{"index_negative_nil", `{"$expr":["index",["get","user","tags"],-1]}`, model, nil},
			{"index_oob_nil", `{"$expr":["index",["get","user","tags"],5]}`, model, nil},
			{"index_non_slice_nil", `{"$expr":["index",["get","scalar"],0]}`, model, nil},

			// lookup
			{"lookup_too_few_args", `{"$expr":["lookup","a"]}`, model, nil},
			{"lookup_hit_normalizes_number", `{"$expr":["lookup","a",{"a":10,"b":20}]}`, model, 10.0},
			{"lookup_miss_with_default", `{"$expr":["lookup","z",{"a":10},"fallback"]}`, model, "fallback"},
			{"lookup_miss_without_default", `{"$expr":["lookup","z",{"a":10}]}`, model, nil},
			{"lookup_numeric_key_stringified", `{"$expr":["lookup",1,{"1":"one"}]}`, model, "one"},
			{"lookup_bool_key_stringified", `{"$expr":["lookup",true,{"true":"yes"}]}`, model, "yes"},
			{"lookup_nil_key_stringified", `{"$expr":["lookup",null,{"":"empty"}]}`, model, "empty"},
			{"lookup_non_map_table_returns_nil_ignoring_default", `{"$expr":["lookup","a",["get","scalar"],"fallback"]}`, model, nil},
			{"lookup_runtime_dynamic_proto_key_returns_nil", `{"$expr":["lookup",["concat","const","ructor"],{"a":1},"fallback"]}`, model, nil},

			// map
			{"map_too_few_args", `{"$expr":["map",["get","items"]]}`, model, []any{}},
			{"map_non_slice_returns_empty", `{"$expr":["map",["get","scalar"],["get","$item"]]}`, model, []any{}},
			{"map_item_nested_field_access", `{"$expr":["map",["get","items"],["get","$item","name"]]}`, model, []any{"alpha", "beta"}},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got, err := EvalExpr(json.RawMessage(tc.expr), tc.m)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("got %#v (%T), want %#v (%T)", got, got, tc.want, tc.want)
				}
			})
		}
	})

	t.Run("eval_errors_and_dos_budgets", func(t *testing.T) {
		ten := `["concat",["get","chunk"],["get","chunk"],["get","chunk"],["get","chunk"],["get","chunk"],["get","chunk"],["get","chunk"],["get","chunk"],["get","chunk"],["get","chunk"]]`
		boom := `["concat",` + ten + `,` + ten + `]`

		errCases := []struct {
			name    string
			expr    string
			wantSub string
		}{
			{"invalid_expr_node_propagated", `{"$expr":["eval","1"]}`, "not in the allowlist"},
			{"trailing_json_rejected", `{"$expr":["add",1,2]} trailing`, "invalid JSON"},
			{"map_source_exceeds_256", `{"$expr":["map",["get","over_list"],["get","$item"]]}`, "map input length exceeds"},
			{"map_source_eval_error", `{"$expr":["map",` + boom + `,["get","$item"]]}`, "concatenated string exceeds"},
			{"map_body_eval_error", `{"$expr":["map",["get","items"],` + boom + `]}`, "concatenated string exceeds"},
			// 256 elements * 4 evalAST steps per element > ExprNodesMost*4 (800).
			{"map_evaluation_budget_exceeded", `{"$expr":["map",["get","max_list"],["add",["get","$item"],1]]}`, "evaluation budget exceeded"},
		}
		for _, tc := range errCases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := EvalExpr(json.RawMessage(tc.expr), model)
				if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("want error containing %q, got %v", tc.wantSub, err)
				}
			})
		}
	})

	t.Run("internal_evalAST_and_evalCall_guards", func(t *testing.T) {
		budget := 10
		if _, err := evalAST(1.0, nil, nil, ExprDepthMost+3, &budget); err == nil || !strings.Contains(err.Error(), "evaluation depth exceeds") {
			t.Fatalf("expected evaluation depth error, got %v", err)
		}

		budget = 0
		if _, err := evalAST(1.0, nil, nil, 0, &budget); err == nil || !strings.Contains(err.Error(), "evaluation budget exceeded") {
			t.Fatalf("expected budget exceeded error when budget=0, got %v", err)
		}

		budget = 10
		if got, err := evalAST(json.Number("1e999"), nil, nil, 0, &budget); err != nil || got != nil {
			t.Fatalf("overflow json.Number: got (%#v, %v), want (nil, nil)", got, err)
		}
		if got, err := evalAST(math.NaN(), nil, nil, 0, &budget); err != nil || got != nil {
			t.Fatalf("NaN float64: got (%#v, %v), want (nil, nil)", got, err)
		}
		if got, err := evalAST(3.5, nil, nil, 0, &budget); err != nil || got != 3.5 {
			t.Fatalf("finite float64: got (%#v, %v), want (3.5, nil)", got, err)
		}
		if got, err := evalAST(struct{}{}, nil, nil, 0, &budget); err != nil || got != nil {
			t.Fatalf("unsupported AST node: got (%#v, %v), want (nil, nil)", got, err)
		}

		if _, err := evalCall(nil, nil, nil, 1, &budget); err == nil || !strings.Contains(err.Error(), "empty call") {
			t.Fatalf("expected empty call error, got %v", err)
		}
		if _, err := evalCall([]any{"bogus"}, nil, nil, 1, &budget); err == nil || !strings.Contains(err.Error(), "unknown op") {
			t.Fatalf("expected unknown op error, got %v", err)
		}
	})
}

func TestEvalExprConcurrentRaceSafety(t *testing.T) {
	sharedModel := map[string]any{
		"base":  10.0,
		"rate":  0.25,
		"mode":  "fast",
		"nums":  []any{1.0, 2.0, 3.0, 4.0},
		"label": "worker",
	}
	exprs := []struct {
		raw  json.RawMessage
		want any
	}{
		{json.RawMessage(`{"$expr":["fmt","{0}:{1}",["get","label"],["percent",["get","rate"],1]]}`), "worker:25.0%"},
		{json.RawMessage(`{"$expr":["map",["get","nums"],["add",["get","$item"],["get","base"]]]}`), []any{11.0, 12.0, 13.0, 14.0}},
		{json.RawMessage(`{"$expr":["lookup",["get","mode"],{"fast":"turbo","slow":"safe"},"other"]}`), "turbo"},
		{json.RawMessage(`{"$expr":["if",["gt",["get","base"],5],["fixed",["div",["get","base"],4],2],"low"]}`), "2.50"},
	}
	modelJSON := []byte(`{"base":10,"rate":0.25,"mode":"fast","nums":[1,2,3,4],"label":"worker"}`)

	const goroutines = 16
	const iterations = 50
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines)

	for g := range goroutines {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range iterations {
				if err := CheckDataModelJSON(modelJSON); err != nil {
					errCh <- fmt.Errorf("g=%d i=%d CheckDataModelJSON: %w", id, i, err)
					return
				}
				tc := exprs[(id+i)%len(exprs)]
				if err := CheckExprCall(tc.raw); err != nil {
					errCh <- fmt.Errorf("g=%d i=%d CheckExprCall: %w", id, i, err)
					return
				}
				got, err := EvalExpr(tc.raw, sharedModel)
				if err != nil {
					errCh <- fmt.Errorf("g=%d i=%d EvalExpr: %w", id, i, err)
					return
				}
				if !reflect.DeepEqual(got, tc.want) {
					errCh <- fmt.Errorf("g=%d i=%d got %#v, want %#v (iter %s)", id, i, got, tc.want, strconv.Itoa(i))
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
