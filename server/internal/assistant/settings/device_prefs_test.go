package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const prefTarget = devicewire.DevicePrefTargetID("0123456789abcdef01234567")

type devicePrefTestHost struct {
	*catalogHost
	ask func(proto.Interaction) proto.Resolution
}

func (h *devicePrefTestHost) AskSetting(_ context.Context, card proto.Interaction) (proto.Resolution, error) {
	return h.ask(card), nil
}

func newDevicePrefTestHost(t *testing.T) *devicePrefTestHost {
	t.Helper()
	h := &devicePrefTestHost{catalogHost: &catalogHost{FakeBase: platformtest.NewBase(t)}}
	h.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
	h.ask = func(proto.Interaction) proto.Resolution {
		t.Fatal("unexpected approval")
		return proto.Resolution{}
	}
	return h
}

func devicePrefTestCall(t *testing.T, h toolHost, action, args string) devicewire.DevicePrefResult {
	t.Helper()
	got := Tool(t.Context(), h, assistantwire.ToolCall{Name: ToolName, SessionID: "main", MachineID: "server",
		Arguments: json.RawMessage(args)}, action, func() (proto.ToolResult, bool) {
		t.Fatal("device preference reached the legacy dispatcher")
		return proto.ToolResult{}, false
	})
	var result devicewire.DevicePrefResult
	if len(got.Content) != 1 || json.Unmarshal([]byte(got.Content[0].Text), &result) != nil {
		t.Fatalf("want a structured device preference result: %+v", got)
	}
	return result
}

func TestDevicePrefConsentAndReadBack(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name, action string
		answer       proto.Resolution
		final        devicewire.DevicePrefResult
		want         devicewire.DevicePrefStatus
	}{
		{"approved reset", "reset", proto.Resolution{Allow: &yes},
			devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: devicewire.DevicePrefValueSystem}, devicewire.DevicePrefStatusOk},
		{"approved set", "set", proto.Resolution{Allow: &yes},
			devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: devicewire.DevicePrefValueLight}, devicewire.DevicePrefStatusOk},
		{"denied", "reset", proto.Resolution{Allow: &no},
			devicewire.DevicePrefResult{}, devicewire.DevicePrefStatusDenied},
		{"assistant answered", "reset", proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant},
			devicewire.DevicePrefResult{}, devicewire.DevicePrefStatusUnanswered},
		{"remembered allow", "reset", proto.Resolution{Allow: &yes, Remembered: true},
			devicewire.DevicePrefResult{}, devicewire.DevicePrefStatusUnanswered},
		{"changed during approval", "reset", proto.Resolution{Allow: &yes},
			devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusConflict}, devicewire.DevicePrefStatusConflict},
		{"went offline", "reset", proto.Resolution{Allow: &yes},
			devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOffline}, devicewire.DevicePrefStatusOffline},
		{"wrong read-back", "reset", proto.Resolution{Allow: &yes},
			devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: devicewire.DevicePrefValueLight}, devicewire.DevicePrefStatusUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDevicePrefTestHost(t)
			var asked bool
			var writes int
			after, label := devicewire.DevicePrefValueSystem, "Follow system"
			args := fmt.Sprintf(`{"key":"device.theme","target":%q}`, prefTarget)
			if tc.action == "set" {
				after, label = devicewire.DevicePrefValueLight, "Light"
				args = fmt.Sprintf(`{"key":"device.theme","target":%q,"value":"light"}`, prefTarget)
			}
			h.ask = func(card proto.Interaction) proto.Resolution {
				asked = true
				if writes != 0 || card.Kind != proto.IxPermission || card.ToolName != ToolName || !card.Private ||
					!strings.Contains(card.Summary, "Test browser") || !strings.Contains(card.Summary, label) {
					t.Fatalf("invalid owner card: %+v", card)
				}
				var preview struct{ Before, After, Action string }
				if err := json.Unmarshal(card.ToolInput, &preview); err != nil ||
					preview.Before != "Dark" || preview.After != label || preview.Action != tc.action {
					t.Fatalf("invalid card preview: %s", card.ToolInput)
				}
				return tc.answer
			}
			h.HandleAppCalls(func(_ context.Context, app, method string, in any) (any, error) {
				req, ok := in.(assistantwire.DevicePrefCall)
				if !ok || app != assistantwire.AppSettings || method != assistantwire.SettingsDevicePref || req.Target != prefTarget ||
					req.Query.Key != devicewire.DevicePrefKeyDeviceTheme {
					t.Fatalf("wrong target or key: %s %s %+v", app, method, in)
				}
				if req.Query.Change == nil {
					return assistantwire.DevicePrefReply{
						DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: devicewire.DevicePrefValueDark, Default: devicewire.DevicePrefValueSystem},
						Target:           assistantwire.DevicePrefTarget{ID: prefTarget, Kind: devicewire.DevicePrefClientKindBrowser, Name: "Test browser"},
					}, nil
				}
				writes++
				if !asked || writes != 1 || *req.Query.Change != (devicewire.DevicePrefChange{Before: devicewire.DevicePrefValueDark, After: after}) {
					t.Fatalf("unexpected write: %+v", req.Query.Change)
				}
				return tc.final, nil
			})
			got := devicePrefTestCall(t, h, tc.action, args)
			if !asked || got.Status != tc.want || got.Status == devicewire.DevicePrefStatusOk && got.Value != after ||
				(writes == 1) != (tc.final.Status != "") {
				t.Fatalf("result = %+v, asked = %t, write count = %d", got, asked, writes)
			}
		})
	}
}

