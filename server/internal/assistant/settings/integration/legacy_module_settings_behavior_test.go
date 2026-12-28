package integration_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// legacyFixedModule registers one of the five profile-backed module settings with the same Value/Check/Describe
// shape the shipped task-workspace module uses. It lets the behaviour pin below run without the real module's ports.
type legacyFixedModule struct{}

func (legacyFixedModule) Info() modapi.Info {
	return modapi.Info{ID: "legacy-fixed-setting", API: modapi.API, Origin: modapi.OriginBuiltin,
		Settings: []string{modapi.OwnerWordsTriageEnabledKey}}
}

func (legacyFixedModule) Register(h modapi.Host) error {
	check := func(proposed json.RawMessage) (json.RawMessage, error) {
		switch strings.TrimSpace(string(proposed)) {
		case "true", "false":
			return json.RawMessage(strings.TrimSpace(string(proposed))), nil
		case "null":
			return nil, nil
		default:
			return nil, legacyFixedValueError
		}
	}
	return h.AddSetting(modapi.Setting{
		Key: modapi.OwnerWordsTriageEnabledKey,
		Value: func(stored json.RawMessage) json.RawMessage {
			v, _ := check(stored)
			if v == nil {
				return json.RawMessage("false")
			}
			return v
		},
		Check: check,
		Describe: func(value json.RawMessage, _ string) string {
			if string(value) == "true" {
				return "on"
			}
			return "off"
		},
	})
}

var legacyFixedValueError = legacyFixedError("Use true or false, or null to restore the default (off).")

type legacyFixedError string

func (e legacyFixedError) Error() string { return string(e) }

// TestLegacyModuleSettingDefaultValidationApprovalAndProfileStorage pins the existing behaviour of one of the five
// profile-backed keys through the real persona_settings tool and owner card: default false, an invalid value rejected
// before any card, an approved change stored in the assistant profile (not a settings-table row), and read back.
func TestLegacyModuleSettingDefaultValidationApprovalAndProfileStorage(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	hub := newBatchTestHub("en", false, assistant.Device{ID: "server", Online: true})
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{legacyFixedModule{}},
		Logf:    safeBatchLogf(t),
	})
	const key = modapi.OwnerWordsTriageEnabledKey

	// The key is listed and reads its default false.
	list := callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "list", "query": key})
	if text := toolText(list); list.IsError || !strings.Contains(text, key) {
		t.Fatalf("list missing %s: %+v", key, list)
	}
	get := callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "get", "key": key})
	if got := toolText(get); get.IsError || strings.TrimSpace(got) != "false" {
		t.Fatalf("default get = %q err=%v, want false", got, get.IsError)
	}

	// An invalid value is rejected synchronously and writes nothing.
	bad := callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": key, "value": json.RawMessage(`"maybe"`)})
	if !bad.IsError || !strings.Contains(toolText(bad), "true or false") {
		t.Fatalf("invalid value result = %+v, want validation error", bad)
	}
	if found, err := store.Setting(ctx, key, new(bool)); err != nil || found {
		t.Fatalf("rejected value wrote a settings-table row: found=%v err=%v", found, err)
	}

	// A valid change waits for the owner card; nothing is stored before the answer.
	run := make(chan proto.ToolResult, 1)
	go func() {
		run <- callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": key, "value": true})
	}()
	card := awaitBatchCard(t, hub)
	if card.Kind != proto.IxPermission {
		t.Fatalf("card kind = %q, want permission", card.Kind)
	}
	if found, _ := store.Setting(ctx, key, new(bool)); found {
		t.Fatal("settings-table row appeared before approval")
	}
	answerCard(t, ctx, s, card.ID, true)
	res := <-run
	if res.IsError {
		t.Fatalf("approved set errored: %s", toolText(res))
	}

	// Read back true.
	get = callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "get", "key": key})
	if got := toolText(get); get.IsError || strings.TrimSpace(got) != "true" {
		t.Fatalf("post-approval get = %q err=%v, want true", got, get.IsError)
	}

	// The value lives in the assistant profile field, not as its own settings row.
	var profile struct {
		OwnerWordsTriageEnabled *bool `json:"owner_words_triage_enabled"`
	}
	if found, err := store.Setting(ctx, "assistant", &profile); err != nil || !found || profile.OwnerWordsTriageEnabled == nil || !*profile.OwnerWordsTriageEnabled {
		t.Fatalf("profile field = %+v found=%v err=%v, want true", profile, found, err)
	}
	if found, _ := store.Setting(ctx, key, new(bool)); found {
		t.Fatal("legacy key must not have its own settings-table row")
	}
}
