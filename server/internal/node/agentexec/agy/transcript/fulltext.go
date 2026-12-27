package transcript

import (
	"slices"

	agytext "github.com/nwverse/persona/server/internal/node/agentexec/agy/agyfulltext"
)

func agyTruncatedText(s *AgyStep, field string) (string, bool) {
	switch field {
	case "content":
		return s.Content(), true
	case "thinking":
		return s.Thinking(), true
	case "error":
		return s.Error(), true
	default:
		return "", false
	}
}

// setAgyTruncatedText writes one of the text fields that can hold restored full output.
func setAgyTruncatedText(s *AgyStep, field, value string) {
	switch field {
	case "content":
		s.SetContent(value)
	case "thinking":
		s.SetThinking(value)
	case "error":
		s.SetError(value)
	}
}

// NeedsFullText reports whether the compact record has a field the full export can restore.
func NeedsFullText(step AgyStep) bool {
	switch stepType(step.Type()) {
	case "USER_INPUT", "PLANNER_RESPONSE", "GENERIC", "ERROR_MESSAGE", "CHECKPOINT":
	default:
		return false
	}
	for _, field := range step.TruncatedFields() {
		if field == "tool_calls" && len(step.ToolCalls()) > 0 {
			return true
		}
		if text, ok := agyTruncatedText(&step, field); ok && (agytext.HasTruncation(text) || agytext.HasTailTruncation(text)) {
			return true
		}
	}
	return false
}

func agyTextCalls(calls []*AgyToolCall) []agytext.ToolCall {
	out := make([]agytext.ToolCall, len(calls))
	for i, c := range calls {
		if c != nil {
			out[i] = agytext.NewToolCall(c.Name(), c.Args())
		}
	}
	return out
}

// RestoreFullText restores matching fields and updates revision memos when provided.
// The compact export owns the sequence, identities, and branch. The full export
// can lag behind a rewind, so verify the record identity, both retained ends,
// and the omitted byte count before replacing text.
func RestoreFullText(steps, full []AgyStep, memos []AgyStepMemo) bool {
	restored := false
	for i, j := 0, 0; i < len(steps) && j < len(full); i++ {
		step := &steps[i]
		if !NeedsFullText(*step) {
			continue
		}
		for j < len(full) && full[j].Seq() < step.Seq() {
			j++
		}
		if j == len(full) {
			break
		}
		record := &full[j]
		if step.Seq() != record.Seq() || step.CreatedAt() == "" || step.CreatedAt() != record.CreatedAt() || stepType(step.Type()) != stepType(record.Type()) ||
			stepSource(step.Source()) != stepSource(record.Source()) || stepStatus(step.Status()) != stepStatus(record.Status()) || (step.ClientMsgID() != "" && record.ClientMsgID() != "" && step.ClientMsgID() != record.ClientMsgID()) {
			continue
		}
		count := len(step.TruncatedFields())
		step.SetTruncatedFields(slices.DeleteFunc(step.TruncatedFields(), func(field string) bool {
			if slices.Contains(record.TruncatedFields(), field) {
				return false
			}
			if field == "tool_calls" {
				if !agytext.MatchingFullToolCalls(agyTextCalls(step.ToolCalls()), agyTextCalls(record.ToolCalls())) {
					return false
				}
				step.SetToolCalls(slices.Clone(record.ToolCalls()))
				return true
			}
			preview, previewOK := agyTruncatedText(step, field)
			full, fullOK := agyTruncatedText(record, field)
			if !previewOK || !fullOK || !(agytext.MatchingFullText(preview, full) || agytext.MatchingTailTruncation(preview, full)) {
				return false
			}
			setAgyTruncatedText(step, field, full)
			return true
		}))
		if len(step.TruncatedFields()) < count {
			restored = true
			step.SetRendered(step.RenderedHash())
			if memos != nil {
				memos[i].SetRendered(step.Rendered())
			}
		}
	}
	return restored
}

// TruncatedTurnInput finds the input used by SummarizeTurn after input preparation.
// A non-explicit input resets the turn, while steering keeps the original prompt.
func TruncatedTurnInput(steps []AgyStep) int {
	for i := len(steps) - 1; i >= 0; i-- {
		step := &steps[i]
		if stepType(step.typ) != "USER_INPUT" {
			continue
		}
		if !ExplicitInput(*step) {
			break
		}
		if step.steered && !agytext.IsCompactCommand(userText(step.content)) {
			continue
		}
		if step.index != nil && slices.Contains(step.truncatedFields, "content") &&
			(agytext.HasTruncation(step.content) || agytext.HasTailTruncation(step.content)) {
			return i
		}
		break
	}
	return -1
}
