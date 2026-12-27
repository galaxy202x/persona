package assistant

import (
	"strconv"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// FirstRegistrationBaseline reports whether a process still has no registered supervision
// identity: no role and no instructions. The hub records the Main/Leader assignment only after the
// session id comes back, so an identity-carrying send against this empty baseline is the initial
// registration (#41245), not an Ordinary -> Main/Leader change. Once either baseline field is set,
// a genuine role change returns false, and a supervision delivery then still waits for idle. Callers additionally require the
// incoming role to be set where the send path knows it (the Claude process path).
func FirstRegistrationBaseline(baselineRole assistantwire.SupervisionRole, baselineInstructions string) bool {
	return baselineRole == assistantwire.SupervisionRoleNone && baselineInstructions == ""
}

// DeferredPolicyNotice is the operator log line for a supervision policy update deferred while the
// runtime works: a same-role wording revision (#29571), or a changed role, the first Main/Leader
// registration against an empty baseline (#41245) included.
func DeferredPolicyNotice(sameRoleRevision bool, from, to assistantwire.SupervisionRole) string {
	if sameRoleRevision {
		return "supervision policy text revised for the same role (" + string(to) + ") while the runtime works: the message goes in on the current text, the new text with the first message once idle"
	}
	return "task follow-up role changed (" + strconv.Quote(string(from)) + " to " + strconv.Quote(string(to)) + ") while the runtime works: the message goes in on the running text, the policy with the first idle message"
}
