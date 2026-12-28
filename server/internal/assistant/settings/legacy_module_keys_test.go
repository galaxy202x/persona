package settings

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
)

// These tests pin the five profile-backed module settings exactly as they are before module-registered settings
// (#45225). The refactor lets a module register a self-described setting stored in its own settings-table row; the
// five legacy keys keep their central catalog entries, their order and their profile storage. A byte change here is
// a behaviour change the issue says must not happen.

func TestLegacyModuleSettingKeysAreFixed(t *testing.T) {
	want := []string{
		BriefingWaitsKey,
		WeeklyReviewKey,
		modapi.OwnerWordsProgressAwayKey,
		modapi.OwnerWordsTriageEnabledKey,
		modapi.OwnerWordsTriageEveryKey,
	}
	if got := append([]string(nil), ModuleSettingKeys...); len(got) != len(want) {
		t.Fatalf("ModuleSettingKeys = %v, want %v", got, want)
	} else {
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("ModuleSettingKeys[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
			}
		}
	}
}

// legacyCatalogEntries are the exact manager catalog entries the five keys ship with. They are the bytes the model
// and the owner see in persona_settings list; the refactor must leave them unchanged.
var legacyCatalogEntries = map[string]struct {
	title string
	about string
	value string
}{
	BriefingWaitsKey: {
		title: "Briefing wait rows",
		about: "thresholds for the deterministic per-direction wait rows in morning/evening facts. Defaults come from the existing " +
			"supervision floors: stalled_minutes=20 (superviseStallMin), silent_minutes=120 (superviseSilentMin), orphan_minutes=10 " +
			"(orphanOfflineAfter), card_minutes=3 (superviseNeedsAfter); max_rows=15 bounds only non-owner rows per direction, and " +
			"every owner-wait row is kept. These values do not change supervision notifications",
		value: "the whole object {stalled_minutes, silent_minutes, orphan_minutes, card_minutes, max_rows}; minutes 1–10080, max_rows 1–100; null restores the defaults",
	},
	WeeklyReviewKey: {
		title: "Weekly review",
		about: "whether Persona prepares a review of the owner's last seven days on its own each week, on which weekday and at what " +
			"local time, and which sources it may read; a review asked for by hand is prepared either way",
		value: "the whole object {enabled, weekday 1 (Monday)–7 (Sunday), time \"HH:MM\", sources {todos, assistant}}; null restores the defaults (off, Friday 17:00, every source)",
	},
	modapi.OwnerWordsProgressAwayKey: {
		title: "Summary when I come back",
		about: "after how many hours away Persona sums up, when you come back, what became of your messages and tasks (Task Workspace)",
		value: "hours: 0 (off) or 0.5–24; null restores the default, 2",
	},
	modapi.OwnerWordsTriageEnabledKey: {
		title: "Create tasks from my messages",
		about: "When you turn this on, Persona can automatically create tasks in Task Workspace from your recent messages. The default is off.",
		value: "true (on), false (off), or null to restore the default (off)",
	},
	modapi.OwnerWordsTriageEveryKey: {
		title: "How long my messages wait to be sorted",
		about: "with automatic task creation from your messages on (Task Workspace), the longest a message waits before Persona sorts the " +
			"waiting ones into tasks in one go; 20 waiting messages are sorted at once. Each sort is one model call, so a longer wait makes fewer calls",
		value: "whole minutes from 5 to 240; null restores the default, 15",
	},
}

func TestLegacyModuleSettingCatalogEntriesByteIdentical(t *testing.T) {
	for _, key := range ModuleSettingKeys {
		want, ok := legacyCatalogEntries[key]
		if !ok {
			t.Fatalf("missing golden for %s", key)
		}
		entry := ManagerEntry(key, []string{"get", "set"})
		if entry.Title != want.title || entry.About != want.about || entry.Value != want.value {
			got, _ := json.MarshalIndent(entry, "", "  ")
			t.Errorf("%s catalog entry changed:\n%s\nwant title=%q about=%q value=%q", key, got, want.title, want.about, want.value)
		}
		if len(entry.Actions) != 2 || entry.Actions[0] != "get" || entry.Actions[1] != "set" {
			t.Errorf("%s actions = %v, want [get set]", key, entry.Actions)
		}
	}
}

// TestLegacyProfileCardCopyPins the central card copy the four profile-backed keys use. Weekly review has its own
// weekly card path and is not in profileSettings.
func TestLegacyProfileCardCopyPins(t *testing.T) {
	want := map[string]string{
		BriefingWaitsKey:                  "change_briefing_waits",
		modapi.OwnerWordsProgressAwayKey:  "change_progress_away",
		modapi.OwnerWordsTriageEnabledKey: "change_owner_words_triage",
		modapi.OwnerWordsTriageEveryKey:   "change_owner_words_triage_every",
	}
	if len(profileSettings) != len(want) {
		t.Fatalf("profileSettings has %d entries, want %d", len(profileSettings), len(want))
	}
	for key, card := range want {
		entry, ok := profileSettings[key]
		if !ok {
			t.Errorf("profileSettings missing %s", key)
			continue
		}
		if entry.card != card {
			t.Errorf("%s card key = %q, want %q", key, entry.card, card)
		}
	}
	if _, ok := profileSettings[WeeklyReviewKey]; ok {
		t.Error("weekly review must keep its own card path, not profileSettings")
	}
}
