package mcp

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/imports"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestFoldedDuplicateKeysAreRejected(t *testing.T) {
	for _, raw := range []string{
		`{"id":"a","Id":"b"}`,
		`{"Id":"b","id":"a"}`,
		`{"id":"a","ID":"b"}`,
		`{"id":"a","id":"b"}`,
		`{"ſtocktake":1,"stocktake":2}`,
	} {
		var out struct {
			ID string `json:"id"`
		}
		if err := decode(json.RawMessage(raw), &out); err == nil {
			t.Fatalf("decode accepted ambiguous keys: %s", raw)
		}
		if _, err := canonicalArgsHash(json.RawMessage(raw)); err == nil {
			t.Fatalf("canonicalArgsHash accepted ambiguous keys: %s", raw)
		}
	}
	// Distinct keys that do not fold together remain valid.
	var out struct {
		ID     string `json:"id"`
		Amount int    `json:"amount"`
	}
	if err := decode(json.RawMessage(`{"id":"a","amount":2}`), &out); err != nil || out.ID != "a" || out.Amount != 2 {
		t.Fatalf("valid arguments rejected: %+v %v", out, err)
	}
}

func TestCanonicalArgsHashDistinguishesLargeIntegers(t *testing.T) {
	a, err := canonicalArgsHash(json.RawMessage(`{"amount":9007199254740992}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := canonicalArgsHash(json.RawMessage(`{"amount":9007199254740993}`))
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("two distinct integers produced the same receipt hash")
	}
}

func TestArgumentsRejectOversizedAndDeepPayloads(t *testing.T) {
	large := `{"type":"item","title":"` + strings.Repeat("a", (1<<20)+1) + `"}`
	var out struct {
		Type  string `json:"type"`
		Title string `json:"title"`
	}
	if err := decode(json.RawMessage(large), &out); err == nil {
		t.Fatal("decode accepted an oversized argument object")
	}
	deep := `{"value":` + strings.Repeat("[", 100) + `0` + strings.Repeat("]", 100) + `}`
	var anyOut any
	if err := decode(json.RawMessage(deep), &anyOut); err == nil {
		t.Fatal("decode accepted a deeply nested argument object")
	}
	envelope := `{"contribution":"household_status","args":{"pad":"` + strings.Repeat("a", (2<<20)+1) + `"}}`
	if err := decodeEnvelope(json.RawMessage(envelope), &wire.MCPToolCallParams{}); err == nil {
		t.Fatal("decodeEnvelope accepted an oversized envelope")
	}
}

func TestStdioServeRejectsOversizedLine(t *testing.T) {
	line := strings.Repeat("a", (4<<20)+1) + "\n"
	if err := Serve(context.Background(), strings.NewReader(line), io.Discard, store.Open(t.TempDir()), shanghai); err == nil {
		t.Fatal("Serve accepted an oversized line")
	}
}

func TestExtHandlerRejectsAmbiguousFoldedWriteArguments(t *testing.T) {
	dir := t.TempDir()
	h := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, nil)
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_save",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"place","title":"a","Title":"b"}`)),
		RequestID:    "folded-1",
	}); extCode(err) != "invalid_params" {
		t.Fatalf("ambiguous folded write code = %q (%v), want invalid_params", extCode(err), err)
	}
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_save",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"place","title":"ok"}`)),
		RequestID:    "folded-1",
	}); err != nil {
		t.Fatalf("rejected input poisoned the request ID: %v", err)
	}
}
