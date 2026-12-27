package tonecards

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ConversationTitleLookup reads a connector's display title for a verified conversation reference.
type ConversationTitleLookup func(context.Context, string, string) string

// ResolveConversationTitle returns the title the owner's app uses for ref. A stored session title wins, then a stored
// session without a title gets the generic unnamed-chat label, then a connector title is used only when it is a real
// display name rather than the raw reference. Unknown references fail closed with no title.
func ResolveConversationTitle(ctx context.Context, ref assistantwire.ToneConversation, storedTitle string, hasStoredSession bool, lookup ConversationTitleLookup, unnamed string) (string, bool) {
	if ref == "" {
		return "", false
	}
	if title := strings.TrimSpace(storedTitle); title != "" {
		return title, true
	}
	if hasStoredSession {
		return unnamed, true
	}
	channel, target, ok := strings.Cut(string(ref), ":")
	if !ok || channel == "" || target == "" || lookup == nil {
		return "", false
	}
	title := outboundtext.SanitizeDisplay(lookup(ctx, channel, target), outboundtext.MaxChatTitleRunes)
	if title == "" || strings.EqualFold(title, target) {
		return "", false
	}
	return title, true
}
