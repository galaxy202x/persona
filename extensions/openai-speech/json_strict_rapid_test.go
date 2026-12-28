package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode"

	"pgregory.net/rapid"
)

// strictJSONAny builds a bounded JSON value from simple scalars, objects and
// arrays with unique object keys.
func strictJSONAny(rt *rapid.T, depth int) any {
	if depth <= 0 || rapid.IntRange(0, 3).Draw(rt, "kind") == 0 {
		switch rapid.IntRange(0, 3).Draw(rt, "leaf") {
		case 0:
			return rapid.StringMatching(`[a-z]{0,6}`).Draw(rt, "string")
		case 1:
			return rapid.IntRange(-1000, 1000).Draw(rt, "integer")
		case 2:
			return rapid.Bool().Draw(rt, "bool")
		default:
			return nil
		}
	}
	if rapid.IntRange(0, 1).Draw(rt, "container") == 0 {
		n := rapid.IntRange(0, 3).Draw(rt, "keys")
		out := map[string]any{}
		for i := 0; i < n; i++ {
			out[fmt.Sprintf("k%d", i)] = strictJSONAny(rt, depth-1)
		}
		return out
	}
	n := rapid.IntRange(0, 3).Draw(rt, "len")
	arr := make([]any, n)
	for i := range arr {
		arr[i] = strictJSONAny(rt, depth-1)
	}
	return arr
}

// foldPartner returns a case-fold partner of the first foldable rune in
// canonical, or "" when the key has no foldable rune.
func foldPartner(canonical string) string {
	runes := []rune(canonical)
	for i, r := range runes {
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			runes[i] = next
			return string(runes)
		}
	}
	return ""
}

var strictFoldPairs = [][2]string{
	{"a", "A"},
	{"b", "B"},
	{"s", "S"},
	{"s", "\u017F"}, // long s: a Unicode simple-fold partner of "s"
	{"k", "K"},
}

func foldDupJSON(pair [2]string, depth int, v1, v2 []byte) string {
	switch depth {
	case 0:
		return fmt.Sprintf(`{%q:%s,%q:%s}`, pair[0], v1, pair[1], v2)
	case 1:
		return fmt.Sprintf(`{"wrap":{%q:%s,%q:%s}}`, pair[0], v1, pair[1], v2)
	default:
		return fmt.Sprintf(`{"wrap":{"deep":{%q:%s,%q:%s}}}`, pair[0], v1, pair[1], v2)
	}
}

func TestRapidStrictObjectAcceptsUniqueKeys(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := map[string]any{"root": strictJSONAny(rt, 4)}
		data, err := json.Marshal(root)
		if err != nil {
			rt.Fatalf("marshal: %v", err)
		}
		if err := checkStrictJSONObject(data, maxConfigBytes); err != nil {
			rt.Fatalf("unique object rejected: %s: %v", data, err)
		}
	})
}

func TestRapidStrictObjectRejectsFoldedDuplicateKeys(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ran := 0
		for _, pair := range strictFoldPairs {
			for depth := 0; depth <= 2; depth++ {
				v1, err := json.Marshal(strictJSONAny(rt, 2))
				if err != nil {
					rt.Fatal(err)
				}
				v2, err := json.Marshal(strictJSONAny(rt, 2))
				if err != nil {
					rt.Fatal(err)
				}
				data := foldDupJSON(pair, depth, v1, v2)
				if err := checkStrictJSONObject([]byte(data), maxConfigBytes); err == nil {
					rt.Fatalf("folded duplicate accepted: %s", data)
				}
				ran++
			}
		}
		if ran != len(strictFoldPairs)*3 {
			rt.Fatalf("coverage only ran %d cases", ran)
		}
	})
}

var strictTrailingTokens = []string{"{}", "[]", "0", `"x"`, "true", "null"}

func TestRapidStrictObjectRejectsTrailingTokens(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ran := 0
		root := map[string]any{"root": strictJSONAny(rt, 3)}
		data, err := json.Marshal(root)
		if err != nil {
			rt.Fatal(err)
		}
		for _, tail := range strictTrailingTokens {
			raw := append(append([]byte{}, data...), byte(' '))
			raw = append(raw, tail...)
			if err := checkStrictJSONObject(raw, maxConfigBytes); err == nil {
				rt.Fatalf("trailing token accepted: %s %s", data, tail)
			}
			ran++
		}
		if ran != len(strictTrailingTokens) {
			rt.Fatalf("coverage only ran %d tails", ran)
		}
	})
}

func TestRapidStrictObjectDepthBoundary(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ran := 0
		for depth := 1; depth <= maxJSONDepth+2; depth++ {
			var b strings.Builder
			for i := 0; i < depth; i++ {
				b.WriteString(`{"a":`)
			}
			b.WriteString("0")
			for i := 0; i < depth; i++ {
				b.WriteString("}")
			}
			err := checkStrictJSONObject([]byte(b.String()), maxConfigBytes)
			if depth <= maxJSONDepth {
				if err != nil {
					rt.Fatalf("depth %d rejected: %v", depth, err)
				}
			} else if err == nil {
				rt.Fatalf("depth %d accepted past the limit %d", depth, maxJSONDepth)
			}
			ran++
		}
		if ran != maxJSONDepth+2 {
			rt.Fatalf("coverage only ran %d depths", ran)
		}
	})
}

