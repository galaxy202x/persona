package outboundonce

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClassifyTool(t *testing.T) {
	cases := map[string]ActionClass{
		"task_create":               ClassInternalTaskCreate(),
		"todo_create":               ClassInternalTaskCreate(),
		"task_update":               ClassInternalTaskWrite(),
		"task_gates":                ClassInternalTaskWrite(),
		"task_links":                ClassInternalTaskWrite(),
		"task_decisions":            ClassInternalTaskWrite(),
		"task_external_run":         ClassInternalTaskWrite(),
		"todo_update":               ClassInternalTaskWrite(),
		"todo_complete":             ClassInternalTaskWrite(),
		"todo_reopen":               ClassInternalTaskWrite(),
		"task_complete":             ClassInternalTaskWrite(),
		"task_reopen":               ClassInternalTaskWrite(),
		"todo_workspace":            ClassInternalTaskWrite(),
		"todo_repositories_set":     ClassInternalTaskWrite(),
		"todo_repository_links_set": ClassInternalTaskWrite(),
		"todo_repository_links_add": ClassInternalTaskWrite(),
		"agent_start":               ClassSameOwnerAgent(),
		"a2a_send":                  ClassSameOwnerAgent(),
		"agent_send":                ClassCrossBoundary(),
		"agent_interrupt":           ClassCrossBoundary(),
		"agent_modes":               ClassCrossBoundary(),
		"agent_switch":              ClassCrossBoundary(),
		"agents_switch":             ClassCrossBoundary(),
		"conversation_send":         ClassCrossBoundary(),
		"conversation_rename":       ClassCrossBoundary(),
		"conversation_archive":      ClassCrossBoundary(),
		"conversation_unarchive":    ClassCrossBoundary(),
		"conversation_tags_set":     ClassCrossBoundary(),
		"conversations_switch":      ClassCrossBoundary(),
		"schedule_routine":          ClassCrossBoundary(),
		"cancel_followup":           ClassCrossBoundary(),
		"page":                      ClassCrossBoundary(),
		"web_publish":               ClassCrossBoundary(),
		"message_send":              ClassCrossBoundary(),
	}
	for tool, want := range cases {
		if got := ClassifyTool(tool); got != want {
			t.Errorf("ClassifyTool(%q) = %v, want %v", tool, got, want)
		}
	}
}

func TestTaskIDFromArgs(t *testing.T) {
	if got := TaskIDFromArgs(json.RawMessage(`{"id":" todo_1 "}`)); got != "todo_1" {
		t.Fatalf("TaskIDFromArgs(id) = %q", got)
	}
	if got := TaskIDFromArgs(json.RawMessage(`{"todo_id":"todo_2"}`)); got != "todo_2" {
		t.Fatalf("TaskIDFromArgs(todo_id) = %q", got)
	}
	if got := TaskIDFromArgs(json.RawMessage(`not-json`)); got != "" {
		t.Fatalf("TaskIDFromArgs(bad) = %q", got)
	}
}

