package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseArgsRejectsDuplicateFoldedAndUnboundedJSON(t *testing.T) {
	bad := []string{
		`{"command":"echo a","command":"echo b"}`,
		`{"command":"echo a","COMMAND":"echo b"}`,
		`{"serial":"s1","\u017ferial":"s2"}`,
		`{"key_code":4,"\u212aey_code":5}`,
	}
	for _, raw := range bad {
		if _, err := parseArgs(json.RawMessage(raw)); err == nil {
			t.Errorf("parseArgs accepted duplicate keys: %s", raw)
		}
	}
	invalidUTF8 := append([]byte(`{"command":"`), 0xff)
	invalidUTF8 = append(invalidUTF8, []byte(`"}`)...)
	if _, err := parseArgs(json.RawMessage(invalidUTF8)); err == nil {
		t.Error("parseArgs accepted invalid UTF-8")
	}
	oversized := `{"command":"` + strings.Repeat("a", (256<<10)+1) + `"}`
	if _, err := parseArgs(json.RawMessage(oversized)); err == nil {
		t.Error("parseArgs accepted oversized args")
	}
}

func TestDecodeObjectRejectsDuplicateFoldedAndUnboundedJSON(t *testing.T) {
	var dst struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	}
	if err := decodeObject(json.RawMessage(`{"name":"x","name":"y"}`), &dst); err == nil {
		t.Error("decodeObject accepted duplicate keys")
	}
	if err := decodeObject(json.RawMessage(`{"name":"x","NAME":"y"}`), &dst); err == nil {
		t.Error("decodeObject accepted case-folded duplicate keys")
	}
	deep := `{"name":"x","future":` + strings.Repeat("[", 80) + strings.Repeat("]", 80) + `}`
	if err := decodeObject(json.RawMessage(deep), &dst); err == nil {
		t.Error("decodeObject accepted deeply nested params")
	}
	oversized := `{"name":"x","pad":"` + strings.Repeat("a", (1<<20)+1) + `"}`
	if err := decodeObject(json.RawMessage(oversized), &dst); err == nil {
		t.Error("decodeObject accepted oversized params")
	}
	if err := decodeObject(json.RawMessage(`{"name":"x","future":{"nested":[1,2]}}`), &dst); err != nil {
		t.Errorf("decodeObject rejected additive fields: %v", err)
	}
	if err := decodeObject(json.RawMessage(`{"name":"x","future":1e400}`), &dst); err != nil {
		t.Errorf("decodeObject rejected valid large-number additive field: %v", err)
	}
}

func TestParseArgsPreservesLegitimateDeviceArguments(t *testing.T) {
	args, err := parseArgs(json.RawMessage(`{"serial":"adb-ABCD1234-xyz._adb-tls-connect._tcp","command":"echo ok","argv":["echo","ok"],"timeout_seconds":30}`))
	if err != nil {
		t.Fatalf("parseArgs rejected legitimate shell args: %v", err)
	}
	if args.Serial != "adb-ABCD1234-xyz._adb-tls-connect._tcp" || args.Command != "echo ok" || len(args.Argv) != 2 || args.TimeoutS != 30 {
		t.Fatalf("parseArgs changed legitimate args: %+v", args)
	}
	textArgs, err := parseArgs(json.RawMessage(`{"serial":"[2001:db8::1]:5555","text":"\u4e2d\u6587"}`))
	if err != nil {
		t.Fatalf("parseArgs rejected IPv6 serial or Unicode text: %v", err)
	}
	if textArgs.Serial != "[2001:db8::1]:5555" || textArgs.Text != "\u4e2d\u6587" {
		t.Fatalf("parseArgs changed legitimate values: %+v", textArgs)
	}
	// A maximum-length text of control characters expands to roughly 120 KiB
	// of JSON escapes and must still pass the args size bound.
	worstText := strings.Repeat("\u0001", 20000)
	worstRaw, err := json.Marshal(map[string]any{"serial": "s1", "text": worstText, "x": 1, "y": 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(worstRaw) <= 20000 || len(worstRaw) > (256<<10) {
		t.Fatalf("unexpected worst-case JSON size %d", len(worstRaw))
	}
	worstArgs, err := parseArgs(worstRaw)
	if err != nil {
		t.Fatalf("parseArgs rejected maximum-length text: %v", err)
	}
	if worstArgs.Text != worstText {
		t.Fatalf("parseArgs changed maximum-length text")
	}
}
