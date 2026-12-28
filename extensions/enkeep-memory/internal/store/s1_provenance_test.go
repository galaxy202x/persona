package store

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// M-1 (serve / LazyLedgers): writing a new agent session while SeenSessions
// is unloaded must NEVER shadow the historical quoteHints map.
func TestQuoteHintLazyLedgersPreservesHistoricalHintsAfterWrite(t *testing.T) {
	dir := t.TempDir()
	stStore, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const managedUID = "11111111-2222-3333-4444-555555555555"
	const humanUID = "66666666-7777-8888-9999-aaaaaaaaaaaa"
	stStore.S.SeenSessions = map[string]*SeenSession{
		"host-a/" + managedUID: {
			SessionClass:       entry.SessionDispatchedTask,
			ByPersona:          true,
			SessionClassReason: "by_persona",
		},
		"host-a/" + humanUID: {
			SessionClass:       entry.SessionDirectHuman,
			SessionClassReason: "legacy_personal_flow_space",
		},
	}
	if err := stStore.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := stStore.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	stStore.Close()

	serveStore, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions(LazyLedgers): %v", err)
	}
	defer serveStore.Close()

	if len(serveStore.S.SeenSessions) != 0 {
		t.Fatalf("expected SeenSessions unloaded under LazyLedgers, got %d", len(serveStore.S.SeenSessions))
	}
	if h := serveStore.S.QuoteHint("agents/host-a/" + managedUID); !h.ByPersona || h.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("pre-write QuoteHint(agents/managed) = %+v, want ByPersona+dispatched_task", h)
	}

	// Write a brand-new agent session into SeenSessions (len 0 -> 1).
	if serveStore.S.SeenSessions == nil {
		serveStore.S.SeenSessions = map[string]*SeenSession{}
	}
	serveStore.S.SeenSessions["host-a/other-spawn-1"] = &SeenSession{
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: "synthetic_origin",
	}

	// Historical managed sessions in quoteHints MUST still be visible for the same agent key.
	if h := serveStore.S.QuoteHint("agents/host-a/" + managedUID); !h.ByPersona || h.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("M-1: post-write QuoteHint(agents/managed) lost historical hint: %+v", h)
	}
	// Chat refs do not borrow a same-UUID agent session mark.
	if h := serveStore.S.QuoteHint("chats/persona-" + managedUID); h.SessionClass != "" || h.ByPersona {
		t.Fatalf("chat QuoteHint borrowed same-UUID agent mark: %+v", h)
	}
	if h := serveStore.S.QuoteHint("agents/host-a/other-spawn-1"); h.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("newly written agent session missing from QuoteHint: %+v", h)
	}
	// Same-prefix lookup on agents/host-a/<humanUID> still sees its own direct_human.
	if h := serveStore.S.QuoteHint("agents/host-a/" + humanUID); h.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("same-prefix QuoteHint(agents/human) = %+v, want direct_human", h)
	}
}
