package jsonsubset

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestDecodeRejectsTrailingTokens(t *testing.T) {
	bad := []string{
		`{"a":1}}`,
		`[1]]`,
		`{"a":1}} trailing`,
		`{"a":1}{"b":2}`,
		`{"a":1} 2`,
	}
	for _, raw := range bad {
		if v, err := Decode([]byte(raw)); err == nil {
			t.Errorf("Decode(%q) = (%#v, nil), want error", raw, v)
		}
	}

	if _, err := Decode([]byte(" \n\t{\"a\": 1}\n\t ")); err != nil {
		t.Fatalf("Decode with surrounding whitespace failed: %v", err)
	}
}

func TestCompileRejectsTrailingTokens(t *testing.T) {
	bad := []string{
		`{"type":"object"} extra`,
		`{"type":"object"}{"type":"string"}`,
		`{"type":"object"}}`,
	}
	for _, raw := range bad {
		if root, err := Compile(json.RawMessage(raw)); err == nil {
			t.Errorf("Compile(%q) = (%#v, nil), want error", raw, root)
		}
	}

	if _, err := Compile(json.RawMessage(" {\"type\":\"object\"} \n")); err != nil {
		t.Fatalf("Compile with surrounding whitespace failed: %v", err)
	}
}

func TestValidateConstAndEnumNumericEquality(t *testing.T) {
	constSchema, err := Compile(json.RawMessage(`{"const": 9007199254740992}`))
	if err != nil {
		t.Fatalf("Compile const schema: %v", err)
	}
	exactVal, err := Decode([]byte(`9007199254740992`))
	if err != nil {
		t.Fatalf("Decode exact value: %v", err)
	}
	if p := Validate(constSchema, exactVal); p != "" {
		t.Fatalf("Validate exact 64-bit const = %q, want empty", p)
	}
	distinctVal, err := Decode([]byte(`9007199254740993`))
	if err != nil {
		t.Fatalf("Decode distinct value: %v", err)
	}
	if p := Validate(constSchema, distinctVal); p == "" {
		t.Fatalf("Validate(9007199254740993 against const 9007199254740992) = empty, want mismatch")
	}

	enumSchema, err := Compile(json.RawMessage(`{"enum": [9007199254740992]}`))
	if err != nil {
		t.Fatalf("Compile enum schema: %v", err)
	}
	if p := Validate(enumSchema, distinctVal); p == "" {
		t.Fatalf("Validate(9007199254740993 against enum [9007199254740992]) = empty, want mismatch")
	}

	nestedConst, err := Compile(json.RawMessage(`{"const": [1.0, {"n": 2e0, "id": 9007199254740992}]}`))
	if err != nil {
		t.Fatalf("Compile nested const: %v", err)
	}
	nestedMatch, err := Decode([]byte(`[1, {"id": 9007199254740992, "n": 2}]`))
	if err != nil {
		t.Fatalf("Decode nested match: %v", err)
	}
	if p := Validate(nestedConst, nestedMatch); p != "" {
		t.Fatalf("Validate nested numerically equal value = %q, want empty", p)
	}
	nestedMismatch, err := Decode([]byte(`[1, {"id": 9007199254740993, "n": 2}]`))
	if err != nil {
		t.Fatalf("Decode nested mismatch: %v", err)
	}
	if p := Validate(nestedConst, nestedMismatch); p == "" {
		t.Fatalf("Validate nested distinct 64-bit integer = empty, want mismatch")
	}
}

func TestValidateRejectsOverflowingJSONNumbers(t *testing.T) {
	typedSchema, err := Compile(json.RawMessage(`{"type": "number", "minimum": 0}`))
	if err != nil {
		t.Fatalf("Compile typed schema: %v", err)
	}
	huge, err := Decode([]byte(`1e999`))
	if err != nil {
		t.Fatalf("Decode 1e999: %v", err)
	}
	if p := Validate(typedSchema, huge); p == "" {
		t.Fatalf("Validate(1e999 against {type:number, minimum:0}) = empty, want error")
	}

	untypedBound, err := Compile(json.RawMessage(`{"minimum": 0}`))
	if err != nil {
		t.Fatalf("Compile untyped schema: %v", err)
	}
	if p := Validate(untypedBound, huge); p == "" {
		t.Fatalf("Validate(1e999 against {minimum:0}) = empty, want error")
	}
	if p := Validate(typedSchema, json.Number("Inf")); p == "" {
		t.Fatalf("Validate(Inf against {type:number, minimum:0}) = empty, want error")
	}
}

