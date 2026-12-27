package store

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestMeetingConfigValidationAndDefaults(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Default bot keeps meeting Q&A disabled with default 10s cooldown.
	saved, err := st.UpsertBot(BotConfig{
		ID:   "default-bot",
		Name: "Default Bot",
	})
	if err != nil {
		t.Fatalf("UpsertBot default failed: %v", err)
	}
	if saved.Meeting.QAEnabled {
		t.Fatal("expected meeting Q&A to default to disabled")
	}
	if got := saved.Meeting.EffectiveQACooldown(); got != DefaultMeetingQACooldownSec {
		t.Fatalf("EffectiveQACooldown() = %d, want %d", got, DefaultMeetingQACooldownSec)
	}

	// Valid full meeting Q&A config normalizes keywords and "off" -> "none".
	savedQA, err := st.UpsertBot(BotConfig{
		ID:   "qa-bot",
		Name: "QA Bot",
		Meeting: MeetingConfig{
			QAEnabled:     true,
			WakeKeywords:  []string{"  Helper ", "helper", "", "小助"},
			QACooldownSec: 15,
			Space:         "meetings",
			Launcher:      "fast-launcher",
			Model:         "gpt-5-mini",
			Effort:        "OFF",
		},
	})
	if err != nil {
		t.Fatalf("UpsertBot QA failed: %v", err)
	}
	if len(savedQA.Meeting.WakeKeywords) != 2 || savedQA.Meeting.WakeKeywords[0] != "Helper" || savedQA.Meeting.WakeKeywords[1] != "小助" {
		t.Fatalf("unexpected normalized wake keywords: %+v", savedQA.Meeting.WakeKeywords)
	}
	if savedQA.Meeting.Effort != "none" {
		t.Fatalf("expected effort 'off' to normalize to 'none', got %q", savedQA.Meeting.Effort)
	}
	if savedQA.Meeting.EffectiveQACooldown() != 15 {
		t.Fatalf("expected cooldown 15, got %d", savedQA.Meeting.EffectiveQACooldown())
	}

	// "default" clears meeting effort override back to empty.
	savedQA.Meeting.Effort = "DEFAULT"
	savedDefault, err := st.UpsertBot(savedQA)
	if err != nil {
		t.Fatalf("UpsertBot default effort failed: %v", err)
	}
	if savedDefault.Meeting.Effort != "" {
		t.Fatalf("expected effort 'default' to normalize to empty, got %q", savedDefault.Meeting.Effort)
	}

	// Invalid configurations must be rejected.
	badCases := []struct {
		name string
		cfg  MeetingConfig
	}{
		{"negative cooldown", MeetingConfig{QACooldownSec: -1}},
		{"excessive cooldown", MeetingConfig{QACooldownSec: MaxMeetingQACooldownSec + 1}},
		{"invalid effort", MeetingConfig{Effort: "turbo"}},
		{"model with whitespace", MeetingConfig{Model: "bad model"}},
		{"space with control char", MeetingConfig{Space: "bad\nspace"}},
		{"launcher with control char", MeetingConfig{Launcher: "bad\tlauncher"}},
		{"summary_chat_id wrong prefix", MeetingConfig{SummaryChatID: "ou_12345"}},
		{"summary_chat_id empty suffix", MeetingConfig{SummaryChatID: "oc_"}},
		{"summary_chat_id whitespace", MeetingConfig{SummaryChatID: "oc_abc def"}},
		{"summary_chat_id too long", MeetingConfig{SummaryChatID: "oc_" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := st.UpsertBot(BotConfig{ID: "bad-bot", Meeting: tc.cfg}); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}

	// Valid SummaryChatID trims surrounding whitespace and persists across reopen.
	savedWithChat, err := st.UpsertBot(BotConfig{
		ID:   "group-sum-bot",
		Name: "Group Summary Bot",
		Meeting: MeetingConfig{
			SummaryChatID: "  oc_default_summary_chat_01  ",
		},
	})
	if err != nil {
		t.Fatalf("UpsertBot with valid SummaryChatID failed: %v", err)
	}
	if savedWithChat.Meeting.SummaryChatID != "oc_default_summary_chat_01" {
		t.Fatalf("SummaryChatID = %q, want oc_default_summary_chat_01", savedWithChat.Meeting.SummaryChatID)
	}
}

func TestMeetingRecordSummaryChatIDPersistenceAndBackwardCompat(t *testing.T) {
	dir := t.TempDir()
	// Legacy state.json with a MeetingRecord missing summary_chat_id must load cleanly.
	legacy := `{
		"bots": {},
		"sessions": {},
		"meetings": [
			{
				"id": "mt_legacy_1",
				"bot_id": "bot1",
				"meeting_id": "vc_legacy_1",
				"meeting_no": "123456789",
				"topic": "Legacy Meeting",
				"status": "ended"
			}
		]
	}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open legacy meeting record failed: %v", err)
	}
	leg, ok := st.FindMeeting("bot1", "mt_legacy_1")
	if !ok || leg.SummaryChatID != "" {
		t.Fatalf("unexpected legacy meeting record: ok=%v rec=%+v", ok, leg)
	}

	// Save a record with SummaryChatID and EndReason and verify persistence + Public() exposure.
	rec := MeetingRecord{
		ID:            "mt_group_1",
		BotID:         "bot1",
		MeetingID:     "vc_group_1",
		MeetingNo:     "987654321",
		Topic:         "Group Summary Meeting",
		Status:        "ended",
		EndReason:     "poll:api_error:131006",
		PollPageToken: "secret_cursor_tok",
		SummaryChatID: "oc_origin_group_01",
	}
	if err := st.SaveMeeting(rec); err != nil {
		t.Fatalf("SaveMeeting failed: %v", err)
	}

	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen store failed: %v", err)
	}
	got, ok := st2.FindMeeting("bot1", "mt_group_1")
	if !ok {
		t.Fatal("expected mt_group_1 after reopen")
	}
	if got.SummaryChatID != "oc_origin_group_01" || got.EndReason != "poll:api_error:131006" {
		t.Fatalf("reloaded fields mismatch: SummaryChatID=%q EndReason=%q", got.SummaryChatID, got.EndReason)
	}
	pub := got.Public()
	if pub.SummaryChatID != "oc_origin_group_01" || pub.EndReason != "poll:api_error:131006" || pub.PollPageToken != "" {
		t.Fatalf("Public() unexpected: %+v", pub)
	}
}

func TestStoreLoadsLegacyMeetingStateWithoutQAFields(t *testing.T) {
	dir := t.TempDir()
	legacy := `{
		"bots": {
			"legacy": {
				"id": "legacy",
				"name": "Legacy Bot",
				"enabled": true,
				"domain": "feishu",
				"route_mode": "per_thread",
				"permit_mode": "ask_owner",
				"meeting": {
					"auto_join": true,
					"title_keywords": ["Weekly"]
				}
			}
		},
		"sessions": {}
	}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open legacy state failed: %v", err)
	}
	b, ok := st.GetBot("legacy")
	if !ok {
		t.Fatal("expected legacy bot to load")
	}
	if !b.Meeting.AutoJoin || b.Meeting.QAEnabled || b.Meeting.EffectiveQACooldown() != DefaultMeetingQACooldownSec {
		t.Fatalf("unexpected legacy meeting config: %+v", b.Meeting)
	}
	// Legacy state without `settings` must still return clean default PluginSettings.
	def := st.GetSettings()
	if def.DefaultDomain != "feishu" || def.DefaultRouteMode != RoutePerThread || def.DefaultPermitMode != PermitAskOwner || def.DefaultShadow {
		t.Fatalf("unexpected default settings from legacy state: %+v", def)
	}
}

func TestPluginSettingsPersistenceValidationAndNewBotInheritance(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-existing bot must remain untouched when plugin defaults change.
	existing, err := st.UpsertBot(BotConfig{
		ID:         "existing-bot",
		Name:       "Existing Bot",
		Domain:     "feishu",
		RouteMode:  RoutePerThread,
		PermitMode: PermitOwnerOnly,
	})
	if err != nil {
		t.Fatal(err)
	}

	want := PluginSettings{
		DefaultDomain:                 "lark",
		DefaultOwnerOpenID:            "ou_global_owner",
		DefaultRouteMode:              RoutePerChat,
		DefaultPermitMode:             PermitAllowAll,
		DefaultSpace:                  "ops-space",
		DefaultLauncher:               "fast-launcher",
		DefaultMachineID:              "devbox-1",
		DefaultShadow:                 true,
		DefaultMeetingAutoJoin:        true,
		DefaultMeetingAcceptInvites:   true,
		DefaultMeetingTitleKeywords:   []string{"评审", "Review"},
		DefaultMeetingExcludeKeywords: []string{"1v1", "面试"},
	}
	input := want
	input.DefaultMeetingTitleKeywords = []string{"  评审 ", "Review", "review", ""}
	input.DefaultMeetingExcludeKeywords = []string{" 1v1 ", "", "面试", "1V1"}
	saved, err := st.SaveSettings(input)
	if err != nil {
		t.Fatalf("SaveSettings failed: %v", err)
	}
	if !reflect.DeepEqual(saved, want) {
		t.Fatalf("SaveSettings = %+v, want %+v", saved, want)
	}

	// Reload from disk and verify persistence.
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen store failed: %v", err)
	}
	got := st2.GetSettings()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reloaded settings = %+v, want %+v", got, want)
	}

	// Existing bot stayed unchanged.
	stillExisting, ok := st2.GetBot(existing.ID)
	if !ok || stillExisting.Domain != "feishu" || stillExisting.RouteMode != RoutePerThread || stillExisting.PermitMode != PermitOwnerOnly || stillExisting.Space != "" || stillExisting.Meeting.AutoJoin {
		t.Fatalf("existing bot was unexpectedly altered: %+v", stillExisting)
	}

	// NewBotConfig inherits all global defaults including meeting defaults.
	draft := got.NewBotConfig("fresh-bot", false)
	if draft.ID != "fresh-bot" || draft.Enabled || draft.Domain != "lark" || draft.OwnerOpenID != "ou_global_owner" ||
		draft.RouteMode != RoutePerChat || draft.PermitMode != PermitAllowAll ||
		draft.Space != "ops-space" || draft.Launcher != "fast-launcher" || draft.MachineID != "devbox-1" || !draft.DefaultShadow ||
		!draft.Meeting.AutoJoin || !draft.Meeting.AcceptInvites ||
		!slices.Equal(draft.Meeting.TitleKeywords, want.DefaultMeetingTitleKeywords) ||
		!slices.Equal(draft.Meeting.ExcludeKeywords, want.DefaultMeetingExcludeKeywords) {
		t.Fatalf("NewBotConfig did not inherit defaults: %+v", draft)
	}

	// Invalid settings must be rejected without clobbering saved values.
	invalidCases := []PluginSettings{
		{DefaultDomain: "invalid-cloud"},
		{DefaultRouteMode: "bad-route"},
		{DefaultPermitMode: "bad-permit"},
		{DefaultOwnerOpenID: "ou bad space"},
		{DefaultSpace: "bad\nspace"},
		{DefaultLauncher: "bad\tlauncher"},
		{DefaultMachineID: "bad\rmachine"},
	}
	for _, tc := range invalidCases {
		if _, err := st2.SaveSettings(tc); err == nil {
			t.Fatalf("expected validation error for %+v", tc)
		}
	}
	if after := st2.GetSettings(); !reflect.DeepEqual(after, want) {
		t.Fatalf("failed SaveSettings mutated stored settings: got %+v, want %+v", after, want)
	}
}
