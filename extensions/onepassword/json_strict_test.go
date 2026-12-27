package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestStrictJSONDecodingAndReferenceControlCharValidation(t *testing.T) {
	a, _ := connected(t)

	// 1. Trailing } or ] bypasses dec.More() in tools.go, plus duplicate keys and cross-tool args.
	for _, badArgs := range []string{
		`{"query":"github"}}`,
		`{"query":"github"}]`,
		`{"query":"a","query":"b"}`,
		`{"Query":"a","query":"b"}`,
		`{"query":"github","item":"unexpected"}`,
	} {
		if _, err := a.callTool(context.Background(), "onepassword_search", json.RawMessage(badArgs)); err == nil {
			t.Errorf("onepassword_search accepted malformed/duplicate/extra args: %s", badArgs)
		}
	}
	if _, err := a.callTool(context.Background(), "onepassword_vaults", json.RawMessage(`{"query":"github"}`)); err == nil {
		t.Error("onepassword_vaults accepted unexpected query argument")
	}
	if _, err := a.callTool(context.Background(), "onepassword_item", json.RawMessage(`{"vault":"Dev","item":"GitHub token","query":"extra"}`)); err == nil {
		t.Error("onepassword_item accepted unexpected query argument")
	}

	// 2. Duplicate JSON keys in decodeStore (params and plaintext values) and decodeMetadata.
	var storeParams wire.SecretStoreParams
	dupStore := []byte(`{"phase":"describe","phase":"prepare","machine":"m","session":"s","target":{"operation":"create","vault":"` + fixVault + `","title":"T","category":"LOGIN","fields":[{"name":"pw","type":"CONCEALED"}]}}`)
	if err := decodeStore(dupStore, &storeParams); err == nil {
		t.Fatal("decodeStore accepted duplicate JSON keys in params")
	}
	var storeVals []storeValue
	dupVal := []byte(`[{"name":"pw","value":"MQ==","value":"Mg=="}]`)
	if err := decodeStore(dupVal, &storeVals); err == nil {
		t.Fatal("decodeStore accepted duplicate JSON keys in decrypted payload")
	}
	dupMeta := []byte(`{"format":"onepassword.metadata","format":"onepassword.metadata","version":1,"source":"s","name_seed":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}`)
	if _, err := decodeMetadata(dupMeta, "s", time.Now()); err == nil {
		t.Fatal("decodeMetadata accepted duplicate JSON keys")
	}

	// 3. Control chars & BiDi overrides in op:// references.
	for _, badRef := range []string{
		"op://Dev/Item/field\x00evil",
		"op://Dev/Item/field\ninjected",
		"op://Dev/Item/field\rinjected",
		"op://Dev/Item/\u202Efield",
		"op://Dev/Item/field?attribute=otp\nfoo",
	} {
		if _, ok := parseReference(badRef); ok {
			t.Fatalf("parseReference accepted control/BiDi character in %q", badRef)
		}
	}
}