func TestValidateBooleanSubschemas(t *testing.T) {
	check := func(rawSchema, rawVal string, wantValid bool) {
		t.Helper()
		root, err := Compile(json.RawMessage(rawSchema))
		if err != nil {
			t.Fatalf("Compile(%s): %v", rawSchema, err)
		}
		val, err := Decode([]byte(rawVal))
		if err != nil {
			t.Fatalf("Decode(%s): %v", rawVal, err)
		}
		got := Validate(root, val)
		if wantValid && got != "" {
			t.Errorf("Validate(%s against %s) = %q, want valid", rawVal, rawSchema, got)
		}
		if !wantValid && got == "" {
			t.Errorf("Validate(%s against %s) = empty, want rejection", rawVal, rawSchema)
		}
	}

	tupleSchema := `{"type":"array","prefixItems":[{"type":"string"},{"type":"integer"}],"items":false}`
	check(tupleSchema, `["ok", 42]`, true)
	check(tupleSchema, `["ok", 42, true]`, false)

	emptyArraySchema := `{"type":"array","items":false}`
	check(emptyArraySchema, `[]`, true)
	check(emptyArraySchema, `[1]`, false)

	prefixFalseSchema := `{"type":"array","prefixItems":[false]}`
	check(prefixFalseSchema, `[]`, true)
	check(prefixFalseSchema, `[1]`, false)

	propBoolSchema := `{"type":"object","properties":{"allowed":true,"forbidden":false}}`
	check(propBoolSchema, `{"allowed":{"x":1}}`, true)
	check(propBoolSchema, `{"forbidden":1}`, false)

	check(`{"allOf":[false]}`, `123`, false)
	check(`{"allOf":[true,{"type":"string"}]}`, `"ok"`, true)
	check(`{"allOf":[true,{"type":"string"}]}`, `123`, false)
	check(`{"anyOf":[false,{"type":"string"}]}`, `"ok"`, true)
	check(`{"anyOf":[false,{"type":"string"}]}`, `123`, false)
	check(`{"oneOf":[false]}`, `123`, false)
}

func TestValidateExactIntegerAnd64BitBounds(t *testing.T) {
	check := func(rawSchema, rawVal string, wantValid bool) {
		t.Helper()
		root, err := Compile(json.RawMessage(rawSchema))
		if err != nil {
			t.Fatalf("Compile(%s): %v", rawSchema, err)
		}
		val, err := Decode([]byte(rawVal))
		if err != nil {
			t.Fatalf("Decode(%s): %v", rawVal, err)
		}
		got := Validate(root, val)
		if wantValid && got != "" {
			t.Errorf("Validate(%s against %s) = %q, want valid", rawVal, rawSchema, got)
		}
		if !wantValid && got == "" {
			t.Errorf("Validate(%s against %s) = empty, want rejection", rawVal, rawSchema)
		}
	}

	check(`{"type":"integer"}`, `4503599627370496.5`, false)
	check(`{"type":"integer"}`, `9007199254740992.5`, false)
	check(`{"type":"integer"}`, `9007199254740993`, true)
	check(`{"type":"integer"}`, `1e2`, true)
	check(`{"type":"integer"}`, `2.0`, true)

	check(`{"minimum":9007199254740993}`, `9007199254740992`, false)
	check(`{"minimum":9007199254740993}`, `9007199254740993`, true)
	check(`{"maximum":9007199254740992}`, `9007199254740993`, false)
	check(`{"maximum":9007199254740992}`, `9007199254740992`, true)
	check(`{"exclusiveMinimum":9007199254740992}`, `9007199254740992`, false)
	check(`{"exclusiveMinimum":9007199254740992}`, `9007199254740993`, true)
	check(`{"exclusiveMaximum":9007199254740993}`, `9007199254740993`, false)
	check(`{"exclusiveMaximum":9007199254740993}`, `9007199254740992`, true)
}

