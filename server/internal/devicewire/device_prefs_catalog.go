package devicewire

import (
	"slices"
	"strings"
)

// DevicePrefOption describes one allowlisted device-local preference key and its closed wire values.
type DevicePrefOption struct {
	Key       DevicePrefKey     `json:"key"`
	Values    []DevicePrefValue `json:"values,omitempty"`
	Gesture   bool              `json:"user_gesture_required,omitempty"`
	Protected bool              `json:"protected,omitempty"`
}

var (
	devicePrefOnOff = []DevicePrefValue{DevicePrefValueOn, DevicePrefValueOff}
	devicePrefTones = []DevicePrefValue{
		DevicePrefValueDefault, DevicePrefValueGraphite, DevicePrefValueDimmed, DevicePrefValueWarm,
		DevicePrefValueMidnight, DevicePrefValueOled, DevicePrefValueForest, DevicePrefValueLavender, DevicePrefValuePaper,
	}
	devicePrefCatalog = []DevicePrefOption{
		{Key: DevicePrefKeyDeviceTheme, Values: []DevicePrefValue{DevicePrefValueSystem, DevicePrefValueLight, DevicePrefValueDark}},
		{Key: DevicePrefKeyDeviceLanguage, Values: []DevicePrefValue{DevicePrefValueSystem, DevicePrefValueEn, DevicePrefValueZhHans, DevicePrefValueJa}},
		{Key: DevicePrefKeyDeviceTextSize, Values: []DevicePrefValue{DevicePrefValueSmall, DevicePrefValueStandard, DevicePrefValueLarge}},
		{Key: DevicePrefKeyDeviceSettingsScrollMode, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDevicePwaInstall, Gesture: true},
		{Key: DevicePrefKeyDeviceNotificationPermission, Gesture: true},

		// Browser-local Labs switches (spec/features.yaml scope:device + Labs.tsx local ConfigurationSources).
		{Key: DevicePrefKeyDeviceLabsTerminalLocalOutput, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceLabsGraphNarrow, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceLabsKbTopicTree, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceLabsSideWorkspace, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceLabsSelectionMenu, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceLabsSelectionAutofocus, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceLabsDirectionOutline, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceLabsSessionInsights, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceLabsHealthWorkspace, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceLabsHealthDashboard, Values: devicePrefOnOff},

		// Appearance, layout, and typography local preferences.
		{Key: DevicePrefKeyDeviceSettingsFocusMode, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceAccent, Values: []DevicePrefValue{
			DevicePrefValueDefault, DevicePrefValuePersona, DevicePrefValueBlue, DevicePrefValueIndigo,
			DevicePrefValueLavender, DevicePrefValueRose, DevicePrefValueCoral, DevicePrefValueGreen,
			DevicePrefValueTeal, DevicePrefValueLark,
		}},
		{Key: DevicePrefKeyDeviceReplyHighlight, Values: []DevicePrefValue{
			DevicePrefValueOff, DevicePrefValueAuto, DevicePrefValueSoft, DevicePrefValueWarm, DevicePrefValueCool, DevicePrefValueAccent,
		}},
		{Key: DevicePrefKeyDeviceSurfaceStyle, Values: []DevicePrefValue{DevicePrefValueDefault, DevicePrefValueLiquidGlass}},
		{Key: DevicePrefKeyDeviceUIPreset, Values: []DevicePrefValue{
			DevicePrefValueDefault, DevicePrefValueCompact, DevicePrefValueEditorial, DevicePrefValueHighContrast,
		}},
		{Key: DevicePrefKeyDeviceLightTone, Values: devicePrefTones},
		{Key: DevicePrefKeyDeviceDarkTone, Values: devicePrefTones},
		{Key: DevicePrefKeyDeviceChatWidth, Values: []DevicePrefValue{DevicePrefValueFocus, DevicePrefValueComfort, DevicePrefValueWide}},
		{Key: DevicePrefKeyDeviceChatComposerWidth, Values: []DevicePrefValue{DevicePrefValueMatch, DevicePrefValueWide}},
		{Key: DevicePrefKeyDeviceTrayHeight, Values: []DevicePrefValue{
			DevicePrefValuePct50, DevicePrefValuePct60, DevicePrefValuePct70, DevicePrefValuePct80, DevicePrefValuePct90,
		}},
		{Key: DevicePrefKeyDeviceAssistantTokenSpeed, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceAgentIconBackdrop, Values: []DevicePrefValue{DevicePrefValueNone, DevicePrefValueCircle}},
		{Key: DevicePrefKeyDeviceAgentEngineBadge, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceTurnLoadingIcon, Values: []DevicePrefValue{
			DevicePrefValueAuto, DevicePrefValuePersona, DevicePrefValueArc, DevicePrefValueRing, DevicePrefValueGrid, DevicePrefValuePulse,
		}},
		{Key: DevicePrefKeyDeviceTurnLoadingSurface, Values: []DevicePrefValue{
			DevicePrefValuePlain, DevicePrefValueCapsule, DevicePrefValueGlow,
		}},

		// Sidebar and navigation local preferences.
		{Key: DevicePrefKeyDeviceSidebarIcons, Values: []DevicePrefValue{DevicePrefValueMonochrome, DevicePrefValueColored}},
		{Key: DevicePrefKeyDevicePhoneNav, Values: []DevicePrefValue{DevicePrefValueSwitch, DevicePrefValueTabs}},
		{Key: DevicePrefKeyDeviceNavRailSide, Values: []DevicePrefValue{DevicePrefValueRight, DevicePrefValueLeft}},
		{Key: DevicePrefKeyDeviceSidebarConversationTree, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceSidebarDirectionsOrder, Values: []DevicePrefValue{DevicePrefValueManual, DevicePrefValueRecent}},
		{Key: DevicePrefKeyDeviceSidebarTimeSort, Values: []DevicePrefValue{
			DevicePrefValueOff, DevicePrefValueMinute, DevicePrefValueHour, DevicePrefValueDay,
		}},
		{Key: DevicePrefKeyDeviceSidebarUsageMode, Values: []DevicePrefValue{
			DevicePrefValueOff, DevicePrefValueAttention, DevicePrefValueAlways,
		}},
		{Key: DevicePrefKeyDeviceSidebarRecentCount, Values: []DevicePrefValue{
			DevicePrefValueCount5, DevicePrefValueCount10, DevicePrefValueCount15, DevicePrefValueCount25,
		}},
		{Key: DevicePrefKeyDeviceConversationTopicsBar, Values: devicePrefOnOff},

		// General, chat, and translation local preferences.
		{Key: DevicePrefKeyDeviceReplyMotion, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceStarredMessages, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceNeedsYouAutoOpen, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceMainChatReturnPosition, Values: []DevicePrefValue{DevicePrefValueLatest, DevicePrefValueRestore}},
		{Key: DevicePrefKeyDeviceTranslateReplyMode, Values: []DevicePrefValue{DevicePrefValueBilingual, DevicePrefValueTranslation}},

		// Notification and messaging local preferences.
		{Key: DevicePrefKeyDeviceAttentionSound, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceSystemNotify, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceSystemNotifyAlways, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceMessagesHome, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceMessagesMixAgents, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceMessagesMixCodingAgents, Values: devicePrefOnOff},

		// Safety confirmation preference: requires explicit owner confirmation and stays protected from unattended CLI writes.
		{Key: DevicePrefKeyDeviceConfirmOutwardActions, Values: devicePrefOnOff, Protected: true},

		// Agents, terminal, shortcuts, integrations, usage, and code-view local preferences.
		{Key: DevicePrefKeyDeviceAgentOpen, Values: []DevicePrefValue{DevicePrefValuePanel, DevicePrefValuePage}},
		{Key: DevicePrefKeyDeviceTerminalDefaultMode, Values: []DevicePrefValue{DevicePrefValueFull, DevicePrefValuePane, DevicePrefValueLast}},
		{Key: DevicePrefKeyDeviceTerminalAppearance, Values: []DevicePrefValue{DevicePrefValuePage, DevicePrefValueLight, DevicePrefValueDark}},
		{Key: DevicePrefKeyDeviceTerminalCursorStyle, Values: []DevicePrefValue{DevicePrefValueBlock, DevicePrefValueBar, DevicePrefValueUnderline}},
		{Key: DevicePrefKeyDeviceTerminalCursorBlink, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceTerminalWrap, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceTerminalWatch, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceTerminalMouse, Values: []DevicePrefValue{DevicePrefValueLocal, DevicePrefValueProgram}},
		{Key: DevicePrefKeyDeviceSidebarTerminals, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceSidebarShell, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDevicePutInTerminal, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceAgentDetails, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceBotmuxTranscriptMode, Values: []DevicePrefValue{DevicePrefValueDecode, DevicePrefValueAll}},
		{Key: DevicePrefKeyDeviceAgentSettingsApplyAll, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceShortcutsEnabled, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceIntegrationsHideUnconfigured, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceIntegrationsLayout, Values: []DevicePrefValue{DevicePrefValueFlat, DevicePrefValueGrouped}},
		{Key: DevicePrefKeyDeviceUsagePercentScale, Values: []DevicePrefValue{DevicePrefValueRemaining, DevicePrefValueUsed}},
		{Key: DevicePrefKeyDeviceUsageViewMode, Values: []DevicePrefValue{DevicePrefValueCards, DevicePrefValueTable}},
		{Key: DevicePrefKeyDeviceUsageTimelineOpen, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceDiffMode, Values: []DevicePrefValue{DevicePrefValueUnified, DevicePrefValueSplit}},
		{Key: DevicePrefKeyDeviceCodeWrap, Values: devicePrefOnOff},
		{Key: DevicePrefKeyDeviceDiffWhitespace, Values: devicePrefOnOff},
	}
	// Retired/graduated device preferences kept on the wire for A6 rolling-upgrade compatibility (#40233).
	// They are omitted from DevicePrefOptions / FilterDevicePrefOptions listings while remaining addressable
	// via LookupDevicePrefOption so older hubs, CLIs, and callers do not fail with invalid.
	retiredDevicePrefCatalog = []DevicePrefOption{
		{Key: DevicePrefKeyDeviceLabsStagedNewAgent, Values: devicePrefOnOff},
	}
)

