package bot

import (
	"encoding/base64"
	"encoding/json"
	"testing"
)

func jsonUnmarshal(raw []byte, v any) error { return json.Unmarshal(raw, v) }

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func b64(data []byte) string { return base64.StdEncoding.EncodeToString(data) }

func TestHelperUsesRealReceiptKey(t *testing.T) {
	if got := receiptKeyOf("abc"); len(got) == 0 || got == "send/abc" {
		t.Fatalf("receipt key must be hashed, got %q", got)
	}
}