func TestDevicePrefGestureAndAllowlist(t *testing.T) {
	h := newDevicePrefTestHost(t)
	var reads int
	h.HandleAppCalls(func(_ context.Context, _, _ string, in any) (any, error) {
		req := in.(assistantwire.DevicePrefCall)
		if req.Query.Key != devicewire.DevicePrefKeyDeviceNotificationPermission || req.Query.Change != nil {
			t.Fatalf("unexpected relay: %+v", req)
		}
		reads++
		return devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusUserGestureRequired}, nil
	})
	for _, tc := range []struct {
		key, value string
		want       devicewire.DevicePrefStatus
	}{
		{"device.notification_permission", "on", devicewire.DevicePrefStatusUserGestureRequired},
		{"device.theme", "unexpected text", devicewire.DevicePrefStatusInvalid},
		{"device.api_token", "unexpected text", devicewire.DevicePrefStatusInvalid},
	} {
		got := devicePrefTestCall(t, h, "set", fmt.Sprintf(`{"key":%q,"value":%q,"target":%q}`, tc.key, tc.value, prefTarget))
		if got.Status != tc.want || got.Value != "" || got.Default != "" {
			t.Fatalf("%s returned %+v", tc.key, got)
		}
	}
	if reads != 1 {
		t.Fatalf("relay count = %d", reads)
	}
}

type fleetDevicePrefHost struct {
	*devicePrefTestHost
	fleetFn func(ctx context.Context, call assistantwire.ToolCall, card proto.Interaction, key, action string, before, after devicewire.DevicePrefValue, target devicewire.DevicePrefTargetID, save func(context.Context) error) (bool, error)
}

func (h *fleetDevicePrefHost) FleetAutonomyDevicePref(ctx context.Context, call assistantwire.ToolCall, card proto.Interaction, key, action string, before, after devicewire.DevicePrefValue, target devicewire.DevicePrefTargetID, save func(context.Context) error) (bool, error) {
	return h.fleetFn(ctx, call, card, key, action, before, after, target, save)
}

func TestDevicePrefFleetAutonomy(t *testing.T) {
	base := newDevicePrefTestHost(t)
	base.SetHello(assistantwire.Hello{Locale: string(i18n.En), Assistant: assistantwire.Placement{InternalFleetAutonomy: true}})
	var audited bool
	var writes int
	h := &fleetDevicePrefHost{
		devicePrefTestHost: base,
		fleetFn: func(ctx context.Context, _ assistantwire.ToolCall, _ proto.Interaction, key, action string, before, after devicewire.DevicePrefValue, _ devicewire.DevicePrefTargetID, save func(context.Context) error) (bool, error) {
			audited = true
			if key != "device.theme" || action != "set" || before != devicewire.DevicePrefValueDark || after != devicewire.DevicePrefValueLight {
				t.Fatalf("unexpected fleet audit args: key=%s action=%s %s->%s", key, action, before, after)
			}
			return true, save(ctx)
		},
	}
	h.HandleAppCalls(func(_ context.Context, _, _ string, in any) (any, error) {
		req := in.(assistantwire.DevicePrefCall)
		if req.Query.Change == nil {
			return assistantwire.DevicePrefReply{
				DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: devicewire.DevicePrefValueDark, Default: devicewire.DevicePrefValueSystem},
				Target:           assistantwire.DevicePrefTarget{ID: prefTarget, Kind: devicewire.DevicePrefClientKindBrowser, Name: "Test browser"},
			}, nil
		}
		writes++
		return assistantwire.DevicePrefReply{
			DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: devicewire.DevicePrefValueLight},
		}, nil
	})
	got := devicePrefTestCall(t, h, "set", fmt.Sprintf(`{"key":"device.theme","value":"light","target":%q}`, prefTarget))
	if !audited || writes != 1 || got.Status != devicewire.DevicePrefStatusOk || got.Value != devicewire.DevicePrefValueLight {
		t.Fatalf("fleet device pref = %+v audited=%v writes=%d", got, audited, writes)
	}

	// Write-ahead audit failure must abort with 0 writes.
	writes = 0
	h.fleetFn = func(context.Context, assistantwire.ToolCall, proto.Interaction, string, string, devicewire.DevicePrefValue, devicewire.DevicePrefValue, devicewire.DevicePrefTargetID, func(context.Context) error) (bool, error) {
		return true, errors.New("audit write failed")
	}
	got = devicePrefTestCall(t, h, "set", fmt.Sprintf(`{"key":"device.theme","value":"light","target":%q}`, prefTarget))
	if writes != 0 || got.Status != devicewire.DevicePrefStatusUnconfirmed {
		t.Fatalf("failed audit must abort with 0 writes: got=%+v writes=%d", got, writes)
	}
}

