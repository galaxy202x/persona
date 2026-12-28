package memoryapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
)

func standingEntry(t *testing.T, id, text string, standing bool) Entry {
	t.Helper()
	e, ok, reason := FromWire(wire.MemoryEntry{
		ID:       id,
		Status:   "active",
		Standing: standing,
		Domain:   "work",
		Text:     text,
	})
	if !ok {
		t.Fatalf("FromWire(%s) rejected: %v", id, reason)
	}
	return e.AtSource("memory-ext", true, false)
}

func runStandingTurn(version *Version, batch []Entry, limit int) (string, []proto.AssistantEntry) {
	selectedBatch := version.Select(batch)
	standingOnly := StandingOnly(selectedBatch)
	var assistantEntries []proto.AssistantEntry
	for _, e := range standingOnly {
		assistantEntries = append(assistantEntries, e.Assistant("English"))
	}
	section, kept := StandingWithActiveRecall(assistantEntries, "English", limit, false)
	version.Remember(selectedBatch, kept)
	return section, kept
}

func TestStandingPinsRefreshImmediatelyOnRevokeEditAndAdd(t *testing.T) {
	var pins Pins
	ruleA := standingEntry(t, "rule-a", "Always include test evidence", true)
	ruleB := standingEntry(t, "rule-b", "Keep responses concise", true)
	note := standingEntry(t, "note-1", "Non-standing project fact", false)

	// Turn 1: pins both standing rules in an open conversation.
	v := pins.Open("mac", "open-chat", "")
	sec1, kept1 := runStandingTurn(v, []Entry{ruleA, ruleB, note}, 4096)
	if len(kept1) != 2 || !strings.Contains(sec1, "Always include test evidence") || !strings.Contains(sec1, "Keep responses concise") {
		t.Fatalf("turn 1 standing = %q (kept=%d)", sec1, len(kept1))
	}

	// Turn 2: unchanged standing list (even with a new non-standing entry and reversed order) stays locked identically.
	note2 := standingEntry(t, "note-2", "Another non-standing fact", false)
	sec2, kept2 := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{ruleB, note, ruleA, note2}, 4096)
	if sec2 != sec1 || len(kept2) != 2 {
		t.Fatalf("unchanged standing list drifted:\nturn1=%q\nturn2=%q", sec1, sec2)
	}

	// Turn 3: revoking ruleA removes it immediately on the next turn without waiting for compaction.
	sec3, kept3 := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{ruleB, note}, 4096)
	if len(kept3) != 1 || strings.Contains(sec3, "Always include test evidence") || !strings.Contains(sec3, "Keep responses concise") {
		t.Fatalf("revoked rule lingered on next turn:\n%s", sec3)
	}

	// Turn 4: editing ruleB switches the open conversation to the new wording on the next turn.
	ruleBEdited := standingEntry(t, "rule-b", "Use structured bullet summaries", true)
	sec4, kept4 := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{ruleBEdited, note}, 4096)
	if len(kept4) != 1 || strings.Contains(sec4, "Keep responses concise") || !strings.Contains(sec4, "Use structured bullet summaries") {
		t.Fatalf("edited rule did not refresh on next turn:\n%s", sec4)
	}

	// Turn 5: demoting the last standing rule to non-standing clears standing memory immediately.
	ruleBDemoted := standingEntry(t, "rule-b", "Use structured bullet summaries", false)
	sec5, kept5 := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{ruleBDemoted, note}, 4096)
	if len(kept5) != 0 || strings.Contains(sec5, "Use structured bullet summaries") {
		t.Fatalf("demoted last standing rule lingered:\n%s", sec5)
	}

	// Turn 6: adding a new standing rule delivers it immediately on the next turn.
	ruleC := standingEntry(t, "rule-c", "Verify links before reporting", true)
	sec6, kept6 := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{ruleC, note}, 4096)
	if len(kept6) != 1 || !strings.Contains(sec6, "Verify links before reporting") {
		t.Fatalf("added standing rule missing on next turn:\n%s", sec6)
	}
}

