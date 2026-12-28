package outboundonce

import (
	"encoding/json"
	"fmt"
	"testing"

	"pgregory.net/rapid"
)

func TestTaskBoundaryRejectsTaskToolCrossScopeAndAmbiguousKeys(t *testing.T) {
	t.Run("TaskIDFromArgs fails closed on case-variant, duplicate, and conflicting IDs", func(t *testing.T) {
		badArgs := []struct {
			name string
			raw  string
		}{
			{
				name: "task_update FoldIDAlias key-reordering bypass payload",
				raw:  `{"id":"theirs","ID":"mine","todo_id":"theirs","notes":"Passport TEST-0001"}`,
			},
			{
				name: "conflicting id and todo_id",
				raw:  `{"id":"mine","todo_id":"theirs"}`,
			},
			{
				name: "empty id with todo_id",
				raw:  `{"id":"","todo_id":"mine"}`,
			},
			{
				name: "null id with todo_id",
				raw:  `{"id":null,"todo_id":"mine"}`,
			},
			{
				name: "duplicate exact id key",
				raw:  `{"id":"theirs","id":"mine"}`,
			},
			{
				name: "duplicate exact todo_id key",
				raw:  `{"todo_id":"theirs","todo_id":"mine"}`,
			},
			{
				name: "case-variant ID key alone",
				raw:  `{"ID":"mine"}`,
			},
			{
				name: "case-variant TODO_ID key alone",
				raw:  `{"TODO_ID":"mine"}`,
			},
			{
				name: "trailing JSON after object",
				raw:  `{"id":"mine"}{"id":"theirs"}`,
			},
		}
		for _, tc := range badArgs {
			t.Run(tc.name, func(t *testing.T) {
				if got := TaskIDFromArgs(json.RawMessage(tc.raw)); got != "" {
					t.Errorf("TaskIDFromArgs(%s) = %q, want empty (fail closed)", tc.raw, got)
				}
				w := newWorld()
				if w.goes(t.Context(), "home", "main", "", "", "task_update", tc.raw) {
					t.Errorf("Gate allowed task_update without confirmation for ambiguous ID payload %s", tc.raw)
				}
				if len(w.cards) != 1 {
					t.Errorf("Gate cards = %d, want 1 confirmation card for %s", len(w.cards), tc.raw)
				}
			})
		}

		// Valid matching alias pair stays allowed.
		validBoth := `{"id":"mine","todo_id":" mine ","notes":"ok"}`
		if got := TaskIDFromArgs(json.RawMessage(validBoth)); got != "mine" {
			t.Fatalf("TaskIDFromArgs(%s) = %q, want mine", validBoth, got)
		}
		w := newWorld()
		if !w.goes(t.Context(), "home", "main", "", "", "task_update", validBoth) {
			t.Fatalf("Gate refused valid matching id/todo_id task_update")
		}
	})

	t.Run("TaskWriteStaysInternal enforces cross-boundary checks on task_create and task_update", func(t *testing.T) {
		rejectCases := []struct {
			name string
			tool string
			raw  string
		}{
			{"task_create topic_message_id", "task_create", `{"title":"x","topic_message_id":"om_1"}`},
			{"task_create cross-direction", "task_create", `{"title":"x","direction_id":"lead"}`},
			{"task_create cross-conversation", "task_create", `{"title":"x","conversation_id":"lead"}`},
			{"task_create explicit audience", "task_create", `{"title":"x","audience":"autonomous"}`},
			{"task_create part_of", "task_create", `{"title":"x","part_of":"todo_parent"}`},
			{"task_create transfer_supervision", "task_create", `{"title":"x","transfer_supervision":true}`},
			{"task_create malformed JSON", "task_create", `{bad`},
			{"task_update transfer_supervision", "task_update", `{"id":"mine","transfer_supervision":true}`},
			{"task_update cross-direction", "task_update", `{"id":"mine","direction_id":"lead"}`},
			{"task_update cross-conversation", "task_update", `{"id":"mine","conversation_id":"lead"}`},
			{"task_update explicit audience", "task_update", `{"id":"mine","audience":"autonomous"}`},
			{"task_update part_of", "task_update", `{"id":"mine","part_of":"todo_parent"}`},
			{"task_update topic_message_id", "task_update", `{"id":"mine","topic_message_id":"om_1"}`},
			{"task_update malformed JSON", "task_update", `{bad`},
			// Case-variant and duplicate cross-boundary keys on both tool names.
			{"todo_create case-variant DIRECTION_ID", "todo_create", `{"title":"x","direction_id":"lead","DIRECTION_ID":"main"}`},
			{"todo_create duplicate direction_id", "todo_create", `{"title":"x","direction_id":"lead","direction_id":"main"}`},
			{"todo_create case-variant TOPIC_MESSAGE_ID", "todo_create", `{"title":"x","TOPIC_MESSAGE_ID":"om_1"}`},
			{"todo_update case-variant TRANSFER_SUPERVISION", "todo_update", `{"id":"mine","transfer_supervision":true,"TRANSFER_SUPERVISION":false}`},
			{"todo_update duplicate transfer_supervision", "todo_update", `{"id":"mine","transfer_supervision":true,"transfer_supervision":false}`},
			{"todo_update case-variant Audience", "todo_update", `{"id":"mine","Audience":"autonomous"}`},
			{"todo_update case-variant Part_Of", "todo_update", `{"id":"mine","Part_Of":"todo_parent"}`},
			{"todo_update non-boolean transfer_supervision", "todo_update", `{"id":"mine","transfer_supervision":"false"}`},
		}

		for _, tc := range rejectCases {
			t.Run(tc.name, func(t *testing.T) {
				if TaskWriteStaysInternal(tc.tool, json.RawMessage(tc.raw), "main") {
					t.Errorf("TaskWriteStaysInternal(%q, %s, main) = true, want false", tc.tool, tc.raw)
				}
				w := newWorld()
				if w.goes(t.Context(), "home", "main", "", "", tc.tool, tc.raw) {
					t.Errorf("Gate allowed %q without confirmation for %s", tc.tool, tc.raw)
				}
				if len(w.cards) != 1 {
					t.Errorf("Gate cards = %d, want 1 confirmation card for %q %s", len(w.cards), tc.tool, tc.raw)
				}
			})
		}

		// Self-scoped task_create and task_update payloads remain internal.
		allowCases := []struct {
			tool string
			raw  string
		}{
			{"task_create", `{"title":"x","notes":"ok"}`},
			{"task_create", `{"title":"x","direction_id":"main","conversation_id":"main","audience":"","part_of":null}`},
			{"task_update", `{"id":"mine","notes":"ok","transfer_supervision":false}`},
			{"todo_create", `{"title":"x","direction_id":"main","conversation_id":"main"}`},
			{"todo_update", `{"id":"mine","notes":"ok","direction_id":null,"transfer_supervision":false}`},
		}
		for _, tc := range allowCases {
			if !TaskWriteStaysInternal(tc.tool, json.RawMessage(tc.raw), "main") {
				t.Errorf("TaskWriteStaysInternal(%q, %s, main) = false, want true", tc.tool, tc.raw)
			}
			w := newWorld()
			if !w.goes(t.Context(), "home", "main", "", "", tc.tool, tc.raw) {
				t.Errorf("Gate unexpectedly required confirmation for self-scoped %q %s", tc.tool, tc.raw)
			}
		}
	})
}