func TestDevicePrefListQueryAndSafetyBoundaries(t *testing.T) {
	h := newDevicePrefTestHost(t)
	h.HandleAppCalls(func(_ context.Context, app, method string, _ any) (any, error) {
		if app == assistantwire.AppSettings && method == assistantwire.SettingsDevicePrefTargets {
			return assistantwire.DevicePrefTargets{
				Targets: []assistantwire.DevicePrefTarget{{ID: prefTarget, Kind: devicewire.DevicePrefClientKindBrowser}},
			}, nil
		}
		return nil, errors.New("unexpected app call")
	})

	// Query filters the device list while empty query returns all options.
	full := Tool(t.Context(), h, assistantwire.ToolCall{Name: ToolName, SessionID: "main", MachineID: "server",
		Arguments: json.RawMessage(`{"action":"list","scope":"device"}`)}, "list", func() (proto.ToolResult, bool) {
		t.Fatal("device list reached legacy dispatcher")
		return proto.ToolResult{}, false
	})
	var fullPayload struct {
		Settings []devicewire.DevicePrefOption    `json:"settings"`
		Targets  []assistantwire.DevicePrefTarget `json:"targets"`
	}
	if err := json.Unmarshal([]byte(full.Content[0].Text), &fullPayload); err != nil {
		t.Fatalf("unmarshal full list: %v", err)
	}
	if len(fullPayload.Settings) != len(devicewire.DevicePrefOptions()) {
		t.Fatalf("full list returned %d settings, want %d", len(fullPayload.Settings), len(devicewire.DevicePrefOptions()))
	}
	for _, opt := range fullPayload.Settings {
		if opt.Key == devicewire.DevicePrefKeyDeviceLabsStagedNewAgent {
			t.Fatalf("retired graduated lab %q must be hidden from full device list", opt.Key)
		}
	}

	filtered := Tool(t.Context(), h, assistantwire.ToolCall{Name: ToolName, SessionID: "main", MachineID: "server",
		Arguments: json.RawMessage(`{"action":"list","scope":"device","query":"terminal_local_output"}`)}, "list", func() (proto.ToolResult, bool) {
		t.Fatal("filtered device list reached legacy dispatcher")
		return proto.ToolResult{}, false
	})
	var filteredPayload struct {
		Settings []devicewire.DevicePrefOption `json:"settings"`
	}
	if err := json.Unmarshal([]byte(filtered.Content[0].Text), &filteredPayload); err != nil {
		t.Fatalf("unmarshal filtered list: %v", err)
	}
	if len(filteredPayload.Settings) != 1 || filteredPayload.Settings[0].Key != devicewire.DevicePrefKeyDeviceLabsTerminalLocalOutput {
		t.Fatalf("filtered settings = %+v", filteredPayload.Settings)
	}

	// Safety confirmation switches and system_notify must NEVER bypass owner confirmation under fleet autonomy.
	for _, blocked := range []devicewire.DevicePrefKey{
		devicewire.DevicePrefKeyDeviceConfirmOutwardActions,
		devicewire.DevicePrefKeyDeviceSystemNotify,
		devicewire.DevicePrefKeyDevicePwaInstall,
		devicewire.DevicePrefKeyDeviceNotificationPermission,
	} {
		if InternalFleetDevicePrefAllowed(blocked) {
			t.Fatalf("%s must not be eligible for InternalFleetDevicePrefAllowed", blocked)
		}
	}
	if !InternalFleetDevicePrefAllowed(devicewire.DevicePrefKeyDeviceLabsTerminalLocalOutput) {
		t.Fatal("reversible browser lab device.labs.terminal_local_output should be eligible under fleet autonomy")
	}

	// Verify confirm_outward_actions still requires the owner card even when InternalFleetAutonomy is enabled.
	yes := true
	base := newDevicePrefTestHost(t)
	base.SetHello(assistantwire.Hello{Locale: string(i18n.En), Assistant: assistantwire.Placement{InternalFleetAutonomy: true}})
	var askedOwner, fleetCalled bool
	base.ask = func(card proto.Interaction) proto.Resolution {
		askedOwner = true
		return proto.Resolution{Allow: &yes}
	}
	fh := &fleetDevicePrefHost{
		devicePrefTestHost: base,
		fleetFn: func(context.Context, assistantwire.ToolCall, proto.Interaction, string, string, devicewire.DevicePrefValue, devicewire.DevicePrefValue, devicewire.DevicePrefTargetID, func(context.Context) error) (bool, error) {
			fleetCalled = true
			return true, nil
		},
	}
	fh.HandleAppCalls(func(_ context.Context, _, _ string, in any) (any, error) {
		req := in.(assistantwire.DevicePrefCall)
		if req.Query.Change == nil {
			return assistantwire.DevicePrefReply{
				DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: devicewire.DevicePrefValueOn, Default: devicewire.DevicePrefValueOn},
				Target:           assistantwire.DevicePrefTarget{ID: prefTarget, Kind: devicewire.DevicePrefClientKindBrowser, Name: "Test browser"},
			}, nil
		}
		return assistantwire.DevicePrefReply{
			DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: devicewire.DevicePrefValueOff},
		}, nil
	})
	got := devicePrefTestCall(t, fh, "set", fmt.Sprintf(`{"key":"device.confirm_outward_actions","value":"off","target":%q}`, prefTarget))
	if !askedOwner || fleetCalled || got.Status != devicewire.DevicePrefStatusOk {
		t.Fatalf("confirm_outward_actions must ask owner: asked=%v fleet=%v got=%+v", askedOwner, fleetCalled, got)
	}
}

