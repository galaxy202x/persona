package codexresume

import (
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ResolveItem resolves a target_item_id from a Codex transcript File into the prompt text,
// 1-based reverse occurrence, and prompts_after count expected by PlanAssistantTarget.
func ResolveItem(f *transcript.File, targetItemID string) (prompt string, occurrence, promptsAfter int, canonicalID string, err error) {
	items, _, _ := f.Page(0, 1<<20)
	if len(items) == 0 {
		return "", 0, 0, "", rewindError(CodeMismatch, "The selected message was not found in the active conversation.")
	}
	compactSeq := f.LatestCompactSeq()
	linePrefix := func(id string) string {
		if i := strings.LastIndexByte(id, '#'); i > 0 {
			return id[:i]
		}
		return id
	}
	wantPrefix := linePrefix(targetItemID)

	type lineGroup struct {
		prefix  string
		firstID string
		seq     int
		items   []proto.Item
	}
	var groups []lineGroup
	byPrefix := map[string]int{}
	for _, it := range items {
		pref := linePrefix(it.ID)
		if idx, ok := byPrefix[pref]; ok {
			groups[idx].items = append(groups[idx].items, it)
			continue
		}
		byPrefix[pref] = len(groups)
		groups = append(groups, lineGroup{prefix: pref, firstID: it.ID, seq: it.Seq, items: []proto.Item{it}})
	}

	type codexInput struct {
		prefix    string
		firstID   string
		seq       int
		raw       string
		matchText bool
	}
	authoredText := func(list []proto.Item) (string, bool) {
		var parts []string
		hasContent := false
		for _, it := range list {
			if it.Role != "user" || it.Queued || it.Wake || it.From != "" || it.Injected != nil || it.Source != nil {
				return "", false
			}
			switch it.Kind {
			case proto.KindText:
				if prompts.IsSuperviseRound(it.Text) {
					return "", false
				}
				if it.ClientMsgID == "" && prompts.ParseInjected(it.Text) != nil {
					return "", false
				}
				parts = append(parts, it.Text)
				hasContent = true
			case proto.KindImage:
				if it.ToolUseID != "" {
					return "", false
				}
				hasContent = true
			default:
				return "", false
			}
		}
		if !hasContent {
			return "", false
		}
		return strings.Join(parts, "\n"), true
	}
	// codexInputGroup matches every transcript group produced from a Codex UserMessage item that opened its turn (including
	// heartbeats, peer relays, wake notices, supervision rounds, and injected prompts) so occurrence and
	// promptsAfter stay aligned with Codex app-server's turn items in PlanAssistantTarget / PlanTarget.
	codexInputGroup := func(list []proto.Item) (string, bool, bool) {
		hasUserItem := false
		for _, it := range list {
			if it.Role == "user" && (it.Kind == proto.KindText || (it.Kind == proto.KindImage && it.ToolUseID == "")) {
				hasUserItem = true
				break
			}
		}
		var parts []string
		hasContent := false
		matchText := true
		for _, it := range list {
			switch {
			case it.Role == "user" && it.Queued:
				return "", false, false // it came into a running turn: no list has it (planTarget)
			case it.Role == "user" && it.Kind == proto.KindText:
				if it.From != "" || it.Source != nil {
					// Transcript parsing strips peer-relay and heartbeat envelopes that raw Codex turn items retain.
					matchText = false
				}
				parts = append(parts, it.Text)
				hasContent = true
			case it.Role == "user" && it.Kind == proto.KindImage && it.ToolUseID == "":
				hasContent = true
			case it.Role == "system" && it.Kind == proto.KindNotice && (it.Wake || hasUserItem):
				matchText = false
				hasContent = true
			default:
				return "", false, false
			}
		}
		if !hasContent {
			return "", false, false
		}
		return strings.Join(parts, "\n"), matchText, true
	}

	targetIdx, ok := byPrefix[wantPrefix]
	if !ok {
		return "", 0, 0, "", rewindError(CodeMismatch, "The selected message was not found in the active conversation.")
	}
	if _, authored := authoredText(groups[targetIdx].items); !authored {
		return "", 0, 0, "", rewindError(CodeUnsupported, "Only your own messages can be edited or rewound.")
	}
	if compactSeq > 0 && groups[targetIdx].seq < compactSeq {
		return "", 0, 0, "", rewindError(proto.CodeRewindBeforeCompact, "Messages before a context compaction cannot be rewound. You can branch to a new chat from there instead.")
	}

	var inputs []codexInput
	chosenPos := -1
	for i := range groups {
		raw, matchText, isInput := codexInputGroup(groups[i].items)
		if !isInput {
			continue
		}
		if i == targetIdx {
			chosenPos = len(inputs)
		}
		inputs = append(inputs, codexInput{
			prefix:    groups[i].prefix,
			firstID:   groups[i].firstID,
			seq:       groups[i].seq,
			raw:       raw,
			matchText: matchText,
		})
	}
	if chosenPos < 0 {
		return "", 0, 0, "", rewindError(CodeMismatch, "The selected message was not found in the active conversation.")
	}
	targetPrompt := withoutContext(inputs[chosenPos].raw)
	wantSquashed := squash(targetPrompt)
	occ := 0
	for i := len(inputs) - 1; i >= chosenPos; i-- {
		if inputs[i].matchText && squash(withoutContext(inputs[i].raw)) == wantSquashed {
			occ++
		}
	}
	return targetPrompt, occ, len(inputs) - 1 - chosenPos, inputs[chosenPos].firstID, nil
}

// PlanAssistantTarget is PlanTarget for a Persona conversation: a message also matches without the context blocks Persona
// puts before the user's words, and the prompt it answers has none.
func PlanAssistantTarget(turns []Turn, o Options) (int, string, error) {
	want := map[string]bool{squash(o.prompt): true, squash(withoutContext(o.prompt)): true}
	return planTarget(turns, o, func(text string) (string, bool) {
		clean := withoutContext(text)
		return clean, squash(text) == squash(o.prompt) || want[squash(clean)]
	})
}

// withoutContext is what the user wrote; a message of context blocks alone stays as it is.
func withoutContext(s string) string {
	if stripped := strings.TrimSpace(transcript.StripInjected(s)); stripped != "" {
		return stripped
	}
	return strings.TrimSpace(s)
}
