package fleetinventory_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRecentStartsMergeReconcileAndExpiry(t *testing.T) {
	var book fleetinventory.RecentStarts
	base := time.Date(2026, 12, 24, 12, 45, 0, 0, time.UTC)

	book.Record("devbox", proto.Session{
		SessionID: "conv-new",
		Assistant: true,
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		UpdatedAt: base,
	}, base)
	// Non-assistant rows are ignored.
	book.Record("devbox", proto.Session{
		SessionID: "agent-only",
		Assistant: false,
		Status:    proto.StatusWorking,
	}, base)

	// Missing from node list -> merged in.
	merged := book.Merge("devbox", []proto.Session{{SessionID: "existing", Assistant: true}}, base.Add(time.Second), nil)
	if len(merged) != 2 || merged[1].SessionID != "conv-new" || merged[1].MachineID != "devbox" {
		t.Fatalf("Merge while absent = %+v, want existing + conv-new", merged)
	}

	// Real node row arrives -> node row wins and fallback is cleared.
	realRow := proto.Session{SessionID: "conv-new", Assistant: true, Status: proto.StatusIdle, Title: "Real title"}
	merged = book.Merge("devbox", []proto.Session{realRow}, base.Add(2*time.Second), nil)
	if len(merged) != 1 || merged[0].Title != "Real title" || merged[0].Status != proto.StatusIdle {
		t.Fatalf("Merge once listed = %+v, want real node row only", merged)
	}
	// Subsequent empty list does not resurrect the already-reconciled entry.
	merged = book.Merge("devbox", nil, base.Add(3*time.Second), nil)
	if len(merged) != 0 {
		t.Fatalf("Merge after reconciliation = %+v, want empty", merged)
	}

	// Forget and expiry remove entries.
	book.Record("devbox", proto.Session{SessionID: "conv-forget", Assistant: true, UpdatedAt: base}, base)
	book.Forget("", "conv-forget")
	if got := book.Merge("devbox", nil, base.Add(time.Second), nil); len(got) != 0 {
		t.Fatalf("Merge after Forget = %+v, want empty", got)
	}

	book.Record("devbox", proto.Session{SessionID: "conv-expire", Assistant: true, UpdatedAt: base}, base)
	if got := book.Merge("devbox", nil, base.Add(fleetinventory.RecentStartTTL), nil); len(got) != 0 {
		t.Fatalf("Merge after TTL = %+v, want empty", got)
	}
}