// DevicePrefOptions returns a defensive copy of all allowlisted device preference options.
func DevicePrefOptions() []DevicePrefOption {
	out := make([]DevicePrefOption, len(devicePrefCatalog))
	for i, opt := range devicePrefCatalog {
		opt.Values = slices.Clone(opt.Values)
		out[i] = opt
	}
	return out
}

// FilterDevicePrefOptions returns the allowlisted device preference options matching query (case-insensitive substring
// on key or allowed values). An empty query returns the full list.
func FilterDevicePrefOptions(query string) []DevicePrefOption {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return DevicePrefOptions()
	}
	tokens := strings.Fields(q)
	out := make([]DevicePrefOption, 0, len(devicePrefCatalog))
	for _, opt := range devicePrefCatalog {
		haystack := strings.ToLower(string(opt.Key))
		matched := true
		for _, tok := range tokens {
			if !strings.Contains(haystack, tok) {
				matched = false
				break
			}
		}
		if matched {
			opt.Values = slices.Clone(opt.Values)
			out = append(out, opt)
		}
	}
	return out
}

// LookupDevicePrefOption returns the catalog descriptor for key if it is allowlisted (including retired wire keys kept
// for A6 rolling-upgrade compatibility).
func LookupDevicePrefOption(key DevicePrefKey) (DevicePrefOption, bool) {
	for _, opt := range devicePrefCatalog {
		if opt.Key == key {
			opt.Values = slices.Clone(opt.Values)
			return opt, true
		}
	}
	for _, opt := range retiredDevicePrefCatalog {
		if opt.Key == key {
			opt.Values = slices.Clone(opt.Values)
			return opt, true
		}
	}
	return DevicePrefOption{}, false
}
