package adbnode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

func TestServeRejectsDuplicateFoldedAndUnboundedCallParams(t *testing.T) {
	r := New("")
	for _, raw := range []string{
		`{"op":"ping","op":"shell"}`,
		`{"op":"ping","OP":"shell"}`,
		`{"op":"ping","\u212aey_code":1,"key_code":2}`,
	} {
		if _, err := Serve(context.Background(), r, "call", json.RawMessage(raw)); err == nil {
			t.Errorf("Serve accepted duplicate keys: %s", raw)
		}
	}
	invalidUTF8 := append([]byte(`{"op":"ping","future":"`), 0xff)
	invalidUTF8 = append(invalidUTF8, []byte(`"}`)...)
	if _, err := Serve(context.Background(), r, "call", json.RawMessage(invalidUTF8)); err == nil {
		t.Error("Serve accepted invalid UTF-8 params")
	}
	deep := `{"op":"ping","future":` + strings.Repeat("[", 80) + strings.Repeat("]", 80) + `}`
	if _, err := Serve(context.Background(), r, "call", json.RawMessage(deep)); err == nil {
		t.Error("Serve accepted deeply nested params")
	}
	oversized := `{"op":"ping","pad":"` + strings.Repeat("a", (1<<20)+1) + `"}`
	if _, err := Serve(context.Background(), r, "call", json.RawMessage(oversized)); err == nil {
		t.Error("Serve accepted oversized params")
	}
	res, err := Serve(context.Background(), r, "call", json.RawMessage(`{"op":"ping","future":{"nested":[1,2]}}`))
	if err != nil {
		t.Fatalf("Serve rejected additive field: %v", err)
	}
	if out, ok := res.(adbwire.Result); !ok || !out.OK || out.Stdout != "pong" {
		t.Fatalf("unexpected ping result: %+v", res)
	}
}