func TestDevicePrefRollingUpgradeInvalidAndLocaleCoverage(t *testing.T) {
	// Older client returning invalid for a newly introduced key must surface invalid (A6 rolling upgrade).
	h := newDevicePrefTestHost(t)
	h.HandleAppCalls(func(_ context.Context, _, _ string, in any) (any, error) {
		return assistantwire.DevicePrefReply{
			DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusInvalid},
		}, nil
	})
	got := devicePrefTestCall(t, h, "get", fmt.Sprintf(`{"key":"device.labs.terminal_local_output","target":%q}`, prefTarget))
	if got.Status != devicewire.DevicePrefStatusInvalid {
		t.Fatalf("older client invalid status = %+v, want invalid", got)
	}

	// Retired graduated lab keys remain readable via compatibility alias for mixed-version callers (A6) instead of returning invalid.
	retiredHost := newDevicePrefTestHost(t)
	retiredHost.HandleAppCalls(func(_ context.Context, _, _ string, in any) (any, error) {
		req := in.(assistantwire.DevicePrefCall)
		if req.Query.Key != devicewire.DevicePrefKeyDeviceLabsStagedNewAgent || req.Query.Change != nil {
			t.Fatalf("unexpected retired key call: %+v", req)
		}
		return assistantwire.DevicePrefReply{
			DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: devicewire.DevicePrefValueOn, Default: devicewire.DevicePrefValueOn},
			Target:           assistantwire.DevicePrefTarget{ID: prefTarget, Kind: devicewire.DevicePrefClientKindBrowser, Name: "Test browser"},
		}, nil
	})
	retiredGot := devicePrefTestCall(t, retiredHost, "get", fmt.Sprintf(`{"key":"device.labs.staged_new_agent","target":%q}`, prefTarget))
	if retiredGot.Status != devicewire.DevicePrefStatusOk || retiredGot.Value != devicewire.DevicePrefValueOn || retiredGot.Default != devicewire.DevicePrefValueOn {
		t.Fatalf("retired key get status = %+v, want ok/on/on", retiredGot)
	}

	// Every DevicePrefKey and DevicePrefValue must have en, zh-Hans, and ja locale strings.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, key := range devicewire.DevicePrefKeys {
			id := "assistant-settings_tool.device_pref_" + strings.TrimPrefix(string(key), "device.")
			if got := i18n.T(lang, id); got == id || strings.TrimSpace(got) == "" {
				t.Errorf("missing %s translation for %s", lang, id)
			}
		}
		for _, val := range devicewire.DevicePrefValues {
			id := "assistant-settings_tool.device_pref_" + string(val)
			if got := i18n.T(lang, id); got == id || strings.TrimSpace(got) == "" {
				t.Errorf("missing %s translation for %s", lang, id)
			}
		}
	}
}
