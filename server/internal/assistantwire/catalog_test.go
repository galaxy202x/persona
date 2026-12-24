package assistantwire

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestMCPCatalogCompatibility(t *testing.T) {
	raw, err := json.Marshal(MCPToolsQuery{Assistant: true})
	if err != nil || strings.Contains(string(raw), "catalog_only") {
		t.Fatalf("ordinary discovery changed: %s", raw)
	}
	var reply MCPToolsReply
	if err := json.Unmarshal([]byte(`{"tools":[],"revision":"legacy"}`), &reply); err != nil || reply.CatalogDigest != "" || reply.Revision != "legacy" {
		t.Fatalf("legacy reply: %+v (%v)", reply, err)
	}
	if err := json.Unmarshal([]byte(`{"catalog_digest":"current"}`), &reply); err != nil || reply.CatalogDigest != "current" {
		t.Fatal("digest missing")
	}
}

// Managers and nodes from before the idle send check (#40169) neither read nor send its mark.
func TestIdleSendCheckCompatibility(t *testing.T) {
	check := MCPToolsQuery{SessionID: "session", Assistant: true, WithVisibility: true, CatalogOnly: true}
	unmarked, err := json.Marshal(check)
	if err != nil || strings.Contains(string(unmarked), "idle_send_check") {
		t.Fatalf("an unmarked check changed: %s (%v)", unmarked, err)
	}
	var query MCPToolsQuery
	if err := json.Unmarshal(unmarked, &query); err != nil || query.IdleSendCheck {
		t.Fatalf("an older node's check reads as marked: %+v (%v)", query, err)
	}

	check.IdleSendCheck = true
	marked, err := json.Marshal(check)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(marked, &query); err != nil || !query.IdleSendCheck {
		t.Fatalf("the mark is lost on the wire: %s (%v)", marked, err)
	}
	// An older manager reads the same check without the mark it does not know.
	var want, got map[string]any
	if err := errors.Join(json.Unmarshal(unmarked, &want), json.Unmarshal(marked, &got)); err != nil || got["idle_send_check"] != true {
		t.Fatalf("marked check: %s (%v)", marked, err)
	}
	if delete(got, "idle_send_check"); !reflect.DeepEqual(got, want) {
		t.Fatalf("besides the mark, the check reads %v, want %v", got, want)
	}
}
