package uiplacementscatalog

import "github.com/nwverse/persona/server/internal/assistantwire"

// WebTemplate returns what a built-in Web template sets on top of the released Web values. Standard is those released
// values, so its sheet is empty. Compact names only the leaves where it differs from Standard.
func (ReleasedSource) WebTemplate(template assistantwire.UIPlacementTemplate) []assistantwire.UIPlacementBucket {
	if template != assistantwire.UIPlacementTemplateCompact {
		return nil
	}
	wide, phone := assistantwire.UIPlacementScope("web:regular"), assistantwire.UIPlacementScope("web:compact")
	header := hiddenEntries("core/conversation.review-changes", "core/conversation.move-direction",
		"core/conversation.mute", "core/conversation.delete")
	header = append(header, assistantwire.UIPlacementEntry{ID: ConversationLocate, Visibility: more})
	// The phone width already keeps these header and menu entries as they are in Standard.
	return append(append(compactSheet(wide),
		assistantwire.UIPlacementBucket{Scope: wide, RegionID: ConversationHeader, Entries: header},
		assistantwire.UIPlacementBucket{Scope: wide, RegionID: MessageFooter, Entries: hiddenEntries("core/message.use-as-context")},
		assistantwire.UIPlacementBucket{Scope: wide, RegionID: "core/navigation.sidebar-conversation-menu", Entries: hiddenEntries(
			"core/navigation.conversation-compact", "core/navigation.conversation-clear", "core/navigation.conversation-new-main")},
	), compactSheet(phone)...)
}

// compactSheet is the part of Compact both Web widths share.
func compactSheet(scope assistantwire.UIPlacementScope) []assistantwire.UIPlacementBucket {
	return []assistantwire.UIPlacementBucket{
		{Scope: scope, RegionID: "core/navigation.sidebar-header", Entries: hiddenEntries("core/navigation.open-split")},
		{
			Scope: scope, RegionID: "core/navigation.sidebar-conversations", Limit: limitPtr(3), Variant: "compact",
			Entries: hiddenEntries("core/navigation.conversation-hover-card", "core/navigation.conversation-direction-details",
				"core/navigation.conversation-row-todo-tag", "core/navigation.conversation-row-secondary-hints"),
		},
		{Scope: scope, RegionID: "core/navigation.sidebar-agents", Entries: hiddenEntries(
			"core/navigation.sidebar-agents-counts", "core/navigation.sidebar-terminal")},
		{Scope: scope, RegionID: "core/navigation.sidebar-footer", Entries: []assistantwire.UIPlacementEntry{
			{ID: "core/navigation.sidebar-usage", Variant: "icon"}}},
		{Scope: scope, RegionID: "core/conversation.chrome", Entries: hiddenEntries(
			"core/conversation.relation-bar", "core/conversation.topics-bar", "core/conversation.goal-bar")},
		{Scope: scope, RegionID: "core/conversation.task-tray", Entries: hiddenEntries("core/conversation.task-tray-review")},
		{Scope: scope, RegionID: MessageProcessBlocks, Entries: hiddenEntries("core/message.thinking-block")},
		{Scope: scope, RegionID: "core/message.selection-toolbar", Entries: hiddenEntries("core/message.selection-share")},
		{Scope: scope, RegionID: "core/composer.actions", Entries: []assistantwire.UIPlacementEntry{
			{ID: "core/composer.permission-mode", Variant: "compact"}}},
	}
}

func hiddenEntries(ids ...assistantwire.UIPlacementID) []assistantwire.UIPlacementEntry {
	entries := make([]assistantwire.UIPlacementEntry, 0, len(ids))
	for _, id := range ids {
		entries = append(entries, assistantwire.UIPlacementEntry{ID: id, Visibility: hidden})
	}
	return entries
}
