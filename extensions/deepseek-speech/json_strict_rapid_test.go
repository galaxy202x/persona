package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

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

var strictFoldPairs = [][2]string{
	{"a", "A"},
	{"b", "B"},
	{"s", "S"},
	{"s", "\u017F"},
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
		if err := checkStrictObject(data, maxConfigBytes); err != nil {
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
				if err := checkStrictObject([]byte(data), maxConfigBytes); err == nil {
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
			if err := checkStrictObject(raw, maxConfigBytes); err == nil {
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
			err := checkStrictObject([]byte(b.String()), maxConfigBytes)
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

func TestRapidKnownSpelling(t *testing.T) {
	known := map[string]struct{}{"voice": {}, "advanced": {}}
	variants := []string{"VOICE", "Voice", "vOiCe", "ADVANCED", "Advanced"}
	exact := []string{"voice", "advanced"}
	rapid.Check(t, func(rt *rapid.T) {
		ran := 0
		for _, name := range variants {
			if err := checkKnownSpelling([]byte(fmt.Sprintf(`{%q:"x"}`, name)), known); err == nil {
				rt.Fatalf("folded spelling %q accepted", name)
			}
			ran++
		}
		for _, name := range exact {
			if err := checkKnownSpelling([]byte(fmt.Sprintf(`{%q:"x","future":1}`, name)), known); err != nil {
				rt.Fatalf("exact key %q with additive field rejected: %v", name, err)
			}
			ran++
		}
		if ran != len(variants)+len(exact) {
			rt.Fatalf("coverage only ran %d cases", ran)
		}
	})
}

func TestRapidSpeakRequestExactSchema(t *testing.T) {
	valid := []string{`{"text":"hi"}`, `{"text":"hi","voice":"stella"}`, `{"text":"hi","lang":"en"}`}
	bad := []string{`{"text":"hi","extra":1}`, `{"Text":"hi"}`, `{"text":"hi","VOICE":"stella"}`}
	rapid.Check(t, func(rt *rapid.T) {
		ran := 0
		for _, raw := range valid {
			if _, err := decodeSpeakRequest([]byte(raw)); err != nil {
				rt.Fatalf("valid speak request rejected: %v", err)
			}
			ran++
		}
		for _, raw := range bad {
			if _, err := decodeSpeakRequest([]byte(raw)); err == nil {
				rt.Fatalf("invalid speak request accepted: %s", raw)
			}
			ran++
		}
		if ran != len(valid)+len(bad) {
			rt.Fatalf("coverage only ran %d cases", ran)
		}
	})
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
			if err := checkStrictObject([]byte(tc.raw), maxConfigBytes); err == nil {
				t.Fatalf("expected rejection for %s: %s", tc.name, tc.raw)
			}
		})
	}
	if _, err := decodeSpeakRequest([]byte(`{"text":"x"}`)); err != nil {
		t.Fatalf("valid speak body rejected: %v", err)
	}
}
