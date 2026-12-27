package outboundonce

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// ActionClass categorizes an outbound-confirmation entry point by whether it writes the owner's own
// internal task/to-do state, hands off to a same-owner agent process, or crosses an external boundary.
type ActionClass struct{ kind uint8 }

func ClassCrossBoundary() ActionClass      { return ActionClass{kind: 0} }
func ClassInternalTaskCreate() ActionClass { return ActionClass{kind: 1} }
func ClassInternalTaskWrite() ActionClass  { return ActionClass{kind: 2} }
func ClassSameOwnerAgent() ActionClass     { return ActionClass{kind: 3} }

// ClassifyTool maps every confirmOutbound tool name into its unified boundary class.
func ClassifyTool(tool string) ActionClass {
	switch tool {
	case "task_create", "todo_create":
		return ClassInternalTaskCreate()
	case "task_update", "task_gates", "task_links", "task_decisions", "task_external_run",
		"todo_update", "todo_complete", "todo_reopen", "task_complete", "task_reopen",
		"todo_workspace", "todo_repositories_set", "todo_repository_links_set", "todo_repository_links_add":
		return ClassInternalTaskWrite()
	case "agent_start", "a2a_send":
		return ClassSameOwnerAgent()
	default:
		return ClassCrossBoundary()
	}
}

// TaskIDFromArgs extracts the target task/to-do identifier ("id" or "todo_id") from tool arguments.
func TaskIDFromArgs(input json.RawMessage) string {
	if len(bytes.TrimSpace(input)) == 0 {
		return ""
	}
	var raw struct {
		ID     string `json:"id"`
		TodoID string `json:"todo_id"`
	}
	if err := json.Unmarshal(input, &raw); err != nil {
		return ""
	}
	return strings.TrimSpace(cmp.Or(raw.ID, raw.TodoID))
}

// TaskWriteStaysInternal reports whether a task/to-do create or update payload stays within self's own
// supervision scope instead of binding an external topic, external audience, parent hierarchy, or
// transferring/assigning to another conversation.
func TaskWriteStaysInternal(tool string, input json.RawMessage, self string) bool {
	if len(bytes.TrimSpace(input)) == 0 {
		return true
	}
	switch tool {
	case "todo_create":
		var in struct {
			TopicMessageID json.RawMessage `json:"topic_message_id"`
			DirectionID    json.RawMessage `json:"direction_id"`
			ConversationID json.RawMessage `json:"conversation_id"`
			Audience       json.RawMessage `json:"audience"`
			PartOf         json.RawMessage `json:"part_of"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return false
		}
		if hasNonEmptyStringField(in.TopicMessageID) || hasNonEmptyStringField(in.Audience) || hasNonEmptyStringField(in.PartOf) {
			return false
		}
		if assignedToOther(in.DirectionID, self) || assignedToOther(in.ConversationID, self) {
			return false
		}
	case "todo_update":
		var in struct {
			TransferSupervision bool            `json:"transfer_supervision"`
			DirectionID         json.RawMessage `json:"direction_id"`
			ConversationID      json.RawMessage `json:"conversation_id"`
			Audience            json.RawMessage `json:"audience"`
			PartOf              json.RawMessage `json:"part_of"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return false
		}
		if in.TransferSupervision || hasNonEmptyStringField(in.Audience) || hasNonEmptyStringField(in.PartOf) {
			return false
		}
		if assignedToOther(in.DirectionID, self) || assignedToOther(in.ConversationID, self) {
			return false
		}
	}
	return true
}

func hasNonEmptyStringField(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return true // fail closed on non-string field
	}
	return strings.TrimSpace(value) != ""
}

func assignedToOther(raw json.RawMessage, self string) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var target string
	if err := json.Unmarshal(trimmed, &target); err != nil {
		return true // fail closed on non-string assignment field
	}
	target = strings.TrimSpace(target)
	return target != "" && target != self
}

var taskTextOrderedFields = []string{
	"title", "notes", "waiting_on", "question", "choice", "reason",
	"target", "condition", "url", "project", "priority", "direction_id", "conversation_id",
}

var taskTextMetadataFields = map[string]bool{
	"id": true, "todo_id": true, "action": true, "expected_revision": true,
	"expected_catalog_revision": true, "expected_updated_at": true, "gate_id": true,
	"operation_id": true, "kind": true, "waiting_kind": true, "item_type": true,
	"audience": true, "transfer_supervision": true, "topic_message_id": true, "all": true,
	"force": true, "delete_branch": true, "repo_id": true, "machine_id": true,
	"layout": true, "role": true,
}

