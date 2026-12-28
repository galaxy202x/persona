package memoryapp

import (
	"os"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// Standing warning lines are operational signals, not delivery limits: an over-threshold section is still sent in
// full. The main conversation, direction leaders and space leaders share the larger default; every other role uses
// the smaller one. Selection is by MemoryRole only, never by CallerScene: a space leader still has caller scene
// work_space.
const (
	StandingWarnMainBytes  = 24 << 10
	StandingWarnOtherBytes = 8 << 10

	// EnvStandingWarnBytes overrides both role defaults when set to a positive byte count. The two role-specific
	// variables take precedence for their own class and leave the other class at its default or global override.
	EnvStandingWarnBytes      = "PERSONA_MEMORY_STANDING_WARN_BYTES"
	EnvStandingWarnMainBytes  = "PERSONA_MEMORY_STANDING_WARN_MAIN_BYTES"
	EnvStandingWarnOtherBytes = "PERSONA_MEMORY_STANDING_WARN_OTHER_BYTES"
)

// StandingReceiver reduces the role to the low-cardinality receiver label used by logs and metrics. Only the exact
// main and leader roles are named; an empty or unknown role is other.
func StandingReceiver(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "main", "leader":
		return strings.ToLower(strings.TrimSpace(role))
	default:
		return "other"
	}
}

// StandingWarnBytes resolves the warning threshold for role: a valid role-specific override, then the global override,
// then 24 KiB for main/leader and 8 KiB for every other role. Invalid, zero and negative values are ignored.
func StandingWarnBytes(role string, getenv func(string) string) int {
	if getenv == nil {
		getenv = os.Getenv
	}
	receiver := StandingReceiver(role)
	specific := EnvStandingWarnOtherBytes
	fallback := StandingWarnOtherBytes
	if receiver != "other" {
		specific = EnvStandingWarnMainBytes
		fallback = StandingWarnMainBytes
	}
	if n, ok := positiveByteOverride(getenv(specific)); ok {
		return n
	}
	if n, ok := positiveByteOverride(getenv(EnvStandingWarnBytes)); ok {
		return n
	}
	return fallback
}

func positiveByteOverride(raw string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// StandingTextBytes is the UTF-8 byte total of the entry text as the standing renderer emits it, excluding the
// heading, stable row IDs and bullets. Applicability adds no tail to standing rows.
func StandingTextBytes(entries []proto.AssistantEntry) int {
	total := 0
	for _, e := range entries {
		total += len(standingText(e))
	}
	return total
}
