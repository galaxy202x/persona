package inboxreconcile

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestItemSessionOwnershipHandoffsAndAttachments(t *testing.T) {
	same := func(m string) bool { return m == "" || m == "box" }

	t.Run("open_pending_suggestion_handoff_is_active_not_detached", func(t *testing.T) {
		ho := []assistantwire.InboxHandoff{{MachineID: "box", SessionID: "s-draft", PendingSuggestion: true}}
		open, looking, failed, pending, old := ItemSessionOwnership(
			"item-1", true, false, "", "", "", false, false, false, "", "", "", ho, "s-draft", "item-1", same,
		)
		if open || looking || failed || !pending || old {
			t.Fatalf("got (%v,%v,%v,%v,%v), want (false,false,false,true,false)", open, looking, failed, pending, old)
		}
	})

	t.Run("resolved_handoff_or_closed_item_marks_detached", func(t *testing.T) {
		hoResolved := []assistantwire.InboxHandoff{{MachineID: "box", SessionID: "s-draft", PendingSuggestion: false}}
		_, _, _, pending, old := ItemSessionOwnership(
			"item-1", true, false, "", "", "", false, false, false, "", "", "", hoResolved, "s-draft", "item-1", same,
		)
		if pending || !old {
			t.Fatalf("resolved handoff got pending=%v old=%v, want (false, true)", pending, old)
		}
		hoPending := []assistantwire.InboxHandoff{{MachineID: "box", SessionID: "s-draft", PendingSuggestion: true}}
		_, _, _, pending, old = ItemSessionOwnership(
			"item-1", false, false, "", "", "", false, false, false, "", "", "", hoPending, "s-draft", "item-1", same,
		)
		if pending || !old {
			t.Fatalf("closed item handoff got pending=%v old=%v, want (false, true)", pending, old)
		}
	})

	t.Run("open_looking_agent_attached", func(t *testing.T) {
		open, looking, failed, pending, old := ItemSessionOwnership(
			"item-1", true, true, "s-1", "box", "running", false, false, true, "s-1", "box", "looking", nil, "s-1", "item-1", same,
		)
		if !open || !looking || failed || pending || old {
			t.Fatalf("got (%v,%v,%v,%v,%v), want (true,true,false,false,false)", open, looking, failed, pending, old)
		}
	})
}
