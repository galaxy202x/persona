// Package safetyrefusal recognizes provider safety refusals so blind background auto-retries (such as WaitTransient
// "Continue" or scheduled provider recovery) never replay a refused turn. Explicit switch, mode-change, continuation,
// predecessor-release, and to-do recovery paths are not blocked by provider safety refusals, while refusal notices and
// Session.ModelFallback stay visible. Its Gate (gate.go) keeps automatic messages out of a refused conversation.
//
//persona:layer library
package safetyrefusal

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// BlocksAutoRetry reports whether session c's current turn error is a provider safety refusal or an unavailable
// refusal fallback that must not trigger automatic background retries. An earlier model_refusal_fallback followed by a
// non-safety turn error (such as 503 or quota exhaustion) returns false.
func BlocksAutoRetry(c proto.Session, turnErrorCode string) bool {
	return turnErrorCode == proto.TurnErrorModelFallbackUnavailable || Text(c.TurnError)
}

// Text reports whether text reads as a provider safety refusal. The web's safeguardsError has the same words, for an
// error no code names; testdata/texts.json holds both to them.
func Text(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return false
	}
	return strings.Contains(t, "safeguards flagged") ||
		(strings.Contains(t, "can't help with this") && strings.Contains(t, "start a new session to continue")) ||
		strings.Contains(t, "safety classifier refused") ||
		strings.Contains(t, "safety_classifier") ||
		strings.Contains(t, "safety refusal") ||
		strings.Contains(t, "content_filter") ||
		strings.Contains(t, "flagged for possible cybersecurity risk") || // Codex cyber_policy
		strings.Contains(t, "flagged for possible biological risk") || // Codex bio_policy
		strings.Contains(t, "limited access to this content for safety reasons") || // Codex invalid_prompt
		strings.Contains(t, "safeguards sometimes flag") || // Claude Code 2.1.353 "can't respond to your last message"
		strings.Contains(t, "prohibited content guidelines") || // Gemini content safety filter
		strings.Contains(t, `"stop_reason":"refusal"`) ||
		strings.Contains(t, `"stop_reason": "refusal"`)
}
