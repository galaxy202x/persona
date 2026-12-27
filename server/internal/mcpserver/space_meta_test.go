package mcpserver

import "testing"

func TestListResultMarksASpaceConversation(t *testing.T) {
	if _, ok := (toolSnapshot{}).listResult().(map[string]any)["_meta"]; ok {
		t.Fatal("a plain list carries no _meta")
	}
	meta, _ := (toolSnapshot{Space: true}).listResult().(map[string]any)["_meta"].(map[string]bool)
	if !meta["persona/space"] || meta["persona/toolBudgetApplied"] {
		t.Fatalf("_meta = %v", meta)
	}
}