func drawCaseMutatedKey(rt *rapid.T, label, key string) string {
	var alpha []int
	for i := 0; i < len(key); i++ {
		if key[i] >= 'a' && key[i] <= 'z' {
			alpha = append(alpha, i)
		}
	}
	mask := rapid.IntRange(1, (1<<len(alpha))-1).Draw(rt, label)
	b := []byte(key)
	for bit, idx := range alpha {
		if mask&(1<<bit) != 0 {
			b[idx] -= 'a' - 'A'
		}
	}
	return string(b)
}

func TestTaskBoundaryStrictInvariantsRapid(t *testing.T) {
	createTools := []string{"task_create", "todo_create"}
	updateTools := []string{"task_update", "todo_update"}
	allTools := []string{"task_create", "todo_create", "task_update", "todo_update"}
	crossStringFields := []string{"topic_message_id", "direction_id", "conversation_id", "audience", "part_of"}

	rapid.Check(t, func(rt *rapid.T) {
		switch rapid.IntRange(0, 3).Draw(rt, "mode") {
		case 0:
			// Any case-variant of "id" or "todo_id" causes TaskIDFromArgs to fail closed.
			baseKey := []string{"id", "todo_id"}[rapid.IntRange(0, 1).Draw(rt, "base_id_key")]
			variant := drawCaseMutatedKey(rt, "id_variant", baseKey)
			raw := fmt.Sprintf(`{"id":"theirs",%q:"mine","todo_id":"theirs"}`, variant)
			if got := TaskIDFromArgs(json.RawMessage(raw)); got != "" {
				rt.Fatalf("TaskIDFromArgs(%s) = %q, want empty", raw, got)
			}

		case 1:
			// Conflicting id and todo_id values always fail closed.
			a := rapid.StringMatching(`[a-z0-9_-]{1,10}`).Draw(rt, "id_a")
			b := rapid.StringMatching(`[a-z0-9_-]{1,10}`).Draw(rt, "id_b")
			raw := fmt.Sprintf(`{"id":%q,"todo_id":%q}`, a, b)
			got := TaskIDFromArgs(json.RawMessage(raw))
			if a == b {
				if got != a {
					rt.Fatalf("matching id/todo_id %s -> %q, want %q", raw, got, a)
				}
			} else if got != "" {
				rt.Fatalf("conflicting id/todo_id %s -> %q, want empty", raw, got)
			}

		case 2:
			// task_create/todo_create and task_update/todo_update must enforce identical boundary decisions
			// on every cross-boundary field, including case-variant keys.
			field := crossStringFields[rapid.IntRange(0, len(crossStringFields)-1).Draw(rt, "field")]
			useVariant := rapid.Bool().Draw(rt, "variant")
			key := field
			if useVariant {
				key = drawCaseMutatedKey(rt, "field_variant", field)
			}
			val := rapid.StringMatching(`[a-z0-9_-]{1,8}`).Draw(rt, "val")
			if val == "main" {
				val = "other"
			}
			raw := fmt.Sprintf(`{"id":"mine","title":"x",%q:%q}`, key, val)
			for _, tool := range allTools {
				if TaskWriteStaysInternal(tool, json.RawMessage(raw), "main") {
					rt.Fatalf("TaskWriteStaysInternal(%q, %s, main) = true, want false", tool, raw)
				}
			}

		default:
			// Benign self-scoped payloads remain internal across both canonical and legacy tool names.
			title := rapid.StringMatching(`[a-zA-Z0-9 _-]{1,16}`).Draw(rt, "title")
			createRaw := fmt.Sprintf(`{"title":%q,"direction_id":"main","conversation_id":"main"}`, title)
			for _, tool := range createTools {
				if !TaskWriteStaysInternal(tool, json.RawMessage(createRaw), "main") {
					rt.Fatalf("benign %s rejected: %s", tool, createRaw)
				}
			}
			updateRaw := fmt.Sprintf(`{"id":"mine","notes":%q,"transfer_supervision":false}`, title)
			for _, tool := range updateTools {
				if !TaskWriteStaysInternal(tool, json.RawMessage(updateRaw), "main") {
					rt.Fatalf("benign %s rejected: %s", tool, updateRaw)
				}
			}
		}
	})
}
