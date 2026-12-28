package inboxsettings

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func ParseMachine(raw json.RawMessage) *string {
	var machine *string
	if json.Unmarshal(raw, &machine) != nil {
		return nil
	}
	return machine
}

func ValidAutoStartDelay(minutes int) bool {
	return minutes >= 0 && minutes <= assistantwire.MaxInboxAutoStartDelayMinutes
}

func ValidAutoStartDelaySeconds(seconds int) bool {
	return seconds >= 0 && seconds <= assistantwire.MaxInboxAutoStartDelaySeconds
}

func ValidConcurrency(count int) bool {
	return count >= assistantwire.MinInboxAgentConcurrency && count <= assistantwire.MaxInboxAgentConcurrency
}

func ValidGroupDebounce(seconds int) bool {
	return seconds >= 0 && seconds <= assistantwire.MaxInboxGroupDebounceSeconds
}

func ValidDMDebounce(seconds int) bool {
	return seconds >= 0 && seconds <= assistantwire.MaxInboxDMDebounceSeconds
}

func ValidActiveChatCooldown(seconds int) bool {
	return seconds >= 0 && seconds <= assistantwire.MaxInboxActiveChatCooldownSeconds
}

func ValidSessionReuse(minutes int) bool {
	return minutes >= 0 && minutes <= assistantwire.MaxInboxSessionReuseMinutes
}
