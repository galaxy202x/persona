package sessioncache

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

func TestRecentStartsLifecycleAndBounds(t *testing.T) {
	var book RecentStarts
	base := time.Date(2026, 12, 24, 12, 45, 0, 0, time.UTC)

	book.Record("devbox", proto.Session{
		SessionID: "conv-1",
		Assistant: true,
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Cwd:       "/home/user/.persona/assistant",
	}, base)

	got, ok := book.Lookup("devbox", "conv-1", base.Add(time.Minute))
	if !ok || got.MachineID != "devbox" || got.SessionID != "conv-1" || !got.Assistant {
		t.Fatalf("Lookup before expiry = (%+v, %v), want live assistant row", got, ok)
	}
	if _, ok := book.Lookup("other", "conv-1", base.Add(time.Minute)); ok {
		t.Fatal("Lookup on another machine must not match")
	}

	// Authoritative list arrival clears the fallback.
	book.ReconcileListed("devbox", []proto.Session{{SessionID: "conv-1", Status: proto.StatusIdle}})
	if _, ok := book.Lookup("devbox", "conv-1", base.Add(time.Minute)); ok {
		t.Fatal("ReconcileListed must clear listed session")
	}

	// Expiry evicts stale rows.
	book.Record("devbox", proto.Session{SessionID: "conv-2", Status: proto.StatusWorking}, base)
	if _, ok := book.Lookup("devbox", "conv-2", base.Add(RecentStartTTL)); ok {
		t.Fatal("Lookup at exact TTL expiry must return false")
	}

	// Deleted rows are never retained, and Forget clears existing ones.
	deleted := proto.Session{SessionID: "conv-del"}
	deleted.SetDeleted(true)
	book.Record("devbox", deleted, base)
	if _, ok := book.Lookup("devbox", "conv-del", base.Add(time.Second)); ok {
		t.Fatal("deleted row must not be recorded")
	}
	book.Record("devbox", proto.Session{SessionID: "conv-3"}, base)
	book.Forget("devbox", "conv-3")
	if _, ok := book.Lookup("devbox", "conv-3", base.Add(time.Second)); ok {
		t.Fatal("Forget must remove session")
	}

	// Capacity bound evicts oldest entry.
	for i := 0; i < recentStartCap+5; i++ {
		book.Record("devbox", proto.Session{SessionID: fmt.Sprintf("s-%03d", i)}, base.Add(time.Duration(i)*time.Millisecond))
	}
	if _, ok := book.Lookup("devbox", "s-000", base.Add(time.Second)); ok {
		t.Fatal("oldest entry should be evicted once cap is exceeded")
	}
	if _, ok := book.Lookup("devbox", fmt.Sprintf("s-%03d", recentStartCap+4), base.Add(time.Second)); !ok {
		t.Fatal("newest entry should remain retained within cap")
	}
}

func TestRecentStartsParseAndResolveExactBoundaries(t *testing.T) {
	var book RecentStarts
	now := time.Date(2026, 12, 24, 12, 45, 51, 0, time.UTC)

	conv := proto.Session{
		MachineID: "box",
		SessionID: "conv-new-1",
		Assistant: true,
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Cwd:       "/home/user/.persona/assistant",
		Launcher:  "claude",
		UpdatedAt: now,
	}
	raw, _ := json.Marshal(map[string]any{"session": conv})
	parsed, ok := ParseConversationStartReply("POST", "/api/v1/assistant/conversations", 200, raw)
	if !ok || parsed.SessionID != "conv-new-1" {
		t.Fatalf("ParseConversationStartReply = (%+v, %v)", parsed, ok)
	}
	if _, ok := ParseConversationStartReply("POST", "/api/v1/assistant/conversations", 500, raw); ok {
		t.Fatal("non-200 reply must not parse as recent start")
	}

	// Cross-manager recording is refused.
	book.RecordIfUnlisted("box-other", "m-other", "assistant", proto.Session{SessionID: "forged-1"}, now, false, false)
	if _, ok := book.Lookup("box-other", "forged-1", now.Add(time.Second)); ok {
		t.Fatal("cross-manager RecordIfUnlisted must be ignored")
	}

	book.RecordIfUnlisted("box", "assistant", "assistant", parsed, now, false, false)
	opts := sessionlist.Options{Machine: "box", ID: sessionlist.ListID("box", "conv-new-1"), Limit: 50}
	row, ok := book.ResolveExact(opts, "box", "assistant", "conv-new-1", now.Add(time.Second), nil, nil, nil)
	if !ok || row == nil {
		t.Fatal("ResolveExact should return newly started session before sessions.list")
	}

	// Manager filter mismatch is rejected.
	wrongMgr := opts
	wrongMgr.Manager = "m-other"
	if _, ok := book.ResolveExact(wrongMgr, "box", "assistant", "conv-new-1", now.Add(time.Second), nil, nil, nil); ok {
		t.Fatal("ResolveExact must reject wrong manager")
	}

	// Private space conversation is hidden when NoPrivate is set (extension callers).
	health := proto.Session{
		MachineID: "box",
		SessionID: "conv-health-1",
		Assistant: true,
		Space:     "health",
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Cwd:       "/home/user/.persona/health",
		UpdatedAt: now,
	}
	book.RecordIfUnlisted("box", "assistant", "assistant", health, now, false, false)
	extOpts := sessionlist.Options{Machine: "box", ID: sessionlist.ListID("box", "conv-health-1"), Limit: 50, NoPrivate: true}
	if _, ok := book.ResolveExact(extOpts, "box", "assistant", "conv-health-1", now.Add(time.Second), nil, nil, nil); ok {
		t.Fatal("ResolveExact must hide private space session when NoPrivate=true")
	}

	// Listed or deleted session returns false and clears fallback.
	if _, ok := book.ResolveExact(opts, "box", "assistant", "conv-new-1", now.Add(time.Second), nil, func() bool { return true }, nil); ok {
		t.Fatal("ResolveExact must yield when real list already has the session")
	}
	if _, still := book.Lookup("box", "conv-new-1", now.Add(time.Second)); still {
		t.Fatal("ResolveExact must clear fallback once listed")
	}
}

func TestInfoHiddenByDeletion(t *testing.T) {
	delAt := time.Date(2026, 12, 24, 12, 50, 0, 0, time.UTC)
	deleted := map[string]time.Time{"s-del": delAt}

	// Offline listed row with UpdatedAt <= delAt is hidden.
	offline := proto.Session{SessionID: "s-del", Status: proto.StatusOffline, UpdatedAt: delAt.Add(-time.Minute)}
	if !InfoHiddenByDeletion("s-del", offline, true, deleted) {
		t.Fatal("deleted offline session should be hidden from /info")
	}

	// Resumed/working session with same id is no longer hidden.
	resumed := proto.Session{SessionID: "s-del", Status: proto.StatusWorking, UpdatedAt: delAt.Add(time.Minute)}
	if InfoHiddenByDeletion("s-del", resumed, true, deleted) {
		t.Fatal("resumed working session must not be hidden from /info")
	}

	// Unlisted tombstoned session is hidden; unrelated unlisted session is not.
	if !InfoHiddenByDeletion("s-del", proto.Session{}, false, deleted) {
		t.Fatal("unlisted hub-deleted session should be hidden from /info")
	}
	if InfoHiddenByDeletion("s-live", proto.Session{}, false, deleted) {
		t.Fatal("unlisted non-deleted session must not be hidden from /info")
	}
}