func TestValidateSubnormalAndHugeNegativeExponentDecimals(t *testing.T) {
	check := func(rawSchema, rawVal string, wantValid bool) {
		t.Helper()
		root, err := Compile(json.RawMessage(rawSchema))
		if err != nil {
			t.Fatalf("Compile(%s): %v", rawSchema, err)
		}
		val, err := Decode([]byte(rawVal))
		if err != nil {
			t.Fatalf("Decode(%s): %v", rawVal, err)
		}
		got := Validate(root, val)
		if wantValid && got != "" {
			t.Errorf("Validate(%s against %s) = %q, want valid", rawVal, rawSchema, got)
		}
		if !wantValid && got == "" {
			t.Errorf("Validate(%s against %s) = empty, want rejection", rawVal, rawSchema)
		}
	}

	// Subnormal and huge negative-exponent values are strictly non-zero and non-integer.
	check(`{"const":0}`, `1e-400`, false)
	check(`{"const":0}`, `-1e-400`, false)
	check(`{"const":0}`, `1e-2000000`, false)
	check(`{"const":0}`, `-0.0`, true)
	check(`{"const":0}`, `0e9999999`, true)
	check(`{"enum":[0,1e-400]}`, `1e-400`, true)
	check(`{"enum":[0,1e-400]}`, `2e-400`, false)

	check(`{"type":"integer"}`, `1e-400`, false)
	check(`{"type":"integer"}`, `1e-2000000`, false)
	check(`{"type":"integer"}`, `0e9999999`, true)
	check(`{"type":"integer"}`, `1.50e1`, true)
	check(`{"type":"integer"}`, `0.005e2`, false)
	check(`{"type":"integer"}`, `0.005e3`, true)

	check(`{"exclusiveMinimum":0}`, `1e-400`, true)
	check(`{"exclusiveMinimum":0}`, `1e-2000000`, true)
	check(`{"exclusiveMinimum":0}`, `0`, false)
	check(`{"exclusiveMinimum":0}`, `-1e-2000000`, false)
	check(`{"maximum":0}`, `1e-400`, false)
	check(`{"maximum":0}`, `1e-2000000`, false)
	check(`{"maximum":0}`, `-1e-2000000`, true)
	check(`{"minimum":2e-2000000}`, `1e-2000000`, false)
	check(`{"minimum":2e-2000000}`, `2e-2000000`, true)
	check(`{"minimum":2e-2000000}`, `3e-2000000`, true)
}

func TestCompileAllowsLiteralRefInDataKeywordsAndPropertyNames(t *testing.T) {
	constSchema, err := Compile(json.RawMessage(`{"const":{"$ref":"https://example.com"}}`))
	if err != nil {
		t.Fatalf("Compile const with literal $ref: %v", err)
	}
	vOK, _ := Decode([]byte(`{"$ref":"https://example.com"}`))
	if p := Validate(constSchema, vOK); p != "" {
		t.Fatalf("Validate const with literal $ref = %q, want empty", p)
	}
	vBad, _ := Decode([]byte(`{"$ref":"https://other.example"}`))
	if p := Validate(constSchema, vBad); p == "" {
		t.Fatal("Validate mismatching const with literal $ref succeeded")
	}

	enumSchema, err := Compile(json.RawMessage(`{"enum":[{"$ref":"#/nonexistent"}]}`))
	if err != nil {
		t.Fatalf("Compile enum with literal $ref: %v", err)
	}
	vEnum, _ := Decode([]byte(`{"$ref":"#/nonexistent"}`))
	if p := Validate(enumSchema, vEnum); p != "" {
		t.Fatalf("Validate enum with literal $ref = %q, want empty", p)
	}

	richSchema, err := Compile(json.RawMessage(`{
		"type": "object",
		"default": {"$ref": "https://example.com/default"},
		"examples": [{"$ref": "#/missing"}],
		"properties": {
			"$ref": {"type": "string"},
			"const": {"$ref": "#/$defs/ok"}
		},
		"$defs": {"ok": {"type": "integer"}}
	}`))
	if err != nil {
		t.Fatalf("Compile schema with default/examples/$ref property: %v", err)
	}
	vRich, _ := Decode([]byte(`{"$ref":"abc","const":7}`))
	if p := Validate(richSchema, vRich); p != "" {
		t.Fatalf("Validate rich schema = %q, want empty", p)
	}

	// A property named "const" still holds a subschema whose broken $ref must be rejected.
	if _, err := Compile(json.RawMessage(`{"properties":{"const":{"$ref":"#/$defs/missing"}}}`)); err == nil {
		t.Fatal("Compile accepted broken $ref inside property named const")
	}
}

