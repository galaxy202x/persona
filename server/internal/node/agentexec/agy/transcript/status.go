package transcript

import "strings"

// stepType normalizes Antigravity step types, stripping CORTEX_STEP_TYPE_.
func stepType(raw string) string {
	return strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(raw)), "CORTEX_STEP_TYPE_")
}

// stepSource normalizes Antigravity step sources, stripping CORTEX_STEP_SOURCE_.
func stepSource(raw string) string {
	return strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(raw)), "CORTEX_STEP_SOURCE_")
}

// stepStatus normalizes Antigravity step statuses, stripping CORTEX_STEP_STATUS_.
func stepStatus(raw string) string {
	return strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(raw)), "CORTEX_STEP_STATUS_")
}

// stepIsDone reports whether an Antigravity step status is DONE or FINISHED (short or prefixed).
func stepIsDone(raw string) bool {
	switch stepStatus(raw) {
	case "DONE", "FINISHED":
		return true
	default:
		return false
	}
}

// liveStatus reports whether an Antigravity step or task status is still active.
func liveStatus(raw string) bool {
	switch stepStatus(raw) {
	case "RUNNING", "PENDING", "IN_PROGRESS", "QUEUED":
		return true
	default:
		return false
	}
}
