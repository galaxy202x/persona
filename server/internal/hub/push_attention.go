package hub

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

// Attention modes, as the hub delivers pushes in them (#13503, docs/server/server.md "Attention modes"). The mode is the
// assistant's to keep: the user sets it through the manager's routes, and the manager reports it in its profile
// (assistantwire.Profile.Attention), which the hub keeps across a restart like the rest of the profile. The hub only
// reads it when it filters a push: in a mode other than normal the grading filter runs regardless of the switch, and
// assistantwire.DecideAttention says what the mode does to each level. A mode never writes the switch, so
// when the mode ends (the hub reads its end itself, Attention.Effective) the switch is what it was.

// attentionMode is the attention mode in the assistant's last profile (nil: normal).
func (h *Hub) attentionMode() *assistantwire.Attention {
	return h.assistantProfile().Attention
}

// attentionNow is the mode in force now: normal when none was reported or its time is over.
func (p *Pusher) attentionNow() assistantwire.Attention {
	if p == nil || p.attention == nil {
		return assistantwire.Attention{Mode: assistantwire.AttentionNormal}
	}
	return p.attention().Effective(p.now())
}

// filteringFor checks the active attention mode and the owner's grading switch.
// Extension layers cannot change the switch.
func (p *Pusher) filteringFor(manager string) bool {
	if p == nil {
		return false
	}
	if p.attentionNow().Active() {
		return true
	}
	cfg, _ := p.effectiveGradingFor(context.Background(), manager)
	return cfg.Enabled
}

// attentionHushes: quiet mode is in force, so every push it lets go goes without a sound (hushed): the stricter of it
// and a device's quiet hours.
func (p *Pusher) attentionHushes() bool {
	return p != nil && p.attentionNow().Mode == assistantwire.AttentionQuiet
}

// hushRule is rule as the attention mode leaves it: every device hushed in quiet mode, else rule unchanged.
func (p *Pusher) hushRule(rule quietRule) quietRule {
	if p.attentionHushes() {
		return quietHushAll
	}
	return rule
}

// attentionPush delegates to the pure rule beside the grading evaluator.
func attentionPush(policy pushPolicy, level string) assistantwire.AttentionPush {
	return pushburst.AttentionPush(gradingPolicyOf(policy), level)
}