func TestTaskWriteStaysInternal(t *testing.T) {
	if !TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Check logs"}`), "conv-1") {
		t.Fatal("plain todo_create should stay internal")
	}
	if !TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Own dir","direction_id":"conv-1","conversation_id":"conv-1"}`), "conv-1") {
		t.Fatal("self-scoped todo_create should stay internal")
	}
	if TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Topic","topic_message_id":"om_123"}`), "conv-1") {
		t.Fatal("Lark topic todo_create must not stay internal")
	}
	if TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Other dir","direction_id":"lead-2"}`), "conv-1") {
		t.Fatal("cross-direction todo_create must not stay internal")
	}
	if TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Other conv","conversation_id":"conv-2"}`), "conv-1") {
		t.Fatal("cross-conversation todo_create must not stay internal")
	}
	if TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Auto","audience":"autonomous"}`), "conv-1") {
		t.Fatal("todo_create with explicit audience must not stay internal")
	}
	if TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Piece","part_of":"todo_parent"}`), "conv-1") {
		t.Fatal("todo_create with non-empty part_of must not stay internal")
	}
	if !TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Clear","part_of":null,"audience":""}`), "conv-1") {
		t.Fatal("todo_create with null part_of and empty audience should stay internal")
	}
	if TaskWriteStaysInternal("todo_create", json.RawMessage(`{"title":"Bad","part_of":123}`), "conv-1") {
		t.Fatal("non-string part_of must fail closed")
	}
	if !TaskWriteStaysInternal("todo_update", json.RawMessage(`{"id":"todo_1","notes":"updated","direction_id":null,"part_of":""}`), "conv-1") {
		t.Fatal("normal todo_update with null direction_id and empty part_of should stay internal")
	}
	if TaskWriteStaysInternal("todo_update", json.RawMessage(`{"id":"todo_1","transfer_supervision":true}`), "conv-1") {
		t.Fatal("transfer_supervision must not stay internal")
	}
	if TaskWriteStaysInternal("todo_update", json.RawMessage(`{"id":"todo_1","direction_id":"lead-2"}`), "conv-1") {
		t.Fatal("reassigning direction_id to another supervisor must not stay internal")
	}
	if TaskWriteStaysInternal("todo_update", json.RawMessage(`{"id":"todo_1","audience":"autonomous"}`), "conv-1") {
		t.Fatal("todo_update with explicit audience must not stay internal")
	}
	if TaskWriteStaysInternal("todo_update", json.RawMessage(`{"id":"todo_1","part_of":"todo_parent"}`), "conv-1") {
		t.Fatal("todo_update attaching part_of must not stay internal")
	}
	if TaskWriteStaysInternal("todo_update", json.RawMessage(`{bad`), "conv-1") {
		t.Fatal("malformed todo_update JSON must fail closed")
	}
}

func TestTaskWriteTextAndNormalize(t *testing.T) {
	raw := json.RawMessage(`{"id":"todo_1","title":"Review release","notes":"Check budget limit","waiting_on":"CI","action":"update","link":{"url":"https://example.com/pr/1","title":"PR 1"}}`)
	got := TaskWriteText(raw)
	for _, want := range []string{"title: Review release", "notes: Check budget limit", "waiting_on: CI", "https://example.com/pr/1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("TaskWriteText = %q, missing %q", got, want)
		}
	}
	if strings.Contains(got, "todo_1") || strings.Contains(got, "action:") {
		t.Fatalf("TaskWriteText should skip metadata fields: %q", got)
	}
	if norm := NormalizeOutboundText("task_update", string(raw), raw); norm != got {
		t.Fatalf("NormalizeOutboundText(task_update) = %q, want %q", norm, got)
	}
	if norm := NormalizeOutboundText("todo_update", "", raw); norm != got {
		t.Fatalf("NormalizeOutboundText(todo_update empty) = %q, want %q", norm, got)
	}
	createRaw := json.RawMessage(`{"title":"Topic item","notes":"Passport TEST-0001","topic_message_id":"om_1"}`)
	if norm := NormalizeOutboundText("todo_create", "", createRaw); !strings.Contains(norm, "title: Topic item") || !strings.Contains(norm, "notes: Passport TEST-0001") || strings.Contains(norm, "om_1") {
		t.Fatalf("NormalizeOutboundText(todo_create empty) = %q", norm)
	}
	if norm := NormalizeOutboundText("task_create", "", createRaw); !strings.Contains(norm, "notes: Passport TEST-0001") {
		t.Fatalf("NormalizeOutboundText(task_create empty) = %q", norm)
	}
	transferOnly := json.RawMessage(`{"id":"todo_1","transfer_supervision":true}`)
	if gotTransfer := TaskWriteText(transferOnly); gotTransfer != "transfer_supervision: true" {
		t.Fatalf("TaskWriteText(transfer_supervision only) = %q, want transfer_supervision: true", gotTransfer)
	}
	if norm := NormalizeOutboundText("agent_send", "raw agent text", raw); norm != "raw agent text" {
		t.Fatalf("NormalizeOutboundText(agent_send) mutated text: %q", norm)
	}
}
