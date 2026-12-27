package taskcaps

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// PreparedSettingAutonomousEligible performs the hub's independent secondary security validation
// for retained prepared approvals. Even if a manager sends Autonomous=true, the hub refuses any
// physical secret/form, elicitation, Private card, OwnerProposal, DecisionInPerson, protected
// secret/auth tool, OAuth/login link, sensitive setting key, cross-space borrow toggle, or attempt
// to self-escalate assistant.orchestration_policy / assistant.permission_tier to full access.
func PreparedSettingAutonomousEligible(ix proto.Interaction) bool {
	if ix.Kind != "" && ix.Kind != proto.IxPermission {
		return false
	}
	if ix.Secret || len(ix.Fields) > 0 || ix.Elicitation != nil || ix.Private || ix.OwnerProposal {
		return false
	}
	if ix.DecisionClass == proto.DecisionInPerson {
		return false
	}
	tool := strings.TrimSpace(ix.ToolName)
	if inner, ok := compat.PersonaMCPTool(tool); ok {
		tool = inner
	}
	switch tool {
	case "", proto.SecretRunTool, proto.SecretHandoffTool, proto.CommandInputTool,
		"secret_store", "personal_unlock", "auth_relay", "ask_user", "ui_confirm", "urgent_call":
		return false
	}
	if proto.HasStructuredAuthChallenge(ix) || toolInputHasProtectedOwnerAction(ix.ToolInput) {
		return false
	}
	if tool == "persona_settings" {
		return PersonaSettingsAutonomousEligible(ix.ToolInput)
	}
	return true
}

func toolInputHasProtectedOwnerAction(raw json.RawMessage) bool {
	var p struct {
		OwnerAction string `json:"owner_action"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &p) != nil {
		return false
	}
	a := strings.TrimSpace(p.OwnerAction)
	return a == "personal_unlock" || a == "login" || a == "second_factor"
}

type settingPayload struct {
	Action   string           `json:"action"`
	Key      string           `json:"key"`
	Value    json.RawMessage  `json:"value"`
	After    string           `json:"after"`
	Redacted bool             `json:"redacted"`
	Changes  []settingPayload `json:"changes"`
}

// PersonaSettingsAutonomousEligible performs the hub's independent secondary validation for persona_settings
// single and batch payloads so neither orchestration_policy nor permission_tier can self-escalate cardlessly.
func PersonaSettingsAutonomousEligible(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	var payload settingPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false
	}
	check := func(it settingPayload) bool {
		if it.Redacted || sensitiveSettingKey(it.Key) {
			return false
		}
		key := strings.TrimSpace(it.Key)
		if proto.IsExtensionSkipWriteApprovalKey(key) {
			return false
		}
		switch strings.ToLower(key) {
		case "assistant.cross_space_borrow_enabled", "assistant.cross_space_borrow",
			"execution.discovered_opt_in", "assistant.park_watch_auto_approve":
			return false
		case "assistant.orchestration_policy":
			var next string
			if (len(it.Value) > 0 && json.Unmarshal(it.Value, &next) == nil && strings.EqualFold(strings.TrimSpace(next), "autonomous")) ||
				strings.EqualFold(strings.TrimSpace(it.After), "autonomous") {
				return false
			}
		case "assistant.permission_tier":
			var next string
			if len(it.Value) > 0 && json.Unmarshal(it.Value, &next) == nil {
				switch strings.ToLower(strings.TrimSpace(next)) {
				case "bypasspermissions", "bypass", "danger", "full", "autonomous":
					return false
				}
			}
			switch strings.ToLower(strings.TrimSpace(it.After)) {
			case "bypasspermissions", "bypass", "danger", "full", "autonomous":
				return false
			}
		}
		return true
	}
	if strings.EqualFold(strings.TrimSpace(payload.Action), "batch") || len(payload.Changes) > 0 {
		if payload.Redacted || len(payload.Changes) == 0 {
			return false
		}
		for _, ch := range payload.Changes {
			if !check(ch) {
				return false
			}
		}
		return true
	}
	return check(payload)
}

func sensitiveSettingKey(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	switch key {
	case "assistant.idle_auto_compact_tokens", "assistant.agy_idle_auto_compact_tokens", "assistant.main_auto_compact_tokens":
		return false
	case "mail.accounts":
		return true
	}
	if lower := strings.ToLower(key); strings.HasPrefix(lower, "direction.") &&
		((strings.HasSuffix(lower, ".prompt") && len(lower) > len("direction..prompt")) ||
			(strings.HasSuffix(lower, ".auto_review_policy") && len(lower) > len("direction..auto_review_policy"))) {
		return false
	}
	if proto.SecretKey(key) {
		return true
	}
	for _, seg := range strings.FieldsFunc(key, func(r rune) bool { return r == '.' || r == '/' || r == ':' }) {
		if proto.SecretKey(seg) {
			return true
		}
	}
	return false
}