func TestStandingPinsStayLockedUnderBudgetTrimWhenUnchanged(t *testing.T) {
	var pins Pins
	large := standingEntry(t, "rule-large", strings.Repeat("alpha ", 60), true)
	small := standingEntry(t, "rule-small", "Short standing rule", true)

	// Tight budget fits only the short standing rule (not large + small).
	secSmallOnly, _ := StandingWithActiveRecall([]proto.AssistantEntry{small.Assistant("English")}, "English", 4096, false)
	secBoth, _ := StandingWithActiveRecall([]proto.AssistantEntry{large.Assistant("English"), small.Assistant("English")}, "English", 4096, false)
	tightBudget := len(secSmallOnly) + 20
	if tightBudget >= len(secBoth) {
		t.Fatalf("expected tightBudget (%d) < len(secBoth) (%d)", tightBudget, len(secBoth))
	}
	sec1, kept1 := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{large, small}, tightBudget)
	if len(kept1) != 1 || !strings.Contains(sec1, "Short standing rule") {
		t.Fatalf("turn 1 tight budget = %q (kept=%d)", sec1, len(kept1))
	}
	st1 := pins.Open("mac", "open-chat", "").state.Load()

	// Subsequent turns with the same unchanged standing set keep the exact same pinned state and bytes.
	for i := range 3 {
		secN, keptN := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{large, small}, tightBudget)
		if secN != sec1 || len(keptN) != len(kept1) || keptN[0].ID != kept1[0].ID {
			t.Fatalf("turn %d drifted under unchanged standing set:\nwant=%q\ngot=%q", i+2, sec1, secN)
		}
		if cur := pins.Open("mac", "open-chat", "").state.Load(); cur != st1 {
			t.Fatalf("turn %d replaced pinned state unnecessarily", i+2)
		}
	}
}

func TestStandingScopeKeyIsolatesVisibilityScopes(t *testing.T) {
	mainScene := NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneOwnerMain)
	leaderWorkA := NewScene("work", "work", []string{"alpha", "beta"}, "").WithCallerScene(wire.MemoryCallerSceneOwnerLeader)
	leaderWorkB := NewScene("work", "work", []string{"beta", "alpha"}, "").WithCallerScene(wire.MemoryCallerSceneOwnerLeader)
	ordinarySpace := NewScene("work", "work", nil, "").WithCallerScene(wire.MemoryCallerSceneWorkSpace)
	feishuTopic := NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneWorkSpace)
	outward := NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneOutward)

	kMain := mainScene.StandingScopeKey("main", "English", true, true)
	kLeaderA := leaderWorkA.StandingScopeKey("leader", "English", true, true)
	kLeaderB := leaderWorkB.StandingScopeKey("leader", "English", true, true)
	kSpace := ordinarySpace.StandingScopeKey("", "English", true, true)
	kTopic := feishuTopic.StandingScopeKey("", "English", true, true)

	if kMain == "" || kLeaderA == "" || kSpace == "" || kTopic == "" {
		t.Fatalf("expected non-empty scope keys for verified owner scenes: main=%q leader=%q space=%q topic=%q", kMain, kLeaderA, kSpace, kTopic)
	}
	if kLeaderA != kLeaderB {
		t.Fatalf("equivalent project sets should produce identical scope keys:\nA=%q\nB=%q", kLeaderA, kLeaderB)
	}
	seen := map[string]string{
		kMain:    "main",
		kLeaderA: "leader",
		kSpace:   "ordinary_space",
		kTopic:   "feishu_topic",
	}
	if len(seen) != 4 {
		t.Fatalf("visibility scopes collided: main=%q leader=%q space=%q topic=%q", kMain, kLeaderA, kSpace, kTopic)
	}
	if got := outward.StandingScopeKey("", "English", true, true); got != "" {
		t.Fatalf("outward scene must stay isolated (empty scope key), got %q", got)
	}
	if got := mainScene.StandingScopeKey("main", "English", false, true); got != "" {
		t.Fatalf("unknown space must stay isolated (empty scope key), got %q", got)
	}
}