// TaskWriteText extracts human-readable user-authored content fields from task/to-do tool JSON
// arguments so privacy screening and confirmation cards inspect readable changes instead of raw JSON.
func TaskWriteText(input json.RawMessage) string {
	trimmed := bytes.TrimSpace(input)
	if len(trimmed) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return string(trimmed)
	}
	var lines []string
	seen := map[string]bool{}
	appendField := func(k string, v any) {
		seen[k] = true
		if s := extractReadableValue(v); s != "" {
			lines = append(lines, k+": "+s)
		}
	}
	for _, k := range taskTextOrderedFields {
		if v, ok := obj[k]; ok {
			appendField(k, v)
		}
	}
	for _, k := range []string{"link", "run", "links", "urls", "repositories"} {
		if v, ok := obj[k]; ok {
			appendField(k, v)
		}
	}
	if v, ok := obj["transfer_supervision"]; ok {
		seen["transfer_supervision"] = true
		if b, ok := v.(bool); ok && b {
			lines = append(lines, "transfer_supervision: true")
		}
	}
	var extra []string
	for k := range obj {
		if !seen[k] && !taskTextMetadataFields[k] {
			extra = append(extra, k)
		}
	}
	slices.Sort(extra)
	for _, k := range extra {
		appendField(k, obj[k])
	}
	return strings.Join(lines, "\n")
}

func extractReadableValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case []any:
		var parts []string
		for _, item := range x {
			if s := extractReadableValue(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "; ")
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			if !taskTextMetadataFields[k] {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		var parts []string
		for _, k := range keys {
			if s := extractReadableValue(x[k]); s != "" {
				parts = append(parts, k+"="+s)
			}
		}
		return strings.Join(parts, ", ")
	case bool:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

// NormalizeOutboundText converts raw JSON task create/write payloads (or empty todo_create/todo_update text)
// into readable extracted field text while leaving non-task outbound text untouched.
func NormalizeOutboundText(tool, text string, input json.RawMessage) string {
	cls := ClassifyTool(tool)
	if cls != ClassInternalTaskCreate() && cls != ClassInternalTaskWrite() {
		return text
	}
	trimmedText := strings.TrimSpace(text)
	trimmedInput := strings.TrimSpace(string(input))
	if trimmedText == "" || trimmedText == trimmedInput {
		if extracted := TaskWriteText(input); extracted != "" {
			return extracted
		}
	}
	return text
}

// inside says whether h stays strictly inside the caller's privacy boundary, by the class of its tool: the owner's own
// to-dos and Agents, or else the custody of the caller. Categories a conversation gathered in a space that does not
// keep its work never force a confirmation for verified internal task writes or hand-offs to the owner's own Agents;
// spaces that do, unknown spaces, guests, outward readers, private turns and another manager's targets stay gated.
func (g *Gate) inside(ctx context.Context, h handoff, space string, known bool) bool {
	ownWrite := h.targetSession == "" && (h.targetMachine == "" || h.targetMachine == h.machine)
	switch ClassifyTool(h.tool) {
	case ClassInternalTaskCreate():
		if ownWrite && TaskWriteStaysInternal(h.tool, h.input, h.self) {
			if _, ok := g.taskCaller(ctx, h.machine, h.self, space, known); ok {
				return true
			}
		}
	case ClassInternalTaskWrite():
		if ownWrite && TaskWriteStaysInternal(h.tool, h.input, h.self) {
			if home, ok := g.taskCaller(ctx, h.machine, h.self, space, known); ok && g.ownTask(ctx, home, h.self, TaskIDFromArgs(h.input)) {
				return true
			}
		}
	case ClassSameOwnerAgent():
		if h.tool == "agent_start" && h.targetMachine != "" && h.targetSession == "" && known && g.onOwnMachine(ctx, g.sessions.Canonical(h.targetMachine)) {
			if _, ok := g.taskCaller(ctx, h.machine, h.self, space, known); ok {
				return true
			}
		}
		if h.tool == "a2a_send" && h.targetMachine != "" && h.targetSession != "" && !h.newDescendant &&
			g.WorkspaceSend(ctx, h.machine, h.self, h.targetMachine, h.targetSession) {
			return true
		}
	}
	return g.custody.Inside(ctx, h.machine, h.self, h.targetMachine, h.targetSession, h.newDescendant, h.tool)
}