func TestRapidSchemaKeysRejectFoldedSpelling(t *testing.T) {
	fields := schemaFields(reflect.TypeOf(settingsForm{}))
	canonical := make([]string, 0, len(fields))
	for name := range fields {
		canonical = append(canonical, name)
	}
	rapid.Check(t, func(rt *rapid.T) {
		ran := 0
		for _, name := range canonical {
			variant := foldPartner(name)
			if variant == "" || variant == name {
				continue
			}
			data := []byte(fmt.Sprintf(`{%q:"x"}`, variant))
			if err := validateSchemaKeys(data, reflect.TypeOf(settingsForm{})); err == nil {
				rt.Fatalf("folded key %q (canonical %q) accepted", variant, name)
			}
			ran++
		}
		if ran == 0 {
			rt.Fatal("no folded spelling was exercised")
		}
	})
}

func TestRapidSchemaKeysAcceptCanonicalAndAdditive(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		canonical := []string{"stt_url", "tts_url", "tts_model", "tts_voice", "advanced"}
		for _, name := range canonical {
			data := []byte(fmt.Sprintf(`{%q:"x"}`, name))
			if err := validateSchemaKeys(data, reflect.TypeOf(settingsForm{})); err != nil {
				rt.Fatalf("canonical key %q rejected: %v", name, err)
			}
		}
		data := []byte(`{"future_key":1}`)
		if err := validateSchemaKeys(data, reflect.TypeOf(settingsForm{})); err != nil {
			rt.Fatalf("additive key rejected: %v", err)
		}
	})
}

// TestStrictJSONConcreteCases pins hand-written failing examples the property
// tests reduce to, plus one valid nested object.
func TestStrictJSONAcceptsValidNumbersOutsideFloatRange(t *testing.T) {
	for _, raw := range []string{
		`{"future_option":1e400}`,
		`{"future_option":-1e400}`,
		`{"future_option":1e1000}`,
		`{"advanced":{"future_nested":1e400}}`,
	} {
		if err := checkStrictJSONObject([]byte(raw), maxConfigBytes); err != nil {
			t.Fatalf("checkStrictJSONObject rejected valid JSON %s: %v", raw, err)
		}
		var probe map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &probe); err != nil {
			t.Fatalf("encoding/json rejected %s: %v", raw, err)
		}
		if _, err := decodeForm(json.RawMessage(raw)); err != nil {
			t.Fatalf("decodeForm rejected unknown additive number %s: %v", raw, err)
		}
	}
	// Known numeric fields still go through the typed decoder and are rejected.
	for _, raw := range []string{
		`{"tts_sample_rate":1e400}`,
		`{"advanced":{"vad_silence_ms":1e400}}`,
	} {
		if _, err := decodeForm(json.RawMessage(raw)); err == nil {
			t.Fatalf("decodeForm accepted out-of-range known number %s", raw)
		}
	}
	// A known additive config next to the huge number still decodes normally.
	f, err := decodeForm(json.RawMessage(`{"stt_url":"http://127.0.0.1:8000/v1","future_option":1e400}`))
	if err != nil {
		t.Fatalf("decodeForm rejected config with huge additive number: %v", err)
	}
	if f.STTURL != "http://127.0.0.1:8000/v1" {
		t.Fatalf("known field lost beside huge additive number: %+v", f)
	}
}

func TestStrictJSONConcreteCases(t *testing.T) {
	deep := strings.Repeat(`{"a":`, maxJSONDepth+1) + "0" + strings.Repeat("}", maxJSONDepth+1)
	cases := []struct {
		name string
		raw  string
	}{
		{"exact duplicate", `{"a":1,"a":2}`},
		{"ascii fold duplicate", `{"s":1,"S":2}`},
		{"unicode fold duplicate", "{\"s\":1,\"\u017F\":2}"},
		{"nested fold duplicate", `{"x":{"a":1,"A":2}}`},
		{"trailing object", `{"a":1}{}`},
		{"trailing scalar", `{"a":1} true`},
		{"array root", `[]`},
		{"scalar root", `1`},
		{"depth past limit", deep},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkStrictJSONObject([]byte(tc.raw), maxConfigBytes); err == nil {
				t.Fatalf("expected rejection for %s: %s", tc.name, tc.raw)
			}
		})
	}
	valid := `{"a":{"b":[1,2,{"c":"x"}]},"d":null}`
	if err := checkStrictJSONObject([]byte(valid), maxConfigBytes); err != nil {
		t.Fatalf("valid nested object rejected: %v", err)
	}
}
