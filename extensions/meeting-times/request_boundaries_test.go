package main

import (
	"errors"
	"strings"
	"testing"
)

func TestRequestKeysMatchLowercaseJSONContract(t *testing.T) {
	const people = `"participants":[{"zone":"UTC"},{"zone":"UTC"}]`
	now := instant(t, "2028-01-01T00:00:00Z")
	if _, err := calculate(t.Context(), checkTool, []byte(`{`+people+`,"start":"2028-02-28T12:00:00Z"}`), now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tool string
		raw  string
	}{
		{checkTool, `{` + people + `,"Start":"2028-02-28T12:00:00Z"}`},
		{checkTool, `{` + people + `,"\u017ftart":"2028-02-28T12:00:00Z"}`},
		{checkTool, `{` + people + `,"start":"2028-02-28T12:00:00Z","start":"2028-02-28T13:00:00Z"}`},
		{checkTool, `{` + people + `,"start":"2028-02-28T12:00:00Z","\u017ftart":"2028-02-28T13:00:00Z"}`},
		{findTool, `{` + people + `,"From":"2028-02-28"}`},
		{findTool, `{` + people + `,"from":"2028-02-28","from":"2028-03-01"}`},
		{findTool, `{` + people + `,"from":"2028-02-28","fro\u006d":"2028-03-01"}`},
	} {
		if _, err := calculate(t.Context(), tc.tool, []byte(tc.raw), now); !errors.Is(err, errInput) {
			t.Fatal(tc.tool, tc.raw, err)
		}
	}
}

func TestRequestShapeRejectsDeepWideAndOversizedInput(t *testing.T) {
	deep := `{"a":` + strings.Repeat("[", 64) + strings.Repeat("]", 64) + `}`
	wide := `{"a":[` + strings.TrimSuffix(strings.Repeat("1,", 29), ",") + `]}`
	manyKeys := `{"a":1,"b":2,"c":3,"d":4,"e":5,"f":6,"g":7,"h":8,"i":9,"j":10,"k":11}`
	longKey := `{"` + strings.Repeat("k", 33) + `":1}`
	padded := `{"a":1}` + strings.Repeat(" ", maxArguments)
	for _, raw := range []string{deep, wide, manyKeys, longKey, padded} {
		var target any
		if _, err := decodeInput([]byte(raw), &target); !errors.Is(err, errInput) {
			t.Fatal(raw[:min(80, len(raw))], err)
		}
	}
	var target any
	if _, err := decodeInput([]byte(`{"a":[1,2]}`), &target); err != nil {
		t.Fatal(err)
	}
	valid := `{"participants":[{"zone":"UTC"},{"zone":"UTC"}],"from":"2028-02-28"}` + strings.Repeat(" ", maxArguments)
	if _, err := calculate(t.Context(), findTool, []byte(valid), instant(t, "2028-01-01T00:00:00Z")); !errors.Is(err, errInput) {
		t.Fatal(err)
	}
}