func TestResolveRefBooleanSubschemasAndArrayPointers(t *testing.T) {
	boolRefSchema, err := Compile(json.RawMessage(`{
		"type": "object",
		"$defs": {"never": false, "any": true},
		"properties": {
			"a": {"$ref": "#/$defs/never"},
			"b": {"$ref": "#/$defs/any"}
		}
	}`))
	if err != nil {
		t.Fatalf("Compile boolean $ref schema: %v", err)
	}
	if v, _ := Decode([]byte(`{"b":[1,"ok"]}`)); Validate(boolRefSchema, v) != "" {
		t.Fatal("Validate rejected valid value against $ref -> true")
	}
	if v, _ := Decode([]byte(`{"a":1}`)); Validate(boolRefSchema, v) == "" {
		t.Fatal("Validate accepted value against $ref -> false")
	}

	arrRefSchema, err := Compile(json.RawMessage(`{
		"type": "object",
		"$defs": {"tuple": {"prefixItems": [{"type": "string"}, {"type": "integer"}]}},
		"properties": {"x": {"$ref": "#/$defs/tuple/prefixItems/1"}}
	}`))
	if err != nil {
		t.Fatalf("Compile array-indexed $ref schema: %v", err)
	}
	if v, _ := Decode([]byte(`{"x":42}`)); Validate(arrRefSchema, v) != "" {
		t.Fatal("Validate rejected integer against #/$defs/tuple/prefixItems/1")
	}
	if v, _ := Decode([]byte(`{"x":"nope"}`)); Validate(arrRefSchema, v) == "" {
		t.Fatal("Validate accepted string against #/$defs/tuple/prefixItems/1")
	}

	for _, badRef := range []string{"#/allOf/01", "#/allOf/-1", "#/allOf/5", "#/allOf/abc"} {
		raw := fmt.Sprintf(`{"allOf":[{"type":"string"}],"properties":{"x":{"$ref":%q}}}`, badRef)
		if _, err := Compile(json.RawMessage(raw)); err == nil {
			t.Fatalf("Compile accepted invalid array pointer %q", badRef)
		}
	}
}

func TestRapidDecimalComparisonAndIntegerInvariants(t *testing.T) {
	drawNumber := func(rt *rapid.T, label string) (json.Number, bool) {
		sign := ""
		if rapid.Bool().Draw(rt, label+"_neg") {
			sign = "-"
		}
		intDigits := fmt.Sprintf("%d", rapid.Int64Range(0, 999999).Draw(rt, label+"_int"))
		frac := ""
		if rapid.Bool().Draw(rt, label+"_has_frac") {
			frac = "." + strings.Repeat("0", rapid.IntRange(0, 3).Draw(rt, label+"_fzeros")) +
				fmt.Sprintf("%d", rapid.IntRange(0, 9999).Draw(rt, label+"_fdig")) +
				strings.Repeat("0", rapid.IntRange(0, 2).Draw(rt, label+"_ftrail"))
		}
		expPart := ""
		expKind := rapid.IntRange(0, 3).Draw(rt, label+"_exp_kind")
		switch expKind {
		case 1:
			expPart = fmt.Sprintf("e%d", rapid.IntRange(-20, 20).Draw(rt, label+"_exp_small"))
		case 2:
			expPart = fmt.Sprintf("e-%d", rapid.IntRange(350, 450).Draw(rt, label+"_exp_subnormal"))
		case 3:
			expPart = fmt.Sprintf("e-%d", rapid.IntRange(1500000, 2500000).Draw(rt, label+"_exp_huge_neg"))
		}
		return json.Number(sign + intDigits + frac + expPart), expKind <= 1
	}

	rapid.Check(t, func(rt *rapid.T) {
		a, smallA := drawNumber(rt, "a")
		b, smallB := drawNumber(rt, "b")

		_, ca, oka := compareBound(a, a)
		if !oka || ca != 0 {
			rt.Fatalf("compareBound(%q, %q) = (%d, %v), want (0, true)", a, a, ca, oka)
		}
		if !numberEqual(a, a) {
			rt.Fatalf("numberEqual(%q, %q) = false, want true", a, a)
		}

		_, cab, okab := compareBound(a, b)
		_, cba, okba := compareBound(b, a)
		if !okab || !okba {
			rt.Fatalf("compareBound failed on valid finite numbers %q, %q", a, b)
		}
		if cab != -cba {
			rt.Fatalf("antisymmetry failed for %q vs %q: %d vs %d", a, b, cab, cba)
		}
		if (cab == 0) != numberEqual(a, b) {
			rt.Fatalf("compareBound (%d) disagrees with numberEqual (%v) for %q vs %q", cab, numberEqual(a, b), a, b)
		}

		// When exponents are small, verify exact agreement with math/big.Rat.
		if smallA {
			ra, ok1 := new(big.Rat).SetString(string(a))
			if !ok1 {
				rt.Fatalf("big.Rat.SetString(%q) failed", a)
			}
			if isInteger(a) != ra.IsInt() {
				rt.Fatalf("isInteger(%q) = %v, big.Rat.IsInt() = %v", a, isInteger(a), ra.IsInt())
			}
			if smallB {
				rb, ok2 := new(big.Rat).SetString(string(b))
				if !ok2 {
					rt.Fatalf("big.Rat.SetString(%q) failed", b)
				}
				if cab != ra.Cmp(rb) {
					rt.Fatalf("compareBound(%q, %q) = %d, big.Rat.Cmp = %d", a, b, cab, ra.Cmp(rb))
				}
			}
		}
	})
}
