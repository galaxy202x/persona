package adbwire

import (
	"errors"
	"strings"
	"testing"
)

func TestFoldJSONKeyMatchesSimpleFoldOrbits(t *testing.T) {
	pairs := [][2]string{
		{"s", "S"},
		{"s", "\u017f"},
		{"S", "\u017f"},
		{"k", "\u212a"},
		{"K", "\u212a"},
		{"serial", "SERIAL"},
		{"seri\u0061l", "SERIAL"},
	}
	for _, p := range pairs {
		if FoldJSONKey(p[0]) != FoldJSONKey(p[1]) {
			t.Errorf("FoldJSONKey(%q) = %q, FoldJSONKey(%q) = %q, want equal", p[0], FoldJSONKey(p[0]), p[1], FoldJSONKey(p[1]))
		}
	}
}

func TestCheckStrictJSONObjectBoundsAndDuplicates(t *testing.T) {
	valid := []string{
		`{}`,
		`{"serial":"adb-ABCD._adb-tls-connect._tcp","x":1,"argv":["echo","ok"]}`,
		`{"future":{"nested":[1,2,{"deep":true}]}}`,
		`{"future":1e400}`,
	}
	for _, raw := range valid {
		if err := CheckStrictJSONObject([]byte(raw), MaxRPCJSONBytes); err != nil {
			t.Errorf("CheckStrictJSONObject(%s) unexpected error: %v", raw, err)
		}
	}

	invalid := []struct {
		name string
		raw  []byte
		want error
	}{
		{"empty", nil, ErrJSONInvalid},
		{"non_object", []byte(`[1]`), ErrJSONInvalid},
		{"trailing", []byte(`{} {}`), ErrJSONInvalid},
		{"invalid_utf8", append(append([]byte(`{"a":"`), 0xff), []byte(`"}`)...), ErrJSONInvalid},
		{"duplicate_exact", []byte(`{"a":1,"a":2}`), ErrJSONDuplicateKey},
		{"duplicate_case", []byte(`{"a":1,"A":2}`), ErrJSONDuplicateKey},
		{"duplicate_long_s", []byte(`{"serial":"a","\u017ferial":"b"}`), ErrJSONDuplicateKey},
		{"duplicate_kelvin", []byte(`{"key_code":1,"\u212aey_code":2}`), ErrJSONDuplicateKey},
		{"duplicate_nested", []byte(`{"future":{"a":1,"A":2}}`), ErrJSONDuplicateKey},
		{"too_deep", []byte(`{"a":` + strings.Repeat("[", MaxJSONNestDepth) + strings.Repeat("]", MaxJSONNestDepth) + `}`), ErrJSONTooDeep},
	}
	for _, tc := range invalid {
		if err := CheckStrictJSONObject(tc.raw, MaxRPCJSONBytes); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	oversized := []byte(`{"a":"` + strings.Repeat("x", 64) + `"}`)
	if err := CheckStrictJSONObject(oversized, 64); !errors.Is(err, ErrJSONTooLarge) {
		t.Errorf("oversized: err = %v, want ErrJSONTooLarge", err)
	}
}
